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

// checkpointTimeline is a database on which checkpoint `after` completes once `completeAfter` of
// readCheckpoint's statements have run: pg_control and num_done answer `before` until then.
type checkpointTimeline struct {
	statements, completeAfter int
	before, after             checkpointReading
}

type checkpointRow struct{ scan func(any) }

func (r checkpointRow) Scan(dest ...any) error {
	r.scan(dest[0])
	return nil
}

func (c *checkpointTimeline) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	now := c.before
	if c.statements >= c.completeAfter {
		now = c.after
	}
	c.statements++
	switch sql {
	case continuationCheckpointTimeStatement:
		return checkpointRow{func(dest any) { *dest.(*time.Time) = now.Start }}
	case continuationCheckpointsDoneStatement:
		return checkpointRow{func(dest any) { *dest.(**int64) = &now.Done }}
	}
	panic("the timeline answers no statement " + sql)
}

// TestContinuationCheckpointReadCountsEveryCompletionItsControlShows: a checkpoint that completes
// between a sample's reads is either both shown and counted or neither, wherever it falls, so
// checkpointPoll.run's count of completions pg_control did not show never misses one.
func TestContinuationCheckpointReadCountsEveryCompletionItsControlShows(t *testing.T) {
	a := checkpointReading{Start: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC), Done: 1}
	b := checkpointReading{Start: a.Start.Add(5 * time.Minute), Done: 2}
	for completeAfter := range 4 {
		got, err := readCheckpoint(context.Background(), &checkpointTimeline{completeAfter: completeAfter, before: a, after: b})
		if err != nil {
			t.Fatal(err)
		}
		if got != a && got != b {
			t.Errorf("with B completing after %d statements, the sample read %+v, want A (%+v) or B (%+v) whole", completeAfter, got, a, b)
		}
	}
}
