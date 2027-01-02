//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheRestAfterABatchHoldsForEveryProcess: each server runs its own workers, and the operator's pace is one for all.
func TestTheRestAfterABatchHoldsForEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openSessionTuplesStore(t)
	another := &Store{Pool: database.Pool}
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	hour := func(float64, int64, time.Duration, int64) time.Duration { return time.Hour }
	require := func(when, by string, want error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := takeBatchTurn(ctx, tx, by); !errors.Is(err, want) {
			t.Errorf("%s, the batch of %s is answered %v, want %v", when, by, err, want)
		}
	}
	const whole = `select (rest_until > clock_timestamp() + interval '59 minutes')::text from key_fill_control`

	changeRow(t, database, `update key_fill_control set paused = false`)
	if _, err := database.pausedAndPaced(clock, hour)(ctx, func() (bool, error) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return false, err
		}
		defer tx.Rollback(ctx)
		if err := takeBatchTurn(ctx, tx, database.keyFillTurn()); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `select pg_sleep(0.1)`); err != nil {
			return false, err
		}
		if err := endBatchTurn(ctx, tx, database.keyFillTurn(), walkedBlocks{}); err != nil {
			return false, err
		}
		var paced bool
		if err := tx.QueryRow(ctx, `select rest_until >= transaction_timestamp() + interval '400 milliseconds' from key_fill_control`).Scan(&paced); err != nil {
			return false, err
		}
		if !paced {
			t.Error("the batch itself leaves a shorter rest than its duty of a quarter asks for")
		}
		return false, tx.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, whole, "true")
	require("in the rest after a batch of the fill", another.keyFillTurn(), errOthersTurn)
	require("in the rest after a batch of the fill", another.sessionTuplesTurn(), errOthersTurn)
	require("in the rest that it sleeps through itself", database.keyFillTurn(), nil)
	if _, err := another.pausedAndPaced(clock, hour)(ctx, func() (bool, error) { return false, errOthersTurn }); !errors.Is(err, errOthersTurn) {
		t.Fatal(err)
	}
	require("after another process was refused its turn", another.keyFillTurn(), errOthersTurn)

	sessionTupleSeed(t, database, "rested", 201, 0, 0)
	sessionTupleUse(t, database, "rested", "ALPHA")
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('graph_tuples', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	changeRow(t, database, `update key_fill_control set rest_by = null, rest_until = null`)
	if _, err := another.pausedAndPaced(clock, hour)(ctx, func() (bool, error) { return false, errSessionTupleMarkLeft }); !errors.Is(err, errSessionTupleMarkLeft) {
		t.Fatal(err)
	}
	require("after the fill found a mark", database.sessionTuplesTurn(), nil)
	if err := database.DrainSessionTuplesInBackground(ctx, discardLog, clock, hour); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, whole, "true")
	require("in the rest after a step of the session tuples", another.sessionTuplesTurn(), errOthersTurn)
	require("in the rest after a step of the session tuples", database.keyFillTurn(), errOthersTurn)
}

// TestTheMigrationsGetTheirKeyBesideAFillAtFullPace: the runner of the migrations tries for its key and never queues for it,
// so it gets the key only in a gap between two batches.
func TestTheMigrationsGetTheirKeyBesideAFillAtFullPace(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, classes := openGuardedFill(t, nil)
	fillCtx, stop := context.WithCancel(ctx)
	unpaced := func(float64, int64, time.Duration, int64) time.Duration { return 0 }
	filled := make(chan error, 1)
	go func() {
		filled <- database.fillKeys(fillCtx, discardLog, classes, []keyFill{{
			table: guardedParent, statement: `select 1, 0, 0 from pg_sleep(0.2 + 0.2 * random()) where $1::tid < $2::tid`, turn: database.keyFillTurn(),
			around: database.inTurn(clock.Real(), database.pausedAndPaced(clock.Real(), unpaced)),
		}})
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the fill to stop", filled)
	})
	waitsFor := func(want string) {
		t.Helper()
		testwait.Until(t, "key_fill_control.waits_for to be "+want, func() (string, bool) {
			var read string
			if err := database.Pool.QueryRow(ctx, `select coalesce(waits_for, 'nothing') from key_fill_control`).Scan(&read); err != nil {
				t.Fatal(err)
			}
			return read, read == want
		})
	}
	testwait.Until(t, "the first batch", func() (struct{}, bool) {
		var begun bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from key_fill_control where rest_by = $1)`, database.keyFillTurn()).Scan(&begun); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, begun
	})
	runner, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Release()
	for migration := range 3 {
		began := time.Now()
		tryCtx, giveUp := context.WithTimeout(ctx, 30*time.Second)
		err := database.pollSessionKey(tryCtx, runner.Conn(), advisorystore.LockMigration(), migrationLockKey, migrationLockName)
		giveUp()
		if err != nil {
			t.Fatalf("migration %d did not get its key beside the fill within 30 seconds: %v", migration, err)
		}
		t.Logf("migration %d got its key after %s", migration, time.Since(began))
		waitsFor("a migration")
		if _, err := runner.Exec(ctx, `select pg_advisory_unlock($1)`, migrationLockKey); err != nil {
			t.Fatal(err)
		}
		waitsFor("nothing")
	}
	contentWant(t, database, `select paused || ' ' || coalesce(stopped_because, 'no stop') from key_fill_control`, "false no stop")
}
