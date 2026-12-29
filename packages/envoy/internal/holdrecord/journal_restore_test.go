package holdrecord_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/holdrecord"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestHoldJournalPrepareRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, x := range []struct {
		name    string
		journal bool
	}{
		{"before its journal starts", false},
		{"after its journal starts and hold set is admitted", true},
	} {
		t.Run("a row lost while the hold is prepare, "+x.name+", is restored released with the hold's id", func(t *testing.T) {
			r := newRig(t)
			c := r.client(t)
			const holdID = "h-lost-in-prepare"
			current := row(t, c)
			if _, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, holdID, "prepare"); err != nil {
				t.Fatal(err)
			}
			if x.journal {
				if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsCreate, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandSet), nil); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
				t.Fatal(err)
			}
			operator := r.client(t)
			var mismatch *holdrecord.RestoreGenError
			if err := operator.Bootstrap(ctx); !errors.As(err, &mismatch) {
				t.Fatalf("Bootstrap with the row lost in prepare answered %v, want a RestoreGenError", err)
			}
			restored, err := operator.RestoreRow(ctx, mismatch.RestoreGen, natsgrant.OperatorPhaseReleased, holdID, "restored after a delete in prepare")
			if err != nil || restored.Gen != mismatch.RestoreGen || restored.Phase != natsgrant.OperatorPhaseReleased || restored.HoldID != holdID {
				t.Fatalf("RestoreRow of released with %s at restore_gen %d = %+v, %v; want released, that hold id, at that gen", holdID, mismatch.RestoreGen, restored, err)
			}
			hold(t, c, "h-after-prepare", holdrecord.WorkflowBucketsCreate, nil)
		})
	}

	t.Run("a held restore of a hold that abort from prepare ended is refused, since the log shows it ended", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-aborted-in-prepare"
		current := row(t, c)
		prepared, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, holdID, "prepare")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowBucketsCreate, nil); err != nil {
			t.Fatal(err)
		}
		if err := c.DeleteCohort(ctx, holdID); err != nil {
			t.Fatal(err)
		}
		if _, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseReleased, holdID, "hold abort from prepare"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		got, err := c.RestoreRow(ctx, 1, natsgrant.OperatorPhaseHeld, holdID, "held after the abort")
		var refusal *holdrecord.RouteError
		if !errors.As(err, &refusal) || refusal.Code != "bad_transition" {
			t.Fatalf("RestoreRow of held for the hold abort from prepare ended answered %+v, %v; want 400 bad_transition", got, err)
		}
		if _, err := c.Row(ctx); !errors.As(err, &refusal) || refusal.Code != "no_row" {
			t.Fatalf("after the refused restore Row answered %v, want no_row", err)
		}
	})
}

func TestHoldJournalRestoreChecksLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a forged released log entry mid-hold restores nothing, and the view does not read released", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-forged-log"
		hold(t, c, holdID, holdrecord.WorkflowCutover, nil)
		if _, err := c.Admit(ctx, holdID, cmd("create-bucket"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `insert into nats_hold_log (gen, phase, hold_id, reason, written_at, written_by, signed_at, sig)
			values (10, 'released', $1, 'forged', now(), 'writer', now(), 'forged')`, holdID); err != nil {
			t.Fatal(err)
		}
		operator := r.client(t)
		gen := uint64(11)
		var mismatch *holdrecord.RestoreGenError
		if err := operator.Bootstrap(ctx); errors.As(err, &mismatch) {
			gen = mismatch.RestoreGen
		}
		got, err := operator.RestoreRow(ctx, gen, natsgrant.OperatorPhaseReleased, holdID, "restored after a delete")
		var refusal *holdrecord.RouteError
		if !errors.Is(err, holdrecord.ErrUnknown) || !errors.As(err, &refusal) || refusal.Code != "below_floor" {
			t.Errorf("RestoreRow of released at gen %d after the forged entry answered %+v, %v; want 409 below_floor, read as ErrUnknown", gen, got, err)
		}
		if phase, known := r.HoldView(false).State(ctx); known && phase == natsgrant.OperatorPhaseReleased {
			t.Errorf("the hold view reads released, known: every client is admitted mid-hold")
		}
	})

	t.Run("a row lost between hold release's done entry and the row's move restores released, by the journal", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-released-unmoved"
		hold(t, c, holdID, holdrecord.WorkflowBucketsCreate, nil)
		run(t, c, holdID, cmd("buckets create"), nil, nil)
		if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandRelease), nil); err != nil {
			t.Fatal(err)
		}
		if err := c.AppendDone(ctx, holdID, holdrecord.CommandRelease, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		operator := r.client(t)
		var mismatch *holdrecord.RestoreGenError
		if err := operator.Bootstrap(ctx); !errors.As(err, &mismatch) {
			t.Fatalf("Bootstrap answered %v, want a RestoreGenError", err)
		}
		restored, err := operator.RestoreRow(ctx, mismatch.RestoreGen, natsgrant.OperatorPhaseReleased, holdID, "restored after the release's done entry")
		if err != nil || restored.Phase != natsgrant.OperatorPhaseReleased || restored.Gen != mismatch.RestoreGen {
			t.Fatalf("RestoreRow of released at restore_gen %d = %+v, %v; want released at that gen", mismatch.RestoreGen, restored, err)
		}
	})

	lostBelowHeld := func(t *testing.T, holdID string) (rig, *holdrecord.Client, holdrecord.Row) {
		t.Helper()
		r := newRig(t)
		c := r.client(t)
		held := hold(t, c, holdID, holdrecord.WorkflowCutover, nil)
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold_log where gen = $1`, int64(held.Gen)); err != nil {
			t.Fatal(err)
		}
		return r, c, held
	}
	storedAt := func(t *testing.T, r rig) (int64, string) {
		t.Helper()
		var gen int64
		var phase string
		if err := r.Pool.QueryRow(ctx, `select gen, phase from nats_hold`).Scan(&gen, &phase); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return gen, phase
	}

	t.Run("a restore at or below the row the broker wrote is refused 409, and stores nothing", func(t *testing.T) {
		r, _, held := lostBelowHeld(t, "h-restore-below")
		fresh := r.client(t)
		got, err := fresh.RestoreRow(ctx, 1, natsgrant.OperatorPhaseHeld, "h-restore-below", "restored below the floor")
		var refusal *holdrecord.RouteError
		if !errors.Is(err, holdrecord.ErrUnknown) || !errors.As(err, &refusal) || refusal.Code != "below_floor" {
			t.Errorf("RestoreRow of held after the writer removed gen %d answered %+v, %v; want 409 below_floor", held.Gen, got, err)
		}
		if gen, phase := storedAt(t, r); gen != 0 {
			t.Errorf("the refused restore stored %s at gen %d", phase, gen)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold_log`); err != nil {
			t.Fatal(err)
		}
		if err := fresh.Bootstrap(ctx); !errors.As(err, &refusal) || refusal.Code != "below_floor" {
			t.Errorf("Bootstrap with the log emptied under a row the broker wrote answered %v, want 409 below_floor", err)
		}
		if gen, phase := storedAt(t, r); gen != 0 {
			t.Errorf("Bootstrap with the log emptied stored %s at gen %d", phase, gen)
		}
	})

	t.Run("RestoreRow follows restore_gen only one above the row it verified", func(t *testing.T) {
		r, c, held := lostBelowHeld(t, "h-follow-below")
		r.UseReplica(true)
		defer r.UseReplica(false)
		got, err := c.RestoreRow(ctx, 1, natsgrant.OperatorPhaseHeld, "h-follow-below", "restored below the client's row")
		if !errors.Is(err, holdrecord.ErrUnknown) || !strings.Contains(err.Error(), "restore_gen") {
			t.Errorf("RestoreRow after the client verified gen %d answered %+v, %v; want ErrUnknown naming restore_gen", held.Gen, got, err)
		}
		if gen, phase := storedAt(t, r); gen != 0 {
			t.Errorf("the refused follow stored %s at gen %d", phase, gen)
		}
	})
}
