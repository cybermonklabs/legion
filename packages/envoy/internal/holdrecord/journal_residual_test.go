package holdrecord_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	forkWholeResidual   = "another history's journal of the live hold put back together with the log entries it names, from a fork taken while the row was `held`"
	forkWholeRemedy     = "A floor both replicas share, kept outside the database, is the remedy for this case"
	abortIntentResidual = "`hold release`'s or `hold abort`'s intent written and the row not yet moved"
	abortIntentCheck    = "`hold abort` compares each disk with the done prove's record, and may write a stop"
)

func residualRows(t *testing.T) {
	ctx := context.Background()
	exec := func(t *testing.T, r rig, sql string, args ...any) {
		t.Helper()
		if _, err := r.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	storedMidHold := func(t *testing.T, r rig) {
		t.Helper()
		fresh := r.client(t)
		if got := restoreRefusal(t, fresh, lostRowGen(t, fresh), natsgrant.OperatorPhaseReleased, ""); got != nil {
			t.Fatalf("the released restore answered %s; the README states this case stores, so a refusal is a fix: flip this row and the README together", refusalText(got))
		}
		if gen, phase := rowStored(t, r); gen == 0 || phase != string(natsgrant.OperatorPhaseReleased) {
			t.Errorf("the table holds %q at gen %d, want released", phase, gen)
		}
		for _, second := range []bool{false, true} {
			if p, known := r.HoldView(second).State(ctx); !known || p != natsgrant.OperatorPhaseReleased {
				t.Errorf("replica second=%v reads %q, known %v; want released, known", second, p, known)
			}
		}
	}

	for _, c := range []struct {
		name    string
		h1Done  bool
		h2Stops bool
	}{
		{"history 1 released with its done entry, history 2 stopped after a change", true, true},
		{"history 1 released, cut before its done entry, history 2 stopped after a change", false, true},
		{"history 1 released with its done entry, history 2 idle", true, false},
	} {
		t.Run("FORK-WHOLE: another history's journal and the log entries it names put back, no restart: stored, the README's residual: "+c.name, func(t *testing.T) {
			readmeSays(t, forkWholeResidual)
			readmeSays(t, forkWholeRemedy)
			r := newRig(t)
			first := r.client(t)
			held := hold(t, first, "h-live", holdrecord.WorkflowBucketsCreate, nil)
			if _, err := first.Admit(ctx, "h-live", cmd("buckets create"), nil); err != nil {
				t.Fatal(err)
			}
			tables := []string{"nats_hold", "nats_hold_log", "nats_hold_records", "nats_hold_record_deletes", "nats_cutover"}
			for _, table := range tables {
				exec(t, r, `create table snap_`+table+` as select * from `+table)
			}
			r.UseReplica(true)
			h1 := r.client(t)
			if err := h1.AppendDone(ctx, "h-live", "buckets create", nil); err != nil {
				t.Fatal(err)
			}
			if c.h1Done {
				release(t, h1, "h-live")
			} else {
				if _, err := h1.Admit(ctx, "h-live", cmd(holdrecord.CommandRelease), nil); err != nil {
					t.Fatal(err)
				}
				if _, err := h1.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, "h-live", "released"); err != nil {
					t.Fatal(err)
				}
			}
			history1 := saveJournal(t, r, "h-live")
			exec(t, r, `create table history1_log as select * from nats_hold_log where gen > $1`, int64(held.Gen))
			r.UseReplica(false)
			for _, table := range tables {
				exec(t, r, `delete from `+table)
				exec(t, r, `insert into `+table+` select * from snap_`+table)
			}
			if c.h2Stops {
				if err := r.client(t).AppendStopLeft(ctx, "h-live", "buckets create", "refused after its change", "bucket b1 created"); err != nil {
					t.Fatal(err)
				}
			}
			putJournalBack(t, r, "h-live", history1)
			exec(t, r, `insert into nats_hold_log select * from history1_log`)
			loseRow(t, r)
			storedMidHold(t, r)
		})
	}

	t.Run("ABORT-INTENT: hold abort admitted, the row still held, the live hold's own released entry put back: stored, the README's residual", func(t *testing.T) {
		readmeSays(t, abortIntentResidual)
		readmeSays(t, abortIntentCheck)
		r := newRig(t)
		c := r.client(t)
		held := hold(t, c, "h-live", holdrecord.WorkflowBucketsCreate, nil)
		if _, err := c.Admit(ctx, "h-live", cmd("buckets create"), nil); err != nil {
			t.Fatal(err)
		}
		if err := c.AppendStop(ctx, "h-live", "buckets create", "refused after its change"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Admit(ctx, "h-live", cmd(holdrecord.CommandAbort), nil); err != nil {
			t.Fatal(err)
		}
		r.UseReplica(true)
		row(t, r.client(t))
		r.UseReplica(false)
		putBackEntry(t, r, held.Gen+1, natsgrant.OperatorPhaseReleased, "h-live")
		loseRow(t, r)
		r.Restart()
		storedMidHold(t, r)
	})
}
