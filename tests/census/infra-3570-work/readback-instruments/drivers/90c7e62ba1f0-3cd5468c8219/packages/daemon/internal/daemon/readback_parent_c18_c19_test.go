package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestReadbackQueuesRootsForAParentChangeOnlyInDispatch(t *testing.T) {
	readbackParentChange(t, true)
}

func TestReadbackLeavesRootsUnqueuedForAParentChangeOnlyInTheNotice(t *testing.T) {
	readbackParentChange(t, false)
}

func readbackParentChange(t *testing.T, storedParentChanges bool) {
	t.Helper()
	r := newBusRig(t)
	ancestor, changed, affected, unrelated := r.key(1), r.key(2), r.key(3), r.key(4)
	r.seedRoot(r.rootAt(ancestor, phase.Admitted))
	issue := r.rootAt(changed, phase.Admitted)
	issue.Parent, issue.Ancestry = record.ParentOf(ancestor), []string{ancestor}
	r.seedRoot(issue)
	r.boot()
	for _, root := range []struct{ key, parent string }{{affected, changed}, {unrelated, ancestor}} {
		queued := r.rootAt(root.key, phase.Admitted)
		queued.Status, queued.DispatchStatus = "todo", "todo"
		queued.Parent, queued.Ancestry = record.ParentOf(root.parent), []string{root.parent}
		r.seedRoot(queued)
	}
	roots, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the fixture's queued roots under the changed issue", func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
		return r.records.QueuedRootsUnder(ctx, tx, changed)
	})
	if err != nil || len(roots) != 1 || roots[0].Key != affected {
		t.Fatalf("the parent fixture has queued roots %+v under %s, want %s: %v", roots, changed, affected, err)
	}
	plain := r.issueUpdated(changed, "in_progress", 2).with(map[string]any{
		"changed": []string{"priority", "resolved_priority"}, "parent": ancestor, "priority": 1, "resolved_priority": 1,
	})
	moved := plain.with(map[string]any{
		"changed": []string{"priority", "resolved_priority", "parent"}, "parent": nil,
	})
	stored, offered := plain, moved
	var want []string
	if storedParentChanges {
		stored, offered = moved, plain
		want = []string{affected}
	}
	r.store(stored)
	r.board.feed(changed, 2)
	seq := r.publish(offered)
	if !readbackDeliverySettled(t, r, seq) {
		t.Errorf("the parent-change offer %d did not settle", stored.ID)
	}
	reads := r.board.idReadsOf(stored.ID)
	if len(reads) == 0 || reads[0].Issue != changed {
		t.Fatalf("the event-ID reads %+v never read %s/%d", reads, changed, stored.ID)
	}
	var woken []string
	for _, row := range r.lines("test observation: a parent edit queued a root", map[string]any{"ancestor": changed}) {
		if key, ok := row["root"].(string); ok {
			woken = append(woken, key)
		}
	}
	t.Logf("ancestor=%s event=%d stream=%d stored_parent_change=%t affected=%s unrelated=%s wakes=%v reads=%v", changed, stored.ID, seq,
		storedParentChanges, affected, unrelated, woken, reads)
	if !slices.Equal(woken, want) {
		t.Errorf("reconciling event %d queued roots %v, want %v", stored.ID, woken, want)
	}
}
