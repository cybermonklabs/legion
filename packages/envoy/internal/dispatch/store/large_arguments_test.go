package store

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	twoTexts     = "select length($1::text) + length($2::text) + $3::int"
	textAndArray = "select length($1::text) + cardinality($2::text[]) + $3::int"
)

func oneText(text string) any { return text }

func pointersToTexts(text string) any { return []*string{&text, nil} }

type largeArgumentRow struct {
	name      string
	statement string
	argument  func(text string) any
	last      any
	run       statementRun
	fails     bool
}

var largeArgumentRows = []largeArgumentRow{
	{name: "a string", statement: twoTexts, argument: oneText, last: 0, run: runAlone},
	{name: "a string before an argument that does not encode", statement: twoTexts, argument: oneText, last: struct{}{}, run: runAlone, fails: true},
	{name: "a slice of pointers to strings", statement: textAndArray, argument: pointersToTexts, last: 0, run: runAlone},
	{name: "a slice of pointers to strings, last in a batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInABatch},
	{name: "a slice of pointers to strings, last in a one-trip batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInOneTrip},
	{name: "a slice of pointers to strings, last in a transaction's one-trip batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInOneTripOfATransaction},
}

//nolint:paralleltest // it holds the process's live heap (liveHeap, runtime.ReadMemStats) to 2 MiB of growth, which the parallel tests' allocations would move.
func TestAReleasedConnectionKeepsNoLargeArguments(t *testing.T) {
	for _, row := range largeArgumentRows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			pool, err := openTestStore(t).Pool.healthPool()
			if err != nil {
				t.Fatalf("open the health probe's pool: %v", err)
			}
			if size := pool.Config().MaxConns; size != 1 {
				t.Fatalf("the health probe's pool holds %d connections, want the one this test reads", size)
			}
			if err := row.run(ctx, pool, row.statement, "a", row.argument("b"), 0); err != nil {
				t.Fatalf("run the statement with small arguments: %v", err)
			}
			made := pool.Stat().NewConnsCount()

			before := liveHeap()
			runWithLargeArgument(ctx, t, pool, row)
			after := liveHeap()

			if stat := pool.Stat(); stat.IdleConns() != 1 || stat.NewConnsCount() != made {
				t.Fatalf("after the release the pool holds %d idle connections and made %d new ones, want its one connection kept",
					stat.IdleConns(), stat.NewConnsCount()-made)
			}
			if grown := int64(after) - int64(before); grown > 2<<20 {
				t.Fatalf("the live heap is %.1f MiB above its level before the statement once its connection is back in the pool, want within 2 MiB",
					float64(grown)/(1<<20))
			}
		})
	}
}

//nolint:paralleltest // it captures the default logger used by argumentReleaser.
func TestAnAbortMarkedReleaseOverwritesNoLargeArguments(t *testing.T) {
	database := openTestStore(t)
	watch := database.Pool
	ctx := context.Background()
	gate, err := watch.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the large statement's gate: %v", err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock(7287001::bigint)`); err != nil {
		t.Fatalf("hold the large statement's gate: %v", err)
	}
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, nil, AbortedStatementBound)
	pool := abortPool(t, database, proxy.Carries(1))
	warmConnections(t, pool.pool, 1)
	before := pool.pool.Stat().NewConnsCount()
	logs := captureLogs(t)
	const marker = "abort with large arguments"
	var next uint32
	request := aborttest.Serve(t, func(ctx context.Context) error {
		conn, err := pool.pool.Acquire(ctx)
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "select length($1::text), pg_advisory_xact_lock(7287001::bigint) /* "+marker+" */",
			pgx.QueryExecModeExec, strings.Repeat("x", largeArgumentBytes+1))
		conn.Release()
		if err != nil {
			return err
		}
		return pool.pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&next)
	})
	backend := awaitRunning(t, watch, marker, true, 1, request)[0]
	request.End()
	held := testwait.Receive(t, "the large statement's held cancel", proxy.Held)
	if held.PID != backend {
		t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the large statement's gate: %v", err)
	}
	awaitIdle(t, watch, backend)
	proxy.Reset(t, held)
	if err := request.Answer(t, "the large statement's release"); err != nil {
		t.Fatalf("the statement or replacement acquire answered %v, want no error", err)
	}
	requireBackendGoneWithin(t, watch, backend, request.Ended(), AbortedStatementBound)
	if lines := logs.Lines("could not give back what its statements left"); lines != "" {
		t.Errorf("the abort-marked release logged a warning:\n%s", lines)
	}
	if next == backend {
		t.Errorf("the next acquire reused aborted backend %d", next)
	}
	if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
		t.Errorf("the pool dialed %d connections after the release, want 1", after-before)
	}
	requireDropped(t, pool, "system", droppedCancelUndelivered)
}

