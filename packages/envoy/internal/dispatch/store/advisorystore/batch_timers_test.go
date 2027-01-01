package advisorystore

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore/lockrecords"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func instrumented(t *testing.T, pool *pgxpool.Pool) timerTest {
	t.Helper()
	met := metrics.New()
	Instrument(met)
	t.Cleanup(func() { activeMetrics.Store(nil) })
	return timerTest{t, testwait.Context(t), pool, met}
}

func (r timerTest) holdLock(holder pgx.Tx, lock Take) {
	r.t.Helper()
	sql, args := lock.SQL()
	r.sql(holder, sql, args...)
}

func (r timerTest) pause(d time.Duration) {
	r.t.Helper()
	select {
	case <-time.After(d):
	case <-r.ctx.Done():
		r.t.Fatal(r.ctx.Err())
	}
}

func (r timerTest) aside(send func(context.Context) error) (<-chan error, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.ctx)
	answered, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		answered <- send(ctx)
	}()
	r.t.Cleanup(func() {
		cancel()
		<-done
	})
	return answered, cancel
}

func (r timerTest) observed(row *Row, metric string, low, high time.Duration) {
	r.t.Helper()
	count, seconds := r.samples(row, metric)
	if count != 1 || seconds < low.Seconds() || seconds >= high.Seconds() {
		r.t.Errorf("%s{lock=%q}: %d samples, %g s; want one, at least %v and under %v", metric, row.Name, count, seconds, low, high)
	}
}

func (r timerTest) cancelledOnce(row *Row) {
	r.t.Helper()
	var series []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(r.met.Text(cancelledMetric))), "\n") {
		if !strings.HasPrefix(line, "#") {
			series = append(series, line)
		}
	}
	if want := cancelledMetric + `{lock="` + row.Name + `"} 1`; len(series) != 1 || series[0] != want {
		r.t.Errorf("%s reads %q, want the one series %q", cancelledMetric, series, want)
	}
}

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

// A batched take's wait is its own statement's. In one batch, two seconds of pg_sleep run before
// the take, and another session lets the take's own lock go 1 s after the take queued behind it,
// once the sleep ended: the take's wait is at least 1 s and under 2 s. A wait timed from the
// batch's send would be about 3 s, and one from the arrival of the result before the take's, which
// arrives with it at the batch's end, about 0: each wrong value stands a second or more past its
// bound, so a starved machine's delay does not cross it.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes, and holds its take's wait to at least 1 s and under 2 s of real time.
func TestABatchedTakeWaitsOnlyForItsOwnStatement(t *testing.T) {
	r := instrumented(t, testPool(t, true))
	lock := LockIssueRank("OWN")
	holder, waiter := r.tx(), r.tx()
	r.holdLock(holder, lock)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`select pg_sleep(2)`)
		locks.Queue(batch, lock)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its take's lock was let go", answered))
	r.counts(&IssueRank, 1, 0)
	r.observed(&IssueRank, waitMetric, time.Second, 2*time.Second)
}

// A batched take's hold starts at its grant. In one batch, opened by a text begin, the take comes
// first, behind another session that holds its lock 2 s after the take queued, then two seconds of
// pg_sleep, then the commit: the take's wait is at least 2 s and under 3 s, and its hold, to the
// commit, at least 2 s and under 3 s. A wait timed to the batch's end would be about 4 s; a hold
// from the batch's send or from the take's statement's start about 4 s; and a hold from the take's
// result, which arrives at the batch's end, about 0.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes, and holds its take's wait and its hold under 3 s of real time.
func TestABatchedTakesHoldStartsAtItsGrant(t *testing.T) {
	r := instrumented(t, testPool(t, true))
	lock := LockIssueRank("GRANT")
	holder, waiter := r.tx(), r.conn()
	r.holdLock(holder, lock)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`begin`)
		locks.Queue(batch, lock)
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(2 * time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its take's lock was let go", answered))
	r.counts(&IssueRank, 1, 1)
	r.observed(&IssueRank, waitMetric, 2*time.Second, 3*time.Second)
	r.observed(&IssueRank, holdMetric, 2*time.Second, 3*time.Second)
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
		r.holdLock(holder, OwnerWrite("issue:NONE-1"))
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
		granted, err := LockMigration().PollTry(r.ctx, conn.Conn(), time.Now())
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
	items := make([]pgx.QueuedQuery, len(batch.QueuedQueries))
	copies := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(items))}
	for i, q := range batch.QueuedQueries {
		items[i] = pgx.QueuedQuery{SQL: q.SQL, Arguments: q.Arguments}
		if read := q.Fn; read != nil {
			items[i].Fn = func(results pgx.BatchResults) error { return read(copiedResults{results}) }
		}
		copies.QueuedQueries[i] = &items[i]
	}
	return copiedResults{s.q.SendBatch(ctx, copies)}
}

