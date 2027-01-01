//go:build testhooks

package advisorystore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore/lockrecords"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func recordTakes(t *testing.T) func() []Taken {
	t.Helper()
	dir := recordInto(t)
	return func() []Taken {
		t.Helper()
		records, _, err := lockrecords.Read[Record](dir)
		must(t, err)
		var takes []Taken
		for _, record := range records {
			takes = append(takes, record.Takes...)
		}
		return takes
	}
}

// A take that failed, a try that answered false and a polled try that answered false start no
// hold and add no take to the recorder. A batched take that waits 0.3 s behind another session and
// fails with SQLSTATE 57014, behind two seconds of pg_sleep in its batch, waits from its start to
// its failure's arrival, at least 0.3 s and under 1.3 s, not from the batch's send, about 2.3 s;
// the statement after it never runs. A granted take behind two seconds of pg_sleep, whose batch's
// later statement fails a second after it, holds from its grant to the rollback, at least 1 s and
// under 2 s, not from its result's arrival, about 0, nor from the batch's send, about 3 s. A
// batched scalar try that answers false observes one wait, and a batched owner try that took no key
// observes none.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches, and two cases hold a wait under 1.3 s or a hold under 2 s of real time.
func TestAFailedOrRefusedTakeRecordsNoHold(t *testing.T) {
	pool := testPool(t, true)
	t.Run("a take that fails waits from its start to its failure", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		lock := LockIssueRank("FAILS")
		holder, waiter := r.tx(), r.tx()
		r.holdLock(holder, lock)
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`select set_config('statement_timeout', '300', true)`)
		locks.Queue(batch, lock)
		ran := false
		batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error { ran = true; return nil })
		err := locks.Send(r.ctx, waiter, batch).Close()
		if !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the batch answered %v, want SQLSTATE %s at its take's bound of 300 ms", err, pgerrcode.QueryCanceled)
		}
		if ran {
			t.Error("the statement after the failed take ran")
		}
		must(t, waiter.Rollback(r.ctx))
		r.counts(&IssueRank, 1, 0)
		r.observed(&IssueRank, waitMetric, 300*time.Millisecond, 1300*time.Millisecond)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from a take that failed, want nothing", takes)
		}
	})
	t.Run("a granted take holds from its grant when a later statement fails", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		tx := r.tx()
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`select pg_sleep(2)`)
		locks.Queue(batch, LockIssueRank("LATER"))
		batch.Queue(`select pg_sleep(1)`)
		batch.Queue(`select 1/0`)
		err := locks.Send(r.ctx, tx, batch).Close()
		if !sqlstate.Read(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("the batch answered %v, want SQLSTATE %s from its last statement", err, pgerrcode.DivisionByZero)
		}
		r.counts(&IssueRank, 1, 0)
		must(t, tx.Rollback(r.ctx))
		r.counts(&IssueRank, 1, 1)
		r.observed(&IssueRank, holdMetric, time.Second, 2*time.Second)
		if takes := recorded(); len(takes) != 1 || takes[0].Class != IssueRank.Name {
			t.Errorf("the recorder took %v, want the granted take of %s alone", takes, IssueRank.Name)
		}
	})
	t.Run("a batched scalar try that answers false observes one wait", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		holder, tx := r.tx(), r.tx()
		r.sql(holder, `select pg_advisory_xact_lock($1)`, BuildAnnounceKey)
		batch := &pgx.Batch{}
		var locks Batch
		item := locks.Queue(batch, TryBuildAnnounce())
		results := locks.Send(r.ctx, tx, batch)
		granted, err := item.Try(results)
		must(t, err)
		must(t, results.Close())
		if granted {
			t.Fatal("a try granted a key another transaction holds")
		}
		r.counts(&BuildAnnounce, 1, 0)
		must(t, tx.Commit(r.ctx))
		r.counts(&BuildAnnounce, 1, 0)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from a try that answered false, want nothing", takes)
		}
	})
	t.Run("a batched owner try that takes no key observes no wait", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		holder, tx := r.tx(), r.tx()
		r.holdLock(holder, ownerWrite(&OwnerIssue, "issue:NONE-1"))
		batch := &pgx.Batch{}
		var locks Batch
		item := locks.Queue(batch, OwnerLocks(Tried, []string{"issue:NONE-1"}))
		results := locks.Send(r.ctx, tx, batch)
		rows, err := item.Query(results)
		must(t, err)
		taken := 0
		for rows.Next() {
			taken++
		}
		must(t, rows.Err())
		must(t, results.Close())
		if taken != 0 {
			t.Fatalf("the owner try took %d keys another transaction holds", taken)
		}
		r.counts(&OwnerIssue, 0, 0)
		must(t, tx.Commit(r.ctx))
		r.counts(&OwnerIssue, 0, 0)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from an owner try that took no key, want nothing", takes)
		}
	})
	t.Run("a polled try that answers false records nothing", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		holder, conn := r.tx(), r.conn()
		r.sql(holder, `select pg_advisory_xact_lock($1)`, MigrationKey)
		granted, err := take(&Migration, Tried, Session, "", MigrationKey).PollTry(r.ctx, conn.Conn(), time.Now())
		must(t, err)
		if granted {
			t.Fatal("a polled try granted a key another transaction holds")
		}
		r.counts(&Migration, 0, 0)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from a polled try that answered false, want nothing", takes)
		}
	})
}