type statementRun func(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error

func runAlone(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	_, err := pool.Exec(ctx, statement, args...)
	return err
}

func lastInABatch(statement string, args []any) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue("select $1::int", 1)
	batch.Queue(statement, args...)
	return batch
}

func runInABatch(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	return pool.SendBatch(ctx, lastInABatch(statement, args)).Close()
}

func runInOneTrip(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	return NewPool(pool).SendBatchInOneTrip(ctx, lastInABatch(statement, args)).Close()
}

func runInOneTripOfATransaction(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	wrapped := NewPool(pool)
	tx, err := wrapped.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return wrapped.SendTxBatchInOneTrip(ctx, tx, lastInABatch(statement, args)).Close()
}

func runWithLargeArgument(ctx context.Context, t *testing.T, pool *pgxpool.Pool, row largeArgumentRow) {
	t.Helper()
	err := row.run(ctx, pool, row.statement, "a", row.argument(strings.Repeat("x", 8<<20)), row.last)
	if row.fails != (err != nil) {
		t.Fatalf("run the statement with an 8 MiB argument and %#v after it: %v", row.last, err)
	}
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// TestABeginAfterAPreparationLeftBehindKeepsItsConnection: an error, or an eviction from a full cache,
// leaves a statement's preparation at the server, and the connection's next use would close it on that
// request's context, where a client that leaves meanwhile costs the connection at BEGIN. The release
// closes it instead.
//
//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestABeginAfterAPreparationLeftBehindKeepsItsConnection(t *testing.T) {
	database := openTestStore(t)
	for _, row := range []struct {
		name   string
		cached int
		leave  func(t *testing.T, pool *Pool)
	}{
		{"a statement whose client left", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			const marker = "abort before a begin"
			request := aborttest.Serve(t, func(ctx context.Context) error {
				_, err := pool.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 30)
				return err
			})
			awaitRunning(t, database.Pool, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the dropped statement"); !cancelRequested(err) {
				t.Fatalf("the dropped statement answered %v, want the 57014 of a cancel request", err)
			}
		}},
		{"a statement whose client left inside a transaction", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			const marker = "abort in a transaction before a begin"
			request := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 30)
				return errors.Join(err, tx.Rollback(ctx))
			})
			awaitRunning(t, database.Pool, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the dropped transaction"); !cancelRequested(err) {
				t.Fatalf("the dropped transaction answered %v, want the 57014 of a cancel request", err)
			}
		}},
		{"a statement that failed", 512, func(t *testing.T, pool *Pool) {
			t.Helper()
			_, err := pool.Exec(context.Background(), "select 1 / $1::int", 0)
			if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != pgerrcode.DivisionByZero {
				t.Fatalf("the failing statement answered %v, want division_by_zero", err)
			}
		}},
		{"a new statement in a full cache", 1, func(t *testing.T, pool *Pool) {
			t.Helper()
			if _, err := pool.Exec(context.Background(), "select $1::int /* it evicts the first */", 1); err != nil {
				t.Fatalf("send the evicting statement: %v", err)
			}
		}},
		{"a batch's new statement in a full cache", 1, func(t *testing.T, pool *Pool) {
			t.Helper()
			var batch pgx.Batch
			batch.Queue("select $1::int /* it evicts the first from a batch */", 1)
			if err := pool.SendBatch(context.Background(), &batch).Close(); err != nil {
				t.Fatalf("send the evicting batch: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, hold := closeHoldingPool(t, database, row.cached)
			backend := backendRunning(t, pool.pool)
			before := pool.pool.Stat().NewConnsCount()
			row.leave(t, pool)

			hold.holding.Store(true)
			next := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := pool.Begin(ctx)
				hold.reached <- struct{}{}
				if err != nil {
					return err
				}
				<-ctx.Done()
				return tx.Rollback(ctx)
			})
			testwait.Receive(t, "the next request's begin, or a close of the preparation left behind before it", hold.reached)
			next.End()
			hold.letClose()
			if err := next.Answer(t, "the next request"); err != nil {
				t.Errorf("the next request, whose client left once it had begun, answered %v, want its rollback", err)
			}
			if after := backendRunning(t, pool.pool); after != backend {
				t.Errorf("the statement after it ran on backend %d, want %d, the pool's one connection", after, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the begin, want none", after-before)
			}
		})
	}
}