type copiedResults struct{ pgx.BatchResults }

func (r copiedResults) Query() (pgx.Rows, error) {
	rows, err := r.BatchResults.Query()
	if rows == nil {
		return nil, err
	}
	return copiedRows{rows}, err
}

func (r copiedResults) QueryRow() pgx.Row { return copiedRow{r.BatchResults.QueryRow()} }

type copiedRows struct{ pgx.Rows }

func (copiedRows) Conn() *pgx.Conn {
	panic("a sender that copies its batch, as store's transactions do, refuses Rows.Conn")
}

func (r copiedRows) Scan(dest ...any) error { return r.Rows.Scan(copiedDest(dest)...) }

type copiedRow struct{ row pgx.Row }

func (r copiedRow) Scan(dest ...any) error { return r.row.Scan(copiedDest(dest)...) }

type copiedScanner struct{ scanner pgx.RowScanner }

func (s copiedScanner) ScanRow(rows pgx.Rows) error { return s.scanner.ScanRow(copiedRows{rows}) }

func copiedDest(dest []any) []any {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return []any{copiedScanner{scanner}}
		}
	}
	return dest
}

// The store's pools send a batch as copies of its items, each callback handed results whose rows
// refuse Conn. Two takes of issue-rank with different keys, in one batch so sent, have the same
// text: they observe two waits and two holds, and the recorder writes the first as taken with
// nothing held and the second as taken behind the first.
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

// A sender that keeps Batch.Send's rule may send one batch of the registry's as several pgx batches
// on one transaction. A take whose statement runs in a later pgx batch is timed and recorded
// there. In the first case, the batch goes out as two pgx batches, a second apart: the first ends
// before the take of issue-rank, and the second runs that take, then a failing statement, which
// leaves the take of spec-terms behind it unrun until the rollback a second later. The issue-rank
// take waits under a second, and holds from its grant to the rollback, at least 1 s and under 2 s:
// a wait timed from the first pgx batch would be over a second, and a hold from it over 2 s. The
// spec-terms take observes no wait and no hold, and the recorder holds the issue-rank take alone.
// In the second, the second pgx batch's take waits behind another transaction's hold until its
// context is cancelled: as a take of a single pgx batch does, it observes no wait and no hold,
// adds no take to the recorder, and counts one cancellation.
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
		locks.Queue(batch, LockSpecTerms("SPLIT"))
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

