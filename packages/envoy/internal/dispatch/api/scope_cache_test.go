package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func drainScopeCache(t testing.TB, database *store.Store, manifest ...string) {
	t.Helper()
	ctx := t.Context()
	worker := refs.ScopeCache{Pool: database.Pool}
	if len(manifest) != 0 {
		worker.Manifest = manifest[0]
	}
	for {
		worked, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("drain scope dependency work: %v", err)
		}
		if !worked {
			break
		}
	}
	var ready bool
	if err := database.Pool.QueryRow(ctx, store.ScopeCacheWith(`select `+store.ScopeCacheReadySQL)).Scan(&ready); err != nil {
		t.Fatalf("read scope dependency readiness: %v", err)
	}
	if !ready {
		t.Fatal("scope dependency worker stopped without authentic completed storage")
	}
}

func scopeCacheWrite(t testing.TB, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local dispatch.scope_cache_worker=on`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
