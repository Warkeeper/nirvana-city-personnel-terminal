package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	GoldOperatingIncome   = "operating_income"
	GoldOperatingExpense  = "operating_expense"
	GoldOperatingAllocate = "operating_allocate"
	goldTypeSQL           = "CASE WHEN operating_allocate = 1 THEN 'operating_allocate' WHEN operating = 0 THEN record_type WHEN record_type = 'in' THEN 'operating_income' ELSE 'operating_expense' END"
)

func operatingGold(typ string) bool {
	return operatingMovement(typ) || typ == GoldOperatingAllocate
}

func operatingMovement(typ string) bool {
	return typ == GoldOperatingIncome || typ == GoldOperatingExpense
}

func isAllocation(typ string) bool { return typ == GoldAllocate || typ == GoldOperatingAllocate }

func goldDirection(typ string) string {
	switch typ {
	case GoldOperatingIncome:
		return GoldIn
	case GoldOperatingExpense:
		return GoldOut
	case GoldOperatingAllocate:
		return GoldAllocate
	default:
		return typ
	}
}

func requireOperatingAccount(ctx context.Context, tx *sql.Tx, code string) error {
	var enabled bool
	err := tx.QueryRowContext(ctx, "SELECT enabled FROM companies WHERE account_code = ?", code).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return fmt.Errorf("%w: 请选择启用中的组织账户", ErrBadRequest)
	}
	return err
}

