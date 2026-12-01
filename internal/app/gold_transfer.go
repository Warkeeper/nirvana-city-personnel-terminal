package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

type GoldTransferInput struct {
	FromCode string `json:"fromCode"`
	ToCode   string `json:"toCode"`
	Amount   int64  `json:"amount"`
}

func (s *Store) goldOperatorTx(ctx context.Context, tx *sql.Tx) (string, error) {
	session, err := s.currentSessionTx(ctx, tx)
	if errors.Is(err, ErrBadRequest) { // Gold can also be posted while the city is closed.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return session.Operator, nil
}

func postGoldTx(ctx context.Context, tx *sql.Tx, resident residentRow, typ string, quantity int64, remark, transferID, operator, now string) error {
	amount := signedGoldAmount(typ, quantity)
	affects := !isAllocation(typ)
	balance := resident.Balance
	if affects {
		if (amount > 0 && balance > math.MaxInt64-amount) || (amount < 0 && balance < math.MinInt64-amount) {
			return fmt.Errorf("%w: 金条余额超出范围", ErrBadRequest)
		}
		balance += amount
		if _, err := tx.ExecContext(ctx, "UPDATE residents SET balance = ?, updated_at = ? WHERE code = ?", balance, now, resident.Code); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO gold_records(
		resident_code, resident_name_snapshot, identity_snapshot, record_type, amount, balance_after,
		remark, transfer_id, operating, operating_allocate, affect_balance, voided, balance_reverted, operator, occurred_at
	) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?)`,
		resident.Code, resident.Name, resident.Identity, goldDirection(typ), amount, balance, remark, transferID, operatingMovement(typ), typ == GoldOperatingAllocate, boolInt(affects), operator, now)
	return err
}

func (s *Store) CreateGoldTransfer(ctx context.Context, in GoldTransferInput, requestKey string) (*AppState, error) {
	in.FromCode = normalizeCode(in.FromCode)
	in.ToCode = normalizeCode(in.ToCode)
	if requestKey == "" || in.FromCode == "" || in.ToCode == "" || in.Amount <= 0 {
		return nil, fmt.Errorf("%w: 请选择双方居民并填写正整数数量", ErrBadRequest)
	}
	if in.FromCode == in.ToCode {
		return nil, fmt.Errorf("%w: 支出人和收入人不能相同", ErrBadRequest)
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		// Store only the receipt. Retries return current balances, even after city close.
		result, err := tx.ExecContext(ctx, `INSERT INTO gold_transfer_requests(request_key, from_code, to_code, amount)
			VALUES(?, ?, ?, ?) ON CONFLICT(request_key) DO NOTHING`, requestKey, in.FromCode, in.ToCode, in.Amount)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			var previous GoldTransferInput
			if err := tx.QueryRowContext(ctx, `SELECT from_code, to_code, amount FROM gold_transfer_requests
				WHERE request_key = ?`, requestKey).Scan(&previous.FromCode, &previous.ToCode, &previous.Amount); err != nil {
				return err
			}
			if in != previous {
				return fmt.Errorf("%w: 同一请求键已用于其他转账", ErrConflict)
			}
			return nil
		}
		from, err := s.residentTx(ctx, tx, in.FromCode)
		if err != nil {
			return err
		}
		to, err := s.residentTx(ctx, tx, in.ToCode)
		if err != nil {
			return err
		}
		if from.Balance < in.Amount {
			short := uint64(in.Amount) - uint64(from.Balance)
			return fmt.Errorf("%w: 支出人当前余额 %d 根，还差 %d 根金条", ErrBadRequest, from.Balance, short)
		}
		operator, err := s.goldOperatorTx(ctx, tx)
		if err != nil {
			return err
		}
		now := s.nowString()
		remark := fmt.Sprintf("转账｜%s，%s（%s）转给%s（%s）%d 根金条",
			s.formatDisplayTime(now), from.Name, from.Code, to.Name, to.Code, in.Amount)
		transferID := randomToken()
		if err := postGoldTx(ctx, tx, from, GoldOut, in.Amount, remark, transferID, operator, now); err != nil {
			return err
		}
		if err := postGoldTx(ctx, tx, to, GoldIn, in.Amount, remark, transferID, operator, now); err != nil {
			return err
		}
		return s.insertAudit(ctx, tx, "gold.transfer", remark, operator, now)
	})
	if err != nil {
		return nil, err
	}
	return s.State(ctx, "")
}

func (s *Store) VoidGoldRecord(ctx context.Context, id int64) (*AppState, error) {
	if id <= 0 {
		return nil, fmt.Errorf("%w: record id is required", ErrBadRequest)
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		session, err := s.currentSessionTx(ctx, tx)
		if err != nil {
			return err
		}
		var transferID, name, typ, remark string
		var amount int64
		if err := tx.QueryRowContext(ctx, `SELECT transfer_id, resident_name_snapshot, `+goldTypeSQL+`, amount, remark
			FROM gold_records WHERE id = ?`, id).Scan(&transferID, &name, &typ, &amount, &remark); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		ids := []int64{id}
		kind := "gold.void"
		message := fmt.Sprintf("作废流水：%s %s %d", name, goldTypeLabel(typ), amount)
		if transferID != "" {
			var peerID int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM gold_records WHERE transfer_id = ? AND id <> ?`, transferID, id).Scan(&peerID); err != nil {
				return err
			}
			ids = append(ids, peerID)
			kind, message = "gold.transfer.void", "作废"+remark
		}
		now := s.nowString()
		changed := false
		for _, recordID := range ids {
			// SQLite promotes an overflowing subtraction to REAL. Roll back both legs in that case.
			var integerBalance bool
			err := tx.QueryRowContext(ctx, `UPDATE residents SET balance = balance - g.amount, updated_at = ?
				FROM gold_records AS g WHERE g.id = ? AND residents.code = g.resident_code
				AND g.affect_balance = 1 AND g.balance_reverted = 0 RETURNING typeof(balance) = 'integer'`, now, recordID).Scan(&integerBalance)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && !integerBalance {
				return fmt.Errorf("%w: 金条余额超出范围", ErrBadRequest)
			}
			result, err := tx.ExecContext(ctx, `UPDATE gold_records SET voided = 1, balance_reverted = affect_balance
				WHERE id = ? AND (voided = 0 OR balance_reverted <> affect_balance)`, recordID)
			if err != nil {
				return err
			}
			marked, err := result.RowsAffected()
			if err != nil {
				return err
			}
			changed = changed || marked > 0
		}
		if !changed {
			return nil
		}
		return s.insertAudit(ctx, tx, kind, message, session.Operator, now)
	})
	if err != nil {
		return nil, err
	}
	return s.State(ctx, "")
}