// TestAReleaseWhoseCloseIsNotAnsweredGivesItsConnectionUp: the release waits for the server's answer no
// longer than AbortedStatementBound, and the pool then takes another connection.
//
//nolint:paralleltest // it captures the default logger used by argumentReleaser.
func TestAReleaseWhoseCloseIsNotAnsweredGivesItsConnectionUp(t *testing.T) {
	pool, losing := closeLosingPool(t, openTestStore(t), 512)
	backend := backendRunning(t, pool.pool)
	logs := captureLogs(t)
	losing.Store(true)
	started := time.Now()
	if _, err := pool.Exec(context.Background(), "select 1 / $1::int", 0); err == nil {
		t.Fatal("the division by zero answered no error")
	}
	if took := time.Since(started); took >= AbortedStatementBound+time.Second {
		t.Errorf("the release whose close the server never answered took %s, want it within the %s bound", took, AbortedStatementBound)
	}
	losing.Store(false)
	if next := backendRunning(t, pool.pool); next == backend {
		t.Errorf("the next statement ran on backend %d, whose connection still owes an answer", next)
	}
	if lines := logs.Lines("could not give back what its statements left"); lines == "" {
		t.Error("the release that closed its connection logged no warning")
	}
}

// TestAHealthProbeThatFailedDoesNotWaitAtItsRelease: the probe has a bound of its own, and the server's
// answer to a close would come on top of it.
func TestAHealthProbeThatFailedDoesNotWaitAtItsRelease(t *testing.T) {
	t.Parallel()
	pool, losing := closeLosingPool(t, openTestStore(t), 512)
	health, err := pool.healthPool()
	if err != nil {
		t.Fatalf("open the health probe's pool: %v", err)
	}
	losing.Store(true)
	started := time.Now()
	if _, err := health.Exec(context.Background(), "select 1 / $1::int", 0); err == nil {
		t.Fatal("the division by zero answered no error")
	}
	if took := time.Since(started); took >= AbortedStatementBound {
		t.Errorf("the failed probe took %s, so its release waited for the answer to a close", took)
	}
}

func closeLosingPool(t *testing.T, database *Store, cached int) (*Pool, *atomic.Bool) {
	t.Helper()
	losing := new(atomic.Bool)
	return oneObservedConnection(t, database, cached, func(conn net.Conn) net.Conn {
		return &statementCloseLoss{Conn: conn, losing: losing}
	}), losing
}

func oneObservedConnection(t *testing.T, database *Store, cached int, observe func(net.Conn) net.Conn) *Pool {
	t.Helper()
	return abortPool(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.ConnConfig.StatementCacheCapacity = cached
		dial := testdb.PlaintextObserverDial(&config.ConnConfig.Config)
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if socket, ok := conn.(*pooledSocket); ok {
				socket.Conn = observe(socket.Conn)
			}
			return conn, err
		}
	})
}

type statementCloseLoss struct {
	net.Conn
	losing *atomic.Bool
}

func (l *statementCloseLoss) Write(b []byte) (int, error) {
	if len(b) > 0 && b[0] == 'C' && l.losing.Load() {
		return len(b), nil
	}
	return l.Conn.Write(b)
}

// TestACommitAfterAnEvictionKeepsItsConnection: a statement of the transaction evicts another from the
// cache, and the client leaves while its preparation is closed just before the COMMIT. The transaction
// rolls back, and its connection stays, also where the cancel ends the close.
//
//nolint:paralleltest // the rollback must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestACommitAfterAnEvictionKeepsItsConnection(t *testing.T) {
	database := openTestStore(t)
	const evicting = "select $1::int /* it evicts the first inside a transaction */"
	transaction := func(ctx context.Context, pool *Pool) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, evicting, 1); err != nil {
			return errors.Join(err, tx.Rollback(ctx))
		}
		return tx.Commit(ctx)
	}
	for _, row := range []struct {
		name     string
		refusing bool
		requests bool
		commit   func(ctx context.Context, pool *Pool) error
	}{
		{"the server closes the preparation", false, false, transaction},
		{"the cancel ends the close", true, false, transaction},
		{"a request's statement in a transaction of its own", false, true, func(ctx context.Context, pool *Pool) error {
			_, err := pool.Exec(WithViewer(ctx, Viewer{}), evicting, pgx.QueryExecModeCacheStatement, 1)
			return err
		}},
		{"a snapshot's bare commit", false, false, func(ctx context.Context, pool *Pool) error {
			first := &pgx.Batch{}
			first.Queue(evicting, 1)
			snapshot, err := pool.ReadSnapshot(ctx, first)
			if err != nil {
				return err
			}
			defer snapshot.Rollback(ctx)
			return snapshot.Commit(ctx, &pgx.Batch{})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, hold := closeHoldingPool(t, database, 1)
			if row.requests {
				var err error
				if pool, err = OpenRequestPoolForTest(context.Background(), pool); err != nil {
					t.Fatalf("open the request pool of one connection: %v", err)
				}
			}
			backend := backendRunning(t, pool.pool)
			before := pool.pool.Stat().NewConnsCount()
			hold.refusing.Store(row.refusing)
			hold.holding.Store(true)
			request := aborttest.Serve(t, func(ctx context.Context) error { return row.commit(ctx, pool) })
			testwait.Receive(t, "the close of the evicted preparation before the commit", hold.reached)
			request.End()
			hold.letClose()
			if err := request.Answer(t, "the commit whose client left"); !CommitStoredNothing(err) || !errors.Is(err, context.Canceled) {
				t.Errorf("the commit whose client left before it was sent answered %v, want the context's error, as one of a commit not sent", err)
			}
			if next := backendRunning(t, pool.pool); next != backend {
				t.Errorf("the statement after it ran on backend %d, want %d, the pool's one connection", next, backend)
			}
			if after := pool.pool.Stat().NewConnsCount(); after != before {
				t.Errorf("the pool dialed %d connections after the commit, want none", after-before)
			}
		})
	}
}

