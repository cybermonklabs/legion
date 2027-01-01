package advisorystore

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	waitRoleDefault    = 200 * time.Millisecond
	waitPastTheDefault = 500 * time.Millisecond
	waitSpanWhy        = "no state shows whether the session's default statement_timeout will cut a take that queued behind the lock, since the waiter stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's release, ends the wait, so the holder keeps the lock past that default before it lets go"
)

func slowPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.RuntimeParams["statement_timeout"] = "200"
	slow, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(slow.Close)
	return slow
}

func statementTimeoutIn(t *testing.T, tx pgx.Tx) time.Duration {
	t.Helper()
	var ms int64
	must(t, tx.QueryRow(t.Context(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&ms))
	return time.Duration(ms) * time.Millisecond
}

func awaitQueuedBehind(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan error) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the wait answered %v before it queued behind the held lock", err)
		default:
		}
		var queued bool
		must(t, holder.QueryRow(reading, `
			select exists (select 1 from pg_locks where pid = $1 and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))
		`, pid).Scan(&queued))
		return queued, queued
	})
}

func takeOf(lock Take) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := lock.Exec(ctx, tx)
		return err
	}
}

// Every path a take that waits goes out by - Exec, Scan, Query of one kind, a batch of two kinds'
// owner takes with the read they guard after them, and a query tracked with a callback of its own
// as a write phase queues it (Track) - waits for its holder past the
// session's default statement_timeout and gives its transaction back the bound in force before:
// the statements Send adds around it lift the default for the take alone (lockwait.go). Each row
// holds the lock in one transaction, waits in another on slowPool, and lets the lock go
// waitPastTheDefault after the waiter queued behind it; the wait answers nil, and its transaction
// reads waitRoleDefault again. The batch row reads the bound inside its own batch, behind the
// takes, where the restore has already run.
//
//nolint:paralleltest // every statement of each row runs under a 200 ms default that the load of parallel tests could push a statement past.
func TestEveryTakeThatWaitsWaitsPastTheRolesDefault(t *testing.T) {
	slow := slowPool(t, testPool(t, true))
	for _, row := range []struct {
		name       string
		hold, wait func(context.Context, pgx.Tx) error
	}{
		{name: "Exec", hold: takeOf(LockIssueRank("WAIT")), wait: takeOf(LockIssueRank("WAIT"))},
		{name: "Scan", hold: takeOf(TakeOf(&SpecTerms, Exclusive, Transaction, "WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			return TakeOf(&SpecTerms, Exclusive, Transaction, "WAIT-1").Scan(ctx, tx, nil)
		}},
		{name: "Query of one kind", hold: takeOf(ownerWrite(&OwnerIssue, "issue:WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			rows, err := ownerLock(&OwnerIssue, Exclusive, "issue:WAIT-1").Query(ctx, tx)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			return rows.Err()
		}},
		{name: "a batch of two kinds and the read they guard", hold: takeOf(ownerWrite(&OwnerProject, "project:WAIT")), wait: func(ctx context.Context, tx pgx.Tx) error {
			batch := &pgx.Batch{}
			var locks Batch
			issue := locks.Queue(batch, ownerLock(&OwnerIssue, Exclusive, "issue:WAIT-1"))
			project := locks.Queue(batch, ownerLock(&OwnerProject, Exclusive, "project:WAIT"))
			batch.Queue(`select setting::bigint from pg_settings where name = 'statement_timeout'`)
			results := locks.Send(ctx, tx, batch)
			defer func() { _ = results.Close() }()
			for _, item := range []QueuedTake{issue, project} {
				rows, err := item.Query(results)
				if err != nil {
					return err
				}
				for rows.Next() {
				}
				if err := rows.Err(); err != nil {
					return err
				}
			}
			var ms int64
			if err := results.QueryRow().Scan(&ms); err != nil {
				return err
			}
			if got := time.Duration(ms) * time.Millisecond; got != waitRoleDefault {
				return errors.New("the read behind the takes ran under statement_timeout " + got.String() + ", not the bound in force before them")
			}
			return results.Close()
		}},
		{name: "a tracked query with its own callback", hold: takeOf(ownerWrite(&OwnerIssue, "issue:WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			owner := ownerWrite(&OwnerIssue, "issue:WAIT-1")
			sql, args := owner.SQL()
			batch := &pgx.Batch{}
			called := false
			q := batch.Queue(sql, args...)
			q.Exec(func(pgconn.CommandTag) error { called = true; return nil })
			var locks Batch
			locks.Track(q, owner)
			if err := locks.Send(ctx, tx, batch).Close(); err != nil {
				return err
			}
			if !called {
				return errors.New("the tracked query's own callback was not called")
			}
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			holder, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			must(t, row.hold(ctx, holder))
			waiter, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			if before := statementTimeoutIn(t, waiter); before != waitRoleDefault {
				t.Fatalf("the waiter starts at statement_timeout %s, want the session's default %s, or this test reads nothing", before, waitRoleDefault)
			}
			var pid uint32
			must(t, waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, waiter) }()
			awaitQueuedBehind(t, holder, pid, waited)
			testwait.Span(t, waitPastTheDefault, waitSpanWhy)
			must(t, holder.Commit(ctx))
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after waiting %s past the default of %s, want nil: a take that waits lifts the default", err, waitPastTheDefault, waitRoleDefault)
			}
			if after := statementTimeoutIn(t, waiter); after != waitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, waitRoleDefault)
			}
		})
	}
}