// TestATakeAfterAFailedCallbackIsStillTimed checks a callback that fully reads an empty
// result and returns pgx.ErrNoRows. A later waiting take and a granted scalar try each
// observe one wait and, at rollback, one hold, and add their take to the recorder. The batch
// answers pgx.ErrNoRows and does not run the caller's callback after the take.
//
//nolint:paralleltest // each row installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestATakeAfterAFailedCallbackIsStillTimed(t *testing.T) {
	pool := testPool(t, true)
	for _, tc := range []struct {
		name string
		take Take
		row  *Row
	}{
		{"a take that waits", LockIssueRank("AFTER"), &IssueRank},
		{"a scalar try", TryBuildAnnounce(), &BuildAnnounce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := instrumented(t, pool)
			recorded := recordTakes(t)
			tx := r.tx()
			batch := &pgx.Batch{}
			var locks Batch
			batch.Queue(`select 1 where false`).QueryRow(func(row pgx.Row) error {
				var one int
				return row.Scan(&one)
			})
			locks.Queue(batch, tc.take)
			ran := false
			batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error { ran = true; return nil })
			if err := locks.Send(r.ctx, tx, batch).Close(); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the batch answered %v, want its failed callback's %v", err, pgx.ErrNoRows)
			}
			if ran {
				t.Error("a callback of the caller's after the failed one ran")
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(tc.row, 1, 1)
			if takes := recorded(); len(takes) != 1 || takes[0].Class != tc.row.Name {
				t.Errorf("the recorder took %v, want the take of %s alone", takes, tc.row.Name)
			}
		})
	}
}

// A batched take whose context is cancelled while the take waits for its own lock reads no answer:
// pgx closes the connection, so no clock of the server's arrives. Behind a statement delayed before
// it, the take is seen waiting behind its lock's holder by its own backend, and its context is then
// cancelled: it observes no wait, starts no hold, adds no take to the recorder, and counts one
// cancellation, labelled by its row's name alone.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestACancelledBatchedTakeIsCountedNotTimed(t *testing.T) {
	r := instrumented(t, testPool(t, true))
	recorded := recordTakes(t)
	lock := LockIssueRank("CANCEL")
	holder, waiter := r.tx(), r.tx()
	r.holdLock(holder, lock)
	pid := waiter.Conn().PgConn().PID()
	answered, cancel := r.aside(func(ctx context.Context) error {
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`select pg_sleep(0.2)`)
		locks.Queue(batch, lock)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	cancel()
	if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
	}
	r.counts(&IssueRank, 0, 0)
	must(t, holder.Commit(r.ctx))
	r.counts(&IssueRank, 0, 0)
	r.cancelledOnce(&IssueRank)
	if takes := recorded(); len(takes) != 0 {
		t.Errorf("the recorder took %v from a cancelled take, want nothing", takes)
	}
}

type splitSender struct {
	t       *testing.T
	q       BatchSender
	after   *pgx.QueuedQuery
	between func()
}

