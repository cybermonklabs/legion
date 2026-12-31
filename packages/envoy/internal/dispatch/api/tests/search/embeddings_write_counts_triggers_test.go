//go:build testhooks

package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// TestTheMaintenancePassInstallsTheWriteCountsTriggersOnceNoLockHoldsThem holds SHARE UPDATE
// EXCLUSIVE on embeddings in another session, as a vacuum to prevent wraparound does, and runs a
// maintenance pass: the pass ends within ten seconds, its other sweeps run, and embeddings carries
// no write-count trigger. Once the holder commits, the next pass installs the three with a coverage
// start, and a third pass keeps that start.
func TestTheMaintenancePassInstallsTheWriteCountsTriggersOnceNoLockHoldsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `lock table public.embeddings in share update exclusive mode`); err != nil {
		t.Fatalf("hold embeddings: %v", err)
	}
	var expired time.Time
	if err := database.Pool.QueryRow(ctx, `select now() - interval '36 days'`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into embeddings_write_counts (class, n, at) values ('insert', 1, $1)`, expired); err != nil {
		t.Fatalf("stage an expired write count: %v", err)
	}

	passCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	api.MaintenancePassForTest(passCtx, database.Pool)
	if passCtx.Err() != nil {
		t.Fatal("a maintenance pass behind a holder of embeddings did not end within ten seconds")
	}
	if _, installed, err := store.EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || installed {
		t.Fatalf("after a pass behind the holder, the triggers are installed: %t, %v; want false", installed, err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings_write_counts`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after a pass behind the holder, %d write counts are left, %v; want the expired one swept", left, err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	start, installed, err := store.EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool)
	if err != nil || !installed || start.IsZero() {
		t.Fatalf("after a pass with no holder, the triggers are installed: %t at %s, %v; want true with a coverage start", installed, start, err)
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if again, _, err := store.EmbeddingsWriteCountsTriggersInstalled(ctx, database.Pool); err != nil || !again.Equal(start) {
		t.Fatalf("after a third pass the coverage start is %s, %v; want %s", again, err, start)
	}
}