// Unlike response caches, these small receipts survive city close. Reserving a key
// in the posting transaction also handles concurrent retries or a lost response.
func reserveOperatingReceipt(ctx context.Context, tx *sql.Tx, r writeReceipt, now string) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO idempotency_requests(key,method,path,payload_hash,response_status,response_body,created_at)
 VALUES(?,?,?,?,0,'',?) ON CONFLICT(key) DO NOTHING`, r.key, r.method, r.path, r.hash, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 0 {
		return false, err
	}
	var existing string
	if err := tx.QueryRowContext(ctx, "SELECT payload_hash FROM idempotency_requests WHERE key=?", r.key).Scan(&existing); err != nil {
		return false, err
	}
	if existing != r.hash {
		return false, fmt.Errorf("%w: 同一请求键已用于其他操作", ErrConflict)
	}
	return true, nil
}

type Company struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AccountCode string `json:"accountCode"`
	Enabled     bool   `json:"enabled"`
	Department  string `json:"department"`
}

type CompanyCard struct {
	Company
	AccountName string          `json:"accountName"`
	Balance     int64           `json:"balance"`
	Members     []CompanyMember `json:"members"`
}

type CompanyMember struct {
	ID              string `json:"id"`
	CompanyID       string `json:"companyId"`
	TravelID        int64  `json:"travelId"`
	ResidentCode    string `json:"residentCode"`
	ResidentName    string `json:"residentName"`
	SessionOpenedAt string `json:"sessionOpenedAt"`
	EnterAt         string `json:"enterAt"`
	StayMinutes     int    `json:"stayMinutes"`
	WorkMinutes     *int   `json:"workMinutes"`
	CanceledAt      string `json:"-"`
	Canceled        bool   `json:"canceled"`
	Removed         bool   `json:"removed"`
}

type MemberInput struct {
	ID          string `json:"id"`
	CompanyID   string `json:"companyId"`
	TravelID    int64  `json:"travelId"`
	WorkMinutes *int   `json:"workMinutes"`
	Remove      bool   `json:"remove"`
}

type rowsQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func companyCards(ctx context.Context, db rowsQuerier, id string) ([]CompanyCard, error) {
	query := `SELECT c.id,c.name,c.account_code,c.enabled,c.department,r.name,r.balance FROM companies c JOIN residents r ON r.code=c.account_code`
	var args []any
	if id != "" {
		query += " WHERE c.id=?"
		args = append(args, id)
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY c.enabled DESC,c.name,c.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cards := []CompanyCard{}
	for rows.Next() {
		var c CompanyCard
		if err := rows.Scan(&c.ID, &c.Name, &c.AccountCode, &c.Enabled, &c.Department, &c.AccountName, &c.Balance); err != nil {
			return nil, err
		}
		c.Members = []CompanyMember{}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// All callers supply a fixed internal predicate. Travel data stays authoritative after extensions or cancellations.
func companyMembers(ctx context.Context, db rowsQuerier, where string, args ...any) ([]CompanyMember, error) {
	rows, err := db.QueryContext(ctx, `SELECT m.id,m.company_id,t.id,t.resident_code,t.resident_name_snapshot,t.session_opened_at,
 t.enter_at,t.stay_minutes,m.work_minutes,COALESCE(t.canceled_at,''),m.removed FROM company_members m
 JOIN travel_records t ON t.id=m.travel_id WHERE `+where+" ORDER BY t.session_opened_at DESC,t.enter_at,m.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []CompanyMember{}
	for rows.Next() {
		var m CompanyMember
		if err := rows.Scan(&m.ID, &m.CompanyID, &m.TravelID, &m.ResidentCode, &m.ResidentName, &m.SessionOpenedAt, &m.EnterAt, &m.StayMinutes, &m.WorkMinutes, &m.CanceledAt, &m.Removed); err != nil {
			return nil, err
		}
		m.Canceled = m.CanceledAt != ""
		members = append(members, m)
	}
	return members, rows.Err()
}

func (s *Store) companyPanel(ctx context.Context, session *CitySession) ([]CompanyCard, error) {
	cards, err := companyCards(ctx, s.db, "")
	if err != nil || session == nil || len(cards) == 0 {
		return cards, err
	}
	members, err := companyMembers(ctx, s.db, "t.session_opened_at=? AND m.removed=0", session.OpenedAt)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*CompanyCard, len(cards))
	for i := range cards {
		byID[cards[i].ID] = &cards[i]
	}
	for _, m := range members {
		if c := byID[m.CompanyID]; c != nil {
			c.Members = append(c.Members, m)
		}
	}
	return cards, nil
}

func (s *Store) SaveCompany(ctx context.Context, in Company) (*AppState, error) {
	return s.saveCompany(ctx, in, false)
}

func (s *Store) saveCompany(ctx context.Context, in Company, preserveDepartment bool) (*AppState, error) {
	in.Department = strings.TrimSpace(in.Department)
	if in.Department != "" && !validDepartment(in.Department) {
		return nil, fmt.Errorf("%w: 请选择有效的对应部门", ErrBadRequest)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.AccountCode = normalizeCode(in.AccountCode)
	if in.Name == "" || in.AccountCode == "" {
		return nil, fmt.Errorf("%w: 请填写组织名称并选择常驻居民账户", ErrBadRequest)
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		account, err := s.residentTx(ctx, tx, in.AccountCode)
		if err != nil {
			return err
		}
		if account.Kind != KindNPC {
			return fmt.Errorf("%w: 组织账户必须是常驻居民", ErrBadRequest)
		}
		if preserveDepartment && in.ID != "" {
			err := tx.QueryRowContext(ctx, "SELECT department FROM companies WHERE id=? AND account_code=?", in.ID, in.AccountCode).Scan(&in.Department)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: 组织不存在或账户已变更", ErrConflict)
			}
			if err != nil {
				return err
			}
		}
		if in.Department != "" && (in.ID == "" || in.Enabled) {
			var occupied bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM companies WHERE department=? AND enabled=1 AND id<>?)", in.Department, in.ID).Scan(&occupied); err != nil {
				return err
			}
			if occupied {
				return fmt.Errorf("%w: %s已绑定其他启用组织", ErrConflict, in.Department)
			}
		}
		if in.ID == "" {
			var used bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM companies WHERE account_code=?)", in.AccountCode).Scan(&used); err != nil {
				return err
			}
			if used {
				return fmt.Errorf("%w: 该账户已绑定组织", ErrConflict)
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO companies(id,name,account_code,enabled,department) VALUES(?,?,?,1,?)", randomToken(), in.Name, in.AccountCode, in.Department)
		} else {
			var res sql.Result
			res, err = tx.ExecContext(ctx, "UPDATE companies SET name=?,enabled=?,department=? WHERE id=? AND account_code=?", in.Name, in.Enabled, in.Department, in.ID, in.AccountCode)
			if err == nil {
				n, e := res.RowsAffected()
				if e != nil {
					return e
				}
				if n == 0 {
					return fmt.Errorf("%w: 组织不存在或账户已变更", ErrConflict)
				}
			}
		}
		if err != nil {
			return err
		}
		operator, err := s.goldOperatorTx(ctx, tx)
		if err != nil {
			return err
		}
		return s.insertAudit(ctx, tx, "company.save", "城邦组织配置："+in.Name+"（"+in.AccountCode+"）", operator, s.nowString())
	})
	if err != nil {
		return nil, err
	}
	return s.State(ctx, "")
}

func (s *Store) SaveCompanyMember(ctx context.Context, in MemberInput) (*AppState, error) {
	if in.WorkMinutes != nil && *in.WorkMinutes < 0 {
		return nil, fmt.Errorf("%w: 工作时长不能为负数", ErrBadRequest)
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		session, err := s.currentSessionTx(ctx, tx)
		if err != nil {
			return err
		}
		var company string
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT name,enabled FROM companies WHERE id=?", in.CompanyID).Scan(&company, &enabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if !enabled {
			return fmt.Errorf("%w: 组织已停用", ErrBadRequest)
		}
		var code, name string
		var canceled bool
		err = tx.QueryRowContext(ctx, `SELECT t.resident_code,t.resident_name_snapshot,t.canceled_at IS NOT NULL FROM travel_records t JOIN residents r ON r.code=t.resident_code
  WHERE t.id=? AND t.session_opened_at=? AND r.kind='player'`, in.TravelID, session.OpenedAt).Scan(&code, &name, &canceled)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: 请选择本场进城的城邦居民", ErrBadRequest)
		}
		if err != nil {
			return err
		}
		if in.ID == "" {
			if canceled || in.Remove {
				return fmt.Errorf("%w: 无法登记已取消的进城记录", ErrBadRequest)
			}
			var duplicate bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM company_members m JOIN travel_records t ON t.id=m.travel_id
    WHERE m.company_id=? AND t.session_opened_at=? AND t.resident_code=? AND t.canceled_at IS NULL AND m.removed=0)`, in.CompanyID, session.OpenedAt, code).Scan(&duplicate); err != nil {
				return err
			}
			if duplicate {
				return fmt.Errorf("%w: 该成员本场已在此组织登记", ErrConflict)
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO company_members(id,company_id,travel_id,work_minutes) VALUES(?,?,?,?)
    ON CONFLICT(company_id,travel_id) DO UPDATE SET removed=0,work_minutes=excluded.work_minutes`, randomToken(), in.CompanyID, in.TravelID, in.WorkMinutes)
		} else {
			res, e := tx.ExecContext(ctx, `UPDATE company_members SET removed=?,work_minutes=CASE WHEN ? THEN work_minutes ELSE ? END
    WHERE id=? AND company_id=? AND travel_id=? AND removed=0`, in.Remove, in.Remove, in.WorkMinutes, in.ID, in.CompanyID, in.TravelID)
			if e != nil {
				return e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return e
			}
			if n == 0 {
				return ErrNotFound
			}
		}
		if err != nil {
			return err
		}
		return s.insertAudit(ctx, tx, "company.member", "组织成员登记："+company+" · "+name+"（"+code+"）", session.Operator, s.nowString())
	})
	if err != nil {
		return nil, err
	}
	return s.State(ctx, "")
}
