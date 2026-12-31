package workflowstore

import (
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReaddedTaskLosesItsPreviousCancellationReason(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	keep := PlanTask{ID: "keep", Role: "implementer"}
	returning := PlanTask{ID: "returning", Role: "implementer"}
	prior := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{keep, returning}}
	removed := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{keep}}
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

// The release before this one restores and cancels a slot with the statements below, copied from
// its SyncTaskPlan: neither names the cancellation columns. Its restore must still clear the slot's
// cancellation, and its next cancellation must not inherit the one a restore removed.
const (
	releaseBeforeRestore = `
		insert into workflow_task_slots as slot (issue_key, task_key, task_id, fixes_defect, merges)
		select $1, t.key, t.slug, nullif(t.defect, '')::uuid, t.merges
		from unnest($2::text[], $3::text[], $4::text[], $5::boolean[]) t(key, slug, defect, merges)
		on conflict (issue_key, task_key) do update
		set task_id = excluded.task_id, fixes_defect = excluded.fixes_defect, merges = excluded.merges,
		    cancelled = false, cancel_reason = null,
		    attempt = case when slot.cancelled then null else slot.attempt end,
		    result_attempt = case when slot.cancelled then null else slot.result_attempt end,
		    closed_at = case when slot.cancelled then null else slot.closed_at end,
		    release_id = case when slot.cancelled then null else slot.release_id end
		where slot.cancelled or slot.cancel_reason is not null or slot.task_id <> excluded.task_id
			or slot.fixes_defect is distinct from excluded.fixes_defect or slot.merges is distinct from excluded.merges`
	releaseBeforeCancel = `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1,
				cancel_reason = $3::jsonb->>task_id
			where issue_key = $1 and not cancelled and task_key = any($2::text[])`
)

func TestTheReleaseBeforeRestoresASlotWithoutItsCancellation(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const issue = "LEG-1"
	seedIssues(t, pool, "LEG", seededIssue{issue, "todo", nil})
	prior := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{{ID: "keep", Role: "implementer"}, {ID: "drop", Role: "implementer"}}}
	removal := &Plan{ID: uuid.NewString(), Issue: issue, Tasks: []PlanTask{{ID: "keep", Role: "implementer"}}}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := SyncTaskPlan(t.Context(), tx, issue, nil, prior, nil); err != nil {
		t.Fatal(err)
	}
	if err := SyncTaskPlan(t.Context(), tx, issue, prior, removal, map[string]string{"drop": "Out of scope."}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); !cancelled || plan == nil || *plan != removal.ID || version == nil || *version != 0 {
		t.Fatalf("the removal left cancelled=%t plan %v version %v, want plan %s version 0", cancelled, heldOrNone(plan), heldOrNone(version), removal.ID)
	}
	if _, err := pool.Exec(t.Context(), releaseBeforeRestore, issue, []string{"default/keep", "default/drop"},
		[]string{"keep", "drop"}, []string{"", ""}, []bool{false, false}); err != nil {
		t.Fatalf("restore as the release before does: %v", err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); cancelled || plan != nil || version != nil {
		t.Errorf("the release before's restore left cancelled=%t plan %v version %v, want an active slot with no cancellation", cancelled, heldOrNone(plan), heldOrNone(version))
	}
	if _, err := pool.Exec(t.Context(), releaseBeforeCancel, issue, []string{"default/drop"}, `{"drop":"Out of scope."}`); err != nil {
		t.Fatalf("cancel as the release before does: %v", err)
	}
	if cancelled, plan, version := slotCancellation(t, pool, issue); !cancelled || plan != nil || version != nil {
		t.Errorf("the release before's cancellation left cancelled=%t plan %v version %v, want a cancelled slot with no cancellation", cancelled, heldOrNone(plan), heldOrNone(version))
	}
}

func slotCancellation(t *testing.T, pool *store.Pool, issue string) (bool, *string, *int64) {
	t.Helper()
	var cancelled bool
	var plan *string
	var version *int64
	if err := pool.QueryRow(t.Context(), `select cancelled, cancellation_plan_id::text, cancellation_plan_version
		from workflow_task_slots where issue_key = $1 and task_key = 'default/drop'`, issue).Scan(&cancelled, &plan, &version); err != nil {
		t.Fatal(err)
	}
	return cancelled, plan, version
}

// heldOrNone prints a nullable cancellation column, naming an absent one.
func heldOrNone[T any](value *T) any {
	if value == nil {
		return "(none)"
	}
	return *value
}
