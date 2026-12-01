package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"testing"
)

func TestIdentityIncomeLifetimeAndPreview(t *testing.T) {
	e := newTestEnv(t)
	s, ctx := e.store, context.Background()
	e.openCity(t, "身份验收")
	e.enterPlayer(t, "player", "00123", "林安", 0)
	e.enterPlayer(t, "other", "123", "小周", 0)
	const department = "九龙资源回收有限公司"
	const intern = department + "实习完成"
	const employee = department + "正式员工"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.UpsertNPC(ctx, NPCInput{Code: "001", Name: "组织账户", Balance: 20})
	must(err)
	preview := func(code, target, reason string) IdentityPreview {
		t.Helper()
		var p IdentityPreview
		q := url.Values{"code": {code}, "identity": {target}}
		e.getJSON(t, "/api/v1/identity/preview?"+q.Encode(), &p)
		if p.Reason != reason {
			t.Fatalf("preview %s %s = %+v, want %s", code, target, p, reason)
		}
		return p
	}
	without := preview("00123", intern, "unbound")
	st, err := s.SaveCompany(ctx, Company{AccountCode: "001", Name: "九龙组", Department: department})
	must(err)
	org := st.Session.Companies[0].Company
	if _, err = s.setIdentity(ctx, "00123", intern, &without); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale preview: %v", err)
	}
	p := preview("00123", intern, "credit")
	if p.Amount != 2 || p.AccountCode != "001" || p.Remark != "居民林安（00123）完成九龙资源回收有限公司实习" {
		t.Fatal(p)
	}
	payload := map[string]any{"code": "00123", "identity": intern, "preview": p}
	for i := 0; i < 2; i++ {
		if status := e.writeJSON(t, "POST", "/api/v1/identity", payload, "income-request", &st); status != 200 {
			t.Fatal(status)
		}
	}
	if st.IdentityResult == nil || st.IdentityResult.Amount != 2 || st.Session.Companies[0].Balance != 22 || st.Stats.DailyExpense != -2 {
		t.Fatal(st.IdentityResult, st.Stats)
	}
	preview("00123", intern, "unchanged")
	_, err = s.DeleteIdentityHistory(ctx, findPlayer(t, *st, "00123").IdentityHistory[0].ID)
	must(err)
	_, err = s.VoidGoldRecord(ctx, st.Session.Records[0].ID)
	must(err)
	_, err = s.UpdateResident(ctx, "00123", "000123", "林安", "")
	must(err)
	preview("000123", department+"实习结束", "unchanged")
	_, err = s.SetIdentity(ctx, "000123", "自由人")
	must(err)
	preview("000123", intern, "reached")
	_, err = s.SetIdentity(ctx, "000123", employee)
	must(err)
	preview("123", employee, "credit")
	// First arrival without a binding consumes only this resident's department/stage.
	st, err = s.SetIdentity(ctx, "123", "物资部正式员工")
	must(err)
	if st.IdentityResult.Reason != "unbound" || st.IdentityResult.StageAmount != 10 {
		t.Fatal(st.IdentityResult)
	}
	org.Department = "物资部"
	_, err = s.SaveCompany(ctx, org)
	must(err)
	_, err = s.SetIdentity(ctx, "123", "自由人")
	must(err)
	preview("123", "物资部正式员工", "reached")
	_, err = s.UpsertNPC(ctx, NPCInput{Code: "02", Name: "其他账户"})
	must(err)
	_, err = s.SaveCompany(ctx, Company{AccountCode: "02", Name: "重复", Department: "物资部"})
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	preview("001", "物资部实习完成", "ineligible")
}

