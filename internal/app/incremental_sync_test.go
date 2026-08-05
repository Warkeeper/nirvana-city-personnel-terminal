package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestNCPTOutboxIsTransactionalCoalescedAndKeepsCodesOpaque(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := env.store.nowString()

	insertResident := func(code, name string) error {
		return env.store.withTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO residents(
				code, name, kind, balance, identity_current, remark, created_at, updated_at
			) VALUES(?, ?, ?, 0, '未设置', '', ?, ?)`, code, name, KindPlayer, now, now)
			return err
		})
	}
	if err := insertResident("01234", "带前导零"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.db.ExecContext(ctx, "UPDATE residents SET remark = ? WHERE code = ?", "同一居民再修改", "01234"); err != nil {
		t.Fatal(err)
	}

	var count, revision int
	if err := env.store.db.QueryRowContext(ctx, `SELECT COUNT(*), MAX(revision)
		FROM ncpt_sync_outbox WHERE entity_type = 'resident' AND entity_key = '01234'`).Scan(&count, &revision); err != nil {
		t.Fatal(err)
	}
	if count != 1 || revision != 2 {
		t.Fatalf("coalesced resident outbox count=%d revision=%d", count, revision)
	}

	err := env.store.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO residents(
			code, name, kind, balance, identity_current, remark, created_at, updated_at
		) VALUES('1234', '应回滚', ?, 0, '未设置', '', ?, ?)`, KindPlayer, now, now); err != nil {
			return err
		}
		return errors.New("force rollback")
	})
	if err == nil {
		t.Fatal("failed transaction unexpectedly committed")
	}
	if err := env.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM residents WHERE code = '1234'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rolled back resident count=%d", count)
	}
	if err := env.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ncpt_sync_outbox").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("failed transaction changed outbox count=%d", count)
	}

	if err := insertResident("1234", "不带前导零"); err != nil {
		t.Fatal(err)
	}
	rows, err := env.store.db.QueryContext(ctx, "SELECT entity_key FROM ncpt_sync_outbox WHERE entity_type = 'resident' ORDER BY entity_key")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			t.Fatal(err)
		}
		codes = append(codes, code)
	}
	if len(codes) != 2 || codes[0] != "01234" || codes[1] != "1234" {
		t.Fatalf("opaque outbox codes=%v", codes)
	}
}

func TestNCPTSyncRetriesSameChangeAfterLostResponseThenDeletesOutbox(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := env.store.nowString()
	if err := env.store.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO residents(
			code, name, kind, balance, identity_current, remark, created_at, updated_at
		) VALUES('01234', '带前导零', ?, 7, '城防部', '', ?, ?)`, KindPlayer, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var requests []NCPTChangesRequest
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ncpt/auth/login":
			writeSyncEnvelope(t, w, map[string]any{"token": "sync-token", "expiresAt": time.Now().Add(time.Hour).UnixMilli()})
		case "/api/ncpt/changes":
			if r.Header.Get("Authorization") != "Bearer sync-token" {
				t.Errorf("authorization=%q", r.Header.Get("Authorization"))
			}
			var request NCPTChangesRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode request: %v", err)
			}
			mu.Lock()
			requests = append(requests, request)
			call := len(requests)
			mu.Unlock()
			if call == 1 {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte("confirmation lost"))
				return
			}
			writeSyncEnvelope(t, w, NCPTChangesStats{Applied: len(request.Changes)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()

	worker := NewNCPTSyncWorker(env.store, NCPTAutoSyncConfig{AdminBaseURL: remote.URL, Password: "secret"}, remote.Client())
	if err := worker.process(ctx); err == nil {
		t.Fatal("lost confirmation should leave a retryable error")
	}
	var count, attempts int
	if err := env.store.db.QueryRowContext(ctx, "SELECT COUNT(*), MAX(attempt_count) FROM ncpt_sync_outbox").Scan(&count, &attempts); err != nil {
		t.Fatal(err)
	}
	if count != 1 || attempts != 1 {
		t.Fatalf("after lost response count=%d attempts=%d", count, attempts)
	}
	if _, err := env.store.db.ExecContext(ctx, "UPDATE ncpt_sync_outbox SET next_attempt_at = NULL"); err != nil {
		t.Fatal(err)
	}
	if err := worker.process(ctx); err != nil {
		t.Fatal(err)
	}
	if err := env.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ncpt_sync_outbox").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("acknowledged outbox count=%d", count)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("change request count=%d", len(requests))
	}
	first, second := requests[0], requests[1]
	if first.SourceID == "" || first.SourceID != second.SourceID {
		t.Fatalf("source IDs first=%q second=%q", first.SourceID, second.SourceID)
	}
	if len(first.Changes) != 1 || len(second.Changes) != 1 || first.Changes[0].ChangeID != second.Changes[0].ChangeID {
		t.Fatalf("change IDs were not stable: %#v %#v", first.Changes, second.Changes)
	}
	if got := first.Changes[0].Residents[0].Code; got != "01234" {
		t.Fatalf("resident code=%q", got)
	}
}

func TestNCPTSlowRemoteDoesNotBlockLocalCommitAndNewRevisionSurvivesAck(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := env.store.nowString()
	if err := env.store.withTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO residents(
			code, name, kind, balance, identity_current, remark, created_at, updated_at
		) VALUES('01234', '本地操作', ?, 0, '未设置', '', ?, ?)`, KindPlayer, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	remoteStarted := make(chan struct{})
	releaseRemote := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(releaseRemote) })
	var mu sync.Mutex
	changesCalls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ncpt/auth/login" {
			writeSyncEnvelope(t, w, map[string]any{"token": "sync-token", "expiresAt": time.Now().Add(time.Hour).UnixMilli()})
			return
		}
		mu.Lock()
		changesCalls++
		call := changesCalls
		mu.Unlock()
		if call == 1 {
			once.Do(func() { close(remoteStarted) })
			<-releaseRemote
		}
		writeSyncEnvelope(t, w, NCPTChangesStats{Applied: 1})
	}))
	defer remote.Close()

	worker := NewNCPTSyncWorker(env.store, NCPTAutoSyncConfig{AdminBaseURL: remote.URL, Password: "secret"}, remote.Client())
	worker.Start(ctx)
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = worker.Stop(stopCtx)
	}()
	select {
	case <-remoteStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("remote request did not start")
	}

	localDone := make(chan error, 1)
	go func() {
		localDone <- env.store.withTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE residents SET remark = ?, updated_at = ? WHERE code = ?", "网络未返回时仍可提交", now, "01234")
			return err
		})
	}()
	select {
	case err := <-localDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		releaseOnce.Do(func() { close(releaseRemote) })
		t.Fatal("local commit was blocked by remote request")
	}
	releaseOnce.Do(func() { close(releaseRemote) })

	deadline := time.Now().Add(3 * time.Second)
	for {
		var count int
		if err := env.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ncpt_sync_outbox").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("outbox did not drain; count=%d", count)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if changesCalls < 2 {
		t.Fatalf("changes calls=%d; newer revision was incorrectly acknowledged", changesCalls)
	}
}

