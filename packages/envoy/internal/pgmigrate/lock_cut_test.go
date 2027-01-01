package pgmigrate

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEachStepOfARunIsCutAtWhatIsLeftOfItsBudget(t *testing.T) {
	t.Parallel()
	const budget = 8 * time.Second
	lockTimeout := &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: pgerrcode.LockNotAvailable}}
	for _, row := range []struct {
		name          string
		timedOutFirst bool
		beforeStep    bool
		left          time.Duration
	}{
		{"a step after a long successful step", false, false, budget},
		{"a step after a timed-out attempt, a pause and a long successful attempt", true, false, 3 * time.Second},
		{"a step no retry begins, after a timed-out attempt, a pause and a long successful attempt", true, true, 3 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := clocktest.New(time.Unix(0, 0).UTC())
			run := Locking{RetryBudget: budget, Clock: fake, Deadline: giveUp(t)}.ForRun()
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