// A take that is the first statement of its own pgx batch, behind a first pgx batch that read its
// start, holds nothing and observes no wait where that pgx batch never answers it: pgx does not send
// the pgx batch, or the connection ends before the take answers, though pgx reads it there, in
// QueryExecModeExec always and in pgx's default mode where the connection ends after the send, and
// answers it that failure. In pgx's default mode and in QueryExecModeExec, a sender cuts a part
// right before a try of project-copies prepared on its connection: where the part's context ended
// before the second pgx batch, the try's row observes no wait and no hold, counts one cancellation,
// and the recorder takes nothing; where the connection closed before the second pgx batch, and
// where another session ended the backend between the two, the row observes no wait and no hold,
// nothing counts as cancelled, and the recorder takes nothing, and where the backend ended, the
// batch answers its fatal failure (SQLSTATE 57P01). In pgx's default mode the backend's end is also
// run with pgx keeping the connection open on a fatal failure, as pgx does where a server
// translates "FATAL": the same holds. In QueryExecModeExec pgx hands the take no fatal failure that
// arrives before any result on an open connection: MultiResultReader.Close reads on to the
// connection's end, which replaces the failure, and closes it.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestATakeFirstInAPgxBatchThatNeverAnsweredItObservesNoWait(t *testing.T) {
	for _, c := range endedBatches(t) {
		t.Run(c.name(), func(t *testing.T) {
			r := instrumented(t, c.mode.pool)
			recorded := recordTakes(t)
			tx := r.tx()
			ctx, cancel := context.WithCancel(r.ctx)
			defer cancel()
			var locks Batch
			batch := &pgx.Batch{}
			locks.Queue(batch, TryProjectCopies("UNSENT"))
			r.prepare(tx, batch.QueuedQueries[0].SQL)
			sender := cutSender{q: tx, between: r.between(c.end, tx, cancel), cut: func(queued []*pgx.QueuedQuery) int {
				return slices.IndexFunc(queued, func(q *pgx.QueuedQuery) bool { return locks.takes[q] != nil })
			}}
			c.answered(t, locks.Send(ctx, sender, batch).Close())
			if c.end == contextEnds {
				must(t, tx.Rollback(r.ctx))
				r.cancelledOnce(&ProjectCopies)
			} else {
				r.cancelledNone()
			}
			r.counts(&ProjectCopies, 0, 0)
			if takes := recorded(); len(takes) != 0 {
				t.Errorf("the recorder took %v from a try pgx never sent, want nothing", takes)
			}
		})
	}
}

// A take that is the first statement of its own pgx batch and fails on the server, with its
// connection left open, keeps its own failure and its wait from its start to the failure's
// arrival. In pgx's default mode and in QueryExecModeExec, a sender cuts a part right before a wait
// for a spec-terms key that another transaction holds, behind its save and its lift, and the second
// pgx batch runs the wait under a lock_timeout of 300 ms: the batch answers its SQLSTATE 55P03, the
// row observes one wait of at least 300 ms and, at the rollback, no hold, nothing counts as
// cancelled, and the recorder takes nothing.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches, and holds its wait to at least 300 ms of real time.
func TestATakeFirstInAPgxBatchThatFailsOnTheServerKeepsItsWait(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			recorded := recordTakes(t)
			lock := LockSpecTerms("FAILS")
			holder, tx := r.tx(), r.tx()
			r.holdLock(holder, lock)
			r.sql(tx, `set local lock_timeout = '300ms'`)
			var locks Batch
			batch := &pgx.Batch{}
			locks.Queue(batch, lock)
			sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int {
				return slices.IndexFunc(queued, func(q *pgx.QueuedQuery) bool { return locks.takes[q] != nil })
			}}
			if err := locks.Send(r.ctx, sender, batch).Close(); !sqlstate.Read(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("the batch answered %v, want the wait's SQLSTATE %s", err, pgerrcode.LockNotAvailable)
			}
			r.observed(&SpecTerms, waitMetric, 300*time.Millisecond, time.Minute)
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 0)
			r.cancelledNone()
			if takes := recorded(); len(takes) != 0 {
				t.Errorf("the recorder took %v from a wait that failed, want nothing", takes)
			}
		})
	}
}

