package holdrecord_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// historyRows are TestTheHoldJournal's rows of rows a database writer brings from elsewhere: a
// signed row of an earlier history of the tables, a restore at a gen the writer chose, a released
// restore of a hold its journal shows held, and a row the store answers changed.
func TestHoldJournalRowHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storedRow := func(t *testing.T, r rig) (int64, string) {
		t.Helper()
		var gen int64
		var phase string
		if err := r.Pool.QueryRow(ctx, `select gen, phase from nats_hold`).Scan(&gen, &phase); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return gen, phase
	}

	t.Run("a signed row of an earlier history, at a higher gen, put back after a reset reads as unknown", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		current := row(t, c)
		prepared, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, "h-history-b", "prepare")
		if err != nil {
			t.Fatal(err)
		}
		held, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, "h-history-b", "held")
		if err != nil {
			t.Fatal(err)
		}
		view := r.HoldView(false)
		if phase, known := view.State(ctx); !known || phase != natsgrant.OperatorPhaseHeld {
			t.Fatalf("the view reads %q, known %v; want held", phase, known)
		}
		earlier := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		sig, err := signedrecord.Sign(r.SigningKey, signedrecord.HoldRow(held.Gen+1, string(natsgrant.OperatorPhaseReleased), "h-history-a", earlier))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `update nats_hold set gen = $1, phase = 'released', hold_id = 'h-history-a', signed_at = $2, sig = $3`,
			int64(held.Gen+1), earlier, sig); err != nil {
			t.Fatal(err)
		}
		if got, err := c.Row(ctx); !errors.Is(err, holdrecord.ErrUnknown) {
			t.Errorf("Row with history A's gen-%d row put back answered %+v, %v; want ErrUnknown", held.Gen+1, got, err)
		}
		if phase, known := view.State(ctx); known && phase == natsgrant.OperatorPhaseReleased {
			t.Errorf("the view reads history A's row as released, known: every client is admitted mid-hold")
		}
	})

	t.Run("a client that has seen gen N sends no restore at another gen than N+1, Bootstrap's gen 1 included", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		hold(t, c, "h-seen", holdrecord.WorkflowCutover, nil)
		if _, err := c.Admit(ctx, "h-seen", cmd("create-bucket"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold_log`); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		if err := c.Bootstrap(ctx); !errors.Is(err, holdrecord.ErrUnknown) {
			t.Errorf("Bootstrap by a client that saw gen 3 answered %v, want ErrUnknown", err)
		}
		if gen, phase := storedRow(t, r); gen != 0 {
			t.Errorf("after Bootstrap the table holds %s at gen %d, want no row", phase, gen)
		}
		if got, err := c.RestoreRow(ctx, 1, natsgrant.OperatorPhaseReleased, "", "released at gen 1"); !errors.Is(err, holdrecord.ErrUnknown) {
			t.Errorf("RestoreRow of released at gen 1 by a client that saw gen 3 answered %+v, %v; want ErrUnknown", got, err)
		}
		if gen, phase := storedRow(t, r); gen != 0 {
			t.Errorf("after RestoreRow the table holds %s at gen %d, want no row", phase, gen)
		}
	})

	t.Run("a released restore naming a hold whose journal shows hold set done and no end is refused, whatever the log shows", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		held := hold(t, c, "h-cut-log", holdrecord.WorkflowCutover, nil)
		if _, err := c.Admit(ctx, "h-cut-log", cmd("create-bucket"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold_log where gen >= $1`, int64(held.Gen)); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		got := restoreRefusal(t, r.client(t), held.Gen, natsgrant.OperatorPhaseReleased, "h-cut-log")
		if !refusedWith(got, http.StatusConflict, "below_floor", `hold "h-cut-log"'s journal entry`, "which the verified log does not hold", handRepair) {
			t.Errorf("RestoreRow of released for h-cut-log answered %s; want 409 below_floor naming the journal's entry whose row the cut log lost", refusalText(got))
		}
		if gen, phase := storedRow(t, r); gen != 0 {
			t.Errorf("after the refused restore the table holds %s at gen %d, want no row", phase, gen)
		}
	})

	t.Run("a row the store answers changed raises no floor, and the genuine row put back still reads", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		current := row(t, c)
		saved := savedHoldRow(t, r)
		if _, err := r.Pool.Exec(ctx, `create function hold_tamper() returns trigger language plpgsql as $$ begin new.gen := new.gen + 1000; return new; end $$;
			create trigger hold_tamper before update on nats_hold for each row execute function hold_tamper()`); err != nil {
			t.Fatal(err)
		}
		if moved, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, "h-tamper", "prepare"); !errors.Is(err, holdrecord.ErrUnknown) {
			t.Errorf("MoveRow under the trigger answered %+v, %v; want ErrUnknown", moved, err)
		}
		if _, err := r.Pool.Exec(ctx, `drop trigger hold_tamper on nats_hold; drop function hold_tamper()`); err != nil {
			t.Fatal(err)
		}
		putHoldRowBack(t, r, saved)
		if got, err := c.Row(ctx); err != nil || got.Gen != current.Gen {
			t.Errorf("Row with the genuine gen-%d row put back answered %+v, %v; want it read", current.Gen, got, err)
		}
	})
}

