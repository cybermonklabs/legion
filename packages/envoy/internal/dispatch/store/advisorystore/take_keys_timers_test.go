//go:build testhooks

package advisorystore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rollback to a savepoint begun before a statement over keys ends the hold of the keys it took,
// and the hold of keys taken before the savepoint lasts to the commit, as Postgres's locks do. In
// one transaction a wait takes spec-terms KEEP, and in a savepoint of it a wait takes spec-terms
// SAVE: the savepoint's rollback ends one hold and leaves the transaction holding one lock, and the
// commit ends the other.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestARollbackToASavepointEndsTheHoldOfTheKeysTakenAfterIt(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	r.keys(tx, WaitKeys(LockSpecTerms("KEEP").Keys(), []Mode{Exclusive}))
	savepoint, err := tx.Begin(r.ctx)
	must(t, err)
	if got := r.keys(savepoint, WaitKeys(LockSpecTerms("SAVE").Keys(), []Mode{Exclusive})).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("the wait in the savepoint was granted %v, want [0]", got)
	}
	r.counts(&SpecTerms, 2, 0)
	must(t, savepoint.Rollback(r.ctx))
	r.counts(&SpecTerms, 2, 1)
	rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
	must(t, err)
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
	must(t, err)
	if len(held) != 1 {
		t.Errorf("after the savepoint's rollback the transaction holds %+v, want the one lock taken before it", held)
	}
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 2, 2)
}

// The keys of a statement over keys are timed and recorded as the registry's own take of them is,
// on a pool with the registry's tracer alone and on one whose tracer is wrapped as store's are: a
// shared wait for an issue's and a project's owner keys observes one wait for each row, starts one
// hold for each to the transaction's end, and adds one take of each row to one recorded line, as
// the registry's shared owner take does; a try records a tried line; and a rollback to a savepoint
// begun before a take ends its hold, which was open until then. The control takes the same locks
// through the registry.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyStatementIsTimedAndRecordedAsTheRegistrysTake(t *testing.T) {
	run := func(t *testing.T, pool *pgxpool.Pool, keyed bool) ([]recordLine, timerTest) {
		r := instrumented(t, pool)
		dir := recordInto(t)
		tx := r.tx()
		r.take(tx, TakeOf(&ProjectArtifacts, Exclusive, Transaction, "ACME"))
		owners := OwnerLocks(Shared, []string{"issue:ACME-1", "project:ACME"})
		if keyed {
			r.keys(tx, WaitKeys(owners.Keys(), []Mode{Shared, Shared}))
		} else {
			r.take(tx, owners)
		}
		r.sql(tx, "savepoint sp_1")
		copies := TryProjectCopies("ACME")
		if keyed {
			if granted := r.keys(tx, TryKeys(Exclusive, copies.Keys()...)).Granted(); !slices.Equal(granted, []int{0}) {
				t.Fatalf("an uncontended try was granted %v, want [0]", granted)
			}
		} else if granted, err := copies.Try(r.ctx, tx); err != nil || !granted {
			t.Fatalf("an uncontended try answered %v, %v", granted, err)
		}
		r.counts(&ProjectCopies, 1, 0)
		r.sql(tx, "rollback to savepoint sp_1")
		r.counts(&ProjectCopies, 1, 1)
		must(t, tx.Commit(r.ctx))
		return r.records(dir), r
	}
	pools := []struct {
		name string
		pool *pgxpool.Pool
	}{{"the registry's tracer", testPool(t, true)}, {"store's wrapped tracer", storePool(t)}}
	for _, pool := range pools {
		for _, keyed := range []bool{false, true} {
			name := pool.name + "/the registry's take"
			if keyed {
				name = pool.name + "/a statement over keys"
			}
			t.Run(name, func(t *testing.T) {
				records, r := run(t, pool.pool, keyed)
				r.counts(&OwnerIssue, 1, 1)
				r.counts(&OwnerProject, 1, 1)
				r.counts(&ProjectArtifacts, 1, 1)
				owners := OwnerIssue.Name + "," + OwnerProject.Name
				want := []recordLine{
					{ProjectArtifacts.Name, "", false},
					{owners, ProjectArtifacts.Name, false},
					{ProjectCopies.Name, owners + "," + ProjectArtifacts.Name, true},
				}
				if !slices.Equal(records, want) {
					t.Errorf("records %+v, want %+v", records, want)
				}
			})
		}
	}
}