// A take that is the first statement of its own pgx batch and that a fatal failure of the server's
// ends while it waits, on a connection pgx keeps open, as pgx does where a server translates
// "FATAL", holds nothing and observes no wait. In pgx's default mode and in QueryExecModeExec, on a
// pool whose pgx keeps the connection open on every failure of the server's, a sender cuts a part
// right before a wait for a spec-terms key that another transaction holds, behind its save and its
// lift, and another session ends the waiting backend once the wait has queued behind the holder:
// the batch answers the backend's fatal failure (SQLSTATE 57P01), the row observes no wait and no
// hold, nothing counts as cancelled, and the recorder takes nothing.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestATakeFirstInAPgxBatchThatAFatalFailureEndsObservesNoWait(t *testing.T) {
	for _, mode := range execModes(t) {
		kept := keptOpen(t, mode)
		t.Run(kept.name, func(t *testing.T) {
			r := instrumented(t, kept.pool)
			recorded := recordTakes(t)
			lock := LockSpecTerms("ENDED")
			holder, tx := r.tx(), r.tx()
			r.holdLock(holder, lock)
			pid := tx.Conn().PgConn().PID()
			answered, _ := r.aside(func(ctx context.Context) error {
				var locks Batch
				batch := &pgx.Batch{}
				locks.Queue(batch, lock)
				sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int {
					return slices.IndexFunc(queued, func(q *pgx.QueuedQuery) bool { return locks.takes[q] != nil })
				}}
				return locks.Send(ctx, sender, batch).Close()
			})
			awaitQueuedBehind(t, holder, pid, answered)
			r.terminate(pid)
			if err := testwait.Receive(t, "the ended wait's batch to answer", answered); !sqlstate.Read(err).Is(pgerrcode.AdminShutdown) {
				t.Fatalf("the batch answered %v, want the ended backend's SQLSTATE %s", err, pgerrcode.AdminShutdown)
			}
			r.counts(&SpecTerms, 0, 0)
			r.cancelledNone()
			if takes := recorded(); len(takes) != 0 {
				t.Errorf("the recorder took %v from a wait that a fatal failure ended, want nothing", takes)
			}
		})
	}
}

type sendsNothing struct{ t *testing.T }

func (s sendsNothing) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	s.t.Fatal("Exec sent a try's statement")
	return pgconn.CommandTag{}, nil
}

func (s sendsNothing) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	s.t.Fatal("Exec sent a try's batch")
	return nil
}

// Exec refuses a try whose answer says whether it took its lock, since Exec drops that answer and
// a granted try's hold would go unrecorded, and it sends nothing.
func TestExecRefusesATryItCannotRead(t *testing.T) {
	t.Parallel()
	if _, err := TryBuildAnnounce().Exec(t.Context(), sendsNothing{t}); err == nil {
		t.Fatal("Exec took a scalar try, whose boolean it drops")
	}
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

type delayOneBatchRead struct {
	net.Conn
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
}

func (c *delayOneBatchRead) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && c.armed.CompareAndSwap(true, false) {
		close(c.reached)
		<-c.release
	}
	return n, err
}

