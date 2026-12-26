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
	LockWaitRoleDefault    = 200 * time.Millisecond
	LockWaitPastTheDefault = 500 * time.Millisecond
	lockWaitSpanWhy        = "no state shows whether the role's default statement_timeout will cut a wait that queued behind the lock, since the waiter stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's release, ends the wait, so the holder keeps the lock past that default before it lets go"
)

type LockWait struct {
	Name       string
	Hold, Wait func(ctx context.Context, tx pgx.Tx) error
}

func RequireLockWaitsPastTheRolesDefault(t *testing.T, database *store.Store, waits []LockWait) {
	t.Helper()
	ctx := context.Background()
	SetRoleDefault(t, database, LockWaitRoleDefault)
	slow := Reopened(t, database, func(*pgxpool.Config) {})
	for _, wait := range waits {
		t.Run(wait.Name, func(t *testing.T) {
			holding := lockWaitConnection(t, slow, func(ctx context.Context, tx pgx.Tx) error {
				if err := wait.Hold(ctx, tx); err != nil {
					return err
				}
				if _, err := QueuedBehind(ctx, tx, 0); err != nil {
					return err
				}
				_, err := LockWaitsOf(ctx, tx, 0)
				return err
			})
			waiting := lockWaitConnection(t, slow, func(ctx context.Context, tx pgx.Tx) error {
				StatementTimeoutIn(t, tx, "in the waiter's warm-up")
				return wait.Wait(ctx, tx)
			})
			holder, err := holding.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if err := wait.Hold(ctx, holder); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := waiting.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = waiter.Rollback(context.Background()) })
			if before := StatementTimeoutIn(t, waiter, "in the waiter's transaction before the wait"); before != LockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, LockWaitRoleDefault)
			}
			pid := waiter.Conn().PgConn().PID()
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

func lockWaitConnection(t *testing.T, slow *store.Store, statements func(context.Context, pgx.Tx) error) *pgxpool.Conn {
	t.Helper()
	connection, err := slow.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take a connection for the lock-wait subtest: %v", err)
	}
	testcleanup.Add(t, connection.Release)
	testdb.Warm(t, connection, statements)
	return connection
}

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

func HoldPastTheDefault(t testing.TB) {
	t.Helper()
	testwait.Span(t, LockWaitPastTheDefault, lockWaitSpanWhy)
}
