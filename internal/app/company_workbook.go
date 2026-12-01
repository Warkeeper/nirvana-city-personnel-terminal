package app

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
)

var companyColumns = []string{"公司ID", "公司名称", "账户编号", "状态"}
var companyMemberColumns = []string{"登记ID", "公司ID", "公司名称", "开城时间", "居民编号", "居民姓名", "进城时间", "进城时长（分钟）", "工作时长（分钟）", "进城状态", "登记状态", "进城取消时间"}

func (s *Store) companySheets(ctx context.Context, tx *sql.Tx) ([]Sheet, error) {
	p, err := loadCompanyProjection(ctx, tx)
	if err != nil {
		return nil, err
	}
	companies := Sheet{Name: "公司配置", Columns: append(slices.Clone(companyColumns), "绑定部门")}
	members := Sheet{Name: "公司成员登记", Columns: companyMemberColumns}
	names := map[string]string{}
	for _, c := range p.Companies {
		status := "启用"
		if !c.Enabled {
			status = "停用"
		}
		names[c.ID] = c.Name
		companies.Rows = append(companies.Rows, map[string]string{"公司ID": c.ID, "公司名称": c.Name, "账户编号": c.AccountCode, "状态": status, "绑定部门": c.Department})
	}
	for _, m := range p.CompanyMembers {
		status := "有效"
		if m.Removed {
			status = "已撤销"
		}
		travel := "有效"
		if m.Canceled {
			travel = "已取消"
		}
		work := ""
		if m.WorkMinutes != nil {
			work = strconv.Itoa(*m.WorkMinutes)
		}
		members.Rows = append(members.Rows, map[string]string{
			"登记ID":     m.ID,
			"公司ID":     m.CompanyID,
			"公司名称":     names[m.CompanyID],
			"开城时间":     s.formatDisplayTime(m.SessionOpenedAt),
			"居民编号":     m.ResidentCode,
			"居民姓名":     m.ResidentName,
			"进城时间":     s.formatDisplayTime(m.EnterAt),
			"进城时长（分钟）": strconv.Itoa(m.StayMinutes),
			"工作时长（分钟）": work,
			"进城状态":     travel,
			"登记状态":     status,
			"进城取消时间":   s.formatDisplayTime(m.CanceledAt),
		})
	}
	return []Sheet{companies, members}, nil
}

func (s *Store) mergeCompanies(ctx context.Context, tx *sql.Tx, sheet *XLSXSheet, report *MergeReport) error {
	withDepartments := slices.Contains(sheet.Headers, "绑定部门")
	if withDepartments {
		// Release bindings in the incoming set so a swap can be restored in either row order.
		for _, row := range sheet.Rows {
			if _, err := tx.ExecContext(ctx, "UPDATE companies SET department='' WHERE id=? AND department<>''", textCell(row, "公司ID")); err != nil {
				return err
			}
		}
	}
	for _, row := range sheet.Rows {
		id, err := requireTextCodeCell(sheet.Name, row, "公司ID")
		if err != nil {
			return err
		}
		code, err := requireTextCodeCell(sheet.Name, row, "账户编号")
		if err != nil {
			return err
		}
		name, status := textCell(row, "公司名称"), textCell(row, "状态")
		department := textCell(row, "绑定部门")
		if department != "" && !validDepartment(department) {
			return mergeCellError(sheet.Name, row.Index, "绑定部门", "未知的对应部门")
		}
		if name == "" || (status != "启用" && status != "停用") {
			return fmt.Errorf("%s row %d: 公司名称或状态无效", sheet.Name, row.Index)
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM companies WHERE id=?)", id).Scan(&exists); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO companies(id,account_code,name,enabled,department) SELECT ?,code,?,?,? FROM residents WHERE code=? AND kind='npc'
   ON CONFLICT(id) DO UPDATE SET name=excluded.name,enabled=excluded.enabled,department=CASE WHEN ? THEN excluded.department ELSE companies.department END WHERE companies.account_code=excluded.account_code`, id, name, status == "启用", department, code, withDepartments)
		if err != nil {
			return mergeCellError(sheet.Name, row.Index, "账户编号", err.Error())
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return mergeCellError(sheet.Name, row.Index, "账户编号", "需要原绑定的常驻居民账户")
		}
		if exists {
			report.addUpdated(sheet.Name)
		} else {
			report.addInserted(sheet.Name)
		}
	}
	return nil
}

func (s *Store) mergeCompanyMembers(ctx context.Context, tx *sql.Tx, sheet *XLSXSheet, report *MergeReport) error {
	for _, row := range sheet.Rows {
		id, err := requireTextCodeCell(sheet.Name, row, "登记ID")
		if err != nil {
			return err
		}
		company, err := requireTextCodeCell(sheet.Name, row, "公司ID")
		if err != nil {
			return err
		}
		code, err := requireTextCodeCell(sheet.Name, row, "居民编号")
		if err != nil {
			return err
		}
		session, err := parseMergeTime(s, sheet.Name, row, "开城时间", true)
		if err != nil {
			return err
		}
		enter, err := parseMergeTime(s, sheet.Name, row, "进城时间", true)
		if err != nil {
			return err
		}
		canceled, err := parseMergeTime(s, sheet.Name, row, "进城取消时间", false)
		if err != nil {
			return err
		}
		var work *int64
		if textCell(row, "工作时长（分钟）") != "" {
			v, err := parseMergeInt(sheet.Name, row, "工作时长（分钟）")
			if err != nil {
				return err
			}
			if v < 0 {
				return mergeCellError(sheet.Name, row.Index, "工作时长（分钟）", "必须为非负整数")
			}
			work = &v
		}
		status := textCell(row, "登记状态")
		if status != "有效" && status != "已撤销" {
			return mergeCellError(sheet.Name, row.Index, "登记状态", "必须为有效或已撤销")
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM company_members WHERE id=?)", id).Scan(&exists); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO company_members(id,company_id,travel_id,work_minutes,removed)
   SELECT ?,?,t.id,?,? FROM travel_records t JOIN residents r ON r.code=t.resident_code WHERE t.session_opened_at=? AND t.enter_at=? AND r.code=? AND r.kind='player' AND COALESCE(t.canceled_at,'')=?
   ON CONFLICT(id) DO UPDATE SET work_minutes=excluded.work_minutes,removed=excluded.removed WHERE company_members.company_id=excluded.company_id AND company_members.travel_id=excluded.travel_id`,
			id, company, work, status == "已撤销", session, enter, code, canceled)
		if err != nil {
			return mergeCellError(sheet.Name, row.Index, "登记ID", err.Error())
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return mergeCellError(sheet.Name, row.Index, "登记ID", "找不到唯一对应的公司及进城记录")
		}
		if exists {
			report.addUpdated(sheet.Name)
		} else {
			report.addInserted(sheet.Name)
		}
	}
	return nil
}
