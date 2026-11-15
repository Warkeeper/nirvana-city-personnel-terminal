package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ncptChangeBatchLimit = 100

type NCPTAutoSyncConfig struct {
	AdminBaseURL string
	Password     string
}

type NCPTChangesRequest struct {
	SourceID string            `json:"sourceId"`
	Changes  []NCPTChangeInput `json:"changes"`
}

type NCPTChangeInput struct {
	CompanyProjection
	ChangeID      string                   `json:"changeId"`
	Type          string                   `json:"type"`
	OccurredAt    string                   `json:"occurredAt"`
	Rename        *NCPTResidentRenameInput `json:"residentRename,omitempty"`
	Residents     []NCPTResidentInput      `json:"residents,omitempty"`
	GoldRecords   []NCPTGoldInput          `json:"goldRecords,omitempty"`
	TravelRecords []NCPTTravelInput        `json:"travelRecords,omitempty"`
}

type NCPTResidentRenameInput struct {
	OldCode string `json:"oldCode"`
	NewCode string `json:"newCode"`
}

type NCPTChangesStats struct {
	Applied       int             `json:"applied"`
	Residents     NCPTChangeStats `json:"residents"`
	GoldRecords   NCPTChangeStats `json:"goldRecords"`
	TravelRecords NCPTChangeStats `json:"travelRecords"`
}

type NCPTAutoSyncStatus struct {
	Enabled       bool   `json:"enabled"`
	Pending       int    `json:"pending"`
	Blocked       int    `json:"blocked"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	LastErrorAt   string `json:"lastErrorAt,omitempty"`
	NextRetryAt   string `json:"nextRetryAt,omitempty"`
}

type ncptOutboxEntry struct {
	Sequence    int64
	ChangeID    string
	EntityType  string
	EntityKey   string
	PreviousKey string
	Revision    int64
	UpdatedAt   string
	Attempts    int
}

type NCPTSyncWorker struct {
	store       *Store
	baseURL     string
	password    string
	client      *http.Client
	configError error

	mu          sync.Mutex
	token       string
	tokenExpiry int64
	cancel      context.CancelFunc
	done        chan struct{}
}

func NewNCPTSyncWorker(store *Store, cfg NCPTAutoSyncConfig, client *http.Client) *NCPTSyncWorker {
	worker := &NCPTSyncWorker{store: store, client: client}
	if worker.client == nil {
		worker.client = &http.Client{Timeout: 30 * time.Second}
	}
	rawURL := strings.TrimSpace(cfg.AdminBaseURL)
	password := strings.TrimSpace(cfg.Password)
	if rawURL == "" && password == "" {
		return worker
	}
	if rawURL == "" || password == "" {
		worker.configError = errors.New("NIRVANA_NCPT_SYNC_ADMIN_BASE_URL 和 NIRVANA_NCPT_SYNC_PASSWORD 必须同时配置")
		return worker
	}
	baseURL, err := normalizeAdminBaseURL(rawURL)
	if err != nil {
		worker.configError = err
		return worker
	}
	worker.baseURL = baseURL
	worker.password = password
	return worker
}

func (w *NCPTSyncWorker) Enabled() bool {
	return w != nil && w.store != nil && w.configError == nil && w.baseURL != "" && w.password != ""
}

func (w *NCPTSyncWorker) Start(parent context.Context) {
	if !w.Enabled() {
		return
	}
	w.mu.Lock()
	if w.cancel != nil {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.done = make(chan struct{})
	done := w.done
	w.mu.Unlock()
	go func() {
		defer close(done)
		w.loop(ctx)
	}()
}

func (w *NCPTSyncWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.cancel = nil
	w.done = nil
	w.mu.Unlock()
	if cancel == nil || done == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *NCPTSyncWorker) Retry(ctx context.Context) error {
	if !w.Enabled() {
		if w != nil && w.configError != nil {
			return w.configError
		}
		return errors.New("ncpt 自动同步未启用")
	}
	err := w.store.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_outbox
			SET status = 'pending', attempt_count = 0, next_attempt_at = NULL, last_error = ''
			WHERE status IN ('pending', 'blocked')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_meta
			SET last_error = '', last_error_at = NULL, next_retry_at = NULL WHERE id = 1`)
		return err
	})
	return err
}

