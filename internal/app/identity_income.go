package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var operatingDepartments = []string{"城防部", "保安部", "探险家公会", "物资部", "丧尸管理部", "九龙资源回收有限公司"}

type stageRule struct {
	suffix, stage string
	amount        int64
}

var incomeStages = []stageRule{
	{"实习完成", "实习完成", 2},
	{"实习结束", "实习完成", 2},
	{"正式员工", "正式员工", 10},
}

func validDepartment(name string) bool { return slices.Contains(operatingDepartments, name) }

func incomeStage(identity string) (string, stageRule) {
	for _, rule := range incomeStages {
		if department, ok := strings.CutSuffix(strings.TrimSpace(identity), rule.suffix); ok && validDepartment(department) {
			return department, rule
		}
	}
	return "", stageRule{}
}

func migrateCityOperations(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		"ALTER TABLE companies ADD COLUMN department TEXT NOT NULL DEFAULT ''",
		"CREATE UNIQUE INDEX idx_company_active_department ON companies(department) WHERE enabled=1 AND department<>''",
		`ALTER TABLE gold_records ADD COLUMN operating_allocate INTEGER NOT NULL DEFAULT 0
			CHECK (operating_allocate=0 OR (operating_allocate=1 AND record_type='allocate' AND amount>0 AND affect_balance=0))`,
		`CREATE TABLE resident_operating_stages (
			resident_code TEXT NOT NULL REFERENCES residents(code),
			department TEXT NOT NULL, stage TEXT NOT NULL,
			PRIMARY KEY(resident_code,department,stage)
		)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return rememberExistingStages(ctx, tx)
}

// Import and migration consume historical stages, including soft-deleted history,
// without posting money. Existing claims are additive even for partial workbooks.
func rememberExistingStages(ctx context.Context, tx *sql.Tx) error {
	var values []string
	var args []any
	for _, department := range operatingDepartments {
		for _, rule := range incomeStages {
			values = append(values, "(?,?,?)")
			args = append(args, department+rule.suffix, department, rule.stage)
		}
	}
	_, err := tx.ExecContext(ctx, `WITH known(identity,department,stage) AS (VALUES `+strings.Join(values, ",")+`),
		previous(code,identity) AS (
			SELECT code,identity_current FROM residents WHERE kind='player' UNION ALL
			SELECT h.resident_code,h.identity FROM identity_history h JOIN residents r ON r.code=h.resident_code WHERE r.kind='player'
		)
		INSERT OR IGNORE INTO resident_operating_stages(resident_code,department,stage)
		SELECT p.code,k.department,k.stage FROM previous p JOIN known k ON k.identity=trim(p.identity)`, args...)
	return err
}

type IdentityPreview struct {
	Code        string `json:"code"`
	Current     string `json:"current"`
	Identity    string `json:"identity"`
	Reason      string `json:"reason"`
	Department  string `json:"department,omitempty"`
	Stage       string `json:"stage,omitempty"`
	StageAmount int64  `json:"stageAmount"`
	Amount      int64  `json:"amount"`
	CompanyID   string `json:"companyId,omitempty"`
	CompanyName string `json:"companyName,omitempty"`
	AccountCode string `json:"accountCode,omitempty"`
	Remark      string `json:"remark,omitempty"`
}

func identityPreviewTx(ctx context.Context, tx *sql.Tx, resident residentRow, identity string) (IdentityPreview, error) {
	p := IdentityPreview{Code: resident.Code, Current: resident.Identity, Identity: identity, Reason: "ineligible"}
	department, rule := incomeStage(identity)
	currentDepartment, currentRule := incomeStage(resident.Identity)
	sameStage := resident.Kind == KindPlayer && department != "" && department == currentDepartment && rule.stage == currentRule.stage
	if resident.Identity == identity || sameStage {
		p.Reason = "unchanged"
		return p, nil
	}
	if resident.Kind != KindPlayer || department == "" {
		return p, nil
	}
	p.Department, p.Stage, p.StageAmount = department, rule.stage, rule.amount
	var reached bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident_operating_stages WHERE resident_code=? AND department=? AND stage=?)", resident.Code, department, rule.stage).Scan(&reached); err != nil {
		return p, err
	}
	if reached {
		p.Reason = "reached"
		return p, nil
	}
	err := tx.QueryRowContext(ctx, "SELECT id,name,account_code FROM companies WHERE department=? AND enabled=1", department).Scan(&p.CompanyID, &p.CompanyName, &p.AccountCode)
	if errors.Is(err, sql.ErrNoRows) {
		p.Reason = "unbound"
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.Reason, p.Amount = "credit", rule.amount
	if rule.stage == "正式员工" {
		p.Remark = fmt.Sprintf("居民%s（%s）成为%s正式员工", resident.Name, resident.Code, department)
	} else {
		p.Remark = fmt.Sprintf("居民%s（%s）完成%s实习", resident.Name, resident.Code, department)
	}
	return p, nil
}

func (s *Store) PreviewIdentity(ctx context.Context, code, identity string) (*IdentityPreview, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	resident, err := s.residentTx(ctx, tx, normalizeCode(code))
	if err != nil {
		return nil, err
	}
	p, err := identityPreviewTx(ctx, tx, resident, normalizeIdentity(identity))
	return &p, err
}

// The transaction holds SQLite's write lock from the preview comparison through posting.
func (s *Store) changeIdentityTx(ctx context.Context, tx *sql.Tx, code, identity, operator, now string, expected *IdentityPreview) (*IdentityPreview, error) {
	r, err := s.residentTx(ctx, tx, code)
	if err != nil {
		return nil, err
	}
	p, err := identityPreviewTx(ctx, tx, r, identity)
	if err != nil {
		return nil, err
	}
	if expected != nil && *expected != p {
		return nil, fmt.Errorf("%w: 身份或组织入账信息已变化，请查看更新后的预览", ErrConflict)
	}
	if p.Reason == "unchanged" {
		return &p, nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE residents SET identity_current=?,updated_at=? WHERE code=?", identity, now, code); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO identity_history(resident_code,resident_name_snapshot,identity,occurred_at) VALUES(?,?,?,?)", code, r.Name, identity, now); err != nil {
		return nil, err
	}
	message := fmt.Sprintf("身份变更：%s(%s) -> %s", r.Name, code, identity)
	if p.Reason == "credit" || p.Reason == "unbound" {
		if _, err = tx.ExecContext(ctx, "INSERT INTO resident_operating_stages(resident_code,department,stage) VALUES(?,?,?)", code, p.Department, p.Stage); err != nil {
			return nil, err
		}
		if p.Reason == "credit" {
			account, err := s.residentTx(ctx, tx, p.AccountCode)
			if err != nil {
				return nil, err
			}
			if err = postGoldTx(ctx, tx, account, GoldOperatingIncome, p.Amount, p.Remark, "", operator, now); err != nil {
				return nil, err
			}
			message += fmt.Sprintf("，%s运营收入 +%d 根", p.CompanyName, p.Amount)
		} else {
			message += fmt.Sprintf("，%s缺少启用的收款组织，可手工补记 %d 根", p.Department, p.StageAmount)
		}
	}
	return &p, s.insertAudit(ctx, tx, "identity.set", message, operator, now)
}