// A take that waits in a transaction that set a statement_timeout of its own keeps that bound: a
// wait on a held lock ends with SQLSTATE 57014 at it, through each path, which answers the failure
// as pgx answers a failed statement and leaves the connection free (the transaction rolls back at
// once); and a wait whose holder lets go inside the bound answers nil and gives the transaction
// back that bound. A take behind a statement that failed - its save and lift fail in an aborted
// transaction - answers that failure, times no wait and starts no hold: its attempt ends there
// (attempt.abandon), through Exec, Scan, Query and a batch's Close alike.
//
//nolint:paralleltest // it installs the process's lock timers and measures waits against 100 ms bounds.
func TestATakeThatWaitsKeepsATransactionsOwnBound(t *testing.T) {
	met := metrics.New()
	Instrument(met)
	t.Cleanup(func() { activeMetrics.Store(nil) })
	pool := testPool(t, true)
	slow := slowPool(t, pool)
	paths := []struct {
		name string
		wait func(key string) func(context.Context, pgx.Tx) error
	}{
		{name: "Exec", wait: func(key string) func(context.Context, pgx.Tx) error { return takeOf(LockIssueRank(key)) }},
		{name: "Scan", wait: func(key string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error { return LockIssueRank(key).Scan(ctx, tx, nil) }
		}},
		{name: "Query", wait: func(key string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				rows, err := LockIssueRank(key).Query(ctx, tx)
				if err != nil {
					return err
				}
				for rows.Next() {
				}
				return rows.Err()
			}
		}},
		{name: "a batch", wait: func(key string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				batch := &pgx.Batch{}
				var locks Batch
				locks.Queue(batch, LockIssueRank(key))
				return locks.Send(ctx, tx, batch).Close()
			}
		}},
	}
	for _, path := range paths {
		t.Run(path.name+" ends at the transaction's own bound", func(t *testing.T) {
			ctx := t.Context()
			holder, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			must(t, takeOf(LockIssueRank("BOUND"))(ctx, holder))
			waiter, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			_, err = waiter.Exec(ctx, `set local statement_timeout = 100`)
			must(t, err)
			err = path.wait("BOUND")(ctx, waiter)
			if !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the wait answered %v, want SQLSTATE %s at the transaction's own bound of 100 ms", err, pgerrcode.QueryCanceled)
			}
			must(t, waiter.Rollback(ctx))
		})
		t.Run(path.name+" keeps the transaction's own bound", func(t *testing.T) {
			ctx := t.Context()
			holder, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			must(t, takeOf(LockIssueRank("KEPT"))(ctx, holder))
			waiter, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			_, err = waiter.Exec(ctx, `set local statement_timeout = 60000`)
			must(t, err)
			var pid uint32
			must(t, waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
			waited := make(chan error, 1)
			go func() { waited <- path.wait("KEPT")(ctx, waiter) }()
			awaitQueuedBehind(t, holder, pid, waited)
			must(t, holder.Commit(ctx))
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v, want nil inside the transaction's own bound", err)
			}
			if after := statementTimeoutIn(t, waiter); after != time.Minute {
				t.Fatalf("statement_timeout = %s after the wait, want the transaction's own 1m0s back", after)
			}
		})
		t.Run(path.name+" behind a failed statement leaves no attempt open", func(t *testing.T) {
			ctx := t.Context()
			r := timerTest{t, testwait.Context(t), pool, met}
			before, _ := r.samples(&IssueRank, waitMetric)
			beforeHolds, _ := r.samples(&IssueRank, holdMetric)
			tx, err := pool.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := tx.Exec(ctx, `select 1/0`); err == nil {
				t.Fatal("a division by zero answered nil")
			}
			err = path.wait("ABORTED")(ctx, tx)
			if !sqlstate.Read(err).Is(pgerrcode.InFailedSQLTransaction) {
				t.Fatalf("the take answered %v, want SQLSTATE %s from the aborted transaction's first statement", err, pgerrcode.InFailedSQLTransaction)
			}
			must(t, tx.Rollback(ctx))
			if waits, _ := r.samples(&IssueRank, waitMetric); waits != before {
				t.Errorf("%d wait samples after a take whose statement never ran, want %d: it timed a wait", waits, before)
			}
			if holds, _ := r.samples(&IssueRank, holdMetric); holds != beforeHolds {
				t.Errorf("%d hold samples after a take whose statement never ran, want %d: it started a hold", holds, beforeHolds)
			}
		})
	}
	t.Run("a queued take behind a failed statement ends its attempt at the batch's end", func(t *testing.T) {
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		must(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `select 1/0`); err == nil {
			t.Fatal("a division by zero answered nil")
		}
		batch := &pgx.Batch{}
		var locks Batch
		item := locks.Queue(batch, LockIssueRank("ABANDONED"))
		if err := locks.Send(ctx, tx, batch).Close(); err == nil {
			t.Fatal("a batch in an aborted transaction answered nil")
		}
		if !item.a.done {
			t.Fatal("the take's attempt is still open after its batch closed without its answer")
		}
	})
}