// Preparing a cold batch - the round trips in which a take that waits has its statements prepared
// under its lift, and pgx's own round trip that prepares the rest - happens before the server takes
// its locks. Neither may enter a take's hold timer, even though pgx calls TraceBatchStart and the
// part arms its clock before either.
//
//nolint:paralleltest // it installs the process's lock timers and measures an injected network delay.
func TestABatchedHoldExcludesItsPreparationRoundTrip(t *testing.T) {
	pool := testPool(t, false)
	r := instrumented(t, pool)
	config := pool.Config().ConnConfig.Copy()
	config.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	config.StatementCacheCapacity = 64
	dial := config.DialFunc
	var wire *delayOneBatchRead
	const delay = 2 * time.Second
	config.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		wire = &delayOneBatchRead{Conn: conn, reached: make(chan struct{}), release: make(chan struct{})}
		return wire, nil
	}
	conn, err := pgx.ConnectConfig(r.ctx, config)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	const delayWhy = "the delay is the measure the hold is read against: no state of the connection or of the registry marks its end, synctest.Wait does not reach a Postgres connection, and the one later action, letting the response through, is what ends it, so the response is held for the span first"
	send := func(cold bool) (held, serverSpan time.Duration) {
		t.Helper()
		holds, before := r.samples(&IssueRank, holdMetric)
		var from, to time.Time
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		var locks Batch
		locks.Queue(batch, LockIssueRank("PREPARATION"))
		batch.Queue(`select clock_timestamp()`).QueryRow(func(row pgx.Row) error { return row.Scan(&from) })
		batch.Queue(`select pg_sleep(0.02)`)
		batch.Queue(`select clock_timestamp()`).QueryRow(func(row pgx.Row) error { return row.Scan(&to) })
		batch.Queue(`commit`)
		if !cold {
			must(t, locks.Send(r.ctx, conn, batch).Close())
		} else {
			release := sync.OnceFunc(func() { close(wire.release) })
			t.Cleanup(release)
			sent := make(chan error, 1)
			go func() { sent <- locks.Send(r.ctx, conn, batch).Close() }()
			reached := testwait.Until(t, "the cold batch to read a response through the delayed connection, or to end", func() (bool, bool) {
				select {
				case <-wire.reached:
					return true, true
				default:
					return false, len(sent) == 1
				}
			})
			if !reached {
				must(t, <-sent)
				t.Fatal("the cold batch read no response through the delayed connection")
			}
			testwait.Span(t, delay, delayWhy)
			release()
			must(t, testwait.Receive(t, "the cold batch to end once its delayed response was let through", sent))
		}
		holdsAfter, after := r.samples(&IssueRank, holdMetric)
		if holdsAfter != holds+1 {
			t.Fatalf("the %s batch observed %d holds of %s, want one", map[bool]string{true: "cold", false: "warm"}[cold], holdsAfter-holds, IssueRank.Name)
		}
		return time.Duration((after - before) * float64(time.Second)), to.Sub(from)
	}
	wire.armed.Store(true)
	cold, coldServer := send(true)
	warm, warmServer := send(false)
	t.Logf("preparation-response delay %v; cold hold %v, server span %v; warm hold %v, server span %v",
		delay, cold, coldServer, warm, warmServer)
	if cold-warm >= delay/2 {
		t.Errorf("the cold batch's hold includes its preparation round trip: cold %v, warm %v, injected delay %v",
			cold, warm, delay)
	}
}

type failingTakeScanner struct{ err error }

func (s failingTakeScanner) ScanRow(pgx.Rows) error { return s.err }

// A take's rows keep pgx's scan-error contract: a failed RowScanner closes the result, retains
// its error and frees the connection for the next statement without an explicit Close.
//
//nolint:paralleltest // each case installs the process's lock timers.
func TestAScalarTryRowScannerFailureEndsItsRows(t *testing.T) {
	pool := testPool(t, false)
	for _, throughTake := range []bool{false, true} {
		name := "pgx control"
		if throughTake {
			name = "scalar take"
		}
		t.Run(name, func(t *testing.T) {
			r := instrumented(t, pool)
			tx := r.tx()
			take := TryBuildAnnounce()
			var rows pgx.Rows
			var err error
			if throughTake {
				rows, err = take.Query(r.ctx, tx)
			} else {
				sql, args := take.SQL()
				rows, err = tx.Query(r.ctx, sql, args...)
			}
			must(t, err)
			t.Cleanup(rows.Close)
			if !rows.Next() {
				t.Fatalf("the uncontended scalar try answered no row: %v", rows.Err())
			}
			scanErr := errors.New("the caller's row scanner refused the row")
			if err := rows.Scan(failingTakeScanner{scanErr}); !errors.Is(err, scanErr) {
				t.Fatalf("Scan returned %v, want the scanner's error %v", err, scanErr)
			}
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Rows.Err returned %v after Scan failed, want %v", err, scanErr)
			}
			var answer int
			if err := tx.QueryRow(r.ctx, `select 42`).Scan(&answer); err != nil || answer != 42 {
				t.Errorf("the next statement answered %d, %v without explicit rows.Close; want 42, nil", answer, err)
			}
			rows.Close()
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Rows.Err returned %v after Close, want the retained scanner error %v", err, scanErr)
			}
		})
	}
}
