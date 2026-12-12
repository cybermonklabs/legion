package holdrecord_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// A command client built with the workflow table before `streams lower` joined streams-update
// refuses a lower intent ErrNotAdmitted, and admits the update-only route as before: the update
// after hold set, whose done entry completes the record. The current table admits the lower
// before the final update, and a lower-only success does not complete the record. The table rows
// run with no broker; the client rows run against the broker's routes (holdrecordtest), which skip
// without BROKER_TEST_DATABASE_URL.
func TestTheOldWorkflowTableRefusesAStreamsLowerIntent(t *testing.T) {
	const lower, update = "streams lower", "streams update"
	set := []holdrecord.Operation{{Command: holdrecord.CommandSet, State: holdrecord.StateIntent}, {Command: holdrecord.CommandSet, State: holdrecord.StateDone}}
	held := holdrecord.Done{Workflow: holdrecord.WorkflowStreamsUpdate, Ops: set}

	t.Run("the table", func(t *testing.T) {
		if err := holdrecord.DecideBeforeStreamsLower(held, cmd(lower)); !errors.Is(err, holdrecord.ErrNotAdmitted) {
			t.Fatalf("the old table answered a streams lower %v, want ErrNotAdmitted", err)
		}
		if err := holdrecord.DecideBeforeStreamsLower(held, cmd(update)); err != nil {
			t.Fatalf("the old table refused the update-only route: %v", err)
		}
		if err := holdrecord.Decide(held, cmd(lower)); err != nil {
			t.Fatalf("control: the current table refused a streams lower after hold set: %v", err)
		}
		if holdrecord.Final(holdrecord.WorkflowStreamsUpdate, lower) || !holdrecord.Final(holdrecord.WorkflowStreamsUpdate, update) {
			t.Fatal("streams lower is final, or streams update is not")
		}
		if !holdrecord.Stoppable(holdrecord.WorkflowStreamsUpdate, lower) {
			t.Fatal("streams lower is not Stoppable")
		}
		lowered := holdrecord.Done{Workflow: holdrecord.WorkflowStreamsUpdate, Ops: append(append([]holdrecord.Operation{}, set...),
			holdrecord.Operation{Command: lower, State: holdrecord.StateIntent}, holdrecord.Operation{Command: lower, State: holdrecord.StateDone})}
		if err := holdrecord.Decide(lowered, cmd(update)); err != nil {
			t.Fatalf("the update after a done lower answered %v, want admitted", err)
		}
		if err := holdrecord.Decide(lowered, cmd(holdrecord.CommandRelease)); !errors.Is(err, holdrecord.ErrOutOfOrder) {
			t.Fatalf("release after a lower-only success answered %v, want ErrOutOfOrder: a lower does not complete the record", err)
		}
	})

	t.Run("the client", func(t *testing.T) {
		ctx := context.Background()
		r := newRig(t)
		old := r.client(t)
		holdrecord.UseTheTableBeforeStreamsLower(old)
		hold(t, old, "h-old", holdrecord.WorkflowStreamsUpdate, nil)
		_, err := old.Admit(ctx, "h-old", cmd(lower), nil)
		refused(t, "the old client's admission of streams lower", err, holdrecord.ErrNotAdmitted, string(holdrecord.WorkflowStreamsUpdate))
		run(t, old, "h-old", cmd(update), nil, nil)
		if d, _ := journal(t, old, "h-old"); !d.Complete {
			t.Fatal("the old client's update-only route did not complete the record")
		}
		release(t, old, "h-old")

		current := r.client(t)
		hold(t, current, "h-new", holdrecord.WorkflowStreamsUpdate, nil)
		run(t, current, "h-new", cmd(lower), nil, nil)
		if d, _ := journal(t, current, "h-new"); d.Complete {
			t.Fatal("a lower-only success completed the record")
		}
		run(t, current, "h-new", cmd(update), nil, nil)
		if d, _ := journal(t, current, "h-new"); !d.Complete {
			t.Fatal("the update after the lower did not complete the record")
		}
		release(t, current, "h-new")
	})
}
