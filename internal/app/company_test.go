package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCompanyOperationsAndWorkbook(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	s := e.store
	session := e.openCity(t, "公司验收").Session.CurrentSession.OpenedAt
	player := findPlayer(t, e.enterPlayer(t, "enter", "01234", "成员", 0), "01234")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	newCompany := func(code, name string) Company {
		_, err := s.UpsertNPC(ctx, NPCInput{Code: code, Name: name, Balance: 10})
		must(err)
		state, err := s.SaveCompany(ctx, Company{AccountCode: code, Name: name})
		must(err)
		for _, c := range state.Session.Companies {
			if c.AccountCode == code {
				return c.Company
			}
		}
		t.Fatal("missing company")
		return Company{}
	}
	first := newCompany("00091", "一公司")
	second := newCompany("91", "二公司")
	_, err := s.SaveCompany(ctx, Company{AccountCode: "00091", Name: "duplicate"})
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	_, err = s.SaveCompany(ctx, Company{AccountCode: "01234", Name: "invalid"})
	if !errors.Is(err, ErrBadRequest) {
		t.Fatal(err)
	}
	in := MemberInput{CompanyID: first.ID, TravelID: player.TravelID}
	_, err = s.SaveCompanyMember(ctx, in)
	must(err)
	_, err = s.SaveCompanyMember(ctx, in)
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	rows, err := companyMembers(ctx, s.db, "m.company_id=?", first.ID)
	must(err)
	if len(rows) != 1 || rows[0].WorkMinutes != nil || rows[0].SessionOpenedAt != session {
		t.Fatal(rows)
	}
	in.ID = rows[0].ID
	mins := 90
	in.WorkMinutes = &mins
	_, err = s.SaveCompanyMember(ctx, in)
	must(err)
	_, err = s.SaveCompanyMember(ctx, MemberInput{CompanyID: second.ID, TravelID: player.TravelID})
	must(err)
	_, err = s.ExtendTravel(ctx, player.TravelID, .5)
	must(err)
	change, ok, err := s.buildNCPTChange(ctx, ncptOutboxEntry{EntityType: "travel", EntityKey: fmt.Sprint(player.TravelID)})
	must(err)
	if !ok || len(change.CompanyMembers) != 2 || change.CompanyMembers[0].StayMinutes != 150 {
		t.Fatal(change)
	}
	e.gold(t, "operating-in", "00091", GoldOperatingIncome, 5)
	st := e.gold(t, "operating-out", "00091", GoldOperatingExpense, 3)
	if st.Stats.DailyExpense != -2 || st.Session.Companies[0].Balance != 12 {
		t.Fatal(st.Session.Companies, st.Stats)
	}
	var expenseID int64
	for _, r := range st.Session.Records {
		if r.TypeCode == GoldOperatingExpense && r.Type == "运营支出" && r.Amount == -3 {
			expenseID = r.ID
		}
	}
	for i := 0; i < 2; i++ {
		_, err = s.VoidGoldRecord(ctx, expenseID)
		must(err)
	}
	summary, err := s.Summary(ctx, "00091")
	must(err)
	if summary["balance"] != int64(15) || summary["in"] != int64(0) || summary[GoldOperatingIncome] != int64(5) || summary[GoldOperatingExpense] != int64(0) {
		t.Fatal(summary)
	}
	in.WorkMinutes = nil
	_, err = s.SaveCompanyMember(ctx, in)
	must(err)
	_, err = s.HideTravel(ctx, player.TravelID)
	must(err)
	rows, err = companyMembers(ctx, s.db, "m.id=?", in.ID)
	must(err)
	if !rows[0].Canceled || rows[0].WorkMinutes != nil {
		t.Fatal(rows)
	}
	in.Remove = true
	_, err = s.SaveCompanyMember(ctx, in)
	must(err)
	e.closeCity(t, "close")
	_, err = s.SaveCompanyMember(ctx, in)
	if !errors.Is(err, ErrBadRequest) {
		t.Fatal(err)
	}
	// Same key after city close, same-second independent operations and a negative balance.
	e.gold(t, "operating-in", "00091", GoldOperatingIncome, 5)
	e.gold(t, "one", "00091", GoldOperatingExpense, 20)
	e.gold(t, "two", "00091", GoldOperatingExpense, 20)
	e.gold(t, "ordinary", "00091", GoldOut, 20)
	_, err = s.UpdateResident(ctx, "00091", "0091", "改号账户", "")
	must(err)
	_, err = s.UpdateResident(ctx, "01234", "001234", "改号成员", "")
	must(err)
	first.AccountCode = "0091"
	first.Enabled = false
	_, err = s.SaveCompany(ctx, first)
	must(err)
	_, err = s.CreateGoldRecord(ctx, GoldInput{Code: "0091", Type: GoldOperatingIncome, Amount: 1})
	if !errors.Is(err, ErrBadRequest) {
		t.Fatal(err)
	}
	snapshot, err := s.BuildNCPTSyncRequest(ctx)
	must(err)
	if len(snapshot.CompanyMembers) != 2 || snapshot.CompanyMembers[0].ResidentCode != "001234" || len(snapshot.GoldRecords) != 5 {
		t.Fatal(snapshot)
	}
	page, err := s.QueryGoldRecords(ctx, GoldRecordQueryInput{ResidentCode: "0091", Page: 1, PageSize: 20})
	must(err)
	if page.Total != 5 {
		t.Fatal(page)
	}
	data, err := s.ExportData(ctx)
	must(err)
	path := writeMergeWorkbook(t, data)
	dest := newMergeStore(t)
	for i := 0; i < 2; i++ {
		_, err = dest.MergeWorkbook(ctx, path)
		must(err)
	}
	actual, err := dest.BuildNCPTSyncRequest(ctx)
	must(err)
	if !reflect.DeepEqual(actual.CompanyProjection, snapshot.CompanyProjection) || !reflect.DeepEqual(actual.GoldRecords, snapshot.GoldRecords) {
		t.Fatalf("round trip: %#v %#v", actual.CompanyProjection, actual.GoldRecords)
	}
	summary, err = dest.Summary(ctx, "0091")
	must(err)
	if summary["balance"] != int64(-45) {
		t.Fatal(summary)
	}
	calibration, ok, err := dest.buildNCPTChange(ctx, ncptOutboxEntry{EntityType: "calibration"})
	must(err)
	if !ok || !reflect.DeepEqual(actual.CompanyProjection, calibration.CompanyProjection) {
		t.Fatal(calibration)
	}
	e.now = e.now.Add(24 * time.Hour)
	next := e.openCity(t, "下一场")
	for _, c := range next.Session.Companies {
		if len(c.Members) != 0 {
			t.Fatal(c)
		}
	}
}