// A take that waits lifts the default statement_timeout its own connection opened with, the one the
// connection recorded in DefaultStatementTimeout, whatever the role's default is by the time it
// waits: as on the boot that applies the role-default migration, where the connections opened
// before it ran start at 0 and those opened after at the role's default. Three connections stay
// open: one opened while the role had no default (0), one at its first default (200 ms) and one
// after that default changed (300 ms). The take on the connection opened before the change waits
// half a second past its own 200 ms, and the take on the one opened after past the new 300 ms: each
// answers nil once its holder lets go, and its transaction reads that default again. On the
// connection opened before the change and on the one opened at 0, a transaction that set a bound of
// its own (150 ms) keeps it for the wait, which ends with SQLSTATE 57014 at it. Each case runs
// through Exec and through a batch, and every lock, the holder's and the waiter's, is a take of the
// registry's. It is the registry's side of store's
// TestConnectionsAcrossARoleDefaultChangeEachLiftTheirOwnDefault.
//
//nolint:paralleltest // each case measures waits against bounds from 150 ms to 2 s that the load of parallel tests could push a statement past.
func TestATakeOnEitherSideOfARoleDefaultChangeLiftsItsConnectionsOwnDefault(t *testing.T) {
	const (
		beforeDefault = 200 * time.Millisecond
		afterDefault  = 300 * time.Millisecond
		waitPastBoth  = 500 * time.Millisecond
		ownBound      = 150 * time.Millisecond
		pastOwnBound  = 2 * time.Second
		recordDefault = `select set_config('` + DefaultStatementTimeout + `', current_setting('statement_timeout'), false)`
	)
	ctx := t.Context()
	pool := testPool(t, false)
	var name string
	must(t, pool.QueryRow(ctx, `select current_database()`).Scan(&name))

	pinned := func(recorded string) *pgxpool.Conn {
		t.Helper()
		config := pool.Config()
		config.ConnConfig.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
			_, err := conn.Exec(ctx, recordDefault).ReadAll()
			return err
		}
		own, err := pgxpool.NewWithConfig(ctx, config)
		must(t, err)
		t.Cleanup(own.Close)
		conn, err := own.Acquire(ctx)
		must(t, err)
		t.Cleanup(conn.Release)
		var got string
		must(t, conn.QueryRow(ctx, `select current_setting($1, true)`, DefaultStatementTimeout).Scan(&got))
		if got != recorded {
			t.Fatalf("the connection recorded %s = %q as it opened, want the role's default then, %q", DefaultStatementTimeout, got, recorded)
		}
		return conn
	}
	atZero := pinned("0")
	_, err := pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, beforeDefault))
	must(t, err)
	beforeTheChange := pinned("200ms")
	_, err = pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, afterDefault))
	must(t, err)
	afterTheChange := pinned("300ms")

	begun := func(t *testing.T, waiter *pgxpool.Conn, opened time.Duration, key string) (holder, tx pgx.Tx) {
		t.Helper()
		ctx := t.Context()
		var err error
		holder, err = pool.Begin(ctx)
		must(t, err)
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		must(t, takeOf(LockIssueRank(key))(ctx, holder))
		tx, err = waiter.Begin(ctx)
		must(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if before := statementTimeoutIn(t, tx); before != opened {
			t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the %s its connection opened with, or this test reads nothing", before, opened)
		}
		return holder, tx
	}
	liftsItsDefault := func(t *testing.T, waiter *pgxpool.Conn, opened time.Duration, key string, wait func(context.Context, pgx.Tx) error) {
		t.Helper()
		ctx := t.Context()
		holder, tx := begun(t, waiter, opened, key)
		var pid uint32
		must(t, tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
		waited := make(chan error, 1)
		go func() { waited <- wait(ctx, tx) }()
		awaitQueuedBehind(t, holder, pid, waited)
		testwait.Span(t, waitPastBoth, waitSpanWhy)
		must(t, holder.Commit(ctx))
		if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
			t.Fatalf("the wait answered %v after waiting %s past its connection's default of %s, want nil: a take that waits lifts the default its connection opened with", err, waitPastBoth, opened)
		}
		if after := statementTimeoutIn(t, tx); after != opened {
			t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, opened)
		}
	}
	keepsItsOwnBound := func(t *testing.T, waiter *pgxpool.Conn, opened time.Duration, key string, wait func(context.Context, pgx.Tx) error) {
		t.Helper()
		ctx := t.Context()
		holder, tx := begun(t, waiter, opened, key)
		_, err := tx.Exec(ctx, "set local statement_timeout = "+strconv.FormatInt(ownBound.Milliseconds(), 10))
		must(t, err)
		waited := make(chan error, 1)
		began := time.Now()
		go func() { waited <- wait(ctx, tx) }()
		select {
		case err = <-waited:
		case <-time.After(pastOwnBound):
			must(t, holder.Commit(ctx))
			t.Fatalf("the wait did not end within %s under the transaction's own bound of %s; once the lock was let go it answered %v", pastOwnBound, ownBound, testwait.Receive(t, "the wait to answer once the lock was let go", waited))
		}
		elapsed := time.Since(began)
		if state := sqlstate.Read(err); !state.Is(pgerrcode.QueryCanceled) || !strings.Contains(state.PgError().Message, "statement timeout") {
			t.Fatalf("the wait answered %v after %s, want SQLSTATE %s (statement timeout) at the transaction's own bound of %s", err, elapsed, pgerrcode.QueryCanceled, ownBound)
		}
		if elapsed < ownBound {
			t.Fatalf("the wait ended with %s after %s, before the transaction's own bound of %s", pgerrcode.QueryCanceled, elapsed, ownBound)
		}
	}

	paths := []struct {
		name string
		wait func(key string) func(context.Context, pgx.Tx) error
	}{
		{name: "Exec", wait: func(key string) func(context.Context, pgx.Tx) error { return takeOf(LockIssueRank(key)) }},
		{name: "a batch", wait: func(key string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				batch := &pgx.Batch{}
				var locks Batch
				locks.Queue(batch, LockIssueRank(key))
				return locks.Send(ctx, tx, batch).Close()
			}
		}},
	}
	for _, c := range []struct {
		name   string
		waiter *pgxpool.Conn
		opened time.Duration
		holds  func(t *testing.T, waiter *pgxpool.Conn, opened time.Duration, key string, wait func(context.Context, pgx.Tx) error)
	}{
		{name: "the connection opened before the change lifts its own default", waiter: beforeTheChange, opened: beforeDefault, holds: liftsItsDefault},
		{name: "the connection opened after the change lifts the new default", waiter: afterTheChange, opened: afterDefault, holds: liftsItsDefault},
		{name: "the connection opened before the change keeps a transaction's own bound", waiter: beforeTheChange, opened: beforeDefault, holds: keepsItsOwnBound},
		{name: "the connection opened at 0 keeps a transaction's own bound", waiter: atZero, opened: 0, holds: keepsItsOwnBound},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, path := range paths {
				t.Run(path.name, func(t *testing.T) {
					key := c.name + "/" + path.name
					c.holds(t, c.waiter, c.opened, key, path.wait(key))
				})
			}
		})
	}
}

