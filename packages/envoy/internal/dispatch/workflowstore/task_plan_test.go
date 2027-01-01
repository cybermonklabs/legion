package workflowstore

import (
	"strings"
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

func TestExplicitPlanNamesDeliveryAndRejectsInvalidMergeEdges(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", Role: "implementer"}
	merge := PlanTask{ID: "deliver", Role: "merger", MergeOf: "work"}
	for _, check := range []struct {
		name  string
		tasks []PlanTask
		want  string
	}{
		{name: "zero merges", tasks: []PlanTask{work}},
		{name: "one merge", tasks: []PlanTask{work, merge}},
		{name: "merger has no target", tasks: []PlanTask{work, {ID: "deliver", Role: "merger"}}, want: "must name the task it merges"},
		{name: "missing source", tasks: []PlanTask{merge}, want: "cannot merge"},
		{name: "duplicate delivery", tasks: []PlanTask{work, merge, {ID: "again", Role: "merger", MergeOf: "work"}}, want: "both merge"},
		{name: "cycle through delivery", tasks: []PlanTask{
			{ID: "work", Role: "implementer", Needs: new([]string{"deliver"})}, merge,
		}, want: "cycle of task dependencies through merge delivery"},
	} {
		t.Run(check.name, func(t *testing.T) {
			err := validatePlanTasks(check.tasks, ExplicitMerges)
			if check.want != "" {
				if err == nil || !strings.Contains(err.Error(), check.want) {
					t.Fatalf("validation returned %v, want %q", err, check.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			plan := Plan{MergeMode: ExplicitMerges, Generation: 1, Tasks: check.tasks}
			if duties := plan.generatedTasks(); len(check.tasks) == 1 && len(duties) != 0 ||
				len(check.tasks) == 2 && (len(duties) != 1 || duties[0].role != generatedRetro) {
				t.Fatalf("selected generated duties = %+v", duties)
			}
		})
	}
}

func TestNamedMergerHoldsNextChangeUntilDeliveryStands(t *testing.T) {
	t.Parallel()
	const convertedKey = "generated/merger/1/default/work"
	for _, tc := range []struct {
		name, key                       string
		delivered, standingReport, held bool
	}{
		{name: "converted merger is waiting", key: convertedKey, held: true},
		{name: "converted merger has protected delivery", key: convertedKey, delivered: true},
		{name: "merger with a standing report loses delivery", key: "default/deliver", standingReport: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := PlanTask{ID: "work", Role: "implementer"}
			merger := PlanTask{ID: "deliver", SlotKey: tc.key, Role: "merger", MergeOf: "work"}
			w := TaskWorkflow{
				Plan: &Plan{Generation: 1, MergeMode: ExplicitMerges, Tasks: []PlanTask{work, merger}},
				TaskWorkflow: report.TaskWorkflow{Tasks: []TaskSlot{
					{ID: "work", Key: "default/work", Attempt: "reported-work"},
					{ID: "deliver", Key: tc.key, DeliveryReady: &tc.delivered},
				}},
				bySlug:    map[string]int{"work": 0, "deliver": 1},
				byAttempt: make(map[string]taskAttemptState),
			}
			w.addAttempt(TaskAttempt{ID: "reported-work", TaskKey: "default/work", PassStands: true})
			if tc.standingReport {
				w.addAttempt(TaskAttempt{ID: "reported-delivery", TaskKey: tc.key, PassStands: true})
				w.Tasks[1].Attempt = "reported-delivery"
			}
			if held, _ := w.currentChangeUnfinished(); held != tc.held {
				t.Fatalf("the next change is held = %t, want %t for named merger %s", held, tc.held, tc.key)
			}
		})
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