// TestACommitWhoseCloseIsNotAnsweredEndsAtItsDeadline: the clear before a COMMIT runs no longer than
// its caller may, and answers the caller's own end, by which a route tells a write stopped at its bound.
//
//nolint:paralleltest // its deadline also covers the begin and a statement, which the parallel tests' load could outlast.
func TestACommitWhoseCloseIsNotAnsweredEndsAtItsDeadline(t *testing.T) {
	pool, losing := closeLosingPool(t, openTestStore(t), 1)
	if _, err := pool.Exec(context.Background(), "select $1::int /* the first in the cache */", 1); err != nil {
		t.Fatalf("send the first statement: %v", err)
	}
	const allowed = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), allowed)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "select $1::int /* it evicts the first before a deadline */", 1); err != nil {
		t.Fatalf("send the evicting statement: %v", err)
	}
	losing.Store(true)
	started := time.Now()
	if err := tx.Commit(ctx); !CommitStoredNothing(err) || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
		t.Errorf("the commit answered %v with its context at %v, want the context's deadline, as one of a commit not sent", err, ctx.Err())
	}
	if took := time.Since(started); took >= AbortedStatementBound {
		t.Errorf("the commit took %s, want it to end with its context, which allowed %s in all", took, allowed)
	}
}

func TestASecondCommitLeavesTheConnectionToItsNextCaller(t *testing.T) {
	t.Parallel()
	pool, _ := closeHoldingPool(t, openTestStore(t), 1)
	ctx := context.Background()
	first, err := pool.Begin(WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return nil }))
	if err != nil {
		t.Fatalf("begin the first transaction: %v", err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first transaction: %v", err)
	}
	next, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the next caller's transaction: %v", err)
	}
	if _, err := next.Exec(ctx, "select $1::int /* it evicts the first for the next caller */", 1); err != nil {
		t.Fatalf("leave a preparation behind on the next caller's connection: %v", err)
	}
	if err := first.Commit(ctx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("a second commit of the first transaction answered %v, want %v", err, pgx.ErrTxClosed)
	}
	if left := leftBehindOn(pgxConnOf(next)); !left.preparation {
		t.Error("the second commit cleared the connection inside the next caller's transaction")
	}
	if err := next.Commit(ctx); err != nil {
		t.Errorf("the next caller's commit answered %v", err)
	}
}

type closeHold struct {
	holding  atomic.Bool
	refusing atomic.Bool
	reached  chan struct{}
	letClose func()
}

func closeHoldingPool(t *testing.T, database *Store, cached int) (*Pool, *closeHold) {
	t.Helper()
	let := make(chan struct{})
	hold := &closeHold{reached: make(chan struct{}, 2), letClose: sync.OnceFunc(func() { close(let) })}
	t.Cleanup(hold.letClose)
	pool := oneObservedConnection(t, database, cached, func(conn net.Conn) net.Conn {
		return &statementCloseHold{Conn: conn, hold: hold, let: let}
	})
	if _, err := pool.Exec(context.Background(), "select $1::int /* the first in the cache */", 1); err != nil {
		t.Fatalf("send the first statement: %v", err)
	}
	return pool, hold
}

type statementCloseHold struct {
	net.Conn
	hold    *closeHold
	let     <-chan struct{}
	refused atomic.Bool
}

func (h *statementCloseHold) Write(b []byte) (int, error) {
	if len(b) == 0 || b[0] != 'C' || !h.hold.holding.CompareAndSwap(true, false) {
		return h.Conn.Write(b)
	}
	h.refused.Store(h.hold.refusing.Load())
	h.hold.reached <- struct{}{}
	if h.refused.Load() {
		return len(b), nil
	}
	<-h.let
	return h.Conn.Write(b)
}

func (h *statementCloseHold) Read(b []byte) (int, error) {
	if !h.refused.CompareAndSwap(true, false) {
		return h.Conn.Read(b)
	}
	<-h.let
	refusal := &pgproto3.ErrorResponse{Severity: "ERROR", Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}
	answer, err := refusal.Encode(nil)
	if err == nil {
		answer, err = (&pgproto3.ReadyForQuery{TxStatus: 'E'}).Encode(answer)
	}
	return copy(b, answer), err
}
