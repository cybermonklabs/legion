package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestContinuationCostRestoresAutovacuumAfterItsConnectionWasCancelled(t *testing.T) {
	db := storetest.Open(t)
	conn, err := pgx.ConnectConfig(context.Background(), db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer closeContinuationConnection(conn)
	if _, err := conn.Exec(context.Background(), continuationTablesAutovacuumOffStatement); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := conn.Exec(ctx, "select pg_sleep(60)"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("interrupted measurement returned %v, want its deadline", err)
	}
	cost := continuationCost{db: continuationDB{conn: conn}}
	if !conn.IsClosed() {
		t.Fatal("the interrupted measurement left its connection open; restoration did not exercise reconnection")
	}
	if err := cost.restore(ctx, continuationTablesAutovacuumResetStatement); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{headerTable, keysTable} {
		var options []string
		if err := db.Pool.QueryRow(context.Background(), "select coalesce(reloptions, '{}'::text[]) from pg_class where oid = $1::regclass", table).Scan(&options); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(options, "autovacuum_enabled=false") {
			t.Errorf("%s still has autovacuum disabled after cancellation: %v", table, options)
		}
	}
}

// TestContinuationCheckpointReadCountsACompletedCheckpoint runs readCheckpoint's two statements on
// a real PostgreSQL 18: a CHECKPOINT raises num_done, and pg_control's checkpoint_time, which holds
// whole seconds, names it. Two checkpoints in one second share a time, which is why the poll counts.
func TestContinuationCheckpointReadCountsACompletedCheckpoint(t *testing.T) {
	db := storetest.Open(t)
	ctx := context.Background()
	before, err := readCheckpoint(ctx, db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	after := testwait.Until(t, "the checkpointer to count the CHECKPOINT", func() (checkpointReading, bool) {
		got, err := readCheckpoint(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return got, got.Done > before.Done
	})
	if after.Start.Before(before.Start) || time.Since(after.Start) > time.Minute {
		t.Errorf("after a CHECKPOINT pg_control's checkpoint_time is %s, want at or after %s and within a minute of now", after.Start, before.Start)
	}
}
