package holdrecord_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// A command client built with the workflow table before the store-recovery workflow refuses its
// commands ErrNotAdmitted. The current table admits `store restore` and `store new-epoch` after
// hold set, each final and Stoppable: one done complete-run restore completes the record, so a
// lost store's recovery, which runs no new epoch, can be released; another complete-run restore
// is admitted after that completion, and leaves the record incomplete until its own done entry.
// A lost quorum's new epoch completes the record alone, once. The table rows run with no broker;
// the client rows run against the broker's routes (holdrecordtest), which skip without BROKER_TEST_DATABASE_URL.
// It fails when the table has no store-recovery row (the old table's answer), when a restore does
// not complete the record (release refused after it), or when a second restore is refused after
// the first completed it.
func TestTheOldWorkflowTableRefusesAStoreRecoveryCommand(t *testing.T) {
	const restore, newEpoch = "store restore", "store new-epoch"
	w := holdrecord.WorkflowStoreRecovery
	set := []holdrecord.Operation{{Command: holdrecord.CommandSet, State: holdrecord.StateIntent}, {Command: holdrecord.CommandSet, State: holdrecord.StateDone}}
	held := holdrecord.Done{Workflow: w, Ops: set}
	with := func(d holdrecord.Done, complete bool, ops ...holdrecord.Operation) holdrecord.Done {
		return holdrecord.Done{Workflow: d.Workflow, Ops: append(append([]holdrecord.Operation{}, d.Ops...), ops...), Complete: complete}
	}
	intent := func(c string) holdrecord.Operation {
		return holdrecord.Operation{Command: c, State: holdrecord.StateIntent}
	}
	done := func(c string) holdrecord.Operation {
		return holdrecord.Operation{Command: c, State: holdrecord.StateDone}
	}

	t.Run("the table", func(t *testing.T) {
		for _, c := range []string{restore, newEpoch} {
			if err := holdrecord.DecideBeforeStoreRecovery(held, cmd(c)); !errors.Is(err, holdrecord.ErrNotAdmitted) {
				t.Fatalf("the old table answered %s %v, want ErrNotAdmitted", c, err)
			}
			if err := holdrecord.Decide(held, cmd(c)); err != nil {
				t.Fatalf("control: the current table refused %s after hold set: %v", c, err)
			}
			if !holdrecord.Final(w, c) || !holdrecord.Stoppable(w, c) {
				t.Fatalf("%s is not final and Stoppable", c)
			}
		}
		if !holdrecord.Repeatable(w, restore) || holdrecord.Repeatable(w, newEpoch) {
			t.Fatal("store restore is not Repeatable, or store new-epoch is")
		}
		restored := with(held, true, intent(restore), done(restore))
		if err := holdrecord.Decide(restored, cmd(holdrecord.CommandRelease)); err != nil {
			t.Fatalf("release after a done restore answered %v, want admitted: the restore completes the record", err)
		}
		if err := holdrecord.Decide(restored, cmd(restore)); err != nil {
			t.Fatalf("another complete-run restore after a complete record answered %v, want admitted", err)
		}
		pending := with(restored, false, intent(restore))
		if err := holdrecord.Decide(pending, cmd(holdrecord.CommandRelease)); !errors.Is(err, holdrecord.ErrBusy) {
			t.Fatalf("release while another complete-run restore is pending answered %v, want ErrBusy", err)
		}
		epoch := with(held, true, intent(newEpoch), done(newEpoch))
		if err := holdrecord.Decide(epoch, cmd(holdrecord.CommandRelease)); err != nil {
			t.Fatalf("release after a done new epoch answered %v, want admitted", err)
		}
		if err := holdrecord.Decide(epoch, cmd(newEpoch)); !errors.Is(err, holdrecord.ErrAlreadyDone) {
			t.Fatalf("a second new epoch answered %v, want ErrAlreadyDone", err)
		}
		if err := holdrecord.Decide(with(held, false, intent(newEpoch)), cmd(newEpoch)); err != nil {
			t.Fatalf("the rerun of a new epoch cut after its intent answered %v, want admitted", err)
		}
	})

	t.Run("the client", func(t *testing.T) {
		ctx := context.Background()
		r := newRig(t)
		old := r.client(t)
		holdrecord.UseTheTableBeforeStoreRecovery(old)
		hold(t, old, "h-old", w, nil)
		for _, c := range []string{restore, newEpoch} {
			_, err := old.Admit(ctx, "h-old", cmd(c), nil)
			refused(t, "the old client's admission of "+c, err, holdrecord.ErrNotAdmitted, string(w))
		}
		current := r.client(t)
		// The old table admits abort in every workflow it holds, and holds no store-recovery row:
		// the current client ends the hold, whose record holds no command's entry.
		release(t, current, "h-old")

		hold(t, current, "h-restore", w, nil)
		run(t, current, "h-restore", cmd(restore), map[string]string{"run_id": "complete-run-1"}, map[string]string{"run_id": "complete-run-1"})
		if d, _ := journal(t, current, "h-restore"); !d.Complete {
			t.Fatal("the first complete run's done restore did not complete the record")
		}
		run(t, current, "h-restore", cmd(restore), map[string]string{"run_id": "complete-run-2"}, map[string]string{"run_id": "complete-run-2"})
		if d, _ := journal(t, current, "h-restore"); !d.Complete {
			t.Fatal("the second complete run's done restore did not complete the record")
		}
		release(t, current, "h-restore")

		hold(t, current, "h-epoch", w, nil)
		run(t, current, "h-epoch", cmd(newEpoch), nil, nil)
		if d, _ := journal(t, current, "h-epoch"); !d.Complete {
			t.Fatal("a done new epoch did not complete the record")
		}
		_, err := current.Admit(ctx, "h-epoch", cmd(newEpoch), nil)
		refused(t, "a second new epoch", err, holdrecord.ErrAlreadyDone, newEpoch)
		release(t, current, "h-epoch")
	})
}