const prepareBlockedSQL = `select pg_advisory_xact_lock($1) from prepare_blocker`

var prepareBlocked = Row{Name: "test-prepare-blocked", Statements: []Statement{{Mode: Exclusive, Scope: Transaction, sql: prepareBlockedSQL}}}

func init() { timed[prepareBlockedSQL] = timedStatement(prepareBlockedSQL) }

// A take that waits, on a connection that has prepared none of its wait's statements, in the pool's
// default exec mode, prepares them under its wait's lift (liftedPrepare). Its statement here reads
// a table that another transaction holds in access exclusive mode, so its prepare queues behind
// that holder, which lets go waitPastTheDefault after the waiter queued: past the session's default
// of waitRoleDefault. The take answers nil and holds its lock: through Exec in a transaction at the
// session's default, which it gives back after; through Exec in a transaction at a bound of its own
// above the hold, which it gives back after; through Exec on a pooled connection that holds no
// transaction, whose session keeps its default; and through a write phase's tracked query (Track).
// A transaction's own bound below the hold still ends the prepare's wait with SQLSTATE 57014 at
// that bound. Each row's waiter runs on a pool of its own, so its connection is cold. Sent with
// only pgx's own preparation, which runs ahead of the lift under the session's default, each row but
// the two at a bound of their own fails at that default with 57014 (error preprocessing batch
// (prepare)).
//
//nolint:paralleltest // every statement of each row runs under a 200 ms default.
func TestATakeWhosePrepareQueuesBehindATableLockWaitsPastTheRolesDefault(t *testing.T) {
	ctx := t.Context()
	base := testPool(t, true)
	_, err := base.Exec(ctx, `create table prepare_blocker (one int); insert into prepare_blocker values (1)`)
	must(t, err)
	lock := take(&prepareBlocked, Exclusive, Transaction, "7303", int64(7303))
	tracked := func(ctx context.Context, q Execer) error {
		sql, args := lock.SQL()
		batch := &pgx.Batch{}
		called := false
		queued := batch.Queue(sql, args...)
		queued.Exec(func(pgconn.CommandTag) error { called = true; return nil })
		var locks Batch
		locks.Track(queued, lock)
		if err := locks.Send(ctx, q, batch).Close(); err != nil {
			return err
		}
		if !called {
			return errors.New("the tracked query's own callback was not called")
		}
		return nil
	}
	for _, row := range []struct {
		name           string
		pooled         bool
		ownBound       time.Duration
		endsAtOwnBound bool
		wait           func(context.Context, Execer) error
	}{
		{name: "Exec in a transaction at the session's default", wait: func(ctx context.Context, q Execer) error {
			_, err := lock.Exec(ctx, q)
			return err
		}},
		{name: "Exec in a transaction at a bound of its own above the hold", ownBound: 5 * time.Second, wait: func(ctx context.Context, q Execer) error {
			_, err := lock.Exec(ctx, q)
			return err
		}},
		{name: "Exec on a pooled connection that holds no transaction", pooled: true, wait: func(ctx context.Context, q Execer) error {
			_, err := lock.Exec(ctx, q)
			return err
		}},
		{name: "a write phase's tracked query", wait: tracked},
		{name: "Exec in a transaction at a bound of its own below the hold", ownBound: 300 * time.Millisecond, endsAtOwnBound: true, wait: func(ctx context.Context, q Execer) error {
			_, err := lock.Exec(ctx, q)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := base.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			_, err = holder.Exec(ctx, `lock table prepare_blocker in access exclusive mode`)
			must(t, err)
			slow := slowPool(t, base)
			var q Execer
			var tx pgx.Tx
			if row.pooled {
				conn, err := slow.Acquire(ctx)
				must(t, err)
				t.Cleanup(conn.Release)
				q = conn
			} else {
				tx, err = slow.Begin(ctx)
				must(t, err)
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				q = tx
			}
			bound := waitRoleDefault
			if row.ownBound != 0 {
				_, err := tx.Exec(ctx, "set local statement_timeout = "+strconv.FormatInt(row.ownBound.Milliseconds(), 10))
				must(t, err)
				bound = row.ownBound
			}
			var pid uint32
			must(t, q.(RowQuerier).QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
			waited := make(chan error, 1)
			began := time.Now()
			go func() { waited <- row.wait(ctx, q) }()
			awaitQueuedBehind(t, holder, pid, waited)
			if row.endsAtOwnBound {
				err := testwait.Receive(t, "the wait to end at the transaction's own bound", waited)
				if !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
					t.Fatalf("the wait answered %v, want SQLSTATE %s at the transaction's own %s bound: the lift keeps a bound the transaction set, for the prepare too", err, pgerrcode.QueryCanceled, row.ownBound)
				}
				if elapsed := time.Since(began); elapsed < row.ownBound {
					t.Fatalf("the wait ended with %s after %s, before the transaction's %s bound", pgerrcode.QueryCanceled, elapsed, row.ownBound)
				}
				return
			}
			testwait.Span(t, waitPastTheDefault, waitSpanWhy)
			must(t, holder.Commit(ctx))
			if err := testwait.Receive(t, "the wait to answer once the table was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after its prepare waited %s past the default of %s, want nil: a take that waits prepares its statements under its lift", err, waitPastTheDefault, waitRoleDefault)
			}
			if row.pooled {
				var ms int64
				must(t, q.(RowQuerier).QueryRow(ctx, `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&ms))
				if after := time.Duration(ms) * time.Millisecond; after != waitRoleDefault {
					t.Fatalf("statement_timeout = %s on the pooled connection after the wait, want its session's %s", after, waitRoleDefault)
				}
				return
			}
			var held bool
			must(t, tx.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted)`).Scan(&held))
			if !held {
				t.Fatal("the wait answered nil, but its transaction holds no advisory lock")
			}
			if after := statementTimeoutIn(t, tx); after != bound {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, bound)
			}
		})
	}
}

