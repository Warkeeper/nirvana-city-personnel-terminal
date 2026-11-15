package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func transferEnv(t *testing.T, balance int64) *testEnv {
	t.Helper()
	e := newTestEnv(t)
	e.openCity(t, "账房")
	e.enterPlayer(t, "payer", "01234", "林青", balance)
	var state AppState
	if status := e.writeJSON(t, http.MethodPost, "/api/v1/residents/npc", NPCInput{
		Code: "1234", Name: "林青", Identity: "保安部",
	}, "payee", &state); status != 200 {
		t.Fatalf("create payee: %d", status)
	}
	return e
}

func assertTransferBalances(t *testing.T, s *Store, from, to int64) {
	t.Helper()
	for code, want := range map[string]int64{"01234": from, "1234": to} {
		var balance int64
		if err := s.db.QueryRow("SELECT balance FROM residents WHERE code = ?", code).Scan(&balance); err != nil || balance != want {
			t.Fatalf("balance of %s = %d, want %d (%v)", code, balance, want, err)
		}
	}
}

func TestGoldTransferAndVoid(t *testing.T) {
	for _, direction := range []string{GoldIn, GoldOut} {
		t.Run(direction, func(t *testing.T) {
			e := transferEnv(t, 5)
			ctx := context.Background()
			payload := GoldTransferInput{" 01234 ", "1234", 5}
			var state AppState
			for range 2 {
				if status := e.writeJSON(t, http.MethodPost, "/api/v1/gold/transfers", payload, "transfer", &state); status != 200 {
					t.Fatalf("POST transfer: %d", status)
				}
			}
			if len(state.Session.Records) != 2 || state.Stats.DailyExpense != 0 {
				t.Fatalf("records=%+v stats=%+v", state.Session.Records, state.Stats)
			}
			assertTransferBalances(t, e.store, 0, 5)
			in, out := state.Session.Records[0], state.Session.Records[1]
			wantRemark := "转账｜2026/6/18 15:00:00，林青（01234）转给林青（1234）5 根金条"
			if in.TypeCode != GoldIn || in.Code != "1234" || in.Amount != 5 || in.Balance != 5 ||
				out.TypeCode != GoldOut || out.Code != "01234" || out.Amount != -5 || out.Balance != 0 ||
				in.TransferID == "" || in.TransferID != out.TransferID || in.Time != out.Time ||
				in.Operator != "账房" || out.Operator != in.Operator || in.Remark != wantRemark || out.Remark != wantRemark {
				t.Fatalf("unexpected transfer rows: %+v, %+v", in, out)
			}
			e.gold(t, "spent", "1234", GoldOut, 4)
			for _, id := range []int64{findRecordID(t, state, direction), in.ID, out.ID} {
				if _, err := e.store.VoidGoldRecord(ctx, id); err != nil {
					t.Fatal(err)
				}
				assertTransferBalances(t, e.store, 5, -4)
			}
			records, err := e.store.loadGoldRecords(ctx)
			if err != nil || len(records) != 3 || records[0].Voided || !records[1].Voided || !records[2].Voided {
				t.Fatalf("voided records: %+v, %v", records, err)
			}
			e.closeCity(t, "closed")
			if _, err := e.store.CreateGoldTransfer(ctx, payload, "transfer"); err != nil {
				t.Fatal(err)
			}
			assertTransferBalances(t, e.store, 5, -4)
			payload.Amount = 1
			if _, err := e.store.CreateGoldTransfer(ctx, payload, "transfer"); !errors.Is(err, ErrConflict) {
				t.Fatalf("changed payload reused receipt: %v", err)
			}
			if _, err := e.store.CreateGoldTransfer(ctx, payload, "offline"); err != nil {
				t.Fatal(err)
			}
			records, err = e.store.loadGoldRecords(ctx)
			if err != nil || len(records) != 5 || records[0].Operator != "" || records[1].Operator != "" {
				t.Fatalf("closed city transfer: %+v, %v", records, err)
			}
			if _, err := e.store.VoidGoldRecord(ctx, records[0].ID); !errors.Is(err, ErrBadRequest) {
				t.Fatalf("closed city void: %v", err)
			}
		})
	}
}

