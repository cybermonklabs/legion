package run

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// A job keeps a step's process group only while it still runs: a group that is empty when its step
// ends, or that has ended by the time a later step ends, is dropped, so the job's end never signals
// a number the kernel may have given another group since.
func TestJobKeepsOnlyGroupsStillRunning(t *testing.T) {
	js := &jobState{}
	done, err := proc.RunCommand(context.Background(), proc.Command{ID: "done", Shell: "bash", Body: "true"})
	if err != nil {
		t.Fatal(err)
	}
	js.keepGroup("done", done.PID)
	if _, ok := js.groups["done"]; ok {
		t.Fatal("a group that was empty when its step ended is kept")
	}
	left, err := proc.RunCommand(context.Background(), proc.Command{ID: "left", Shell: "bash", Body: "sleep 0.5 &"})
	if err != nil || !proc.GroupAlive(left.PID) {
		t.Fatalf("no group left running: %+v, %v", left, err)
	}
	t.Cleanup(func() { proc.EndGroup(left.PID) })
	js.keepGroup("left", left.PID)
	if js.groups["left"] != left.PID {
		t.Fatal("a group still running when its step ended is not kept")
	}
	for proc.GroupAlive(left.PID) {
	}
	js.keepGroup("done", done.PID)
	if _, ok := js.groups["left"]; ok {
		t.Fatal("a group that has ended since is still kept")
	}
}

// A job made incomplete reads as cancelled to the jobs that read its result: incompleteJob sets
// the result itself, so no caller can leave it empty.
func TestIncompleteJobSetsTheResult(t *testing.T) {
	e := &executor{}
	n := &node{display: "job", job: &Job{ID: "job"}}
	e.incompleteJob(n, "its inputs cannot be read")
	if n.result != ResultCancelled || n.reason != "its inputs cannot be read" {
		t.Fatalf("the job's result is %q (%q), want cancelled with the reason", n.result, n.reason)
	}
}

// A job's timeout-minutes is spent only while one of its steps runs: a local run's jobs share a
// few slots, so a job waits for one where CI's has a runner of its own, and the wait is not the
// job's. Once it is spent, a step's context ends at once with the job's cause.
func TestJobClockSpendsOnlyWhileAStepRuns(t *testing.T) {
	clock := newJobClock(300*time.Millisecond, errors.New("the job's timeout-minutes, 0.005, ended"))
	for range 2 {
		ctx, done := clock.step(context.Background())
		time.Sleep(100 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatal("a step ended before the job's time was spent")
		}
		done()
		time.Sleep(400 * time.Millisecond) // waiting for a slot: not the job's time
	}
	ctx, done := clock.step(context.Background())
	select {
	case <-ctx.Done():
		t.Fatal("the third step ended at once, though 100 ms of the job's time is left")
	case <-time.After(50 * time.Millisecond):
	}
	<-ctx.Done()
	if cause := context.Cause(ctx); cause == nil || cause.Error() != "the job's timeout-minutes, 0.005, ended" {
		t.Fatalf("the step ended with %v", cause)
	}
	done()
	spent, done2 := clock.step(context.Background())
	defer done2()
	if spent.Err() == nil {
		t.Fatal("a step after the job's time was spent did not end at once")
	}
}