func TestOperatingIncomeConcurrencyAndAllocationRoundTrip(t *testing.T) {
	e := newTestEnv(t)
	s, ctx := e.store, context.Background()
	e.openCity(t, "入账验收")
	e.enterPlayer(t, "enter", "007", "阿七", 0)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.UpsertNPC(ctx, NPCInput{Code: "07", Name: "城防账户", Balance: math.MaxInt64})
	check(err)
	_, err = s.SaveCompany(ctx, Company{AccountCode: "07", Name: "城防", Department: "城防部"})
	check(err)
	if _, err = s.SetIdentity(ctx, "007", "城防部正式员工"); !errors.Is(err, ErrBadRequest) {
		t.Fatal(err)
	}
	p, err := s.PreviewIdentity(ctx, "007", "城防部正式员工")
	check(err)
	if p.Current != "城防部实习中" || p.Reason != "credit" {
		t.Fatalf("partial posting: %+v", p)
	}
	_, err = s.db.Exec("UPDATE residents SET balance=5 WHERE code='07'")
	check(err)
	done := make(chan error, 5)
	for i := 0; i < cap(done); i++ {
		go func() { _, err := s.SetIdentity(ctx, "007", "城防部正式员工"); done <- err }()
	}
	for i := 0; i < cap(done); i++ {
		check(<-done)
	}
	e.gold(t, "personal", "07", GoldAllocate, 3)
	e.gold(t, "operating", "07", GoldOperatingAllocate, 3)
	st := e.gold(t, "operating", "07", GoldOperatingAllocate, 3)
	if len(st.Session.Records) != 3 || st.Stats.DailyExpense != -4 || st.Session.Companies[0].Balance != 15 {
		t.Fatal(st.Stats, st.Session.Records)
	}
	id := st.Session.Records[0].ID
	change, ok, err := s.buildNCPTChange(ctx, ncptOutboxEntry{EntityType: "gold", EntityKey: fmt.Sprint(id)})
	check(err)
	if !ok || len(change.GoldRecords) != 1 || change.GoldRecords[0].RecordType != GoldOperatingAllocate || *change.GoldRecords[0].AffectBalance {
		t.Fatal(change)
	}
	voided, err := s.VoidGoldRecord(ctx, id)
	check(err)
	if voided.Stats.DailyExpense != -7 || voided.Session.Companies[0].Balance != 15 {
		t.Fatal(voided.Stats)
	}
	book, err := s.ExportData(ctx)
	check(err)
	path := writeMergeWorkbook(t, book)
	dest := newMergeStore(t)
	for i := 0; i < 2; i++ {
		_, err = dest.MergeWorkbook(ctx, path)
		check(err)
	}
	ss, err := dest.BuildNCPTSyncRequest(ctx)
	check(err)
	if len(ss.GoldRecords) != 3 || len(ss.Companies) != 1 || ss.Companies[0].Department != "城防部" {
		t.Fatal(ss.Companies, ss.GoldRecords)
	}
	summary, err := dest.Summary(ctx, "07")
	check(err)
	if summary[GoldOperatingIncome] != int64(10) || summary[GoldOperatingAllocate] != int64(0) || summary[GoldAllocate] != int64(3) || summary["balance"] != int64(15) {
		t.Fatal(summary)
	}
	_, err = dest.SetIdentity(ctx, "007", "自由人")
	check(err)
	p, err = dest.PreviewIdentity(ctx, "007", "城防部正式员工")
	check(err)
	if p.Reason != "reached" {
		t.Fatal(p)
	}
	// Initial identity is historical state even when supplied directly in an entry request.
	initial, err := dest.EnterPlayer(ctx, EnterResidentInput{Code: "0007", Name: "新居民", Identity: "城防部实习结束", EnterTime: "14:30", StayHours: 2})
	check(err)
	if initial.Session.Companies[0].Balance != 15 {
		t.Fatal(initial.Session.Companies)
	}
	p, err = dest.PreviewIdentity(ctx, "0007", "城防部实习完成")
	check(err)
	if p.Reason != "unchanged" {
		t.Fatal(p)
	}
}

func TestV7IdentityHistoryAndLegacyCompanyWorkbook(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old, err := OpenStore(ctx, Config{DataDir: dir})
	check(err)
	removeCityOperationsSchema(t, old.db)
	_, err = old.db.Exec(`UPDATE schema_migrations SET version=7;
		INSERT INTO residents(code,name,kind,identity_current,created_at,updated_at) VALUES
		('002','历史居民','player','城防部正式员工','2026-01-01T14:30:00+08:00','2026-01-01T14:30:00+08:00'),
		('02','组织账户','npc','城防部正式员工','2026-01-01T14:30:00+08:00','2026-01-01T14:30:00+08:00');
		INSERT INTO identity_history(resident_code,resident_name_snapshot,identity,occurred_at,deleted_at) VALUES
		('002','旧名','物资部实习结束','2026-01-01T14:30:00+08:00','2026-02-01T14:30:00+08:00');
		INSERT INTO companies(id,account_code,name,enabled) VALUES('c','02','城防部',1)`)
	check(err)
	check(old.Close())
	s, err := OpenStore(ctx, Config{DataDir: dir})
	check(err)
	t.Cleanup(func() { s.Close() })
	var claims, postings int
	check(s.db.QueryRow("SELECT (SELECT count(*) FROM resident_operating_stages),(SELECT count(*) FROM gold_records)").Scan(&claims, &postings))
	if claims != 2 || postings != 0 {
		t.Fatal(claims, postings)
	}
	state, err := s.State(ctx, "")
	check(err)
	org := state.Session.Companies[0].Company
	if org.Department != "" {
		t.Fatal(org)
	}
	org.Department = "城防部"
	_, err = s.SaveCompany(ctx, org)
	check(err)
	_, err = s.SetIdentity(ctx, "002", "自由人")
	check(err)
	for _, identity := range []string{"物资部实习完成", "城防部正式员工"} {
		p, err := s.PreviewIdentity(ctx, "002", identity)
		check(err)
		if p.Reason != "reached" {
			t.Fatal(p)
		}
	}
	data, err := s.ExportData(ctx)
	check(err)
	// The old current identity had no history row. Only the exported claim can
	// preserve that stage after switching to a different identity and restoring to a fresh terminal.
	fresh := newMergeStore(t)
	_, err = fresh.MergeWorkbook(ctx, writeMergeWorkbook(t, data))
	check(err)
	preview, err := fresh.PreviewIdentity(ctx, "002", "城防部正式员工")
	check(err)
	if preview.Reason != "reached" {
		t.Fatal(preview)
	}
	// Restore a pre-upgrade ten-sheet workbook whose configuration lacks both optional columns.
	for i := range data.Sheets {
		sh := &data.Sheets[i]
		if sh.Name == "数据库" || sh.Name == "公司配置" {
			sh.Columns = sh.Columns[:len(sh.Columns)-1]
		}
	}
	_, err = s.MergeWorkbook(ctx, writeMergeWorkbook(t, data))
	check(err)
	state, err = s.State(ctx, "")
	check(err)
	if state.Session.Companies[0].Department != "城防部" {
		t.Fatal(state.Session.Companies)
	}
	check(s.db.QueryRow("SELECT COUNT(*) FROM resident_operating_stages WHERE resident_code='002'").Scan(&claims))
	if claims != 2 {
		t.Fatal(claims)
	}
}
