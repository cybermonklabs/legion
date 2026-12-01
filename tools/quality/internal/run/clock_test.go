package run

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A job's timeout-minutes is spent only while one of its steps runs: a local run's jobs share a
// few slots, so a job waits for one where CI's has a runner of its own, and the wait is not the
// job's. A step's deadline is what is left of the job's time; once it is spent, a step's context
// ends at once with the job's cause. The clock is the test's, so no sleep decides the result.
func TestJobClockSpendsOnlyWhileAStepRuns(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	clock := newJobClock(3*time.Hour, errors.New("the job's timeout-minutes, 180, ended"))
	clock.now = func() time.Time { return now }
	left := func(ctx context.Context) time.Duration {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("a step's context has no deadline")
		}
		return time.Until(deadline)
	}
	ctx, done := clock.step(context.Background())
	if got := left(ctx); got < 3*time.Hour-time.Minute || got > 3*time.Hour {
		t.Fatalf("the first step's deadline is %v away, want the job's 3 h", got)
	}
	now = now.Add(time.Hour) // the step runs an hour
	done()
	now = now.Add(4 * time.Hour) // the job waits four hours for a slot: not its time
	ctx, done = clock.step(context.Background())
	if got := left(ctx); got < 2*time.Hour-time.Minute || got > 2*time.Hour {
		t.Fatalf("after one hour of steps and four of waiting, the deadline is %v away, want 2 h", got)
	}
	now = now.Add(2 * time.Hour)
	done()
	spent, done := clock.step(context.Background())
	defer done()
	if spent.Err() == nil {
		t.Fatal("a step after the job's time was spent did not end at once")
	}
	if cause := context.Cause(spent); cause == nil || cause.Error() != "the job's timeout-minutes, 180, ended" {
		t.Fatalf("the step ended with %v", cause)
	}
}