// restoreJournalRows are TestTheHoldJournal's rows of a released restore judged by every hold's
// journal: refused while any journal that verifies shows hold set done and no end, refused while
// the named hold's journal does not verify, and admitted for a hold whose release or abort moved
// the row to released before its done entry was written.
func TestHoldJournalRestoreChecksOtherJournals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := func(t *testing.T, r rig) (int64, string, string) {
		t.Helper()
		var gen int64
		var phase, holdID string
		if err := r.Pool.QueryRow(ctx, `select gen, phase, hold_id from nats_hold`).Scan(&gen, &phase, &holdID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return gen, phase, holdID
	}
	restoreGen := func(t *testing.T, c *holdrecord.Client) uint64 {
		t.Helper()
		var mismatch *holdrecord.RestoreGenError
		if err := c.Bootstrap(ctx); !errors.As(err, &mismatch) {
			t.Fatalf("Bootstrap with the row lost answered %v, want a RestoreGenError", err)
		}
		return mismatch.RestoreGen
	}

	t.Run("a released restore with no hold id is refused while any held hold's journal shows hold set done and no end", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		hold(t, c, "h-cut-to-1", holdrecord.WorkflowCutover, nil)
		if _, err := c.Admit(ctx, "h-cut-to-1", cmd("create-bucket"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold_log where gen > 1`); err != nil {
			t.Fatal(err)
		}
		r.Restart()
		fresh := r.client(t)
		got := restoreRefusal(t, fresh, restoreGen(t, fresh), natsgrant.OperatorPhaseReleased, "")
		if !refusedWith(got, http.StatusConflict, "below_floor", `hold "h-cut-to-1"'s journal entry`, "which the verified log does not hold", handRepair) {
			t.Errorf("RestoreRow of released with no hold id answered %s; want 409 below_floor naming the journal's entry whose row the cut log lost", refusalText(got))
		}
		if gen, phase, _ := stored(t, r); gen != 0 {
			t.Errorf("after the refused restore the table holds %s at gen %d, want no row", phase, gen)
		}
	})

	t.Run("a released restore naming a hold whose done record does not verify is refused", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-forged-named"
		current := row(t, c)
		if _, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, holdID, "prepare"); err != nil {
			t.Fatal(err)
		}
		if err := c.StartJournal(ctx, holdID, holdrecord.WorkflowCutover, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `update nats_hold_records set sig = 'forged' where hold_id = $1 and kind = 'done'`, holdID); err != nil {
			t.Fatal(err)
		}
		fresh := r.client(t)
		got, err := fresh.RestoreRow(ctx, restoreGen(t, fresh), natsgrant.OperatorPhaseReleased, holdID, "released with a forged journal")
		var refusal *holdrecord.RouteError
		if !errors.Is(err, holdrecord.ErrUnknown) || !errors.As(err, &refusal) || refusal.Code != "below_floor" {
			t.Errorf("RestoreRow of released naming %s answered %+v, %v; want 409 below_floor, read as ErrUnknown", holdID, got, err)
		}
		if gen, phase, _ := stored(t, r); gen != 0 {
			t.Errorf("after the refused restore the table holds %s at gen %d, want no row", phase, gen)
		}
	})

	t.Run("a release cut between its row move and its done entry restores released with the hold's id", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-cut-release"
		held := hold(t, c, holdID, holdrecord.WorkflowBucketsRestore, nil)
		run(t, c, holdID, cmd("buckets restore"), nil, nil)
		if _, err := c.Admit(ctx, holdID, cmd(holdrecord.CommandRelease), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, holdID, "release"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pool.Exec(ctx, `delete from nats_hold`); err != nil {
			t.Fatal(err)
		}
		fresh := r.client(t)
		gen := restoreGen(t, fresh)
		restored, err := fresh.RestoreRow(ctx, gen, natsgrant.OperatorPhaseReleased, holdID, "the release's row, restored")
		if err != nil || restored.Phase != natsgrant.OperatorPhaseReleased || restored.HoldID != holdID {
			t.Errorf("RestoreRow of released naming %s answered %+v, %v; want it stored", holdID, restored, err)
		}
	})
}