// A try of keys that took none answers no row, so it observes no wait, starts no hold and records
// nothing, as the registry's batched owner try that took no key does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyTryThatTookNoKeyObservesNothing(t *testing.T) {
	pool := testPool(t, true)
	for _, keyed := range []bool{false, true} {
		name := "the registry's batched owner try"
		if keyed {
			name = "a try of keys"
		}
		t.Run(name, func(t *testing.T) {
			r := instrumented(t, pool)
			dir := recordInto(t)
			holder, tx := r.tx(), r.tx()
			r.holdLock(holder, OwnerWrite("issue:NONE-1"))
			owner := OwnerLocks(Tried, []string{"issue:NONE-1"})
			if keyed {
				if granted := r.keys(tx, TryKeys(Exclusive, owner.Keys()...)).Granted(); len(granted) != 0 {
					t.Fatalf("the try took %v, a key another transaction holds", granted)
				}
			} else {
				batch := &pgx.Batch{}
				var locks Batch
				item := locks.Queue(batch, owner)
				results := locks.Send(r.ctx, tx, batch)
				rows, err := item.Query(results)
				must(t, err)
				for rows.Next() {
					t.Error("the owner try took a key another transaction holds")
				}
				must(t, rows.Err())
				must(t, results.Close())
			}
			must(t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 0, 0)
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// A statement over keys whose batch's context ends before it answers observes no wait, starts no
// hold, adds no take to the recorder, and counts one cancellation, labelled by its row's name alone:
// a wait that its batch never ran, behind a statement of the batch that waits for another lock,
// and a wait that waits for its own key's holder.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestACancelledKeyStatementIsCountedNotTimed(t *testing.T) {
	pool := testPool(t, false)
	keys := LockSpecTerms("CANCEL").Keys()
	for _, c := range []struct {
		name   string
		hold   string
		before bool
	}{
		{"a statement its batch never ran", "select pg_advisory_xact_lock(7303)", true},
		{"a statement that waits", "select pg_advisory_xact_lock(" + keys[0].SQL + ")", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := instrumented(t, pool)
			dir := recordInto(t)
			holder, waiter := r.tx(), r.tx()
			args := keys[0].Args
			if c.before {
				args = nil
			}
			r.sql(holder, c.hold, args...)
			answered, cancel := r.aside(func(ctx context.Context) error {
				var locks Batch
				batch := &pgx.Batch{}
				if c.before {
					batch.Queue(c.hold)
				}
				locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
				return locks.Send(ctx, waiter, batch).Close()
			})
			awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
			cancel()
			if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
			}
			must(t, holder.Commit(r.ctx))
			r.counts(&SpecTerms, 0, 0)
			r.cancelledOnce(&SpecTerms)
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// On a connection without the registry's tracer a statement over keys observes its wait and starts
// no hold and no record, as the registry's own take there does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyStatementOnAConnectionWithoutTheTracerTimesItsWaitAlone(t *testing.T) {
	pool := testPool(t, false)
	r := instrumented(t, pool)
	dir := recordInto(t)
	config := pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(r.ctx, config)
	must(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.Begin(r.ctx)
	must(t, err)
	if got := r.keys(tx, WaitKeys(LockSpecTerms("ACME-1").Keys(), []Mode{Exclusive})).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("the wait was granted %v, want [0]", got)
	}
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 1, 0)
	if got := r.records(dir); len(got) != 0 {
		t.Errorf("records %+v, want none", got)
	}
}

// A statement over keys in a part that also holds a take of the registry's reads its clocks
// against the part's own T0 and S, as the take does, and each is held and recorded as a take of its
// own. In one batch, opened by a text begin, a take of project-artifacts, then a wait for a
// spec-terms key that another session lets go 2 s after the wait queued behind it, then two seconds
// of pg_sleep, then the commit: the take and the wait each observe one wait and one hold, the
// wait's wait and hold each at least 2 s and under 3 s, and the recorder writes the take's line and
// then the wait's, beside the take.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches, and holds its wait and its hold under 3 s of real time.
func TestAStatementOverKeysBesideATakeReadsThePartsClocks(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	holder, waiter := r.tx(), r.conn()
	keys := LockSpecTerms("BESIDE").Keys()
	r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		locks.Queue(batch, TakeOf(&ProjectArtifacts, Exclusive, Transaction, "BESIDE"))
		locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(2 * time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its key was let go", answered))
	r.counts(&ProjectArtifacts, 1, 1)
	r.counts(&SpecTerms, 1, 1)
	r.observed(&SpecTerms, waitMetric, 2*time.Second, 3*time.Second)
	r.observed(&SpecTerms, holdMetric, 2*time.Second, 3*time.Second)
	want := []recordLine{{ProjectArtifacts.Name, "", false}, {SpecTerms.Name, ProjectArtifacts.Name, false}}
	if got := r.records(dir); !slices.Equal(got, want) {
		t.Errorf("records %+v, want %+v", got, want)
	}
}

// A statement over keys in a later part of a batch counts as cancelled where the context of an
// earlier part ends. A batch sent in two parts through one Batch, as store's SendBatch sends one,
// whose first part waits behind another transaction's lock until its context ends, never sends its
// second part, which holds the statement: the statement observes no wait, starts no hold, adds no
// take to the recorder, and counts one cancellation.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysInALaterPartCountsAsCancelled(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	holder, waiter := r.tx(), r.tx()
	const hold = "select pg_advisory_xact_lock(7303)"
	r.sql(holder, hold)
	answered, cancel := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(hold)
		locks.QueueKeys(batch, WaitKeys(LockSpecTerms("LATER").Keys(), []Mode{Exclusive}))
		for _, part := range [][]*pgx.QueuedQuery{batch.QueuedQueries[:1], batch.QueuedQueries[1:]} {
			if err := locks.Send(ctx, waiter, &pgx.Batch{QueuedQueries: part}).Close(); err != nil {
				return err
			}
		}
		return nil
	})
	awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
	cancel()
	if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
	}
	must(t, holder.Commit(r.ctx))
	r.counts(&SpecTerms, 0, 0)
	r.cancelledOnce(&SpecTerms)
	if got := r.records(dir); len(got) != 0 {
		t.Errorf("records %+v, want none", got)
	}
}

