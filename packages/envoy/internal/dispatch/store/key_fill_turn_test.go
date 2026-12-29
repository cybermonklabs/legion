package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOneBatchAtATimeLeavesARestAndNoneRunsBesideAMigration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	try := func(by string) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		return takeBatchTurn(ctx, tx, by)
	}
	require := func(when, by string, want error) {
		t.Helper()
		if err := try(by); !errors.Is(err, want) {
			t.Errorf("%s, the batch of %s is answered %v, want %v", when, by, err, want)
		}
	}

	batch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Rollback(ctx)
	if err := takeBatchTurn(ctx, batch, keyFillTurn); err != nil {
		t.Fatal(err)
	}
	require("beside an open batch", "a worker", errOthersTurn)
	if _, err := batch.Exec(ctx, `select pg_sleep(3)`); err != nil {
		t.Fatal(err)
	}
	if err := endBatchTurn(ctx, batch, keyFillTurn); err != nil {
		t.Fatal(err)
	}
	if err := batch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	require("in the rest after it", "a worker", errOthersTurn)
	require("in its own rest, which it sleeps through itself", keyFillTurn, nil)
	testwait.Until(t, "the rest after the batch to end", func() (error, bool) {
		err := try("a worker")
		return err, err == nil
	})

	runner, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Release()
	if err := database.lockMigrations(ctx, runner.Conn()); err != nil {
		t.Fatal(err)
	}
	require("while a migration runs", "a worker", errMigrationRuns)
	if _, err := runner.Exec(ctx, `select pg_advisory_unlock($1)`, migrationLockKey); err != nil {
		t.Fatal(err)
	}
	require("after the migration", "a worker", nil)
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
			table: guardedParent, statement: `select 1, 0, 0 from pg_sleep(0.3) where $1::tid < $2::tid`, turn: keyFillTurn,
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
		if err := database.Pool.QueryRow(ctx, `select exists (select from key_fill_control where rest_by = $1)`, keyFillTurn).Scan(&begun); err != nil {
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
		tryCtx, giveUp := context.WithTimeout(ctx, 8*time.Second)
		err := database.lockMigrations(tryCtx, runner.Conn())
		giveUp()
		if err != nil {
			t.Fatalf("migration %d did not get its key beside the fill within 8 seconds: %v", migration, err)
		}
		waitsFor("a migration")
		if _, err := runner.Exec(ctx, `select pg_advisory_unlock($1)`, migrationLockKey); err != nil {
			t.Fatal(err)
		}
		waitsFor("nothing")
	}
	contentWant(t, database, `select paused || ' ' || coalesce(stopped_because, 'no stop') from key_fill_control`, "false no stop")
}

func TestAPauseIsAtLeastAsLongAsItsBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	start := time.Unix(0, 0)
	clock := clocktest.New(start)
	clock.MoveAtEachArm(t)
	around := database.pausedAndPaced(clock, func(float64, int64, time.Duration, int64) time.Duration { return 0 })
	if _, err := around(t.Context(), func() (bool, error) {
		clock.Advance(2 * time.Second)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if passed := clock.Now().Sub(start); passed != 4*time.Second {
		t.Errorf("a batch of 2s and its pause take %s at full pace, want 4s", passed)
	}
}

func TestASessionTupleStepTakesItsTurnOnlyWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	changeRow(t, database, `insert into agent_sessions (id) values ('turned')`)
	runner, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Release()
	if err := database.lockMigrations(ctx, runner.Conn()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.stepSessionTuples(ctx, "turned", sessionTuplesTurn()); !errors.Is(err, errMigrationRuns) {
		t.Errorf("beside a migration a step in turn is answered %v, want %v", err, errMigrationRuns)
	}
	if _, err := database.StepSessionTuples(ctx, "turned"); err != nil {
		t.Errorf("beside a migration a step out of turn is answered %v, want none of its waits", err)
	}
}
