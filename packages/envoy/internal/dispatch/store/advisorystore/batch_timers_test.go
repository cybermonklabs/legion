package advisorystore

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of a batched take's timing on the server's clock (Batch.Send). Each is serial: it
// installs the process's lock timers, and holds a lock for a span of real time that its bounds
// measure.

// instrumented is a timerTest on pool with the process's lock timers installed for t alone.
func instrumented(t *testing.T, pool *pgxpool.Pool) timerTest {
	t.Helper()
	met := metrics.New()
	Instrument(met)
	t.Cleanup(func() { activeMetrics.Store(nil) })
	return timerTest{t, testwait.Context(t), pool, met}
}

// holdLock takes lock in holder by hand, as another session that holds it does, outside the
// registry's timers.
func (r timerTest) holdLock(holder pgx.Tx, lock Take) {
	r.t.Helper()
	sql, args := lock.SQL()
	r.sql(holder, sql, args...)
}

// pause holds the test for d: the span a holder keeps its lock once its waiter queued behind it,
// which the timers measure.
func (r timerTest) pause(d time.Duration) {
	r.t.Helper()
	select {
	case <-time.After(d):
	case <-r.ctx.Done():
		r.t.Fatal(r.ctx.Err())
	}
}

// aside runs send on a goroutine of its own, on a context that the returned cancel ends, and
// answers its result. The test's cleanup cancels that context and waits for the goroutine.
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

// observed fails the test unless row's metric holds one observation, at least low and under high.
func (r timerTest) observed(row *Row, metric string, low, high time.Duration) {
	r.t.Helper()
	count, seconds := r.samples(row, metric)
	if count != 1 || seconds < low.Seconds() || seconds >= high.Seconds() {
		r.t.Errorf("%s{lock=%q}: %d samples, %g s; want one, at least %v and under %v", metric, row.Name, count, seconds, low, high)
	}
}

// recordTakes turns the recorder on, into a directory of t's own (recordInto), and answers what
// reads the takes recorded so far.
func recordTakes(t *testing.T) func() []Taken {
	t.Helper()
	dir := recordInto(t)
	return func() []Taken {
		t.Helper()
		records, _, err := ReadRecords(dir)
		must(t, err)
		var takes []Taken
		for _, record := range records {
			takes = append(takes, record.Takes...)
		}
		return takes
	}
}

// A batched take's wait is its own statement's. In one batch, a second of pg_sleep runs before the
// take, and another session lets the take's own lock go 0.3 s after the take queued behind it,
// once the sleep ended: the take's wait is at least 0.3 s and under 0.8 s. A wait timed from the
// batch's send would be about 1.3 s, and one from the arrival of the result before the take's,
// which arrives with it at the batch's end, about 0.
func TestABatchedTakeWaitsOnlyForItsOwnStatement(t *testing.T) {
	r := instrumented(t, testPool(t, true))
	lock := LockIssueRank("OWN")
	holder, waiter := r.tx(), r.tx()
	r.holdLock(holder, lock)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		batch := &pgx.Batch{}
		var locks Batch
		batch.Queue(`select pg_sleep(1)`)
		locks.Queue(batch, lock)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(300 * time.Millisecond)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its take's lock was let go", answered))
	r.counts(&IssueRank, 1, 0)
	r.observed(&IssueRank, waitMetric, 300*time.Millisecond, 800*time.Millisecond)
}