type writeCounter struct {
	net.Conn
	writes *atomic.Int64
}

func (c writeCounter) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

// A take that waits, on a connection that has prepared its wait's statements, sends its batch in
// one round trip and opens no scope to prepare them in: the probe of which statements the
// connection prepared (unprepared) answers from pgx's own map and sends nothing. The round trips are
// counted at the socket, since the scope's statements go out past the tracer (prepareUnderLift);
// the first take on the connection, which opens the scope, shows the count sees them. That first
// take prepares under the lift exactly the k statements a waiting take sends around its lock
// (sentPart.queue: the save, the lift with its clock, the timed lock and the restore), and makes at
// most k + 2 round trips more than the same statements make sent in one pgx batch on a new
// connection, which prepares them in one round trip of its own before the batch: the scope's
// opening, one prepare each and the scope's end.
func TestATakeThatWaitsOnAConnectionThatPreparedItsStatementsSendsOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := testPool(t, true)
	_, err := base.Exec(ctx, `create table prepare_blocker (one int); insert into prepare_blocker values (1)`)
	must(t, err)
	var writes atomic.Int64
	config := base.Config()
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return writeCounter{Conn: conn, writes: &writes}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	must(t, err)
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(ctx)
	must(t, err)
	t.Cleanup(conn.Release)
	lock := take(&prepareBlocked, Exclusive, Transaction, "7303", int64(7303))
	wait := func() int64 {
		tx, err := conn.Begin(ctx)
		must(t, err)
		before := writes.Load()
		_, err = lock.Exec(ctx, tx)
		must(t, err)
		sent := writes.Load() - before
		must(t, tx.Commit(ctx))
		return sent
	}
	cold := wait()
	waiting := []string{SaveStatementTimeout, liftWithClock, timed[prepareBlockedSQL], RestoreStatementTimeout}
	if lifted := slices.Sorted(maps.Keys(liftedTexts(conn.Conn().PgConn()))); !slices.Equal(lifted, slices.Sorted(slices.Values(waiting))) {
		t.Fatalf("the first take on the connection prepared under its lift %q, want the %d statements a waiting take sends, %q", lifted, len(waiting), waiting)
	}
	warm := wait()
	if warm != 1 {
		t.Fatalf("a take that waits sent %d round trips on a connection that had prepared its statements, want 1: its batch alone", warm)
	}
	fresh, err := pool.Acquire(ctx)
	must(t, err)
	t.Cleanup(fresh.Release)
	tx, err := fresh.Begin(ctx)
	must(t, err)
	batch := &pgx.Batch{}
	for _, sql := range []string{clockSQL, SaveStatementTimeout, liftWithClock, timed[prepareBlockedSQL], RestoreStatementTimeout} {
		if sql == timed[prepareBlockedSQL] {
			batch.Queue(sql, int64(7304))
			continue
		}
		batch.Queue(sql)
	}
	before := writes.Load()
	must(t, tx.SendBatch(ctx, batch).Close())
	plain := writes.Load() - before
	must(t, tx.Commit(ctx))
	if k := int64(len(waiting)); cold-plain > k+2 {
		t.Fatalf("the first take on the connection sent %d round trips, %d more than its statements sent in one pgx batch on a new connection, want at most %d more: one each to open and end its scope and one for each of its %d prepares",
			cold, cold-plain, k+2, k)
	}
}