func (s splitSender) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut := slices.Index(batch.QueuedQueries, s.after) + 1
	if cut == 0 {
		s.t.Fatal("the batch holds no statement to split it after")
	}
	rest := &pgx.Batch{QueuedQueries: batch.QueuedQueries[cut:]}
	return &splitResults{
		BatchResults: s.q.SendBatch(ctx, &pgx.Batch{QueuedQueries: batch.QueuedQueries[:cut:cut]}),
		next: func() pgx.BatchResults {
			s.between()
			return s.q.SendBatch(ctx, rest)
		},
	}
}

type splitResults struct {
	pgx.BatchResults
	next func() pgx.BatchResults
}

func (r *splitResults) Close() error {
	if err := r.BatchResults.Close(); err != nil || r.next == nil {
		return err
	}
	r.BatchResults, r.next = r.next(), nil
	return r.BatchResults.Close()
}

type copyingSender struct{ q BatchSender }

func (s copyingSender) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	copies := &pgx.Batch{}
	for _, q := range batch.QueuedQueries {
		item := *q
		copies.QueuedQueries = append(copies.QueuedQueries, &item)
	}
	return s.q.SendBatch(ctx, copies)
}

// The store's pools send a batch as copies of its items. Two takes of issue-rank with different
// keys, in one batch so sent, have the same text: they observe two waits and two holds, and the
// recorder writes the first as taken with nothing held and the second as taken behind the first.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestATakeThatItsSenderCopiesIsTimedAndRecorded(t *testing.T) {
	r := instrumented(t, testPool(t, true))
	dir := recordInto(t)
	tx := r.tx()
	batch := &pgx.Batch{}
	var locks Batch
	locks.Queue(batch, LockIssueRank("COPY-A"))
	batch.Queue(`select 1`)
	locks.Queue(batch, LockIssueRank("COPY-B"))
	must(t, locks.Send(r.ctx, copyingSender{tx}, batch).Close())
	must(t, tx.Rollback(r.ctx))
	r.counts(&IssueRank, 2, 2)
	records, _, err := lockrecords.Read[Record](dir)
	must(t, err)
	if len(records) != 2 || len(records[0].Takes) != 1 || len(records[0].Held) != 0 ||
		len(records[1].Takes) != 1 || records[1].Takes[0] == records[0].Takes[0] || !slices.Equal(records[1].Held, records[0].Takes) {
		t.Errorf("the recorder wrote %+v, want the take of %s at the first Queue, then the one at the second with the first held", records, IssueRank.Name)
	}
}