// A batched take's hold starts at its grant. In one batch, opened by a text begin, the take comes
// first, behind another session that holds its lock 0.5 s after the take queued, then a second of
// pg_sleep, then the commit: the take's wait is at least 0.5 s and under 0.9 s, and its hold, to
// the commit, at least 1 s and under 1.4 s. A wait timed to the batch's end would be about 1.5 s;
// a hold from the batch's send or from the take's statement's start about 1.5 s; and a hold from
// the take's result, which arrives at the batch's end, about 0.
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
		batch.Queue(`select pg_sleep(1)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(500 * time.Millisecond)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its take's lock was let go", answered))
	r.counts(&IssueRank, 1, 1)
	r.observed(&IssueRank, waitMetric, 500*time.Millisecond, 900*time.Millisecond)
	r.observed(&IssueRank, holdMetric, time.Second, 1400*time.Millisecond)
}

// A take that failed, a try that answered false and a polled try that answered false start no
// hold and add no take to the recorder. A batched take that waits 0.3 s behind another session and
// fails with SQLSTATE 57014, behind a second of pg_sleep in its batch, waits from its start to its
// failure's arrival, at least 0.3 s and under 0.8 s, not from the batch's send; the statement after
// it never runs. A granted take whose batch's later statement fails holds from its grant to the
// rollback, at least 1 s and under 1.4 s, not from its result's arrival. A batched scalar try that
// answers false observes one wait, and a batched owner try that took no key observes none.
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
		batch.Queue(`select pg_sleep(1)`)
		batch.Queue(`select set_config('statement_timeout', '300', true)`)
		locks.Queue(batch, lock)
		ran := false
		batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error { ran = true; return nil })
		err := locks.Send(r.ctx, waiter, batch).Close()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
			t.Fatalf("the batch answered %v, want SQLSTATE 57014 at its take's bound of 300 ms", err)
		}
		if ran {
			t.Error("the statement after the failed take ran")
		}
		must(t, waiter.Rollback(r.ctx))
		r.counts(&IssueRank, 1, 0)
		r.observed(&IssueRank, waitMetric, 300*time.Millisecond, 800*time.Millisecond)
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
		batch.Queue(`select pg_sleep(0.5)`)
		locks.Queue(batch, LockIssueRank("LATER"))
		batch.Queue(`select pg_sleep(1)`)
		batch.Queue(`select 1/0`)
		err := locks.Send(r.ctx, tx, batch).Close()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Fatalf("the batch answered %v, want SQLSTATE 22012 from its last statement", err)
		}
		r.counts(&IssueRank, 1, 0)
		must(t, tx.Rollback(r.ctx))
		r.counts(&IssueRank, 1, 1)
		r.observed(&IssueRank, holdMetric, time.Second, 1400*time.Millisecond)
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
		item := locks.Queue(batch, OwnerLocks(Tried, []string{"issue:NONE-1"}, 600, 3600))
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

// A batched take whose context is cancelled while the take waits for its own lock reads no answer:
// pgx closes the connection, so no clock of the server's arrives. Behind a statement delayed before
// it, the take is seen waiting behind its lock's holder by its own backend, and its context is then
// cancelled: it observes no wait, starts no hold, adds no take to the recorder, and counts one
// cancellation, labelled by its row's name alone.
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
	var series []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(r.met.Text(cancelledMetric))), "\n") {
		if !strings.HasPrefix(line, "#") {
			series = append(series, line)
		}
	}
	if want := cancelledMetric + `{lock="` + IssueRank.Name + `"} 1`; len(series) != 1 || series[0] != want {
		t.Errorf("%s reads %q, want the one series %q", cancelledMetric, series, want)
	}
	if takes := recorded(); len(takes) != 0 {
		t.Errorf("the recorder took %v from a cancelled take, want nothing", takes)
	}
}

// A granted scalar try keeps its hold and recorder take when Track preserves a caller's
// callback, whether that callback scans the boolean or only consumes the command tag.
func TestATrackedScalarTryRecordsItsGrantedHold(t *testing.T) {
	// Not parallel: each case installs the process's lock timers and recorder.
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

// delayOneBatchRead holds back one response on a real Postgres connection. Armed after Connect,
// its next response is the first of a cold batch's preparation, before the batch's statements run:
// the answer to the lift that its take that waits has its statements prepared under
// (liftedPrepare). The read closes reached once that response has arrived, and returns it once
// release is closed.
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
func TestABatchedHoldExcludesItsPreparationRoundTrip(t *testing.T) {
	// Not parallel: it installs the process's lock timers and measures an injected network delay.
	pool := testPool(t, false)
	r := instrumented(t, pool)
	config := pool.Config().ConnConfig.Copy()
	config.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	config.StatementCacheCapacity = 64
	dial := config.DialFunc
	var wire *delayOneBatchRead
	const delay = 400 * time.Millisecond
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
		_, before := r.samples(&IssueRank, holdMetric)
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
			// The batch goes out on a goroutine of its own, so the span that holds its response back
			// runs on the test's.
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
		_, after := r.samples(&IssueRank, holdMetric)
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
func TestAScalarTryRowScannerFailureEndsItsRows(t *testing.T) {
	// Not parallel: each case installs the process's lock timers.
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
