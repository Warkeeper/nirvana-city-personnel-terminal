package app

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func assertIdempotencyKeys(t *testing.T, env *testEnv, want ...string) {
	t.Helper()
	rows, err := env.store.db.QueryContext(context.Background(), "SELECT key FROM idempotency_requests ORDER BY key")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		got = append(got, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("idempotency keys=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("idempotency keys=%v want=%v", got, want)
		}
	}
}

func TestCloseCityClearsPriorIdempotencyRequests(t *testing.T) {
	env := newTestEnv(t)
	env.openCity(t, "cycle-1")
	assertIdempotencyKeys(t, env, "open-cycle-1")

	env.closeCity(t, "close-cycle-1")
	assertIdempotencyKeys(t, env, "close-cycle-1")
	env.closeCity(t, "close-cycle-1")
	assertIdempotencyKeys(t, env, "close-cycle-1")

	var failedClose map[string]any
	status := env.writeJSON(t, http.MethodPost, "/api/v1/city/close", map[string]any{}, "failed-close-key", &failedClose)
	if status != http.StatusBadRequest {
		t.Fatalf("close without active session status=%d body=%v", status, failedClose)
	}
	assertIdempotencyKeys(t, env, "close-cycle-1")

	env.now = env.now.Add(24 * time.Hour)
	env.openCity(t, "cycle-2")
	assertIdempotencyKeys(t, env, "close-cycle-1", "open-cycle-2")
	env.closeCity(t, "close-cycle-2")
	assertIdempotencyKeys(t, env, "close-cycle-2")
}

func TestCloseCityRollsBackWhenIdempotencyCleanupFails(t *testing.T) {
	env := newTestEnv(t)
	env.openCity(t, "cleanup-rollback")
	if _, err := env.store.db.Exec(`CREATE TRIGGER fail_idempotency_cleanup
		BEFORE DELETE ON idempotency_requests
		BEGIN
			SELECT RAISE(ABORT, 'forced idempotency cleanup failure');
		END`); err != nil {
		t.Fatal(err)
	}

	var body map[string]any
	status := env.writeJSON(t, http.MethodPost, "/api/v1/city/close", map[string]any{}, "failed-cleanup-close-key", &body)
	if status != http.StatusInternalServerError {
		t.Fatalf("close with failed cleanup status=%d body=%v", status, body)
	}
	state, err := env.store.State(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if state.Session.CurrentSession == nil {
		t.Fatal("failed cleanup did not roll back city close")
	}
	assertIdempotencyKeys(t, env, "open-cleanup-rollback")
}
