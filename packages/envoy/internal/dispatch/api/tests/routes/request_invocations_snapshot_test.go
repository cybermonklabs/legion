//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func invocationStorageSnapshot(t *testing.T, database *store.Store) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select coalesce(jsonb_agg(to_jsonb(i) order by login, invocation_id), '[]'::jsonb) from request_invocations i),
		(select coalesce(jsonb_agg(to_jsonb(s) order by login, generation, step_key), '[]'::jsonb) from request_invocation_steps s),
		(select coalesce(jsonb_agg(to_jsonb(k) order by login, idempotency_key), '[]'::jsonb) from request_keys k)
	)::text`).Scan(&snapshot); err != nil {
		t.Fatalf("read invocation storage snapshot: %v", err)
	}
	return snapshot
}
