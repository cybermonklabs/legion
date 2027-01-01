package workflowstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReaddedTaskKeepsItsCancellationReason(t *testing.T) {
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
	type slotRow struct {
		cancelled bool
		reason    *string
		version   string
	}
	read := func() slotRow {
		t.Helper()
		var slot slotRow
		if err := pool.QueryRow(t.Context(), `select cancelled, cancel_reason, xmin::text from workflow_task_slots
			where issue_key = $1 and task_key = 'default/returning'`, issue).Scan(&slot.cancelled, &slot.reason, &slot.version); err != nil {
			t.Fatal(err)
		}
		return slot
	}
	sync(nil, prior, nil)
	const firstReason = "The original work was settled elsewhere."
	sync(prior, removed, map[string]string{"returning": firstReason})
	cancelled := read()
	if !cancelled.cancelled || cancelled.reason == nil || *cancelled.reason != firstReason {
		t.Fatalf("original cancellation: %+v, want true and %q", cancelled, firstReason)
	}
	sync(removed, prior, nil)
	restored := read()
	if restored.cancelled || restored.reason == nil || *restored.reason != firstReason || restored.version == cancelled.version {
		t.Fatalf("re-added task: %+v, want a new row version with cancelled=false and reason %q", restored, firstReason)
	}
	sync(prior, prior, nil)
	if unchanged := read(); unchanged.version != restored.version {
		t.Fatalf("an unchanged plan rewrote the restored slot: row version %s became %s", restored.version, unchanged.version)
	}
	const nextReason = "The new work was superseded."
	sync(prior, removed, map[string]string{"returning": nextReason})
	if next := read(); !next.cancelled || next.reason == nil || *next.reason != nextReason {
		t.Errorf("second cancellation: %+v, want true and %q", next, nextReason)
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

func TestArchitectPlanAttestsEachUnfinishedLocalProducer(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", Role: "implementer", Merges: new(false)}
	join := PlanTask{ID: "work", Role: "joiner"}
	child := PlanTask{ID: "work", Role: "implementer", ChildIssue: "LEG-2"}
	for _, tc := range []struct {
		name        string
		group       string
		producer    PlanTask
		check       PlanTask
		wantRefusal bool
	}{
		{name: "lone implementer", producer: work, wantRefusal: true},
		{name: "only a self check", producer: PlanTask{ID: "work", Role: "implementer", Attests: []string{"work"}}, wantRefusal: true},
		{name: "lone joiner", producer: join, wantRefusal: true},
		{name: "testing attests", producer: work, check: PlanTask{ID: "check", Role: "tester", Attests: []string{"work"}}},
		{name: "review attests", producer: join, check: PlanTask{ID: "check", Role: "reviewer", Attests: []string{"work"}}},
		{name: "custom review", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "review", Attests: []string{"work"}}},
		{name: "repository checker", producer: work, check: PlanTask{ID: "check", Role: "audit", Attests: []string{"work"}}},
		{name: "repository role without a declared kind", producer: PlanTask{ID: "work", Role: "builder"}},
		{name: "declared implementation", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "implementation", Attests: []string{"work"}}},
		{name: "declared joining", producer: work, check: PlanTask{ID: "check", Role: "audit", Type: "joining", Attests: []string{"work"}}},
		{name: "implementer named as checker", producer: work, check: PlanTask{ID: "check", Role: "implementer", Attests: []string{"work"}}},
		{name: "joiner named as checker", producer: work, check: PlanTask{ID: "check", Role: "joiner", Attests: []string{"work"}}},
		{name: "only a need", producer: work, check: PlanTask{ID: "check", Role: "tester", Needs: new([]string{"work"})}, wantRefusal: true},
		{name: "acceptance", producer: work, check: PlanTask{ID: "check", Role: RoleAcceptance, Attests: []string{"work"}}},
		{name: "planning", producer: work, check: PlanTask{ID: "check", Role: "planner", Attests: []string{"work"}}},
		{name: "architect", producer: work, check: PlanTask{ID: "check", Role: "architect", Attests: []string{"work"}}},
		{name: "merger", producer: work, check: PlanTask{ID: "check", Role: "merger", Attests: []string{"work"}}},
		{name: "retro", producer: work, check: PlanTask{ID: "check", Role: "retro", Attests: []string{"work"}}},
		{name: "child checker", producer: work, check: PlanTask{ID: "check", Role: "tester", ChildIssue: "LEG-2", Attests: []string{"work"}}},
		{name: "another task", producer: work, check: PlanTask{ID: "check", Role: "reviewer", Attests: []string{"other"}}, wantRefusal: true},
		{name: "architect only", group: "owner-alone", producer: work},
		{name: "delegated", producer: child},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := &Plan{Group: tc.group, Tasks: []PlanTask{tc.producer}}
			if tc.check.ID != "" {
				selected.Tasks = append(selected.Tasks, tc.check)
				if tc.check.ProducesWork() {
					selected.Tasks = append(selected.Tasks, PlanTask{ID: "check-the-checker", Role: "reviewer", Attests: []string{"check"}})
				}
			}
			err := ValidateArchitectPlanAttestations(nil, selected, nil, nil)
			if tc.wantRefusal {
				if !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), "no task checks work. Add a task whose attests names work.") {
					t.Fatalf("selection returned %v, want refusal naming work", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestArchitectPlanCanOmitTheAttesterOfUnchangedFinishedWork(t *testing.T) {
	t.Parallel()
	work := PlanTask{ID: "work", BlockID: "LEG-1/plan-md#work@1", Role: "implementer", Merges: new(false)}
	check := PlanTask{ID: "check", Role: "tester", Attests: []string{"work"}}
	join := PlanTask{ID: "join", BlockID: "LEG-1/plan-md#join@1", Role: "joiner", Merges: new(true), Needs: new([]string{"work"})}
	joinCheck := PlanTask{ID: "check-join", Role: "reviewer", Attests: []string{"join"}}
	for _, tc := range []struct {
		name        string
		ready       *bool
		reported    bool
		delivered   bool
		included    bool
		joined      bool
		completed   bool
		changed     bool
		adopted     bool
		transferred bool
		cancelled   bool
		held        bool
		neededLater bool
		recorded    string
		merges      *bool
		wantRefusal bool
	}{
		{name: "no standing report", wantRefusal: true},
		{name: "completed without a commit", completed: true},
		{name: "finished without a merge", reported: true},
		{name: "delivered", reported: true, delivered: true},
		{name: "delivery proof missing", reported: true, delivered: true, ready: new(false), wantRefusal: true},
		{name: "delivery proof stands", reported: true, ready: new(true)},
		{name: "changed work after a delivery", reported: true, delivered: true, changed: true, wantRefusal: true},
		{name: "first authored block keeps finished generated work", reported: true, delivered: true, adopted: true},
		{name: "transfer of finished work", reported: true, delivered: true, transferred: true},
		{name: "transfer of unfinished work", transferred: true, wantRefusal: true},
		{name: "included in an unfinished merge", reported: true, included: true, wantRefusal: true},
		{name: "included in a finished merge", reported: true, included: true, joined: true},
		{name: "released work recorded as an implementation owes its own merge", reported: true, recorded: "implementation", wantRefusal: true},
		{name: "held work recorded as an implementation with proof of its own merge", reported: true, held: true, recorded: "implementation", merges: new(true), ready: new(true)},
		{name: "work recorded as an implementation that merges with nothing", reported: true, recorded: "implementation", merges: new(false)},
		{name: "work recorded as testing", reported: true, recorded: "testing"},
		{name: "held work recorded as an implementation that a new producer needs", reported: true, held: true, recorded: "implementation", neededLater: true, wantRefusal: true},
		{name: "cancelled work recorded as an implementation", reported: true, held: true, recorded: "implementation", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := work
			if tc.recorded != "" {
				work.Role, work.Merges = "client-generator", tc.merges
			}
			previous := &Plan{ID: "plan", Issue: "LEG-1", Document: &PlanDocument{ArtifactID: "document", Version: 1},
				Tasks: []PlanTask{work, check}}
			selected := &Plan{ID: previous.ID, Issue: previous.Issue, Document: &PlanDocument{ArtifactID: "document", Version: 2},
				Tasks: []PlanTask{work}}
			if tc.adopted {
				previous.Tasks[0].BlockID = ""
				previous.Source, selected.Source = PlanSourceDefault, PlanSourceOwner
				previous.Generation, selected.Generation = 1, 1
				previous.Document = nil
				previous.CarryTaskSlotKeys(selected.ID, &selected.Source, &selected.Generation, selected.Tasks)
			}
			if tc.transferred {
				selected.Tasks[0].ID, selected.Tasks[0].BlockID = "moved", "LEG-1/plan-md#moved@1"
				if err := previous.TransferTaskSlotKeys(selected.Tasks, []report.PlanTaskTransfer{{Task: work.ID, Binding: "moved"}}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.changed {
				selected.Tasks[0].Agent = "replacement"
			}
			if tc.included {
				previous.Tasks = append(previous.Tasks, join, joinCheck)
				selected.Tasks = append(selected.Tasks, join, joinCheck)
			}
			if tc.neededLater {
				selected.Tasks = append(selected.Tasks,
					PlanTask{ID: "bundle", BlockID: "LEG-1/plan-md#bundle@1", Role: "implementer", Merges: new(false), Needs: new([]string{"work"})},
					PlanTask{ID: "check-bundle", Role: "reviewer", Attests: []string{"bundle"}})
			}
			slot := TaskSlot{ID: work.ID, Key: previous.Tasks[0].TaskKey(), CompletedWithoutCommit: tc.completed, DeliveryReady: tc.ready,
				Cancelled: tc.cancelled}
			if tc.held {
				slot.Attempt = "written"
			}
			prior := &TaskWorkflow{Plan: previous, byTaskKey: map[string]taskSlotState{slot.Key: {index: 0}},
				byAttempt: make(map[string]taskAttemptState)}
			prior.Issue = previous.Issue
			if tc.reported {
				prior.Attempts = []TaskAttempt{{ID: "written", TaskKey: slot.Key, Definition: report.AttemptPlanTask(work),
					RoleType: tc.recorded, PassStands: true, Delivered: tc.delivered}}
				prior.byTaskKey[slot.Key] = taskSlotState{index: 0, resultAttempt: "written"}
				prior.byAttempt["written"] = taskAttemptState{index: 0}
			}
			if tc.joined {
				prior.Attempts = append(prior.Attempts, TaskAttempt{ID: "joined", TaskKey: join.TaskKey(),
					Definition: report.AttemptPlanTask(join), PassStands: true, Delivered: true, Inputs: []AttemptInput{{Attempt: "written"}}})
				prior.byAttempt["joined"] = taskAttemptState{index: 1}
			}
			prior.Tasks = []TaskSlot{slot}
			err := ValidateArchitectPlanAttestations(previous, selected, prior, nil)
			if tc.wantRefusal && !errors.Is(err, ErrPlanInput) || !tc.wantRefusal && err != nil {
				t.Fatalf("selection returned %v, want refusal=%t", err, tc.wantRefusal)
			}
		})
	}
}
