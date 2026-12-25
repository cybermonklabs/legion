package workflowstore

import (
	"testing"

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
