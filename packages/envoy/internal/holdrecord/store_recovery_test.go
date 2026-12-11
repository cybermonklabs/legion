package holdrecord_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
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
	const restore, restart, newEpoch = "store restore", "store restore-restart", "store new-epoch"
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
		for _, c := range []string{restore, restart, newEpoch} {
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
		if !holdrecord.Repeatable(w, restore) || !holdrecord.Repeatable(w, restart) || holdrecord.Repeatable(w, newEpoch) {
			t.Fatal("store restore and store restore-restart must be Repeatable, and store new-epoch must not")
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
		for _, c := range []string{restore, restart, newEpoch} {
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

// TestTheUnresolvedRestoreFencePrecedenceAndDischarge verifies table.Decide precedence
// (RowReleased, EndIsFinal, Serialize, then the Ops-derived unresolved-restore fence before
// release and Complete/afterComplete shortcuts), inconsistent Complete:true handling, and restart
// discharge without wrapping ErrAlreadyDone.
func TestTheUnresolvedRestoreFencePrecedenceAndDischarge(t *testing.T) {
	const restore, restart, newEpoch = "store restore", "store restore-restart", "store new-epoch"
	w := holdrecord.WorkflowStoreRecovery
	set := []holdrecord.Operation{
		{Command: holdrecord.CommandSet, State: holdrecord.StateIntent},
		{Command: holdrecord.CommandSet, State: holdrecord.StateDone},
	}
	with := func(complete bool, ops ...holdrecord.Operation) holdrecord.Done {
		return holdrecord.Done{Workflow: w, Ops: append(append([]holdrecord.Operation{}, set...), ops...), Complete: complete}
	}
	intent := func(c string) holdrecord.Operation {
		return holdrecord.Operation{Command: c, State: holdrecord.StateIntent}
	}
	done := func(c string) holdrecord.Operation {
		return holdrecord.Operation{Command: c, State: holdrecord.StateDone}
	}
	stop := func(c, left string) holdrecord.Operation {
		var out map[string]string
		if left != "" {
			out = map[string]string{"left": left}
		}
		return holdrecord.Operation{Command: c, State: holdrecord.StateStop, Outputs: out}
	}

	cases := []struct {
		name string
		d    holdrecord.Done
	}{
		{"changed stop", with(false, intent(restore), stop(restore, "KV_envoy_interests restored under the new stream id id-1"))},
		{"unknown stop", with(false, intent(restore), stop(restore, "unknown: read the protected streams; unread timeout"))},
		{"empty-left stop", with(false, intent(restore), stop(restore, ""))},
		{"cut restore intent followed by unchanged stop", with(false, intent(restore), intent(restore), stop(restore, holdrecord.LeftUnchanged))},
		{"inconsistent Complete=true over changed stop", with(true, intent(restore), stop(restore, "ENVOY_NOTIFICATIONS restored but unverified"))},
		{"failed restart stop after done restore", with(true, intent(restore), done(restore), intent(restart), stop(restart, "deleted the intent-owned KV_envoy_interests"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !holdrecord.UnresolvedRestore(tc.d.Ops) {
				t.Fatalf("UnresolvedRestore(%+v) = false, want true", tc.d.Ops)
			}
			for _, fenced := range []string{holdrecord.CommandRelease, newEpoch, restore, "store verify"} {
				err := holdrecord.Decide(tc.d, cmd(fenced))
				if !errors.Is(err, holdrecord.ErrOutOfOrder) || errors.Is(err, holdrecord.ErrAlreadyDone) {
					t.Fatalf("Decide(%s) = %v, want ErrOutOfOrder without ErrAlreadyDone", fenced, err)
				}
			}
			if err := holdrecord.Decide(tc.d, cmd(restart)); err != nil {
				t.Fatalf("Decide(%s) = %v, want admitted", restart, err)
			}
			if err := holdrecord.Decide(tc.d, cmd(holdrecord.CommandAbort)); err != nil {
				t.Fatalf("Decide(%s) = %v, want admitted after stop", holdrecord.CommandAbort, err)
			}
			// RowReleased takes precedence over the unresolved fence.
			if err := holdrecord.Decide(tc.d, holdrecord.Request{Command: restart, RowReleased: true}); !errors.Is(err, holdrecord.ErrNotHeld) {
				t.Fatalf("RowReleased Decide(%s) = %v, want ErrNotHeld", restart, err)
			}
		})
	}

	t.Run("EndIsFinal precedence over unresolved abort without Complete=true", func(t *testing.T) {
		aborted := with(false, intent(restore), stop(restore, "partial restore"),
			intent(holdrecord.CommandAbort), done(holdrecord.CommandAbort))
		for _, c := range []string{holdrecord.CommandRelease, restart, restore, newEpoch, holdrecord.CommandAbort} {
			if err := holdrecord.Decide(aborted, cmd(c)); !errors.Is(err, holdrecord.ErrAlreadyDone) {
				t.Fatalf("after abort done, Decide(%s) = %v, want ErrAlreadyDone", c, err)
			}
		}
	})

	t.Run("Serialize precedence and crash rerun of pending restore-family command", func(t *testing.T) {
		pendingRestore := with(false, intent(restore))
		if err := holdrecord.Decide(pendingRestore, cmd(restore)); err != nil {
			t.Fatalf("crash rerun of pending restore = %v, want admitted", err)
		}
		for _, other := range []string{restart, newEpoch, holdrecord.CommandRelease, holdrecord.CommandAbort} {
			if err := holdrecord.Decide(pendingRestore, cmd(other)); !errors.Is(err, holdrecord.ErrBusy) {
				t.Fatalf("Decide(%s) with pending restore = %v, want ErrBusy", other, err)
			}
		}
		pendingRestart := with(false, intent(restore), stop(restore, "partial"), intent(restart))
		if err := holdrecord.Decide(pendingRestart, cmd(restart)); err != nil {
			t.Fatalf("crash rerun of pending restart = %v, want admitted", err)
		}
		for _, other := range []string{restore, newEpoch, holdrecord.CommandRelease, holdrecord.CommandAbort} {
			if err := holdrecord.Decide(pendingRestart, cmd(other)); !errors.Is(err, holdrecord.ErrBusy) {
				t.Fatalf("Decide(%s) with pending restart = %v, want ErrBusy", other, err)
			}
		}
	})

	t.Run("restart discharge clears fence and admits release", func(t *testing.T) {
		discharged := with(true, intent(restore), stop(restore, "partial"), intent(restart), done(restart))
		if holdrecord.UnresolvedRestore(discharged.Ops) {
			t.Fatal("UnresolvedRestore remained true after verified store restore-restart done")
		}
		if err := holdrecord.Decide(discharged, cmd(holdrecord.CommandRelease)); err != nil {
			t.Fatalf("release after restart discharge = %v, want admitted", err)
		}
	})

	t.Run("uncut unchanged stop is not unresolved", func(t *testing.T) {
		cleanStop := with(false, intent(restore), stop(restore, holdrecord.LeftUnchanged))
		if holdrecord.UnresolvedRestore(cleanStop.Ops) {
			t.Fatal("UnresolvedRestore = true for an uncut unchanged stop")
		}
		if err := holdrecord.Decide(cleanStop, cmd(restore)); err != nil {
			t.Fatalf("restore after unchanged preflight refusal = %v, want admitted", err)
		}
		if err := holdrecord.Decide(cleanStop, cmd(holdrecord.CommandRelease)); err != nil {
			t.Fatalf("release after unchanged preflight refusal = %v, want admitted", err)
		}
	})
}

// storeRecoveryFenceRows exercises the store-recovery fence, broker journalEnded behavior,
// RowReleased/EndIsFinal/Serialize precedence, abort WayOut without Complete:true, and restart
// discharge against the real Postgres-backed broker hold routes in TestTheHoldJournal.
func storeRecoveryFenceRows(t *testing.T) {
	const restore, restart, newEpoch = "store restore", "store restore-restart", "store new-epoch"
	ctx := context.Background()

	restoreGen := func(t *testing.T, c *holdrecord.Client) uint64 {
		t.Helper()
		var mismatch *holdrecord.RestoreGenError
		if err := c.Bootstrap(ctx); !errors.As(err, &mismatch) {
			t.Fatalf("Bootstrap with lost row = %v, want RestoreGenError", err)
		}
		return mismatch.RestoreGen
	}

	t.Run("store-recovery unresolved stop keeps broker journalEnded false and discharges on restart", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		hold(t, c, "h-sr-discharge", holdrecord.WorkflowStoreRecovery, nil)
		planned := map[string]string{"planned_stream_id.ENVOY_NOTIFICATIONS": "planned-1"}
		if _, err := c.Admit(ctx, "h-sr-discharge", cmd(restore), planned); err != nil {
			t.Fatal(err)
		}
		// Serialize: another command is ErrBusy; crash rerun of pending restore is admitted.
		if _, err := c.Admit(ctx, "h-sr-discharge", cmd(restart), nil); !errors.Is(err, holdrecord.ErrBusy) {
			t.Fatalf("restart while restore pending = %v, want ErrBusy", err)
		}
		if _, err := c.Admit(ctx, "h-sr-discharge", cmd(restore), planned); err != nil {
			t.Fatalf("crash rerun of pending restore = %v, want admitted", err)
		}
		if err := c.AppendStopLeft(ctx, "h-sr-discharge", restore, "verification failed", "ENVOY_NOTIFICATIONS restored but unverified"); err != nil {
			t.Fatal(err)
		}
		// Release, new-epoch, ordinary restore are fenced without ErrAlreadyDone.
		for _, fenced := range []string{holdrecord.CommandRelease, newEpoch, restore} {
			_, err := c.Admit(ctx, "h-sr-discharge", cmd(fenced), nil)
			if !errors.Is(err, holdrecord.ErrOutOfOrder) || errors.Is(err, holdrecord.ErrAlreadyDone) {
				t.Fatalf("Admit(%s) while unresolved = %v, want ErrOutOfOrder without ErrAlreadyDone", fenced, err)
			}
		}
		// Broker journalEnded must stay false: after losing nats_hold, RestoreRow(released) is refused.
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		fresh := r.client(t)
		gen := restoreGen(t, fresh)
		got := restoreRefusal(t, fresh, gen, natsgrant.OperatorPhaseReleased, "")
		if !refusedWith(got, http.StatusBadRequest, "bad_transition", "h-sr-discharge") {
			t.Fatalf("RestoreRow(released) while restore unresolved = %s, want 400 bad_transition", refusalText(got))
		}
		if _, err := fresh.RestoreRow(ctx, gen, natsgrant.OperatorPhaseHeld, "h-sr-discharge", "recover row held"); err != nil {
			t.Fatalf("RestoreRow(held) = %v", err)
		}
		// LeftUnchanged is refused while a restore is unresolved.
		planned2 := map[string]string{"planned_stream_id.ENVOY_NOTIFICATIONS": "planned-2"}
		if _, err := fresh.Admit(ctx, "h-sr-discharge", cmd(restart), planned2); err != nil {
			t.Fatalf("Admit(%s) = %v", restart, err)
		}
		if err := fresh.AppendStopLeft(ctx, "h-sr-discharge", restart, "refused", holdrecord.LeftUnchanged); !errors.Is(err, holdrecord.ErrOutOfOrder) {
			t.Fatalf("AppendStopLeft(LeftUnchanged) while unresolved = %v, want ErrOutOfOrder", err)
		}
		if err := fresh.AppendDone(ctx, "h-sr-discharge", restart, map[string]string{"stream_id.ENVOY_NOTIFICATIONS": "planned-2"}); err != nil {
			t.Fatalf("AppendDone(%s) = %v", restart, err)
		}
		if d, _ := journal(t, fresh, "h-sr-discharge"); !d.Complete || holdrecord.UnresolvedRestore(d.Ops) {
			t.Fatalf("after restart done, journal = %+v, want Complete=true and resolved", d)
		}
		release(t, fresh, "h-sr-discharge")
		// Now journalEnded is true: losing nats_hold allows RestoreRow(released).
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		afterRelease := r.client(t)
		gen = restoreGen(t, afterRelease)
		if row, err := afterRelease.RestoreRow(ctx, gen, natsgrant.OperatorPhaseReleased, "", "after release"); err != nil || row.Gen != gen {
			t.Fatalf("RestoreRow(released) after restart discharge + release = %+v, %v", row, err)
		}
	})

	t.Run("store-recovery abort ends unresolved hold without Complete=true and preserves planned ids", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		held := hold(t, c, "h-sr-abort", holdrecord.WorkflowStoreRecovery, nil)
		if _, err := c.Admit(ctx, "h-sr-abort", cmd(restore), map[string]string{
			"planned_stream_id.ENVOY_NOTIFICATIONS":        "planned-abort-1",
			"preflight_empty_stream_id.KV_envoy_interests": "empty-abort-1",
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.AppendStopLeft(ctx, "h-sr-abort", restore, "verification failed", "ENVOY_NOTIFICATIONS restored under planned-abort-1 (unverified)"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Admit(ctx, "h-sr-abort", cmd(holdrecord.CommandAbort), nil); err != nil {
			t.Fatalf("Admit(abort) after unresolved stop = %v", err)
		}
		d, _ := journal(t, c, "h-sr-abort")
		abortIntent, ok := d.Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
		if !ok {
			t.Fatal("missing abort intent")
		}
		items, _ := abortIntent.Left()
		if len(items) != 1 || !strings.Contains(items[0].Left, "planned-abort-1") {
			t.Fatalf("abort intent lost stop left record: %+v", items)
		}
		foundPlanned := false
		for k, v := range abortIntent.Inputs {
			if strings.HasSuffix(k, ".planned_stream_id.ENVOY_NOTIFICATIONS") && v == "planned-abort-1" {
				foundPlanned = true
			}
		}
		if !foundPlanned {
			t.Fatalf("abort intent omitted planned_stream_id: %+v", abortIntent.Inputs)
		}
		if abortIntent.Inputs["restore_intent.2.preflight_empty_stream_id.KV_envoy_interests"] != "empty-abort-1" {
			t.Fatalf("abort intent omitted the original preflight identity: %+v", abortIntent.Inputs)
		}
		if _, err := c.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, "h-sr-abort", "abort unresolved restore"); err != nil {
			t.Fatal(err)
		}
		if err := c.AppendDone(ctx, "h-sr-abort", holdrecord.CommandAbort, nil); err != nil {
			t.Fatal(err)
		}
		d, _ = journal(t, c, "h-sr-abort")
		if d.Complete {
			t.Fatalf("abort of unresolved restore set Complete=true: %+v", d)
		}
		// EndIsFinal refuses every command ErrAlreadyDone, and broker journalEnded is true.
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		fresh := r.client(t)
		gen := restoreGen(t, fresh)
		if row, err := fresh.RestoreRow(ctx, gen, natsgrant.OperatorPhaseReleased, "", "after unresolved abort"); err != nil || row.Gen != gen {
			t.Fatalf("RestoreRow(released) after unresolved abort = %+v, %v", row, err)
		}
	})
}

// The broker preserves the same intent inputs that the store model uses as deletion authority.
// Runtime command tests independently check these readings against actual authenticated targets.
func storeRecoveryPreflightRows(t *testing.T) {
	const restore, restart = "store restore", "store restore-restart"
	ctx := context.Background()
	for _, tc := range []struct {
		name, id, control   string
		messages, consumers uint64
		readable, want      bool
	}{
		{"earlier-store failure leaves later preflight-empty store", "original-empty", "omit", 0, 0, true, true},
		{"older journal records no preflight identity", "original-empty", "adopt", 0, 0, true, false},
		{"changed preflight identity", "changed-empty", "identity", 0, 0, true, false},
		{"unreadable preflight identity", "", "identity", 0, 0, true, false},
		{"preflight target gained a message", "original-empty", "empty", 1, 0, true, false},
		{"preflight target gained a consumer", "original-empty", "empty", 0, 1, true, false},
		{"preflight target state unreadable", "original-empty", "state", 0, 0, false, false},
	} {
		t.Run("store-recovery "+tc.name, func(t *testing.T) {
			r := newRig(t)
			c := r.client(t)
			const id = "h-preflight"
			held := hold(t, c, id, holdrecord.WorkflowStoreRecovery, nil)
			inputs := map[string]string{"planned_stream_id.A": "planned-A", "planned_stream_id.B": "planned-B"}
			if tc.control != "adopt" {
				inputs["preflight_empty_stream_id.B"] = "original-empty"
			}
			if _, err := c.Admit(ctx, id, cmd(restore), inputs); err != nil {
				t.Fatal(err)
			}
			if err := c.AppendStopLeft(ctx, id, restore, "earlier store failed", "A restored under planned-A; B not started"); err != nil {
				t.Fatal(err)
			}
			before, _ := journal(t, c, id)
			r.Restart()
			c = r.client(t)
			d, _ := journal(t, c, id)
			if !reflect.DeepEqual(before.Ops, d.Ops) {
				t.Fatal("broker restart lost an original intent or stop account")
			}
			got := holdrecord.RestoreTargetOwnedInModel(d, "B", tc.id, tc.messages, tc.consumers, tc.readable, "")
			if got != tc.want {
				t.Fatalf("verified journal grants B authority=%v, want %v: %+v", got, tc.want, d)
			}
			control := tc.control
			if control == "omit" {
				d.Ops = append([]holdrecord.Operation{}, d.Ops...)
				d.Ops[2].Inputs = map[string]string{"planned_stream_id.A": "planned-A", "planned_stream_id.B": "planned-B"}
				control = ""
			}
			if got := holdrecord.RestoreTargetOwnedInModel(d, "B", tc.id, tc.messages, tc.consumers, tc.readable, control); got == tc.want {
				t.Fatalf("removing %s did not fail the ownership obligation", tc.control)
			}
			if tc.want {
				if _, err := c.Admit(ctx, id, cmd(restart), map[string]string{"planned_stream_id.A": "fresh-A",
					"planned_stream_id.B": "fresh-B", "preflight_empty_stream_id.B": "original-empty"}); err != nil {
					t.Fatal(err)
				}
				if err := c.AppendDone(ctx, id, restart, map[string]string{"stream_id.A": "fresh-A", "stream_id.B": "fresh-B"}); err != nil {
					t.Fatal(err)
				}
				after, _ := journal(t, c, id)
				if !after.Complete || holdrecord.UnresolvedRestore(after.Ops) || !reflect.DeepEqual(after.Ops[:len(before.Ops)], before.Ops) {
					t.Fatalf("same-journal restart lost intent/accounting or did not discharge: %+v", after)
				}
				release(t, c, id)
				return
			}
			if _, err := c.Admit(ctx, id, cmd(holdrecord.CommandRelease), nil); !errors.Is(err, holdrecord.ErrOutOfOrder) {
				t.Fatalf("release after refused recovery = %v", err)
			}
			if _, err := c.Admit(ctx, id, cmd(holdrecord.CommandAbort), nil); err != nil {
				t.Fatal(err)
			}
			aborting, _ := journal(t, c, id)
			intent, _ := aborting.Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
			if tc.control != "adopt" && intent.Inputs["restore_intent.2.preflight_empty_stream_id.B"] != "original-empty" {
				t.Fatalf("abort lost original empty-target identity: %+v", intent)
			}
			if _, err := c.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, id, "abort recovery"); err != nil {
				t.Fatal(err)
			}
			if err := c.AppendDone(ctx, id, holdrecord.CommandAbort, nil); err != nil {
				t.Fatal(err)
			}
			after, _ := journal(t, c, id)
			if after.Complete {
				t.Fatal("abort certified unresolved recovery")
			}
		})
	}
	t.Run("store-recovery crash after durable preflight before delete", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const id = "h-preflight-crash"
		hold(t, c, id, holdrecord.WorkflowStoreRecovery, nil)
		inputs := map[string]string{"planned_stream_id.B": "planned-before-crash", "preflight_empty_stream_id.B": "original-empty"}
		if _, err := c.Admit(ctx, id, cmd(restore), inputs); err != nil {
			t.Fatal(err)
		}
		before, _ := journal(t, c, id)
		r.Restart()
		c = r.client(t)
		if _, err := c.Admit(ctx, id, cmd(restore), map[string]string{
			"planned_stream_id.B": "planned-rerun", "preflight_empty_stream_id.B": "original-empty",
		}); err != nil {
			t.Fatal(err)
		}
		rerun, _ := journal(t, c, id)
		if !reflect.DeepEqual(rerun.Ops[:len(before.Ops)], before.Ops) ||
			!holdrecord.RestoreTargetOwnedInModel(rerun, "B", "original-empty", 0, 0, true, "") {
			t.Fatalf("crash rerun lost original identities: %+v", rerun)
		}
		without := holdrecord.Done{Ops: []holdrecord.Operation{{Command: restore, State: holdrecord.StateIntent,
			Inputs: map[string]string{"planned_stream_id.B": "planned-before-crash"}}}}
		if holdrecord.RestoreTargetOwnedInModel(without, "B", "original-empty", 0, 0, true, "") {
			t.Fatal("control: a crash rerun adopted an identity absent from the original intent")
		}
		if err := c.AppendDone(ctx, id, restore, map[string]string{"stream_id.B": "planned-rerun"}); err != nil {
			t.Fatal(err)
		}
		release(t, c, id)
	})
}