// Two statements over keys in one pgx batch are both timed: the second shares the write clock that
// the first armed for the batch. A wait of spec-terms and a wait of person-marks, sent in one batch,
// each observe one wait and, at the commit, one hold.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestTwoStatementsOverKeysInOneBatchAreBothTimed(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	var locks Batch
	batch := &pgx.Batch{}
	locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BOTH").Keys(), []Mode{Exclusive}))
	locks.QueueKeys(batch, WaitKeys(LockPersonMarks("alice", Exclusive).Keys(), []Mode{Exclusive}))
	must(t, locks.Send(r.ctx, tx, batch).Close())
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 1, 1)
	r.counts(&PersonMarks, 1, 1)
}

// A wait for keys is timed to its last grant, and the hold of its keys starts there. In one batch,
// opened by a text begin, a wait for two spec-terms keys, the second in the order of their numbers
// held by another session that lets it go 2 s after the wait queued behind it, then two seconds of
// pg_sleep, then the commit: the wait is at least 2 s and under 3 s, and the hold, to the commit,
// at least 2 s and under 3 s. Timed to its first grant, the wait would be about 0 and the hold
// about 4 s.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes, and holds its wait and its hold under 3 s of real time.
func TestAKeyWaitIsTimedToItsLastGrant(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	holder, waiter := r.tx(), r.conn()
	keys, _ := keysByNumber(t, holder, append(LockSpecTerms("FIRST").Keys(), LockSpecTerms("LAST").Keys()...))
	r.sql(holder, "select pg_advisory_xact_lock("+keys[1].SQL+")", keys[1].Args...)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive, Exclusive}))
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(2 * time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its last key was let go", answered))
	r.counts(&SpecTerms, 1, 1)
	r.observed(&SpecTerms, waitMetric, 2*time.Second, 3*time.Second)
	r.observed(&SpecTerms, holdMetric, 2*time.Second, 3*time.Second)
}

// A try of one key waits from its statement's start to its grant, as the registry's batched try
// waits from the clock read just before it, and not from its first grant: its wait is more than 0.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestAOneKeyTryWaitsFromItsStatementsStart(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	if got := r.keys(tx, TryKeys(Exclusive, TryProjectCopies("START").Keys()...)).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("an uncontended try was granted %v, want [0]", got)
	}
	r.counts(&ProjectCopies, 1, 0)
	if _, seconds := r.samples(&ProjectCopies, waitMetric); seconds <= 0 {
		t.Errorf("the try's wait is %g s, want more than 0, from its statement's start to its grant", seconds)
	}
}

// A wait for keys that its bound cuts before its first row observes its wait, from the start of the
// write that carries it to its failure's arrival, as a take of the registry's that fails does: a
// wait for 300 000 keys, which Postgres sorts before it answers its first row, under a bound of
// 10 ms, which the probe before it answers well within, fails with its own SQLSTATE 57014 having
// answered no row, and its row observes one wait and no hold.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestAKeyWaitCutBeforeItsFirstRowObservesItsWait(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	keys := make([]TakeKey, 0, 300000)
	for i := range 300000 {
		keys = append(keys, LockSpecTerms(strconv.Itoa(i)).Keys()...)
	}
	var locks Batch
	batch := &pgx.Batch{}
	batch.Queue(SaveStatementTimeout)
	batch.Queue(`select pg_catalog.set_config('statement_timeout', '10', true)`)
	answer := locks.QueueKeys(batch, WaitKeys(keys, slices.Repeat([]Mode{Exclusive}, len(keys))))
	batch.Queue(RestoreStatementTimeout)
	if err := locks.Send(r.ctx, tx, batch).Close(); !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the batch answered %v, want SQLSTATE %s at the wait's bound of 10 ms", err, pgerrcode.QueryCanceled)
	}
	if !sqlstate.Read(answer.Err()).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the wait answered %v, want its own SQLSTATE %s, not the probe's", answer.Err(), pgerrcode.QueryCanceled)
	}
	if listed := answer.Listed(); len(listed) != 0 {
		t.Fatalf("the wait listed %d keys before its bound cut it, want none", len(listed))
	}
	must(t, tx.Rollback(r.ctx))
	r.counts(&SpecTerms, 1, 0)
}
