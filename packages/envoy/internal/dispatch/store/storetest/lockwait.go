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
// database's own database (testdb.WithRoleStatementTimeout), on a store whose pool opens every
// connection after, so each starts at that default. Each subtest holds the lock with Hold in one
// transaction, runs Wait in another, and lets the lock go LockWaitPastTheDefault after Wait's
// backend queued behind it (WaitForQueuedBehind). Wait must then answer nil, and its transaction
// read LockWaitRoleDefault again. The subtests run one at a time, and the caller runs no other
// test in parallel with this one: every statement of a subtest runs under 200 ms, a wall-clock
// bound the parallel tests' load could push a statement around the wait past.
func RequireLockWaitsPastTheRolesDefault(t *testing.T, database *store.Store, waits []LockWait) {
	t.Helper()
	ctx := context.Background()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, LockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", LockWaitRoleDefault, err)
	}
	slow := Reopened(t, database, func(*pgxpool.Config) {})
	for _, wait := range waits {
		t.Run(wait.Name, func(t *testing.T) {
			holder, err := slow.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := wait.Hold(ctx, holder); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := slow.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = waiter.Rollback(context.Background()) })
			if before := lockWaitTimeout(t, waiter, "in the waiter's transaction before the wait"); before != LockWaitRoleDefault {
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
			time.Sleep(LockWaitPastTheDefault)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the lock go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after waiting %s past the role's default of %s, want nil: the wait runs with no statement_timeout",
					err, LockWaitPastTheDefault, LockWaitRoleDefault)
			}
			if after := lockWaitTimeout(t, waiter, "in the waiter's transaction after the wait"); after != LockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, LockWaitRoleDefault)
			}
		})
	}
}

// lockWaitTimeout reads the statement_timeout in force in tx, as pg_settings holds it in
// milliseconds; where says where for a failure.
func lockWaitTimeout(t *testing.T, tx pgx.Tx, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := tx.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout %s: %v", where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}
