package pgmigrate

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each attempt of a run's step, and each step no retry begins, whose cut BeforeStep sets, gets a
// cut of its own: the moment it began plus what was left of the run's budget then
// (runBudget.begin), from which the lock watch of its Exec or ExecNonTransactional cancels a wait
// that holds readers (budgetCut; TestARunsBudgetCutCancelsALockWait holds the watch to it). On a
// fake clock, under a budget of 8 s, each row reads the cut that step 2 runs under, from inside
// its first attempt or just after BeforeStep set it:
//
//   - after a step whose one attempt succeeded 10 min later, as a long index build does, step 2's
//     cut is the whole 8 s after it began, since an attempt that succeeds spends nothing;
//   - after a step whose first attempt timed out 3 s after it began, whose pause of 2 s followed,
//     and whose second attempt succeeded 10 min later, the run has spent 5 s, and step 2's cut is
//     the 3 s left after it began;
//   - after that same step, the cut of a step no retry begins, such as a broker migration batch,
//     is the 3 s left after it began, when BeforeStep set it.
//
// Controls: with the cut left where ForRun set it, the run's start plus the budget, every row fails
// (the cut is then 10 min behind step 2); with a cut that ignores what the run spent, the moment
// plus the whole budget, the last two rows fail.
func TestEachStepOfARunIsCutAtWhatIsLeftOfItsBudget(t *testing.T) {
	t.Parallel()
	const budget = 8 * time.Second
	lockTimeout := &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: lockNotAvailable}}
	for _, row := range []struct {
		name string
		// timedOutFirst says step 1's first attempt times out 3 s after it began, and its pause of
		// 2 s follows, before the attempt that succeeds 10 min later.
		timedOutFirst bool
		// beforeStep says step 2 is a step no retry begins, whose cut BeforeStep sets.
		beforeStep bool
		// left is how long after step 2 began its cut falls.
		left time.Duration
	}{
		{"a step after a long successful step", false, false, budget},
		{"a step after a timed-out attempt, a pause and a long successful attempt", true, false, 3 * time.Second},
		{"a step no retry begins, after a timed-out attempt, a pause and a long successful attempt", true, true, 3 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := clocktest.New(time.Unix(0, 0).UTC())
			run := Locking{RetryBudget: budget, Clock: fake}.ForRun()
			start := fake.Now()
			step1 := make(chan error, 1)
			go func() {
				attempts := 0
				step1 <- run.RetryLockTimeouts(ctx, "0001_held.up.sql", func(context.Context) error {
					attempts++
					if row.timedOutFirst && attempts == 1 {
						fake.Advance(3 * time.Second)
						return lockTimeout
					}
					fake.Advance(10 * time.Minute)
					return nil
				})
			}()
			if row.timedOutFirst {
				due := start.Add(5 * time.Second)
				fake.AwaitArmedAt(t, "step 1's pause of 2s after its timed-out attempt", due)
				// Forward only: the attempt the pause wakes moves the fake on (driveRetry).
				fake.Advance(due.Sub(fake.Now()))
			}
			if err := testwait.Receive(t, "step 1 to return", step1); err != nil {
				t.Fatalf("step 1 returned %v, want nil: its last attempt succeeded", err)
			}

			var began, cut time.Time
			var cuts bool
			if row.beforeStep {
				began = fake.Now()
				if err := run.BeforeStep("the transaction that applies the migrations not recorded in", "broker_schema_migrations"); err != nil {
					t.Fatalf("BeforeStep returned %v, want nil: the Locking's RetryBudget is positive", err)
				}
				cut, cuts = run.budgetCut()
			} else if err := run.RetryLockTimeouts(ctx, "0002_next.up.sql", func(context.Context) error {
				began = fake.Now()
				cut, cuts = run.budgetCut()
				return nil
			}); err != nil {
				t.Fatalf("step 2 returned %v, want nil", err)
			}
			if want := began.Add(row.left); !cuts || !cut.Equal(want) {
				t.Errorf("step 2 began %v after the run did, and is cut %v after it (%t), want %v: %v after step 2 began, what was left of the budget of %v",
					began.Sub(start), cut.Sub(start), cuts, want.Sub(start), row.left, budget)
			}
		})
	}
}