func TestOperatingGoldConcurrentRetry(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	_, err := e.store.UpsertNPC(ctx, NPCInput{Code: "001", Name: "账户"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.store.SaveCompany(ctx, Company{AccountCode: "001", Name: "公司"})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan int, 4)
	for i := 0; i < 4; i++ {
		go func() {
			<-start
			done <- e.writeJSON(t, "POST", "/api/v1/gold/records", GoldInput{Code: "001", Type: GoldOperatingIncome, Amount: 5}, "concurrent", nil)
		}()
	}
	close(start)
	for i := 0; i < 4; i++ {
		if status := <-done; status != 200 {
			t.Fatalf("status %d", status)
		}
	}
	summary, err := e.store.Summary(ctx, "001")
	if err != nil || summary["balance"] != int64(5) || summary["count"] != 1 {
		t.Fatal(summary, err)
	}
}

func removeCityOperationsSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{"DROP INDEX idx_company_active_department", "ALTER TABLE companies DROP COLUMN department", "ALTER TABLE gold_records DROP COLUMN operating_allocate", "DROP TABLE resident_operating_stages"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCompanyUpgradePreservesV6Ledger(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old, err := OpenStore(ctx, Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	removeCityOperationsSchema(t, old.db)
	for _, stmt := range []string{
		"DROP TABLE company_members", "DROP TABLE companies",
		"ALTER TABLE gold_records DROP COLUMN operating",
		"UPDATE schema_migrations SET version=6",
		`INSERT INTO residents(code,name,kind,balance,created_at,updated_at) VALUES('001','甲','npc',6,'2026-11-01','2026-11-01'),('1','乙','npc',4,'2026-11-01','2026-11-01')`,
		`INSERT INTO gold_records(id,resident_code,resident_name_snapshot,identity_snapshot,record_type,amount,balance_after,affect_balance,occurred_at,transfer_id) VALUES(41,'001','甲','','out',-4,6,1,'2026-11-01','pair'),(42,'1','乙','','in',4,4,1,'2026-11-01','pair')`,
	} {
		if _, err := old.db.Exec(stmt); err != nil {
			old.Close()
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenStore(ctx, Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	backups, err := filepath.Glob(filepath.Join(dir, "backups", "ncfms-migration-*.db"))
	if err != nil || len(backups) != 1 || upgraded.SchemaVersion(ctx) != schemaVersion {
		t.Fatal(backups, err)
	}
	records, err := upgraded.loadGoldRecords(ctx)
	if err != nil || len(records) != 2 {
		t.Fatal(records, err)
	}
	if records[0].ID != 42 || records[1].ID != 41 || records[1].Code != "001" || records[0].TransferID != "pair" || records[0].TypeCode != GoldIn || records[1].TypeCode != GoldOut {
		t.Fatal(records)
	}
	state, err := upgraded.SaveCompany(ctx, Company{AccountCode: "001", Name: "迁移公司"})
	if err != nil {
		t.Fatal(err)
	}
	if state.Session.Companies[0].Balance != 6 {
		t.Fatal(state.Session.Companies)
	}
}
