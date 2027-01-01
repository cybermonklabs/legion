package workflowstore

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TestAWalkOverEarlierAttemptsEndsAtACircle reads the earlier attempts of a task through Previous.
// An import stores attempts of one task that name each other as previous (task_import.go checks
// only that they share the task), so attempts a and b follow each other. The walk for the nearest
// earlier report (reportedBefore) and the walk for an attempt or a later one of it
// (attemptOrLater) each end with no answer, where before they walked the circle for ever. The
// controls are the same walks along a line: a later attempt of b, and the report of b.
func TestAWalkOverEarlierAttemptsEndsAtACircle(t *testing.T) {
	t.Parallel()
	key := PlanTask{ID: "work"}.TaskKey()
	workflow := func(reported bool, attempts ...TaskAttempt) *TaskWorkflow {
		w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{}}
		for i, a := range attempts {
			a.TaskKey = key
			if reported && a.ID == "b" {
				a.Report = &report.Receipt{ID: "report-b"}
			}
			w.Attempts = append(w.Attempts, a)
			w.byAttempt[a.ID] = taskAttemptState{index: i}
		}
		return w
	}
	circle := workflow(false, TaskAttempt{ID: "a", Previous: "b"}, TaskAttempt{ID: "b", Previous: "a"})
	line := workflow(true, TaskAttempt{ID: "a", Previous: "b"}, TaskAttempt{ID: "b"})
	for _, row := range []struct {
		name string
		walk func() bool
	}{
		{"the nearest earlier report of a, in a circle, is none", func() bool { return circle.reportedBefore(circle.Attempt("a")) == nil }},
		{"a is no attempt or later attempt of c, in a circle", func() bool { return !circle.attemptOrLater("a", []string{"c"}) }},
		{"control: the nearest earlier report of a, in a line, is b's", func() bool { return line.reportedBefore(line.Attempt("a")) == line.Attempt("b") }},
		{"control: a is a later attempt of b, in a line", func() bool { return line.attemptOrLater("a", []string{"b"}) }},
	} {
		answered := make(chan bool, 1)
		go func() { answered <- row.walk() }()
		select {
		case right := <-answered:
			if !right {
				t.Errorf("%s: the walk gave another answer", row.name)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the walk did not end in 10 s", row.name)
		}
	}
}