type probeCaller struct{}

type prepareProbes struct {
	tracer
	callers []any
}

func (p *prepareProbes) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	p.callers = append(p.callers, ctx.Value(probeCaller{}))
	return ctx
}

func (*prepareProbes) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

// The probe of which statements a connection has not prepared (unprepared) hands each prepare's
// tracer the caller's context values, so a test's statement guard reads the probe as its own
// request's, and it sends nothing to Postgres: its context has ended, so pgconn refuses each prepare
// before it writes. Writes are counted at the socket. The registry's own tracer, which the probes
// wrap, records no hold from it.
func TestTheProbeOfUnpreparedStatementsCarriesTheCallersValuesAndSendsNothing(t *testing.T) {
	t.Parallel()
	base := testPool(t, false)
	var writes atomic.Int64
	probes := &prepareProbes{}
	config := base.Config()
	config.ConnConfig.Tracer = probes
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return writeCounter{Conn: conn, writes: &writes}, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(t.Context())
	must(t, err)
	t.Cleanup(conn.Release)
	ctx := context.WithValue(t.Context(), probeCaller{}, "the caller")
	statements := []*pgx.QueuedQuery{{SQL: SaveStatementTimeout}, {SQL: RestoreStatementTimeout}, {SQL: SaveStatementTimeout}}
	probes.callers = nil
	before := writes.Load()
	cold := unprepared(ctx, conn.Conn(), statements)
	if sent := writes.Load() - before; sent != 0 {
		t.Fatalf("the probe wrote %d times to the connection, want none", sent)
	}
	if want := []string{SaveStatementTimeout, RestoreStatementTimeout}; !slices.Equal(cold, want) {
		t.Fatalf("the probe of a new connection answered %q unprepared, want %q", cold, want)
	}
	if want := []any{"the caller", "the caller"}; !slices.Equal(probes.callers, want) {
		t.Fatalf("the prepare tracer read the caller's value as %v across the probe's prepares, want %v", probes.callers, want)
	}
	if state := tracked(conn.Conn()); len(state.tx) != 0 || len(state.session) != 0 {
		t.Fatalf("the registry's tracer recorded %d transaction and %d session holds from the probe, want none", len(state.tx), len(state.session))
	}
	if conn.Conn().IsClosed() {
		t.Fatal("the probe closed the connection")
	}
}

