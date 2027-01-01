package workflowstore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReaddedTaskLosesItsPreviousCancellationReason(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	keep := PlanTask{ID: "keep", Role: "implementer"}
	returning := PlanTask{ID: "returning", Role: "implementer"}
	prior := &Plan{Issue: issue, Tasks: []PlanTask{keep, returning}}
	removed := &Plan{Issue: issue, Tasks: []PlanTask{keep}}
	sync := func(previous, selected *Plan, reasons map[string]string) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if err := SyncTaskPlan(t.Context(), tx, issue, previous, selected, reasons); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (bool, *string) {
		t.Helper()
		var cancelled bool
		var reason *string
		if err := pool.QueryRow(t.Context(), `select cancelled, cancel_reason from workflow_task_slots
			where issue_key = $1 and task_key = 'default/returning'`, issue).Scan(&cancelled, &reason); err != nil {
			t.Fatal(err)
		}
		return cancelled, reason
	}
	sync(nil, prior, nil)
	const firstReason = "The original work was settled elsewhere."
	sync(prior, removed, map[string]string{"returning": firstReason})
	if cancelled, stored := read(); !cancelled || stored == nil || *stored != firstReason {
		t.Fatalf("original cancellation: cancelled=%t reason=%v, want true and %q", cancelled, stored, firstReason)
	}
	sync(removed, prior, nil)
	if cancelled, stored := read(); cancelled || stored != nil {
		t.Errorf("re-added task: cancelled=%t reason=%v, want active with no reason", cancelled, stored)
	}
	const nextReason = "The new work was superseded."
	sync(prior, removed, map[string]string{"returning": nextReason})
	if cancelled, stored := read(); !cancelled || stored == nil || *stored != nextReason {
		t.Errorf("second cancellation: cancelled=%t reason=%v, want true and %q", cancelled, stored, nextReason)
	}
}

// TestANeedByAMovedFixsBlockBelongsToTheNextChange checks the next change's membership when a fix
// was moved onto a document task's block: the fix keeps its earlier slot key, and a task needs it by
// the stored block key. That task belongs to the next change, so it does not hold the fix. The
// control row adds an unstarted current task, which holds the fix.
func TestANeedByAMovedFixsBlockBelongsToTheNextChange(t *testing.T) {
	t.Parallel()
	const issue = "LEG-1"
	fix := PlanTask{ID: "x-doc", BlockID: issue + "/plan#x-doc@1", SlotKey: "default/x", Role: "implementer"}
	after := PlanTask{ID: "x-after", Role: "implementer",
		QualifiedNeeds: []report.TaskNeed{{Reference: "dispatch://" + issue + "/plan#x-doc", Issue: issue, TaskKey: fix.BlockID}}}
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		held  bool
	}{
		{name: "the task that needs the fix by its block", tasks: []PlanTask{fix, after}},
		{name: "control: an unstarted current task beside them", tasks: []PlanTask{fix, after, {ID: "current", Role: "implementer"}}, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := TaskWorkflow{Plan: &Plan{Issue: issue, Tasks: tc.tasks}, bySlug: map[string]int{},
				byTaskKey: map[string]taskSlotState{fix.TaskKey(): {fixesDefect: "defect-receipt"}}}
			w.Issue = issue
			for i, task := range tc.tasks {
				w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
				w.bySlug[task.ID] = i
			}
			if held, _ := w.currentChangeUnfinished(); held != tc.held {
				t.Fatalf("the next change is held %t, want %t: fix key %s, need key %s", held, tc.held, fix.TaskKey(), fix.BlockID)
			}
		})
	}
}

func TestRepositoryRoleNoticeUsesTheCorrectedCheckerAfterItsUnreportedLaunchRetires(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", Role: "implementer"}
	check := PlanTask{ID: "check", Role: "repository-check", Attests: []string{"work"}}
	alternate := PlanTask{ID: "alternate", Role: "alternate-review", Type: "review", Attests: []string{"work"}}
	corrected := alternate
	corrected.RolePrompt = new("Review the work independently.")
	verify := PlanTask{ID: "verify", Role: "reviewer", Attests: []string{"check"}}
	for _, tc := range []struct {
		name    string
		retired bool
		receipt *report.Receipt
		want    []string
	}{
		{name: "previous launch still running", want: []string{"work"}},
		{name: "previous launch retired without a report", retired: true},
		{name: "result was made by an implementation launch", retired: true, receipt: &report.Receipt{Launch: 1}, want: []string{"work"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &TaskWorkflow{
				Plan:      &Plan{Tasks: []PlanTask{work, check, corrected, verify}},
				byTaskKey: map[string]taskSlotState{},
				byAttempt: map[string]taskAttemptState{"alternate-run": {index: 0}},
			}
			w.Open = true
			for i, task := range w.Plan.Tasks {
				w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
				w.byTaskKey[task.TaskKey()] = taskSlotState{index: i}
			}
			w.Tasks[2].Attempt = "alternate-run"
			w.Attempts = []TaskAttempt{{
				ID: "alternate-run", TaskKey: alternate.TaskKey(), Definition: report.AttemptPlanTask(alternate), Report: tc.receipt,
				Launches: []AttemptLaunch{{Number: 1, RoleType: "implementation", Retired: tc.retired}},
			}}
			input := &TaskAttempt{TaskKey: check.TaskKey(), Definition: report.AttemptPlanTask(check)}
			if got := w.MissingRepositoryRoleAttestations(input, "implementation"); !slices.Equal(got, tc.want) {
				t.Errorf("notice names %v, want %v", got, tc.want)
			}
		})
	}
}
