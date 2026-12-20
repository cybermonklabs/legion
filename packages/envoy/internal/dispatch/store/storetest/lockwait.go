package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// LockWaitRoleDefault is the role's default a lock-wait test gives its database
	// (RequireLockWaitsPastTheRolesDefault): short enough that a wait it cut would fail at once,
	// and long against the few-millisecond statements around the wait.
	LockWaitRoleDefault = 200 * time.Millisecond
	// LockWaitPastTheDefault is how long the holder keeps the lock once the waiter has queued
	// behind it: past LockWaitRoleDefault, so a wait that default bounded ends first.
	LockWaitPastTheDefault = 500 * time.Millisecond
	// lockWaitSpanWhy is why a holder keeps the lock past the default with a span (testwait.Span).
	lockWaitSpanWhy = "no state shows whether the role's default statement_timeout will cut a wait that queued behind the lock, since the waiter stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's release, ends the wait, so the holder keeps the lock past that default before it lets go"
)

// LockWait is one lock a writer waits for, as a lock-wait test drives it: Wait takes the lock in
// tx as the writer takes it, and Hold takes a lock Wait waits behind in a transaction of the
// test's own.
type LockWait struct {
	Name       string
	Hold, Wait func(ctx context.Context, tx pgx.Tx) error
}

// RequireLockWaitsPastTheRolesDefault holds each of waits, in a subtest of its own, to waiting for
// its lock past the role's default statement_timeout and giving its transaction back the bound in
// force before. It gives the role of the test's login a default of LockWaitRoleDefault in
// database's own database (SetRoleDefault), on a store whose pool opens every connection after,
// so each starts at that default. Each subtest holds the lock with Hold in one transaction, runs
// Wait in another, and lets the lock go LockWaitPastTheDefault after Wait's backend queued behind
// it (WaitForQueuedBehind). Wait must then answer nil, and its transaction read
// LockWaitRoleDefault again. The subtests run one at a time, and the caller runs no other test in
// parallel with this one: every statement of a subtest runs under 200 ms, a wall-clock bound the
// parallel tests' load could push a statement around the wait past.
//
// The waiter's transaction runs on a connection that has already run each of its statements once
// (warmLockWaiter): pgx prepares a statement new to a connection in a round trip of its own, under
// the session's default, before the batch that lifts that default runs, so on a loaded runner the
// prepare alone could pass 200 ms and cut a wait that never queued.
func RequireLockWaitsPastTheRolesDefault(t *testing.T, database *store.Store, waits []LockWait) {
	t.Helper()
	ctx := context.Background()
	SetRoleDefault(t, database, LockWaitRoleDefault)
	slow := Reopened(t, database, func(*pgxpool.Config) {})
	for _, wait := range waits {
		t.Run(wait.Name, func(t *testing.T) {
			connection := warmLockWaiter(t, slow, wait)
			holder, err := slow.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := wait.Hold(ctx, holder); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := connection.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = waiter.Rollback(context.Background()) })
			if before := StatementTimeoutIn(t, waiter, "in the waiter's transaction before the wait"); before != LockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, LockWaitRoleDefault)
			}
			var pid uint32
			if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the waiter's backend: %v", err)
			}
			waited := make(chan error, 1)
			go func() { waited <- wait.Wait(ctx, waiter) }()
			if err, early := WaitForQueuedBehind(t, holder, pid, waited); early {
				t.Fatalf("the wait answered %v before it queued behind the held lock: it waited on no lock the holder holds", err)
			}
			HoldPastTheDefault(t)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the lock go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after waiting %s past the role's default of %s, want nil: the wait lifts the session's default statement_timeout",
					err, LockWaitPastTheDefault, LockWaitRoleDefault)
			}
			if after := StatementTimeoutIn(t, waiter, "in the waiter's transaction after the wait"); after != LockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, LockWaitRoleDefault)
			}
		})
	}
}

// warmLockWaiter takes a connection of slow for the waiter, released when t ends, and runs on it
// once, with no lock held and its statement_timeout off for that transaction alone, the statements
// the waiter's transaction sends: the timeout read, the backend read and wait.Wait. pgx then holds
// each prepared on that connection, so the timed wait sends no prepare round under the role's
// default. The transaction rolls back, so Wait's own writes, if any, do not stay.
func warmLockWaiter(t *testing.T, slow *store.Store, wait LockWait) *pgxpool.Conn {
	t.Helper()
	ctx := context.Background()
	connection, err := slow.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the waiter's connection: %v", err)
	}
	testcleanup.Add(t, connection.Release)
	warm, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's warm-up: %v", err)
	}
	defer func() { _ = warm.Rollback(context.Background()) }()
	if _, err := warm.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the warm-up's statement_timeout off: %v", err)
	}
	StatementTimeoutIn(t, warm, "in the waiter's warm-up")
	var pid uint32
	if err := warm.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the waiter's backend in its warm-up: %v", err)
	}
	if err := wait.Wait(ctx, warm); err != nil {
		t.Fatalf("run the wait once with no lock held, to prepare its statements: %v", err)
	}
	return connection
}

// SetRoleDefault gives the role of the test's login a default statement_timeout of d in
// database's own database (testdb.WithRoleStatementTimeout), which every session of the role
// opened there from now on starts with.
func SetRoleDefault(t testing.TB, database *store.Store, d time.Duration) {
	t.Helper()
	ctx := context.Background()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, d)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", d, err)
	}
}

// HoldPastTheDefault keeps the caller, which holds a lock a waiter has queued behind, for
// LockWaitPastTheDefault, so a wait the role's default bounded ends before the caller lets go.
func HoldPastTheDefault(t testing.TB) {
	t.Helper()
	testwait.Span(t, LockWaitPastTheDefault, lockWaitSpanWhy)
}
