package holdrecord_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// A command client built with the workflow table before the selection-ttl workflow joined it holds
// no row of that workflow, so it refuses the rewrite's intent ErrNotAdmitted, naming the workflow,
// and writes nothing. The current table admits the rewrite after hold set, as the workflow's one
// final command: its done entry completes the record, so hold release follows, a second rewrite in
// the same hold is refused ErrAlreadyDone, and hold abort is admitted after its stop. The table
// rows run with no broker; the client rows run against the broker's routes (holdrecordtest), which
// skip without BROKER_TEST_DATABASE_URL. Run with a table that leaves the workflow out, the current
// rows fail; with the rewrite not final, release after its done entry does.
func TestTheOldWorkflowTableRefusesASelectionTTLRewrite(t *testing.T) {
	rewrite := holdrecord.CommandSelectionTTLRewrite
	set := []holdrecord.Operation{{Command: holdrecord.CommandSet, State: holdrecord.StateIntent}, {Command: holdrecord.CommandSet, State: holdrecord.StateDone}}
	held := holdrecord.Done{Workflow: holdrecord.WorkflowSelectionTTL, Ops: set}
	with := func(ops ...holdrecord.Operation) []holdrecord.Operation {
		return append(append([]holdrecord.Operation{}, set...), ops...)
	}

	t.Run("the table", func(t *testing.T) {
		if err := holdrecord.DecideBeforeSelectionTTL(held, cmd(rewrite)); !errors.Is(err, holdrecord.ErrNotAdmitted) {
			t.Fatalf("the old table answered a selection-ttl rewrite %v, want ErrNotAdmitted", err)
		}
		if err := holdrecord.Decide(held, cmd(rewrite)); err != nil {
			t.Fatalf("control: the current table refused the rewrite after hold set: %v", err)
		}
		if !holdrecord.Final(holdrecord.WorkflowSelectionTTL, rewrite) || !holdrecord.Stoppable(holdrecord.WorkflowSelectionTTL, rewrite) ||
			holdrecord.Repeatable(holdrecord.WorkflowSelectionTTL, rewrite) {
			t.Fatal("the rewrite is not final and Stoppable, or it is Repeatable")
		}
		done := holdrecord.Done{Workflow: holdrecord.WorkflowSelectionTTL, Complete: true,
			Ops: with(holdrecord.Operation{Command: rewrite, State: holdrecord.StateIntent}, holdrecord.Operation{Command: rewrite, State: holdrecord.StateDone})}
		if err := holdrecord.Decide(done, cmd(holdrecord.CommandRelease)); err != nil {
			t.Fatalf("release after the rewrite's done entry answered %v, want admitted", err)
		}
		if err := holdrecord.Decide(done, cmd(rewrite)); !errors.Is(err, holdrecord.ErrAlreadyDone) {
			t.Fatalf("a second rewrite in a complete hold answered %v, want ErrAlreadyDone", err)
		}
		stopped := holdrecord.Done{Workflow: holdrecord.WorkflowSelectionTTL,
			Ops: with(holdrecord.Operation{Command: rewrite, State: holdrecord.StateIntent}, holdrecord.Operation{Command: rewrite, State: holdrecord.StateStop})}
		if err := holdrecord.Decide(stopped, cmd(holdrecord.CommandAbort)); err != nil {
			t.Fatalf("hold abort after the rewrite's stop answered %v, want admitted", err)
		}
	})

	t.Run("the client", func(t *testing.T) {
		ctx := context.Background()
		r := newRig(t)
		old := r.client(t)
		holdrecord.UseTheTableBeforeSelectionTTL(old)
		hold(t, old, "h-old", holdrecord.WorkflowSelectionTTL, nil)
		_, before := journal(t, old, "h-old")
		_, err := old.Admit(ctx, "h-old", cmd(rewrite), nil)
		refused(t, "the old client's admission of the selection-ttl rewrite", err, holdrecord.ErrNotAdmitted, string(holdrecord.WorkflowSelectionTTL))
		if _, after := journal(t, old, "h-old"); after != before {
			t.Fatalf("the refused admission wrote: the record's gen moved from %d to %d", before, after)
		}
		release(t, old, "h-old")

		current := r.client(t)
		hold(t, current, "h-new", holdrecord.WorkflowSelectionTTL, nil)
		run(t, current, "h-new", cmd(rewrite), nil, nil)
		if d, _ := journal(t, current, "h-new"); !d.Complete {
			t.Fatal("the rewrite's done entry did not complete the record")
		}
		release(t, current, "h-new")
	})
}
