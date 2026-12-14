package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// Two processes that read one over-bound attempt as due again both run the retake, and the one
// whose update moves the attempt is the one that attempts the unit: the other's update, which
// waited for the first's row lock, reads the moved attempt and moves nothing. An attempt is
// recorded only while its Keep owes an input.
//
// Control: with the retake's `attempted_at <= $4` dropped, the second process's update moves the
// attempt again, and both processes attempt the unit.
func TestTwoProcessesRetakeAnOverBoundAttemptOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	writeCaptureProject(t, ctx, db, "WALK")
	d := writeCaptureDocument(t, ctx, db, "WALK", "owed")
	cut := time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)
	if written, err := RecordKeepOverBound(ctx, db.Pool, d.artifact, d.block, CaptureBoundRecording, "walker-a", cut); err != nil || !written {
		t.Fatalf("record the over-bound attempt of an owed Keep = %t, %v; want it written", written, err)
	}

	due := cut.Add(5 * time.Minute)
	first, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatalf("begin the first process's retake: %v", err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	moved, err := RetakeKeepOverBound(ctx, first, d.artifact, d.block, due, due.Add(-5*time.Minute))
	if err != nil || !moved {
		t.Fatalf("the first process's retake of a due attempt = %t, %v; want it moved", moved, err)
	}
	second := make(chan bool, 1)
	go func() {
		moved, err := RetakeKeepOverBound(ctx, db.Pool, d.artifact, d.block, due.Add(time.Second), due.Add(time.Second-5*time.Minute))
		if err != nil {
			t.Errorf("the second process's retake: %v", err)
		}
		second <- moved
	}()
	testwait.Eventually(t, "the second process's retake to wait for the first's row lock", func() bool {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity
				where datname = current_database() and `+lockwaittest.Waiting+`)`).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting
	})
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first process's retake: %v", err)
	}
	if testwait.Receive(t, "the second process's retake", second) {
		t.Error("the second process moved an attempt the first had just moved, so both would attempt the unit")
	}

	mustExecCapture(t, ctx, db, "record the Keep's input", fmt.Sprintf(keepInputFromKeep, QuoteLiteral(d.artifact), QuoteLiteral(d.block)))
	if written, err := RecordKeepOverBound(ctx, db.Pool, d.artifact, d.block, CaptureBoundRecording, "walker-a", due); err != nil || written {
		t.Errorf("record the over-bound attempt of a Keep that holds its input = %t, %v; want nothing written", written, err)
	}
}