func TestGoldTransferRollbackAndConcurrentRequests(t *testing.T) {
	e := transferEnv(t, 5)
	ctx := context.Background()
	in := GoldTransferInput{"01234", "1234", 5}
	for _, bad := range []GoldTransferInput{{"01234", " 01234", 1}, {"01234", "1234", 0},
		{"01234", "1234", -1}, {"01234", "1234", 6}, {"01234", "missing", 1}} {
		if _, err := e.store.CreateGoldTransfer(ctx, bad, "retry"); err == nil {
			t.Fatalf("invalid transfer accepted: %+v", bad)
		}
	}
	if _, err := e.store.db.Exec(`CREATE TRIGGER fail_credit BEFORE INSERT ON gold_records
		WHEN NEW.record_type = 'in' BEGIN SELECT RAISE(ABORT, 'test credit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.CreateGoldTransfer(ctx, in, "retry"); err == nil {
		t.Fatal("expected second posting to fail")
	}
	assertTransferBalances(t, e.store, 5, 0)
	for _, table := range []string{"gold_records", "gold_transfer_requests"} {
		var count int
		if err := e.store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("rollback %s: %d, %v", table, count, err)
		}
	}
	if _, err := e.store.db.Exec("DROP TRIGGER fail_credit"); err != nil {
		t.Fatal(err)
	}
	run := func(keys []string) int {
		t.Helper()
		start := make(chan struct{})
		results := make(chan error, len(keys))
		for _, key := range keys {
			go func() {
				<-start
				_, err := e.store.CreateGoldTransfer(ctx, in, key)
				results <- err
			}()
		}
		close(start)
		var ok int
		for range keys {
			err := <-results
			if err == nil {
				ok++
			} else if !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "还差") {
				t.Fatalf("concurrent transfer: %v", err)
			}
		}
		return ok
	}
	if got := run([]string{"retry", "retry", "retry", "retry"}); got != 4 {
		t.Fatalf("same-key successes: %d", got)
	}
	assertTransferBalances(t, e.store, 0, 5)
	e.gold(t, "more", "01234", GoldIn, 5)
	if got := run([]string{"one", "two", "three", "four"}); got != 1 {
		t.Fatalf("separate transfers succeeded: %d", got)
	}
	assertTransferBalances(t, e.store, 0, 10)
}

func TestGoldTransferExcelRoundTrip(t *testing.T) {
	e := transferEnv(t, 15)
	ctx := context.Background()
	e.gold(t, "ordinary", "01234", GoldOut, 5)
	for i := range 2 {
		if _, err := e.store.CreateGoldTransfer(ctx, GoldTransferInput{"01234", "1234", 5}, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	data, err := e.store.ExportData(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := writeMergeWorkbook(t, data)
	dest := newMergeStore(t)
	for range 2 {
		if _, err := dest.MergeWorkbook(ctx, path); err != nil {
			t.Fatal(err)
		}
	}
	assertTransferBalances(t, dest, 0, 10)
	records, err := dest.loadGoldRecords(ctx)
	if err != nil || len(records) != 5 {
		t.Fatalf("reimported records: %+v (%v)", records, err)
	}
	if _, err := dest.VoidGoldRecord(ctx, records[0].ID); err != nil {
		t.Fatal(err)
	}
	assertTransferBalances(t, dest, 5, 5)
	records, err = dest.loadGoldRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var voided int
	for _, r := range records {
		if r.Voided {
			voided++
			if r.TransferID == "" || r.TransferID != records[0].TransferID {
				t.Fatalf("voided unrelated record: %+v", r)
			}
		}
	}
	if voided != 2 {
		t.Fatalf("voided rows = %d", voided)
	}
	sheet := sheetByName(data, "金条流水")
	sheet.Rows = sheet.Rows[:len(sheet.Rows)-1]
	if _, err := dest.MergeWorkbook(ctx, writeMergeWorkbook(t, data)); err == nil {
		t.Fatal("accepted an incomplete transfer")
	}
	assertTransferBalances(t, dest, 5, 5)
}

func TestGoldTransferRenameAndSync(t *testing.T) {
	e := transferEnv(t, 5)
	ctx := context.Background()
	in := GoldTransferInput{"01234", "1234", 5}
	state, err := e.store.CreateGoldTransfer(ctx, in, "rename-test")
	if err != nil {
		t.Fatal(err)
	}
	record := state.Session.Records[1]
	var count int
	if err := e.store.db.QueryRow("SELECT COUNT(*) FROM ncpt_sync_outbox WHERE entity_type = 'gold'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("queued gold projections: %d, %v", count, err)
	}
	status := e.writeJSON(t, http.MethodPatch, "/api/v1/residents/01234/profile", map[string]string{"code": "001234", "name": "新名字"}, "rename", &state)
	if status != 200 {
		t.Fatalf("rename status %d", status)
	}
	projected, _, found, err := e.store.ncptGoldByID(ctx, fmt.Sprint(record.ID))
	if err != nil || !found || projected.ResidentCode != "001234" || projected.Remark != record.Remark || projected.Amount != -5 {
		t.Fatalf("gold snapshot after rename: %+v, %v", projected, err)
	}
	if _, err := e.store.CreateGoldTransfer(ctx, in, "rename-test"); err != nil {
		t.Fatalf("retry after renumber: %v", err)
	}
	if _, err := e.store.VoidGoldRecord(ctx, record.ID); err != nil {
		t.Fatal(err)
	}
	projected, _, found, err = e.store.ncptGoldByID(ctx, fmt.Sprint(record.ID))
	if err != nil || !found || !projected.Voided || projected.Remark != record.Remark {
		t.Fatalf("voided projection: %+v, %v", projected, err)
	}
	var balance int
	if err := e.store.db.QueryRow("SELECT balance FROM residents WHERE code = '001234'").Scan(&balance); err != nil || balance != 5 {
		t.Fatalf("renumbered balance=%d, %v", balance, err)
	}
}

func TestConcurrentTransferExportMatchesBalances(t *testing.T) {
	e := transferEnv(t, 60)
	ctx := context.Background()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		for i := range 60 {
			if _, err := e.store.CreateGoldTransfer(ctx, GoldTransferInput{"01234", "1234", 1}, fmt.Sprint(i)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	<-started
	var mismatch error
	for range 60 {
		book, err := e.store.ExportData(ctx)
		if err != nil {
			mismatch = err
			break
		}
		records := len(sheetByName(book, "金条流水").Rows)
		posted := records / 2
		for _, resident := range sheetByName(book, "数据库").Rows {
			want := posted
			if resident["编号"] == "01234" {
				want = 60 - posted
			}
			if records%2 != 0 || resident["金条余额"] != strconv.Itoa(want) {
				mismatch = fmt.Errorf("export with %d ledger rows: balance %s for %s, want %d", records, resident["金条余额"], resident["编号"], want)
				break
			}
		}
		if mismatch != nil {
			break
		}
		snapshot, err := e.store.BuildNCPTSyncRequest(ctx)
		if err != nil {
			mismatch = err
			break
		}
		checkSync := func(residents []NCPTResidentInput, records []NCPTGoldInput) error {
			if len(records)%2 != 0 || len(residents) != 2 {
				return fmt.Errorf("incomplete snapshot: %d records, %d residents", len(records), len(residents))
			}
			for _, resident := range residents {
				want := len(records) / 2
				if resident.Code == "01234" {
					want = 60 - want
				}
				if resident.Balance != want {
					return fmt.Errorf("sync snapshot with %d records: %s balance %d, want %d", len(records), resident.Code, resident.Balance, want)
				}
			}
			return nil
		}
		if mismatch = checkSync(snapshot.Residents, snapshot.GoldRecords); mismatch != nil {
			break
		}
		change, _, err := e.store.buildNCPTChange(ctx, ncptOutboxEntry{EntityType: "calibration"})
		if err != nil {
			mismatch = err
			break
		}
		if mismatch = checkSync(change.Residents, change.GoldRecords); mismatch != nil {
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if mismatch != nil {
		t.Fatal(mismatch)
	}
}

func TestTransferDoesNotOverflowDailyExpense(t *testing.T) {
	e := transferEnv(t, math.MaxInt64)
	e.gold(t, "allocated", "01234", GoldAllocate, 1)
	state, err := e.store.CreateGoldTransfer(t.Context(), GoldTransferInput{"01234", "1234", math.MaxInt64}, "large-transfer")
	if err != nil {
		t.Fatal(err)
	}
	if state.Stats.DailyExpense != 1 || len(state.Session.Records) != 3 {
		t.Fatalf("expense=%d rows=%d", state.Stats.DailyExpense, len(state.Session.Records))
	}
}
