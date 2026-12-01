package run

import (
	"context"
	"testing"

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