func (w *NCPTSyncWorker) Status(ctx context.Context) (NCPTAutoSyncStatus, error) {
	status := NCPTAutoSyncStatus{Enabled: w.Enabled()}
	if w == nil || w.store == nil {
		return status, nil
	}
	if w.configError != nil {
		status.LastError = w.configError.Error()
	}
	var immediatePending int
	var queuedNextRetry sql.NullString
	if err := w.store.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN status = 'pending' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'blocked' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'pending' AND next_attempt_at IS NULL THEN 1 ELSE 0 END), 0),
		MIN(CASE WHEN status = 'pending' THEN next_attempt_at END)
		FROM ncpt_sync_outbox`).Scan(&status.Pending, &status.Blocked, &immediatePending, &queuedNextRetry); err != nil {
		return status, err
	}
	var lastSuccess, lastError, lastErrorAt, nextRetry sql.NullString
	if err := w.store.db.QueryRowContext(ctx, `SELECT last_success_at, last_error, last_error_at, next_retry_at
		FROM ncpt_sync_meta WHERE id = 1`).Scan(&lastSuccess, &lastError, &lastErrorAt, &nextRetry); err != nil {
		return status, err
	}
	status.LastSuccessAt = nullText(lastSuccess)
	if status.LastError == "" {
		status.LastError = nullText(lastError)
	}
	status.LastErrorAt = nullText(lastErrorAt)
	status.NextRetryAt = nullText(nextRetry)
	if status.Pending == 0 || immediatePending > 0 {
		status.NextRetryAt = ""
	} else if queuedNextRetry.Valid {
		status.NextRetryAt = nullText(queuedNextRetry)
	}
	return status, nil
}

func (w *NCPTSyncWorker) loop(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := w.process(ctx); err != nil && !errors.Is(err, context.Canceled) {
			// 状态已经写入固定的 meta 行，循环继续等待重试。
		}
		select {
		case <-ctx.Done():
			return
		case <-w.store.syncWake:
		case <-ticker.C:
		}
	}
}

func (w *NCPTSyncWorker) process(ctx context.Context) error {
	for ctx.Err() == nil {
		entries, err := w.store.pendingNCPTChanges(ctx, ncptChangeBatchLimit)
		if err != nil || len(entries) == 0 {
			return err
		}
		blockedRenameCodes, err := w.store.blockedNCPTRenameCodes(ctx)
		if err != nil {
			return err
		}
		changes := make([]NCPTChangeInput, 0, len(entries))
		active := make([]ncptOutboxEntry, 0, len(entries))
		stale := make([]ncptOutboxEntry, 0)
		dependent := make([]ncptOutboxEntry, 0)
		for _, entry := range entries {
			change, ok, err := w.store.buildNCPTChange(ctx, entry)
			if err != nil {
				return w.markTransient(ctx, entries, err)
			}
			if !ok {
				stale = append(stale, entry)
				continue
			}
			if blockedCode := ncptBlockedRenameDependency(change, blockedRenameCodes); blockedCode != "" {
				dependent = append(dependent, entry)
				continue
			}
			changes = append(changes, change)
			active = append(active, entry)
		}
		if len(stale) > 0 {
			if err := w.ack(ctx, stale); err != nil {
				return err
			}
		}
		if len(dependent) > 0 {
			if err := w.markBlocked(ctx, dependent, errors.New("依赖的居民编号迁移尚未解决")); err != nil {
				return err
			}
		}
		if len(active) == 0 {
			continue
		}
		err = w.send(ctx, changes)
		if err == nil {
			if err := w.ack(ctx, active); err != nil {
				return err
			}
			continue
		}
		if isPermanentNCPTSyncError(err) && len(active) > 1 {
			for index := range active {
				if blockedCode := ncptBlockedRenameDependency(changes[index], blockedRenameCodes); blockedCode != "" {
					if err := w.markBlocked(ctx, active[index:index+1], fmt.Errorf("依赖尚未解决的居民编号迁移：%s", blockedCode)); err != nil {
						return err
					}
					continue
				}
				individualErr := w.send(ctx, []NCPTChangeInput{changes[index]})
				switch {
				case individualErr == nil:
					if err := w.ack(ctx, active[index:index+1]); err != nil {
						return err
					}
				case isPermanentNCPTSyncError(individualErr):
					if err := w.markBlocked(ctx, active[index:index+1], individualErr); err != nil {
						return err
					}
					if changes[index].Rename != nil {
						blockedRenameCodes[changes[index].Rename.NewCode] = struct{}{}
					}
				default:
					return w.markTransient(ctx, active[index:], individualErr)
				}
			}
			continue
		}
		if isPermanentNCPTSyncError(err) {
			if err := w.markBlocked(ctx, active, err); err != nil {
				return err
			}
			continue
		}
		return w.markTransient(ctx, active, err)
	}
	return ctx.Err()
}

func (s *Store) blockedNCPTRenameCodes(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT entity_key FROM ncpt_sync_outbox
		WHERE status = 'blocked' AND entity_type = 'resident_rename'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	codes := map[string]struct{}{}
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		codes[normalizeCode(code)] = struct{}{}
	}
	return codes, rows.Err()
}

func ncptBlockedRenameDependency(change NCPTChangeInput, blockedCodes map[string]struct{}) string {
	for _, c := range change.Companies {
		if _, blocked := blockedCodes[c.AccountCode]; blocked {
			return c.AccountCode
		}
	}
	for _, m := range change.CompanyMembers {
		if _, blocked := blockedCodes[m.ResidentCode]; blocked {
			return m.ResidentCode
		}
	}
	for _, resident := range change.Residents {
		if _, blocked := blockedCodes[normalizeCode(resident.Code)]; blocked {
			return normalizeCode(resident.Code)
		}
	}
	for _, record := range change.GoldRecords {
		if _, blocked := blockedCodes[normalizeCode(record.ResidentCode)]; blocked {
			return normalizeCode(record.ResidentCode)
		}
	}
	for _, record := range change.TravelRecords {
		if _, blocked := blockedCodes[normalizeCode(record.ResidentCode)]; blocked {
			return normalizeCode(record.ResidentCode)
		}
	}
	return ""
}

func (w *NCPTSyncWorker) send(ctx context.Context, changes []NCPTChangeInput) error {
	sourceID, err := ncptSourceID(ctx, w.store.db)
	if err != nil {
		return err
	}
	token, err := w.uploadToken(ctx, false)
	if err != nil {
		return err
	}
	request := NCPTChangesRequest{SourceID: sourceID, Changes: changes}
	_, err = postAdminJSON[NCPTChangesStats](ctx, w.client, w.baseURL+"/api/ncpt/changes", token, request, "admin incremental sync")
	if remoteStatusCode(err) != http.StatusUnauthorized {
		return err
	}
	token, loginErr := w.uploadToken(ctx, true)
	if loginErr != nil {
		return loginErr
	}
	_, err = postAdminJSON[NCPTChangesStats](ctx, w.client, w.baseURL+"/api/ncpt/changes", token, request, "admin incremental sync")
	return err
}

func (w *NCPTSyncWorker) uploadToken(ctx context.Context, force bool) (string, error) {
	w.mu.Lock()
	if !force && w.token != "" && w.tokenExpiry > time.Now().Add(time.Minute).UnixMilli() {
		token := w.token
		w.mu.Unlock()
		return token, nil
	}
	w.mu.Unlock()
	login, err := postAdminJSON[ncptLoginResponse](ctx, w.client, w.baseURL+"/api/ncpt/auth/login", "", map[string]string{"password": w.password}, "admin login")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(login.Token) == "" {
		return "", errors.New("admin login failed: empty token")
	}
	w.mu.Lock()
	w.token = login.Token
	w.tokenExpiry = login.ExpiresAt
	w.mu.Unlock()
	return login.Token, nil
}

func (s *Store) pendingNCPTChanges(ctx context.Context, limit int) ([]ncptOutboxEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sequence, change_id, entity_type, entity_key,
		COALESCE(previous_key, ''), revision, updated_at, attempt_count
		FROM ncpt_sync_outbox
		WHERE status = 'pending' AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
		ORDER BY CASE WHEN entity_type='resident_rename' THEN 0 ELSE 1 END, sequence ASC LIMIT ?`, time.Now().UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []ncptOutboxEntry{}
	for rows.Next() {
		var entry ncptOutboxEntry
		if err := rows.Scan(&entry.Sequence, &entry.ChangeID, &entry.EntityType, &entry.EntityKey,
			&entry.PreviousKey, &entry.Revision, &entry.UpdatedAt, &entry.Attempts); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Store) buildNCPTChange(ctx context.Context, entry ncptOutboxEntry) (NCPTChangeInput, bool, error) {
	change := NCPTChangeInput{ChangeID: entry.ChangeID, Type: entry.EntityType, OccurredAt: entry.UpdatedAt}
	switch entry.EntityType {
	case "calibration":
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return change, false, err
		}
		defer tx.Rollback()
		change.Residents, err = s.ncptResidents(ctx, tx)
		if err != nil {
			return change, false, err
		}
		change.GoldRecords, err = s.ncptGoldRecords(ctx, tx)
		if err != nil {
			return change, false, err
		}
		change.TravelRecords, err = s.ncptTravelRecords(ctx, tx)
		if err != nil {
			return change, false, err
		}
		change.CompanyProjection, err = loadCompanyProjection(ctx, tx)
		if err != nil {
			return change, false, err
		}
		return change, true, tx.Commit()
	case "company":
		var err error
		change.Companies, err = loadCompanies(ctx, s.db, entry.EntityKey)
		return change, len(change.Companies) > 0, err
	case "company_member":
		var err error
		change.CompanyMembers, err = companyMembers(ctx, s.db, "m.id=?", entry.EntityKey)
		return change, len(change.CompanyMembers) > 0, err
	case "resident_rename":
		change.Rename = &NCPTResidentRenameInput{OldCode: entry.PreviousKey, NewCode: entry.EntityKey}
		if resident, found, err := s.ncptResidentByCode(ctx, entry.EntityKey); err != nil {
			return change, false, err
		} else if found {
			change.Residents = []NCPTResidentInput{resident}
		}
		return change, true, nil
	case "resident":
		resident, ok, err := s.ncptResidentByCode(ctx, entry.EntityKey)
		if err != nil || !ok {
			return change, false, err
		}
		change.Residents = []NCPTResidentInput{resident}
		return change, true, nil
	case "gold":
		record, code, ok, err := s.ncptGoldByID(ctx, entry.EntityKey)
		if err != nil || !ok {
			return change, false, err
		}
		change.GoldRecords = []NCPTGoldInput{record}
		if resident, found, err := s.ncptResidentByCode(ctx, code); err != nil {
			return change, false, err
		} else if found {
			change.Residents = []NCPTResidentInput{resident}
		}
		return change, true, nil
	case "travel":
		record, code, ok, err := s.ncptTravelByID(ctx, entry.EntityKey)
		if err != nil || !ok {
			return change, false, err
		}
		change.TravelRecords = []NCPTTravelInput{record}
		change.CompanyMembers, err = companyMembers(ctx, s.db, "m.travel_id=?", entry.EntityKey)
		if err != nil {
			return change, false, err
		}
		if resident, found, err := s.ncptResidentByCode(ctx, code); err != nil {
			return change, false, err
		} else if found {
			change.Residents = []NCPTResidentInput{resident}
		}
		return change, true, nil
	default:
		return change, false, nil
	}
}