// A transaction that set its bound equal to the session's default reads as one that set none: the
// lift cannot tell the two apart, so a take that waits in it lifts the default and waits past it,
// and the transaction reads that bound again after. One row's connection records its default as
// store's connect hook does (DefaultStatementTimeout); the other's records none, so the lift reads
// pg_settings, whose reset_val is the role's default.
//
//nolint:paralleltest // it measures a wait against the 200 ms default of its connections.
func TestATransactionsBoundEqualToTheDefaultReadsAsNoneSet(t *testing.T) {
	slow := slowPool(t, testPool(t, true))
	for _, row := range []struct {
		name     string
		recorded bool
	}{{"with the default recorded", true}, {"with no default recorded", false}} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			holder, err := slow.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			must(t, takeOf(LockIssueRank("EQUAL"))(ctx, holder))
			conn, err := slow.Acquire(ctx)
			must(t, err)
			// Registered before the waiter's rollback, so it runs after it: a release before the
			// rollback hands the pool a connection still in a transaction.
			t.Cleanup(conn.Release)
			recorded := `''`
			if row.recorded {
				recorded = `current_setting('statement_timeout')`
			}
			_, err = conn.Exec(ctx, `select set_config('`+DefaultStatementTimeout+`', `+recorded+`, false)`)
			must(t, err)
			waiter, err := conn.Begin(ctx)
			must(t, err)
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			_, err = waiter.Exec(ctx, `set local statement_timeout = 200`)
			must(t, err)
			var set, record, resetVal string
			must(t, waiter.QueryRow(ctx, `select current_setting('statement_timeout'),
				coalesce(current_setting('`+DefaultStatementTimeout+`', true), ''), reset_val
				from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&set, &record, &resetVal))
			if row.recorded && set != record {
				t.Fatalf("the transaction's bound %s does not equal the recorded default %q, or this row reads nothing", set, record)
			}
			if !row.recorded && (record != "" || resetVal != "200") {
				t.Fatalf("the connection recorded %q and resets to %s ms, want none and 200, or this row reads nothing", record, resetVal)
			}
			var pid uint32
			must(t, waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
			waited := make(chan error, 1)
			go func() { waited <- takeOf(LockIssueRank("EQUAL"))(ctx, waiter) }()
			awaitQueuedBehind(t, holder, pid, waited)
			testwait.Span(t, waitPastTheDefault, waitSpanWhy)
			must(t, holder.Commit(ctx))
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait in a transaction whose own bound equals the session's default of %s answered %v after waiting %s, want nil: such a bound reads as none set", waitRoleDefault, err, waitPastTheDefault)
			}
			if after := statementTimeoutIn(t, waiter); after != waitRoleDefault {
				t.Fatalf("statement_timeout = %s after the wait, want the transaction's %s back", after, waitRoleDefault)
			}
		})
	}
}