func TestNCPTBlockedChangeDoesNotStopIndependentChange(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := env.store.nowString()
	for _, code := range []string{"01234", "1234"} {
		if err := env.store.withTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO residents(
				code, name, kind, balance, identity_current, remark, created_at, updated_at
			) VALUES(?, ?, ?, 0, '未设置', '', ?, ?)`, code, code, KindPlayer, now, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ncpt/auth/login" {
			writeSyncEnvelope(t, w, map[string]any{"token": "sync-token", "expiresAt": time.Now().Add(time.Hour).UnixMilli()})
			return
		}
		var request NCPTChangesRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if len(request.Changes) > 1 || request.Changes[0].Residents[0].Code == "01234" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 409, "message": "rename conflict", "data": nil})
			return
		}
		writeSyncEnvelope(t, w, NCPTChangesStats{Applied: 1})
	}))
	defer remote.Close()

	worker := NewNCPTSyncWorker(env.store, NCPTAutoSyncConfig{AdminBaseURL: remote.URL, Password: "secret"}, remote.Client())
	if err := worker.process(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := worker.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Blocked != 1 || status.Pending != 0 {
		t.Fatalf("status=%+v", status)
	}
	if status.LastError == "" {
		t.Fatalf("blocked error was cleared by a later independent success: %+v", status)
	}
	var blockedCode string
	if err := env.store.db.QueryRowContext(ctx, "SELECT entity_key FROM ncpt_sync_outbox WHERE status = 'blocked'").Scan(&blockedCode); err != nil {
		t.Fatal(err)
	}
	if blockedCode != "01234" {
		t.Fatalf("blocked code=%q", blockedCode)
	}
}

func TestNCPTBlockedRenameAlsoHoldsDependentProjection(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := env.store.nowString()
	if err := env.store.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO residents(
			code, name, kind, balance, identity_current, remark, created_at, updated_at
		) VALUES('1234', '新编号', ?, 0, '未设置', '', ?, ?)`, KindPlayer, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM ncpt_sync_outbox"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ncpt_sync_outbox(
			change_id, entity_type, entity_key, previous_key, created_at, updated_at
		) VALUES('rename-1', 'resident_rename', '1234', '01234', ?, ?)`, now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO ncpt_sync_outbox(
			change_id, entity_type, entity_key, created_at, updated_at
		) VALUES('resident-1', 'resident', '1234', ?, ?)`, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var changesCalls int
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ncpt/auth/login" {
			writeSyncEnvelope(t, w, map[string]any{"token": "sync-token", "expiresAt": time.Now().Add(time.Hour).UnixMilli()})
			return
		}
		changesCalls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 409, "message": "rename conflict", "data": nil})
	}))
	defer remote.Close()

	worker := NewNCPTSyncWorker(env.store, NCPTAutoSyncConfig{AdminBaseURL: remote.URL, Password: "secret"}, remote.Client())
	if err := worker.process(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := worker.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Blocked != 2 || status.Pending != 0 {
		t.Fatalf("status=%+v", status)
	}
	if changesCalls != 2 {
		t.Fatalf("changes calls=%d; dependent resident should not be sent individually", changesCalls)
	}
}

func writeSyncEnvelope(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "ok", "data": data}); err != nil {
		t.Errorf("encode response: %v", err)
	}
}