func (s *Store) ncptResidentByCode(ctx context.Context, code string) (NCPTResidentInput, bool, error) {
	var record NCPTResidentInput
	var balance int64
	err := s.db.QueryRowContext(ctx, `SELECT code, name, kind, balance, identity_current, remark, updated_at
		FROM residents WHERE code = ?`, code).Scan(&record.Code, &record.Name, &record.Kind, &balance,
		&record.IdentityCurrent, &record.Remark, &record.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return record, false, nil
	}
	if err != nil {
		return record, false, err
	}
	converted, err := int64ToInt(balance, "resident balance")
	if err != nil {
		return record, false, err
	}
	record.Code = normalizeCode(record.Code)
	record.Name = strings.TrimSpace(record.Name)
	record.Balance = converted
	record.IdentityCurrent = normalizeIdentity(record.IdentityCurrent)
	record.Remark = strings.TrimSpace(record.Remark)
	record.UpdatedAt, err = s.ncptTime(record.UpdatedAt, "resident updatedAt")
	if err != nil {
		return record, false, err
	}
	if record.Kind == KindNPC {
		visible := isNPCVisible(ctx, s.db, record.Code)
		record.Visible = &visible
	}
	return record, true, nil
}

func (s *Store) ncptGoldByID(ctx context.Context, rawID string) (NCPTGoldInput, string, bool, error) {
	var record NCPTGoldInput
	var id, amount, balance int64
	var affectBalance, voided int
	err := s.db.QueryRowContext(ctx, `SELECT id, resident_code, resident_name_snapshot, identity_snapshot,
		`+goldTypeSQL+`, amount, balance_after, remark, affect_balance, voided, operator, occurred_at
		FROM gold_records WHERE id = ?`, rawID).Scan(&id, &record.ResidentCode, &record.ResidentName,
		&record.Identity, &record.RecordType, &amount, &balance, &record.Remark, &affectBalance,
		&voided, &record.Operator, &record.OccurredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return record, "", false, nil
	}
	if err != nil {
		return record, "", false, err
	}
	record.ClientRecordID = strconv.FormatInt(id, 10)
	record.ResidentCode = normalizeCode(record.ResidentCode)
	record.ResidentName = strings.TrimSpace(record.ResidentName)
	record.Identity = strings.TrimSpace(record.Identity)
	record.Remark = strings.TrimSpace(record.Remark)
	record.Operator = strings.TrimSpace(record.Operator)
	record.Amount, err = int64ToInt(amount, "gold amount")
	if err != nil {
		return record, "", false, err
	}
	record.BalanceAfter, err = int64ToInt(balance, "gold balanceAfter")
	if err != nil {
		return record, "", false, err
	}
	record.AffectBalance = boolPointer(affectBalance != 0)
	record.Voided = voided != 0
	record.OccurredAt, err = s.ncptTime(record.OccurredAt, "gold occurredAt")
	return record, record.ResidentCode, err == nil, err
}

