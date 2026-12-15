package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A job held while a write of its run is open, and a write of the run while a hold is open, meet
// on the run's row, so one of the two writes the held job whichever commits first. The write run
// beside the open transaction must queue behind its lock of the run's row: one that answers first
// took no lock of it.
//
// "a hold beside an open run write": a transaction stands for a run write that moved run 1060 to
// attempt 2 and found no held job, and has not committed. The CI intake's hold of a job of attempt
// 2 (holdRunJob, then applyHeldJobs, as holdJob makes them) waits on the run's row until that
// write commits, then writes the job.
// Negative control: a hold that takes no lock of the run's row waits on nothing, and answers before
// the open write commits.
//
// "a run write beside an open hold": a transaction stands for a hold of a job of attempt 2 of run
// 1061, with the run's row locked, and has not committed. A write of the run at attempt 2
// (UpsertRun) waits on the row, then reads the held job in a statement after its own and writes it.
// Negative control: a run write that reads the held jobs before its own statement reads them before
// the hold commits, and neither writes the job.
func TestAHoldAndARunWriteThatMeetWriteTheHeldJob(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		runID int64
		// open is the statements of the transaction left open; meets, the write that meets it.
		open  []string
		meets func(ctx context.Context, pool *store.Pool) error
	}{
		{
			name:  "a hold beside an open run write",
			runID: 1060,
			open: []string{
				`update delivery_runs set run_attempt = 2 where repo = 'acme/widgets' and run_id = 1060`,
				`select exists (select 1 from delivery_held_jobs where repo = 'acme/widgets' and run_id = 1060)`,
			},
			meets: func(ctx context.Context, pool *store.Pool) error {
				started := ciStarted(2)
				job := DeliveryRunJob{Repo: "acme/widgets", RunID: 1060, Name: "lint", RunAttempt: new(2), StartedAt: &started}
				if err := holdRunJob(ctx, pool, job, ciHeadSHA, time.Now()); err != nil {
					return err
				}
				return applyHeldJobs(ctx, pool, "acme/widgets", 1060)
			},
		},
		{
			name:  "a run write beside an open hold",
			runID: 1061,
			open: []string{
				`select 1 from delivery_runs where repo = 'acme/widgets' and run_id = 1061 for no key update`,
				`insert into delivery_held_jobs (repo, run_id, run_attempt, name, head_sha, started_at, held_at)
					values ('acme/widgets', 1061, 2, 'lint', '` + ciHeadSHA + `', now(), now())`,
			},
			meets: func(ctx context.Context, pool *store.Pool) error {
				return UpsertRun(ctx, pool, ciPRChecksRun(1061, 2, false, false))
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			if err := UpsertRun(ctx, pool, ciPRChecksRun(row.runID, 1, false, false)); err != nil {
				t.Fatalf("store run %d at attempt 1: %v", row.runID, err)
			}
			gate, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the open transaction: %v", err)
			}
			defer func() { _ = gate.Rollback(ctx) }()
			for _, statement := range row.open {
				if _, err := gate.Exec(ctx, statement); err != nil {
					t.Fatalf("open transaction: %s: %v", statement, err)
				}
			}
			met := goTimed(func() error { return row.meets(ctx, pool) })
			testwait.Until(t, "the write that met the open transaction to queue behind its lock of the run's row", func() (int, bool) {
				select {
				case call := <-met:
					t.Fatalf("the write that met the open transaction answered (%v) before that transaction committed: it took no lock of the run's row", call.err)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, gate)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting >= 1
			})
			if err := gate.Commit(ctx); err != nil {
				t.Fatalf("commit the open transaction: %v", err)
			}
			if call := testwait.Receive(t, "the write that met the open transaction to answer", met); call.err != nil {
				t.Fatalf("the write that met the open transaction: %v", call.err)
			}
			if written := count(t, ctx, pool, `select count(*) from delivery_run_jobs where run_id = $1 and name = 'lint' and run_attempt = 2`, row.runID); written != 1 {
				t.Errorf("run %d holds %d rows of its held job once both committed, want 1", row.runID, written)
			}
			if held := count(t, ctx, pool, `select count(*) from delivery_held_jobs where run_id = $1`, row.runID); held != 0 {
				t.Errorf("%d jobs of run %d are still held once both committed, want none", held, row.runID)
			}
		})
	}
}
