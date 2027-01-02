package workflowstore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// TestTheNextChangeWaitsForEachCurrentMergeAndForEachDelegatedChildClose checks
// that repair work waits for separately merging tasks and delegated children.
func TestTheNextChangeWaitsForEachCurrentMergeAndForEachDelegatedChildClose(t *testing.T) {
	t.Parallel()
	const issue = "LEG-1"
	needsA := []string{"a"}
	producer := PlanTask{ID: "a", Role: "implementer"}
	builder := PlanTask{ID: "b", Role: "implementer", Needs: &needsA}
	delegated := PlanTask{ID: "d", Role: "implementer", ChildIssue: "LEG-2"}
	needsGate := []string{"g"}
	fixReview := PlanTask{ID: "x", Role: "reviewer", Attests: []string{"a"}, Needs: &needsGate}
	gate := PlanTask{ID: "g", Role: "implementer"}
	otherFix := PlanTask{ID: "y", Role: "implementer"}
	noMerge := false
	needsFixAndC := []string{"f", "c"}
	nextMerge := []PlanTask{{ID: "f", Role: "implementer"}, {ID: "c", Role: "implementer"},
		{ID: "i", Role: "implementer", Needs: &needsFixAndC}, {ID: "r", Role: "reviewer", Attests: []string{"c"}}, producer}
	type attempt struct {
		task                                 string
		passStands, delivered, deliveryReady bool
	}
	for _, tc := range []struct {
		name      string
		tasks     []PlanTask
		attempts  []attempt
		fixes     []string
		childDone bool
		held      bool
	}{
		{name: "a separately merging task published but not delivered", tasks: []PlanTask{producer},
			attempts: []attempt{{task: "a", passStands: true}}, held: true},
		{name: "a separately merging task delivered", tasks: []PlanTask{producer},
			attempts: []attempt{{task: "a", passStands: true, delivered: true}}},
		{name: "a task the plan says does not merge finishes at its standing pass", tasks: []PlanTask{{ID: "a", Role: "implementer", Merges: &noMerge}},
			attempts: []attempt{{task: "a", passStands: true}}},
		{name: "a separately merging task with no changes finishes once its delivery is ready", tasks: []PlanTask{producer},
			attempts: []attempt{{task: "a", passStands: true, deliveryReady: true}}},
		{name: "a check and its next-change inputs wait beside an unfinished current merge", tasks: []PlanTask{producer, fixReview, gate, otherFix},
			attempts: []attempt{{task: "a", passStands: true}}, fixes: []string{"x", "g", "y"}, held: true},
		{name: "a check of a next-change merge waits beside the rest of the next change", tasks: nextMerge,
			attempts: []attempt{{task: "c", passStands: true}, {task: "a", passStands: true}}, fixes: []string{"f", "r"}, held: true},
		{name: "a task whose work another task builds on needs no delivery of its own", tasks: []PlanTask{producer, builder},
			attempts: []attempt{{task: "a", passStands: true}, {task: "b", passStands: true, delivered: true}}},
		{name: "a delegated task whose child is open", tasks: []PlanTask{delegated}, held: true},
		{name: "a delegated task whose child closed verified", tasks: []PlanTask{delegated}, childDone: true},
		{name: "an unfinished authored retro", tasks: []PlanTask{{ID: "r", Role: "retro"}}, held: true},
		{name: "control: an unstarted current task beside them", tasks: []PlanTask{producer, delegated, {ID: "c", Role: "implementer"}},
			attempts: []attempt{{task: "a", passStands: true, delivered: true}}, childDone: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := TaskWorkflow{Plan: &Plan{Issue: issue, Tasks: tc.tasks}, bySlug: map[string]int{},
				byTaskKey: map[string]taskSlotState{}, byAttempt: map[string]taskAttemptState{},
				dependencies: map[string]resolvedTaskDependencies{}}
			w.Issue = issue
			for i, task := range tc.tasks {
				w.Tasks = append(w.Tasks, TaskSlot{ID: task.ID, Key: task.TaskKey()})
				w.bySlug[task.ID] = i
				w.byTaskKey[task.TaskKey()] = taskSlotState{index: i}
				if slices.Contains(tc.fixes, task.ID) {
					w.byTaskKey[task.TaskKey()] = taskSlotState{index: i, fixesDefect: "defect-report"}
				}
				if task.ChildIssue != "" && tc.childDone {
					w.dependencies[task.TaskKey()] = resolvedTaskDependencies{delegated: &TaskDependencyResult{}}
				}
			}
			for i, a := range tc.attempts {
				id := "attempt-" + a.task
				w.Attempts = append(w.Attempts, TaskAttempt{ID: id, TaskKey: PlanTask{ID: a.task}.TaskKey(),
					PassStands: a.passStands, Delivered: a.delivered})
				w.byAttempt[id] = taskAttemptState{index: i}
				w.Tasks[w.bySlug[a.task]].Attempt = id
				w.Tasks[w.bySlug[a.task]].DeliveryReady = &a.deliveryReady
			}
			if len(tc.attempts) == 0 {
				// derive recomputes attempt standings from stored reports, so only rows without
				// attempts go through it.
				w.derive()
			}
			w.applyNextChangeHold()
			if w.nextChangeHeld != tc.held {
				t.Fatalf("the next change is held %t, want %t", w.nextChangeHeld, tc.held)
			}
			for _, id := range tc.fixes {
				if stopped := w.heldForNextChange(&w.Tasks[w.bySlug[id]]); stopped != tc.held {
					t.Errorf("the hold stops next-change task %s: %t, want %t", id, stopped, tc.held)
				}
			}
		})
	}
}

func TestCurrentGeneratedTasksHoldTheNextChangeUntilTheyReport(t *testing.T) {
	t.Parallel()
	for _, role := range []string{generatedMerger, generatedRetro, generatedProduction} {
		t.Run(role, func(t *testing.T) {
			key := (generatedTask{role: role, generation: 1, serves: "work"}).key()
			w := TaskWorkflow{byAttempt: map[string]taskAttemptState{"current": {index: 0}}}
			w.Tasks = []TaskSlot{{ID: key, Key: key, Attempt: "current"}}
			w.Attempts = []TaskAttempt{{ID: "current", TaskKey: key, Current: true}}
			w.applyNextChangeHold()
			if !w.nextChangeHeld {
				t.Fatal("an unreported current task left the next change unheld")
			}
			w.Attempts[0].Report = &report.Receipt{ID: "report"}
			w.applyNextChangeHold()
			if w.nextChangeHeld {
				t.Fatal("the reported task still held the next change")
			}
		})
	}
}