func (s *Store) ncptTravelByID(ctx context.Context, rawID string) (NCPTTravelInput, string, bool, error) {
	var record NCPTTravelInput
	var id int64
	var canceledAt, hiddenAt sql.NullString
	var hiddenAfterLeave int
	err := s.db.QueryRowContext(ctx, `SELECT id, session_opened_at, resident_code, resident_name_snapshot,
		identity_snapshot, enter_at, leave_at, stay_minutes, canceled_at, hidden_at,
		hidden_after_leave, operator, created_at FROM travel_records WHERE id = ?`, rawID).Scan(
		&id, &record.SessionOpenedAt, &record.ResidentCode, &record.ResidentName, &record.Identity,
		&record.EnterAt, &record.LeaveAt, &record.StayMinutes, &canceledAt, &hiddenAt,
		&hiddenAfterLeave, &record.Operator, &record.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return record, "", false, nil
	}
	if err != nil {
		return record, "", false, err
	}
	record.ClientRecordID = strconv.FormatInt(id, 10)
	record.ResidentCode = normalizeCode(record.ResidentCode)
	record.ResidentName = strings.TrimSpace(record.ResidentName)
	record.Identity = strings.TrimSpace(record.Identity)
	record.Operator = strings.TrimSpace(record.Operator)
	record.HiddenAfterLeave = hiddenAfterLeave != 0
	for field, value := range map[string]*string{
		"travel sessionOpenedAt": &record.SessionOpenedAt,
		"travel enterAt":         &record.EnterAt,
		"travel leaveAt":         &record.LeaveAt,
		"travel createdAt":       &record.CreatedAt,
	} {
		parsed, err := s.ncptTime(*value, field)
		if err != nil {
			return record, "", false, err
		}
		*value = parsed
	}
	record.CanceledAt, err = s.ncptNullTime(canceledAt, "travel canceledAt")
	if err != nil {
		return record, "", false, err
	}
	record.HiddenAt, err = s.ncptNullTime(hiddenAt, "travel hiddenAt")
	return record, record.ResidentCode, err == nil, err
}

