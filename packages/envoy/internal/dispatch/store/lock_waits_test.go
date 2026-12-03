package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// lockWaitRoleDefault is the role's default TestTheOwnerLocksWaitPastTheRolesDefault gives its
	// database, short enough that a wait it cut would fail at once, and long against the
	// few-millisecond statements around the wait; storetest.LockWaitRoleDefault is the other
	// packages' copy, which this package's tests cannot import.
	lockWaitRoleDefault = 200 * time.Millisecond
	// lockWaitPastTheDefault is how long the holder keeps the lock once the waiter has queued
	// behind it: past lockWaitRoleDefault, so a wait that default bounded ends first.
	lockWaitPastTheDefault = 500 * time.Millisecond
)

// Each owner lock that waits, and the machine-login approvals' lock, waits for its holder past the
// role's default statement_timeout and gives its transaction back the bound in force before
// (lockOwnersAt, ExecLockWait): the owner's writer - a block-index pass over a large document
// among them - holds it through its whole transaction. The role's default is lockWaitRoleDefault
// on the test's database; each row holds the lock in one transaction, runs the wait in another
// and lets the lock go lockWaitPastTheDefault after the waiter's backend queued behind it. The
// wait answers nil, and its transaction reads the role's default again. A shared wait waits behind
// an exclusive hold. The last row registers a process of an earlier build, so the owner lock takes
// the owner's row too, and the holder holds the row alone, as that build's writer does
// (lockOwnerRows); the mark that registration leaves keeps the fleet beside an earlier build for
// the rest of the test, so the row comes last.
func TestTheOwnerLocksWaitPastTheRolesDefault(t *testing.T) {
	// Not parallel: every statement of each row runs under the role's default of 200 ms, a
	// wall-clock bound the parallel tests' load could push a statement around the wait past.
	ctx := context.Background()
	s, owners := openFleetStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, lockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", lockWaitRoleDefault, err)
	}
	opened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool at the role's default: %v", err)
	}
	t.Cleanup(opened.Close)
	slow := &Store{Pool: NewPool(opened)}

	lock := func(owners ...Owner) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners...) }
	}
	approvals := func(ctx context.Context, tx pgx.Tx) error {
		return LockMachineLoginApprovals(ctx, tx, "approvals@example.test")
	}
	for _, row := range []struct {
		name       string
		hold, wait func(context.Context, pgx.Tx) error
		// earlier registers a process of an earlier build before the row.
		earlier bool
	}{
		{name: "an owner (LockOwner)", hold: lock(owners.issueA), wait: func(ctx context.Context, tx pgx.Tx) error {
			return LockOwner(ctx, tx, owners.issueA)
		}},
		{name: "several owners (LockOwners)", hold: lock(owners.issueB), wait: lock(owners.all()...)},
		{name: "an owner, shared (LockOwnersShared)", hold: lock(owners.issueA), wait: func(ctx context.Context, tx pgx.Tx) error {
			return LockOwnersShared(ctx, tx, owners.issueA)
		}},
		{name: "an owner and the read it guards (LockOwnerAndRead)", hold: lock(owners.issueA), wait: func(ctx context.Context, tx pgx.Tx) error {
			var open bool
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select closed_at is null from issues where key = $1`, []any{owners.issueA.Key}, &open)
		}},
		{name: "a person's machine-login approvals (LockMachineLoginApprovals)", hold: approvals, wait: approvals},
		{
			name: "an owner's row beside an earlier build (LockOwner, lockOwnerRows)",
			hold: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from issues where key = $1 for no key update`, owners.issueA.Key)
				return err
			},
			wait: lock(owners.issueA), earlier: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.earlier {
				registerFleetProcess(t, s, 0, 0)
			}
			holder, err := slow.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := row.hold(ctx, holder); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := slow.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
			}
			var pid uint32
			if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the waiter's backend: %v", err)
			}
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, waiter) }()
			testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the wait answered %v before it queued behind the held lock", err)
				default:
				}
				var queued bool
				if err := holder.QueryRow(ctx, `
					select exists (select 1 from pg_locks where pid = $1 and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))
				`, pid).Scan(&queued); err != nil {
					t.Fatalf("read whether the waiter queued behind the holder: %v", err)
				}
				return queued, queued
			})
			time.Sleep(lockWaitPastTheDefault)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the lock go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after waiting %s past the role's default of %s, want nil: the wait runs with no statement_timeout",
					err, lockWaitPastTheDefault, lockWaitRoleDefault)
			}
			if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, lockWaitRoleDefault)
			}
		})
	}
}

// lockWaitTimeoutIn reads the statement_timeout in force in tx, as pg_settings holds it in
// milliseconds.
func lockWaitTimeoutIn(t *testing.T, tx pgx.Tx) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := tx.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout in the waiter's transaction: %v", err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}
