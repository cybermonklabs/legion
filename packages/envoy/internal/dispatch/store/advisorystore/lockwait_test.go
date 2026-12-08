package advisorystore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// waitRoleDefault is the statement_timeout every session of slowPool starts with, standing in
	// for the role's default: short enough that a wait it cut fails at once, and long against the
	// few-millisecond statements around a wait.
	waitRoleDefault = 200 * time.Millisecond
	// waitPastTheDefault is how long a holder keeps its lock once the waiter queued behind it.
	waitPastTheDefault = 500 * time.Millisecond
)

// slowPool is a pool on pool's database whose every session starts at a statement_timeout of
// waitRoleDefault, the session's default: its reset value, which LiftDefaultStatementTimeout reads
// where the connection recorded no default of its own, as here.
func slowPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.RuntimeParams["statement_timeout"] = "200"
	slow, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(slow.Close)
	return slow
}

// statementTimeoutIn is the statement_timeout in force in tx.
func statementTimeoutIn(t *testing.T, tx pgx.Tx) time.Duration {
	t.Helper()
	var ms int64
	must(t, tx.QueryRow(t.Context(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&ms))
	return time.Duration(ms) * time.Millisecond
}

// awaitQueuedBehind waits until the backend pid queues behind a lock holder holds, and fails the
// test where the wait answers first.
func awaitQueuedBehind(t *testing.T, holder pgx.Tx, pid uint32, answered <-chan error) {
	t.Helper()
	testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the wait answered %v before it queued behind the held lock", err)
		default:
		}
		var queued bool
		must(t, holder.QueryRow(t.Context(), `
			select exists (select 1 from pg_locks where pid = $1 and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))
		`, pid).Scan(&queued))
		return queued, queued
	})
}

// takeOf runs lock through Exec, as most callers do.
func takeOf(lock Take) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := lock.Exec(ctx, tx)
		return err
	}
}

// Every path a take that waits goes out by - Exec, Scan, Query of one kind, a batch of two kinds'
// owner takes with the read they guard after them, and a query tracked with a callback of its own
// as a write phase queues it (Track, WriteBatch's queueAdvisory) - waits for its holder past the
// session's default statement_timeout and gives its transaction back the bound in force before:
// the statements Send adds around it lift the default for the take alone (lockwait.go). Each row
// holds the lock in one transaction, waits in another on slowPool, and lets the lock go
// waitPastTheDefault after the waiter queued behind it; the wait answers nil, and its transaction
// reads waitRoleDefault again. The batch row reads the bound inside its own batch, behind the
// takes, where the restore has already run.
func TestEveryTakeThatWaitsWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: every statement of each row runs under a 200 ms default, a wall-clock bound
	// the parallel tests' load could push a statement around the wait past.
	slow := slowPool(t, testPool(t, true))
	for _, row := range []struct {
		name       string
		hold, wait func(context.Context, pgx.Tx) error
	}{
		{name: "Exec", hold: takeOf(LockIssueRank("WAIT")), wait: takeOf(LockIssueRank("WAIT"))},
		{name: "Scan", hold: takeOf(LockSpecTerms("WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			return LockSpecTerms("WAIT-1").Scan(ctx, tx, nil)
		}},
		{name: "Query of one kind", hold: takeOf(OwnerWrite("issue:WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			rows, err := OwnerLocks(Exclusive, []string{"issue:WAIT-1"}, 600, 3600).Query(ctx, tx)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			return rows.Err()
		}},
		{name: "a batch of two kinds and the read they guard", hold: takeOf(OwnerWrite("project:WAIT")), wait: func(ctx context.Context, tx pgx.Tx) error {
			batch := &pgx.Batch{}
			var locks Batch
			issue := locks.Queue(batch, OwnerLocks(Exclusive, []string{"issue:WAIT-1"}, 600, 3600))
			project := locks.Queue(batch, OwnerLocks(Exclusive, []string{"project:WAIT"}, 600, 3600))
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
		{name: "a tracked query with its own callback", hold: takeOf(OwnerWrite("issue:WAIT-1")), wait: func(ctx context.Context, tx pgx.Tx) error {
			owner := OwnerWrite("issue:WAIT-1")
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
			time.Sleep(waitPastTheDefault)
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
func TestATakeThatWaitsKeepsATransactionsOwnBound(t *testing.T) {
	// Not parallel: it installs the process's lock timers and measures waits against 100 ms bounds.
	met := metrics.New()
	Instrument(met)
	t.Cleanup(func() { activeMetrics.Store(nil) })
	pool := testPool(t, true)
	slow := slowPool(t, pool)
	// Each path takes the issue rank lock of key.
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
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
				t.Fatalf("the wait answered %v, want SQLSTATE 57014 at the transaction's own bound of 100 ms", err)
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
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "25P02" {
				t.Fatalf("the take answered %v, want SQLSTATE 25P02 from the aborted transaction's first statement", err)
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