func ncptSourceID(ctx context.Context, db rowQuerier) (string, error) {
	var sourceID string
	err := db.QueryRowContext(ctx, "SELECT source_id FROM ncpt_sync_meta WHERE id = 1").Scan(&sourceID)
	return strings.TrimSpace(sourceID), err
}

func (s *Store) enqueueResidentRenameTx(ctx context.Context, tx *sql.Tx, oldCode, newCode, now string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ncpt_sync_outbox(
		change_id, entity_type, entity_key, previous_key, revision, status, attempt_count,
		next_attempt_at, last_error, created_at, updated_at
	) VALUES(lower(hex(randomblob(16))), 'resident_rename', ?, ?, 1, 'pending', 0, NULL, '', ?, ?)
	ON CONFLICT(entity_type, entity_key) DO UPDATE SET
		change_id = lower(hex(randomblob(16))), previous_key = excluded.previous_key,
		revision = ncpt_sync_outbox.revision + 1, status = 'pending', attempt_count = 0,
		next_attempt_at = NULL, last_error = '', updated_at = excluded.updated_at`,
		newCode, oldCode, now, now)
	return err
}

func (w *NCPTSyncWorker) ack(ctx context.Context, entries []ncptOutboxEntry) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return w.store.withTx(ctx, func(tx *sql.Tx) error {
		for _, entry := range entries {
			if _, err := tx.ExecContext(ctx, "DELETE FROM ncpt_sync_outbox WHERE sequence = ? AND revision = ?", entry.Sequence, entry.Revision); err != nil {
				return err
			}
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM ncpt_sync_outbox").Scan(&remaining); err != nil {
			return err
		}
		query := "UPDATE ncpt_sync_meta SET last_success_at = ? WHERE id = 1"
		if remaining == 0 {
			query = `UPDATE ncpt_sync_meta SET last_success_at = ?,
				last_error = '', last_error_at = NULL, next_retry_at = NULL WHERE id = 1`
		}
		_, err := tx.ExecContext(ctx, query, now)
		return err
	})
}

func (w *NCPTSyncWorker) markTransient(ctx context.Context, entries []ncptOutboxEntry, syncErr error) error {
	delay := retryDelay(entries)
	now := time.Now().UTC()
	next := now.Add(delay).Format(time.RFC3339Nano)
	message := compactSyncError(syncErr)
	err := w.store.withTx(ctx, func(tx *sql.Tx) error {
		for _, entry := range entries {
			if _, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_outbox SET attempt_count = attempt_count + 1,
				next_attempt_at = ?, last_error = ? WHERE sequence = ? AND revision = ?`,
				next, message, entry.Sequence, entry.Revision); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_meta SET last_error = ?, last_error_at = ?,
			next_retry_at = ? WHERE id = 1`, message, now.Format(time.RFC3339Nano), next)
		return err
	})
	if err != nil {
		return err
	}
	return syncErr
}

func (w *NCPTSyncWorker) markBlocked(ctx context.Context, entries []ncptOutboxEntry, syncErr error) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	message := compactSyncError(syncErr)
	return w.store.withTx(ctx, func(tx *sql.Tx) error {
		for _, entry := range entries {
			if _, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_outbox SET status = 'blocked',
				attempt_count = attempt_count + 1, next_attempt_at = NULL, last_error = ?
				WHERE sequence = ? AND revision = ?`, message, entry.Sequence, entry.Revision); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE ncpt_sync_meta SET last_error = ?, last_error_at = ?,
			next_retry_at = NULL WHERE id = 1`, message, now)
		return err
	})
}

func retryDelay(entries []ncptOutboxEntry) time.Duration {
	maxAttempts := 0
	for _, entry := range entries {
		if entry.Attempts > maxAttempts {
			maxAttempts = entry.Attempts
		}
	}
	seconds := 1 << minInt(maxAttempts, 8)
	if seconds > 300 {
		seconds = 300
	}
	return time.Duration(seconds) * time.Second
}

func isPermanentNCPTSyncError(err error) bool {
	status := remoteStatusCode(err)
	return status >= 400 && status < 500 && status != http.StatusUnauthorized && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func remoteStatusCode(err error) int {
	var statusErr statusError
	if errors.As(err, &statusErr) {
		return statusErr.remoteStatus
	}
	return 0
}

func compactSyncError(err error) string {
	if err == nil {
		return ""
	}
	message := strings.TrimSpace(err.Error())
	if len(message) > 600 {
		message = message[:600]
	}
	return message
}

func nullText(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return strings.TrimSpace(value.String)
}

func boolPointer(value bool) *bool {
	return &value
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