// A sender may send one batch of the registry's as several pgx batches. A take whose statement
// runs in a later pgx batch of its transaction is timed and recorded there, and a take whose
// transaction ends before its statement runs is not. In the first case, the batch goes out as two
// pgx batches on one transaction, a second apart: the first ends before the take of issue-rank,
// and the second runs that take, then a failing statement, which leaves the take of spec-terms
// behind it unrun until the rollback a second later. The issue-rank take waits under a second, and
// holds from its grant to the rollback, at least 1 s and under 2 s: a wait timed from the first
// pgx batch would be over a second, and a hold from it over 2 s. The spec-terms take observes no
// wait and no hold, and the recorder holds the issue-rank take alone. In the second case, the
// first pgx batch begins and commits a transaction, and the second runs a take outside it: that
// take observes no wait and no hold, and adds no take to the recorder. In the third, the second pgx
// batch's take waits behind another transaction's hold until its context is cancelled: as a take
// of a single pgx batch does, it observes no wait and no hold, adds no take to the recorder, and
// counts one cancellation.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches, and the first holds a wait under 1 s and a hold under 2 s of real time.
func TestATakeInALaterBatchOfItsTransactionIsTimed(t *testing.T) {
	pool := testPool(t, true)
	t.Run("a take that the second batch runs is timed and recorded, and one it never runs is not", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		tx := r.tx()
		batch := &pgx.Batch{}
		var locks Batch
		first := batch.Queue(`select 1`)
		locks.Queue(batch, LockIssueRank("SPLIT"))
		batch.Queue(`select 1/0`)
		locks.Queue(batch, TakeOf(&SpecTerms, Exclusive, Transaction, "SPLIT"))
		err := locks.Send(r.ctx, splitSender{t, tx, first, func() { r.pause(time.Second) }}, batch).Close()
		if !sqlstate.Read(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("the batch answered %v, want SQLSTATE %s from the statement between its takes", err, pgerrcode.DivisionByZero)
		}
		r.pause(time.Second)
		must(t, tx.Rollback(r.ctx))
		r.observed(&IssueRank, waitMetric, 0, time.Second)
		r.observed(&IssueRank, holdMetric, time.Second, 2*time.Second)
		r.counts(&SpecTerms, 0, 0)
		if takes := recorded(); len(takes) != 1 || takes[0].Class != IssueRank.Name {
			t.Errorf("the recorder took %v, want the take of %s alone", takes, IssueRank.Name)
		}
	})
	t.Run("a take whose transaction ends before its batch is not timed", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		conn := r.conn()
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`begin`)
		committed := batch.Queue(`commit`)
		locks.Queue(batch, LockIssueRank("COMMITTED"))
		must(t, locks.Send(r.ctx, splitSender{t, conn, committed, func() {}}, batch).Close())
		r.counts(&IssueRank, 0, 0)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from a take whose transaction ended before it ran, want nothing", takes)
		}
	})
	t.Run("a take that the second batch runs is counted, not timed, when its context ends", func(t *testing.T) {
		r := instrumented(t, pool)
		recorded := recordTakes(t)
		lock := LockIssueRank("SPLIT-CANCEL")
		holder, waiter := r.tx(), r.tx()
		r.holdLock(holder, lock)
		pid := waiter.Conn().PgConn().PID()
		answered, cancel := r.aside(func(ctx context.Context) error {
			batch := &pgx.Batch{}
			var locks Batch
			first := batch.Queue(`select 1`)
			locks.Queue(batch, lock)
			return locks.Send(ctx, splitSender{t, waiter, first, func() {}}, batch).Close()
		})
		awaitQueuedBehind(t, holder, pid, answered)
		cancel()
		if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
		}
		must(t, holder.Commit(r.ctx))
		r.counts(&IssueRank, 0, 0)
		r.cancelledOnce(&IssueRank)
		if takes := recorded(); len(takes) != 0 {
			t.Errorf("the recorder took %v from a cancelled take, want nothing", takes)
		}
	})
}

// A granted scalar try keeps its hold and recorder take when Track preserves a caller's
// callback, whether that callback scans the boolean or only consumes the command tag.
//
//nolint:paralleltest // each case installs the process's lock timers and recorder.
func TestATrackedScalarTryRecordsItsGrantedHold(t *testing.T) {
	pool := testPool(t, true)
	for _, callback := range []string{"QueryRow", "Query", "Exec"} {
		t.Run(callback, func(t *testing.T) {
			r := instrumented(t, pool)
			recorded := recordTakes(t)
			tx, observer := r.tx(), r.tx()
			lock := TryBuildAnnounce()
			sql, args := lock.Fragment()
			batch := &pgx.Batch{}
			query := batch.Queue(sql, args...)
			var granted bool
			switch callback {
			case "QueryRow":
				query.QueryRow(func(row pgx.Row) error { return row.Scan(&granted) })
			case "Query":
				query.Query(func(rows pgx.Rows) error {
					if !rows.Next() {
						return pgx.ErrNoRows
					}
					return rows.Scan(&granted)
				})
			case "Exec":
				query.Exec(func(pgconn.CommandTag) error { return nil })
			}
			var locks Batch
			locks.Track(query, lock)
			must(t, locks.Send(r.ctx, tx, batch).Close())
			if callback != "Exec" && !granted {
				t.Fatal("the callback read a refusal from an uncontended try")
			}
			var available bool
			must(t, observer.QueryRow(r.ctx, sql, args...).Scan(&available))
			if available {
				t.Fatal("another transaction took the key the tracked try granted")
			}
			r.counts(&BuildAnnounce, 1, 0)
			must(t, tx.Commit(r.ctx))
			r.counts(&BuildAnnounce, 1, 1)
			if takes := recorded(); len(takes) != 1 || takes[0].Class != BuildAnnounce.Name {
				t.Errorf("the recorder took %v, want the granted take of %s", takes, BuildAnnounce.Name)
			}
		})
	}
}
