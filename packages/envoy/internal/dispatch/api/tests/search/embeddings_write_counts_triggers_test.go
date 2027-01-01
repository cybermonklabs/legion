//go:build testhooks

package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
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
	usecases.MaintenancePassForTest(passCtx, database.Pool)
	if passCtx.Err() != nil {
		t.Fatal("a maintenance pass behind a holder of embeddings did not end within ten seconds")
	}
	if _, installed := writeCountsCoverage(t, database); installed {
		t.Fatal("after a pass behind the holder, the triggers are installed; want none")
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings_write_counts`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after a pass behind the holder, %d write counts are left, %v; want the expired one swept", left, err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	usecases.MaintenancePassForTest(ctx, database.Pool)
	start, installed := writeCountsCoverage(t, database)
	if !installed || start.IsZero() {
		t.Fatalf("after a pass with no holder, the triggers are installed: %t at %s; want true with a coverage start", installed, start)
	}
	usecases.MaintenancePassForTest(ctx, database.Pool)
	if again, _ := writeCountsCoverage(t, database); !again.Equal(start) {
		t.Fatalf("after a third pass the coverage start is %s; want %s", again, start)
	}
}

func writeCountsCoverage(t *testing.T, database *store.Store) (start time.Time, installed bool) {
	t.Helper()
	var comments []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(coalesce(obj_description(oid, 'pg_trigger'), '')), '{}')
		from pg_trigger where tgrelid = 'public.embeddings'::regclass and starts_with(tgname::text, 'embeddings_write_counts_')`).Scan(&comments); err != nil {
		t.Fatalf("read the write counts' triggers: %v", err)
	}
	if len(comments) != 3 || comments[0] != comments[1] || comments[0] != comments[2] {
		return time.Time{}, false
	}
	start, err := time.Parse(time.RFC3339Nano, comments[0])
	return start, err == nil
}
