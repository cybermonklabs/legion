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

// TestContinuationCheckpointReadCountsACompletedCheckpoint runs readCheckpoint's statements on a
// real PostgreSQL 18: a CHECKPOINT raises num_done, pg_control's checkpoint_time, which holds whole
// seconds, names it, and a sample that finds the checkpointer asleep after it counts it. Two
// checkpoints in one second share a time, which is why the poll counts.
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
	after := testwait.Until(t, "the checkpointer to sleep after the CHECKPOINT", func() (checkpointReading, bool) {
		got, err := readCheckpoint(ctx, db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return got, got.Idle
	})
	if after.Done <= before.Done {
		t.Errorf("a sample that found the checkpointer asleep after a CHECKPOINT counts %d checkpoints, want more than the %d before it", after.Done, before.Done)
	}
	if after.Start.Before(before.Start) || time.Since(after.Start) > time.Minute {
		t.Errorf("after a CHECKPOINT pg_control's checkpoint_time is %s, want at or after %s and within a minute of now", after.Start, before.Start)
	}
}

// checkpointTimeline is a database on which checkpoint `after` runs from the `starts`th of
// readCheckpoint's statements, writes pg_control at the `written`th, is counted at the `counted`th
// and sleeps again from the `sleeps`th, in the checkpointer's order
// (continuationCheckpointerIdleStatement); pg_control and num_done answer `before` until then.
type checkpointTimeline struct {
	statements, starts, written, counted, sleeps int
	before, after                                checkpointReading
}

type checkpointRow struct{ scan func(any) }

func (r checkpointRow) Scan(dest ...any) error {
	r.scan(dest[0])
	return nil
}

func (c *checkpointTimeline) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	n := c.statements
	c.statements++
	switch sql {
	case continuationCheckpointTimeStatement:
		start := c.before.Start
		if n >= c.written {
			start = c.after.Start
		}
		return checkpointRow{func(dest any) { *dest.(*time.Time) = start }}
	case continuationCheckpointsDoneStatement:
		done := c.before.Done
		if n >= c.counted {
			done = c.after.Done
		}
		return checkpointRow{func(dest any) { *dest.(**int64) = &done }}
	case continuationCheckpointerIdleStatement:
		idle := n < c.starts || n >= c.sleeps
		return checkpointRow{func(dest any) { *dest.(*bool) = idle }}
	}
	panic("the timeline answers no statement " + sql)
}

// TestContinuationCheckpointReadCountsEveryCompletionItsControlShows: a checkpoint that completes
// between a sample's reads is either both shown and counted or neither, wherever it falls, so
// checkpointPoll.run's count of completions pg_control did not show never misses one.
func TestContinuationCheckpointReadCountsEveryCompletionItsControlShows(t *testing.T) {
	a := checkpointReading{Start: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC), Done: 1}
	b := checkpointReading{Start: a.Start.Add(5 * time.Minute), Done: 2}
	for completeAfter := range 5 {
		got, err := readCheckpoint(context.Background(), &checkpointTimeline{written: completeAfter, counted: completeAfter, sleeps: completeAfter, before: a, after: b})
		if err != nil {
			t.Fatal(err)
		}
		if whole := (checkpointReading{Start: got.Start, Done: got.Done}); whole != a && whole != b {
			t.Errorf("with B completing after %d statements, the sample read %+v, want A (%+v) or B (%+v) whole", completeAfter, got, a, b)
		}
	}
}

// TestContinuationCheckpointReadIsIdleOnlyWhereItsCountHoldsWhatItShows: the checkpointer counts a
// checkpoint after it writes pg_control and sleeps only after that, so a sample whose idle read
// does not fall after the pg_control read it keeps and before its count read can find it asleep
// with a count that lacks the checkpoint it shows. Every placement of those steps among a sample's
// reads is tried.
func TestContinuationCheckpointReadIsIdleOnlyWhereItsCountHoldsWhatItShows(t *testing.T) {
	a := checkpointReading{Start: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC), Done: 1}
	b := checkpointReading{Start: a.Start.Add(5 * time.Minute), Done: 2}
	const statements = 8
	idleOnB := false
	for starts := range statements {
		for written := starts; written < statements; written++ {
			for counted := written; counted < statements; counted++ {
				for sleeps := counted; sleeps < statements; sleeps++ {
					timeline := &checkpointTimeline{starts: starts, written: written, counted: counted, sleeps: sleeps, before: a, after: b}
					got, err := readCheckpoint(context.Background(), timeline)
					if err != nil {
						t.Fatal(err)
					}
					shown := a
					if got.Start.Equal(b.Start) {
						shown = b
					}
					if got.Done > shown.Done || got.Idle && got.Done != shown.Done {
						t.Errorf("with B starting at statement %d, written at %d, counted at %d and asleep from %d, the sample read %+v; an idle sample must count each checkpoint it shows and no sample one it does not", starts, written, counted, sleeps, got)
					}
					idleOnB = idleOnB || got.Idle && got.Start.Equal(b.Start)
				}
			}
		}
	}
	if !idleOnB {
		t.Error("no sample found the checkpointer asleep after B, want one wherever B completed and slept before the sample's reads")
	}
}
