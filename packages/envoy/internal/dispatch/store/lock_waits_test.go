package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	// lockWaitSpanWhy is why a holder keeps the lock past the default with a span (testwait.Span).
	lockWaitSpanWhy = "no state shows whether the role's default statement_timeout will cut a wait that queued behind the lock, since the waiter stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's release, ends the wait, so the holder keeps the lock past that default before it lets go"
)

// Each owner lock that waits, the machine-login approvals' lock, a write phase's lock wait
// (WriteBatch.QueueLockWait), the search items lock, the priority_members lock and a pending
// GitHub link's row lock wait for their holder past the role's default statement_timeout and give
// their transaction back the bound in force before (lockOwnersAt, ExecLockWait): the owner's
// writer - a block-index pass over a large document among them - holds its lock through its whole
// transaction, as a search items batch, a priority_members recompute or fill batch and a link
// completion hold theirs. The role's default is lockWaitRoleDefault on the test's database; each
// row holds the lock in one transaction, runs the wait in another and lets the lock go
// lockWaitPastTheDefault after the waiter's backend queued behind it. The wait answers nil, and
// its transaction reads the role's default again. A shared wait waits behind an exclusive hold.
// The last row registers a process of an earlier build, so the owner lock takes the owner's row
// too, and the holder holds the row alone, as that build's writer does (lockOwnerRows); the mark
// that registration leaves keeps the fleet beside an earlier build for the rest of the test, so
// the row comes last.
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
	writePhase := func(ctx context.Context, tx pgx.Tx) error {
		return RunWrite(ctx, tx, func(b *WriteBatch) error {
			b.QueueLockWait("take the test's lock", `select pg_advisory_xact_lock(hashtext('dispatch-test-write-phase'))`)
			return nil
		})
	}
	claim := GitHubLinkClaim{Nonce: "lock-wait-nonce", Principal: auth.Principal{Issuer: "https://issuer.example.test", Subject: "lock-wait-subject"}}
	if _, err := s.Pool.Exec(ctx, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
		values ($1, 'waiter@example.test', $2, $3, 0)`, claim.Nonce, claim.Principal.Issuer, claim.Principal.Subject); err != nil {
		t.Fatalf("record the pending GitHub link whose row the lock waits on: %v", err)
	}
	pendingLink := func(ctx context.Context, tx pgx.Tx) error { return lockPendingLink(ctx, tx, claim) }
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
		{name: "a write phase's lock (WriteBatch.QueueLockWait)", hold: writePhase, wait: writePhase},
		{name: "the search items (lockSearchItems)", hold: lockSearchItems, wait: lockSearchItems},
		{name: "the priority_members lock (lockPriorityMembers)", hold: lockPriorityMembers, wait: lockPriorityMembers},
		{name: "a pending GitHub link's row (lockPendingLink)", hold: pendingLink, wait: pendingLink},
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
			testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the lock go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after waiting %s past the role's default of %s, want nil: the wait lifts the session's default statement_timeout",
					err, lockWaitPastTheDefault, lockWaitRoleDefault)
			}
			if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, lockWaitRoleDefault)
			}
		})
	}
}

// A lock wait of the store's helpers, on a connection that has prepared none of its wait's
// statements, in the pool's default exec mode, prepares them under its wait's lift
// (QueueLiftDefaultStatementTimeout, advisorystore.QueueLift). Its lock statement here reads a
// table that another transaction holds in access exclusive mode, so its prepare queues behind that
// holder, which lets go lockWaitPastTheDefault after the waiter queued: past the role's default of
// lockWaitRoleDefault. The wait answers nil and holds its lock: through ExecLockWait in a
// transaction, through ExecLockWaitTag, which answers the lock statement's own rows, through
// ExecLockWait on a pooled connection that holds no transaction, and through a write phase's
// QueueLockWait between two reads of the bound, which both read the role's default. Each row's
// waiter runs on a pool of its own, opened after the role's default, so its connection is cold.
// Sent with only pgx's own preparation, which runs ahead of the lift under the role's default,
// each row fails at that default with SQLSTATE 57014 (error preprocessing batch (prepare)).
func TestALockWaitWhosePrepareQueuesBehindATableLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: every statement of each row runs under the role's default of 200 ms.
	ctx := context.Background()
	s := openEmptyTestStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `create table prepare_blocker (one int); insert into prepare_blocker values (1)`); err != nil {
		t.Fatalf("create the table the lock statement reads: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, lockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", lockWaitRoleDefault, err)
	}
	const lockSQL = `select pg_advisory_xact_lock(hashtext('dispatch-test-prepare-blocked')) from prepare_blocker`
	const boundSQL = `select setting::bigint from pg_settings where name = 'statement_timeout'`
	for _, row := range []struct {
		name string
		// pooled runs the wait on a pooled connection that holds no transaction.
		pooled bool
		wait   func(context.Context, LockWaiter) error
	}{
		{name: "ExecLockWait in a transaction", wait: func(ctx context.Context, q LockWaiter) error { return ExecLockWait(ctx, q, lockSQL) }},
		{name: "ExecLockWaitTag in a transaction", wait: func(ctx context.Context, q LockWaiter) error {
			tag, err := ExecLockWaitTag(ctx, q, lockSQL)
			if err == nil && tag.RowsAffected() != 1 {
				return errors.New("ExecLockWaitTag answered the tag " + tag.String() + ", not the lock statement's one row")
			}
			return err
		}},
		{name: "ExecLockWait on a pooled connection that holds no transaction", pooled: true, wait: func(ctx context.Context, q LockWaiter) error {
			return ExecLockWait(ctx, q, lockSQL)
		}},
		{name: "a write phase's lock (WriteBatch.QueueLockWait)", wait: func(ctx context.Context, q LockWaiter) error {
			var before, after int64
			read := func(into *int64) func(pgx.Row) error {
				return func(row pgx.Row) error { return row.Scan(into) }
			}
			if err := RunWrite(ctx, q.(pgx.Tx), func(b *WriteBatch) error {
				b.Queue("read the bound before the wait", boundSQL).QueryRow(read(&before))
				b.QueueLockWait("take the test's lock", lockSQL)
				b.Queue("read the bound after the wait", boundSQL).QueryRow(read(&after))
				return nil
			}); err != nil {
				return err
			}
			for _, read := range []int64{before, after} {
				if got := time.Duration(read) * time.Millisecond; got != lockWaitRoleDefault {
					return errors.New("a statement beside the wait ran under statement_timeout " + got.String() + ", not the role's default")
				}
			}
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the table: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, `lock table prepare_blocker in access exclusive mode`); err != nil {
				t.Fatalf("hold the table: %v", err)
			}
			opened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
			if err != nil {
				t.Fatalf("open a pool at the role's default: %v", err)
			}
			t.Cleanup(opened.Close)
			conn, err := opened.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire the waiter's connection: %v", err)
			}
			t.Cleanup(conn.Release)
			var q interface {
				LockWaiter
				QueryRow(context.Context, string, ...any) pgx.Row
			} = conn
			var tx pgx.Tx
			if !row.pooled {
				if tx, err = conn.Begin(ctx); err != nil {
					t.Fatalf("begin the waiter's transaction: %v", err)
				}
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				q = tx
			}
			var pid uint32
			if err := q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the waiter's backend: %v", err)
			}
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, q) }()
			testwait.Until(t, "the waiter to queue behind the held table", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the wait answered %v before it queued behind the held table", err)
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
			testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the table go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the table was let go", waited); err != nil {
				t.Fatalf("the wait answered %v after its prepare waited %s past the role's default of %s, want nil: a lock wait prepares its statements under its lift",
					err, lockWaitPastTheDefault, lockWaitRoleDefault)
			}
			var after int64
			if err := q.QueryRow(ctx, boundSQL).Scan(&after); err != nil {
				t.Fatalf("read the waiter's statement_timeout after the wait: %v", err)
			}
			if got := time.Duration(after) * time.Millisecond; got != lockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s on the waiter after the wait, want the %s in force before it back", got, lockWaitRoleDefault)
			}
			if row.pooled {
				return
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted)`).Scan(&held); err != nil {
				t.Fatalf("read whether the waiter holds its lock: %v", err)
			}
			if !held {
				t.Fatal("the wait answered nil, but its transaction holds no advisory lock")
			}
		})
	}
}

// A lock wait in a transaction that set a statement_timeout of its own keeps that bound rather than
// lifting it (ExecLockWait, WriteBatch.QueueLockWait, LiftDefaultStatementTimeout): with the
// role's default longer than the transaction's bound, a wait on a held lock ends with SQLSTATE
// 57014 at the transaction's bound, and a wait whose holder lets go inside that bound answers nil
// and leaves the transaction's bound in force after it.
func TestALockWaitKeepsATransactionsOwnBound(t *testing.T) {
	// Not parallel: the kept-bound subtest measures a wall-clock wait against a 200 ms bound.
	ctx := context.Background()
	s := openEmptyTestStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, RoleStatementTimeout)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", RoleStatementTimeout, err)
	}
	opened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool at the role's default: %v", err)
	}
	t.Cleanup(opened.Close)
	bounded := &Store{Pool: NewPool(opened)}

	const lockSQL = `select pg_advisory_xact_lock(hashtext('dispatch-test-kept-bound'))`
	const (
		ownBound  = 200 * time.Millisecond
		pastBound = 500 * time.Millisecond
		keptBound = 5 * time.Second
	)
	for _, wait := range []struct {
		name string
		wait func(context.Context, pgx.Tx) error
	}{
		{name: "ExecLockWait", wait: func(ctx context.Context, tx pgx.Tx) error { return ExecLockWait(ctx, tx, lockSQL) }},
		{name: "WriteBatch.QueueLockWait", wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				b.QueueLockWait("take the test's lock", lockSQL)
				return nil
			})
		}},
	} {
		t.Run(wait.name+" ends at the transaction's own bound", func(t *testing.T) {
			holder, err := bounded.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, lockSQL); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := bounded.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			if initial := lockWaitTimeoutIn(t, waiter); initial != RoleStatementTimeout {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", initial, RoleStatementTimeout)
			}
			if _, err := waiter.Exec(ctx, StatementTimeoutSetting(ownBound)); err != nil {
				t.Fatalf("set the waiter transaction's own bound: %v", err)
			}
			var pid uint32
			if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the waiter's backend: %v", err)
			}
			waited := make(chan error, 1)
			began := time.Now()
			go func() { waited <- wait.wait(ctx, waiter) }()
			var errWait error
			var answered bool
			testwait.Until(t, "the waiter to queue behind the held lock or answer", func() (bool, bool) {
				select {
				case errWait = <-waited:
					answered = true
					return true, true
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
			if !answered {
				select {
				case errWait = <-waited:
				case <-time.After(pastBound):
					_ = holder.Commit(ctx)
					errWait = testwait.Receive(t, "the wait to answer once the lock was let go", waited)
					t.Fatalf("the wait did not end within %s after queuing under the transaction's own %s bound (answered %v after the holder let go): %s lifted the transaction's bound",
						pastBound, ownBound, errWait, wait.name)
				}
			}
			elapsed := time.Since(began)
			var pgErr *pgconn.PgError
			if !errors.As(errWait, &pgErr) || pgErr.Code != "57014" || !strings.Contains(pgErr.Message, "statement timeout") {
				t.Fatalf("the wait answered %v after %s, want SQLSTATE 57014 (statement timeout) at the transaction's %s bound", errWait, elapsed, ownBound)
			}
			if elapsed < ownBound {
				t.Fatalf("the wait ended with 57014 after %s, before the transaction's %s bound", elapsed, ownBound)
			}
		})
		t.Run(wait.name+" keeps the transaction's own bound after a wait that succeeds", func(t *testing.T) {
			holder, err := bounded.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the lock: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, lockSQL); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := bounded.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			if _, err := waiter.Exec(ctx, StatementTimeoutSetting(keptBound)); err != nil {
				t.Fatalf("set the waiter transaction's own bound: %v", err)
			}
			var pid uint32
			if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the waiter's backend: %v", err)
			}
			waited := make(chan error, 1)
			go func() { waited <- wait.wait(ctx, waiter) }()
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
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let the lock go: %v", err)
			}
			if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
				t.Fatalf("the wait answered %v once the holder let go inside the %s bound, want nil", err, keptBound)
			}
			if after := lockWaitTimeoutIn(t, waiter); after != keptBound {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the transaction's own %s bound back", after, keptBound)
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

// A connection whose recorded default statement_timeout a `discard all` cleared
// (pgmigrate.ResetSession) - or a connection opened without the connect hook - still lifts its
// session's default for a lock wait and still keeps a bound its transaction set of its own:
// LiftDefaultStatementTimeout reads pg_settings where defaultStatementTimeout is absent (an empty
// string after discard all, NULL when never recorded).
func TestALockWaitFallsBackToPgSettingsWhenTheRecordedDefaultIsAbsent(t *testing.T) {
	// Not parallel: every subtest measures waits against 200 ms and 300 ms bounds.
	ctx := context.Background()
	s := openEmptyTestStore(t)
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

	const lockSQL = `select pg_advisory_xact_lock(hashtext('dispatch-test-fallback-lift'))`
	const (
		ownBound  = 300 * time.Millisecond
		pastBound = 600 * time.Millisecond
	)
	for _, tc := range []struct {
		name       string
		openWaiter func(t *testing.T) lockWaitBeginner
	}{
		{
			name: "after discard all",
			openWaiter: func(t *testing.T) lockWaitBeginner {
				t.Helper()
				pool, err := pgxpool.NewWithConfig(ctx, slow.Pool.Config())
				if err != nil {
					t.Fatalf("open a pool for the discard-all subtest: %v", err)
				}
				t.Cleanup(pool.Close)
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire a pooled connection: %v", err)
				}
				t.Cleanup(conn.Release)
				var recorded *string
				if err := conn.QueryRow(ctx, `select current_setting($1, true)`, defaultStatementTimeout).Scan(&recorded); err != nil {
					t.Fatalf("read %s before discard all: %v", defaultStatementTimeout, err)
				}
				if recorded == nil || *recorded == "" {
					t.Fatalf("%s before discard all = %v, want the connect hook's recorded value", defaultStatementTimeout, recorded)
				}
				if err := pgmigrate.ResetSession(ctx, conn.Conn()); err != nil {
					t.Fatalf("reset the session with discard all: %v", err)
				}
				var after *string
				if err := conn.QueryRow(ctx, `select current_setting($1, true)`, defaultStatementTimeout).Scan(&after); err != nil {
					t.Fatalf("read %s after discard all: %v", defaultStatementTimeout, err)
				}
				if after == nil || *after != "" {
					t.Fatalf("%s after discard all = %v, want empty string", defaultStatementTimeout, after)
				}
				return conn
			},
		},
		{
			name: "without the connect hook",
			openWaiter: func(t *testing.T) lockWaitBeginner {
				t.Helper()
				config := slow.Pool.Config().ConnConfig.Copy()
				config.AfterConnect = nil
				conn, err := pgx.ConnectConfig(ctx, config)
				if err != nil {
					t.Fatalf("connect without the connect hook: %v", err)
				}
				t.Cleanup(func() { _ = conn.Close(context.Background()) })
				var recorded *string
				if err := conn.QueryRow(ctx, `select current_setting($1, true)`, defaultStatementTimeout).Scan(&recorded); err != nil {
					t.Fatalf("read %s without the connect hook: %v", defaultStatementTimeout, err)
				}
				if recorded != nil {
					t.Fatalf("%s without the connect hook = %q, want NULL", defaultStatementTimeout, *recorded)
				}
				return conn
			},
		},
	} {
		t.Run(tc.name+" lifts the session's default", func(t *testing.T) {
			waiterConn := tc.openWaiter(t)
			assertLockWaitLiftsDefault(t, slow.Pool, waiterConn, lockSQL, lockWaitRoleDefault, lockWaitPastTheDefault)
		})
		t.Run(tc.name+" keeps a transaction's own bound", func(t *testing.T) {
			waiterConn := tc.openWaiter(t)
			assertLockWaitKeepsOwnBound(t, slow.Pool, waiterConn, lockSQL, lockWaitRoleDefault, ownBound, pastBound)
		})
	}
}

// A connection opened before the role's default statement_timeout changes keeps lifting its own
// default (the one it opened with and recorded in defaultStatementTimeout), and one opened after
// lifts the new default - as on the boot that applies the role-default migration, where the pool
// opened before the migration starts at 0 and connections opened after start at the role's default.
func TestConnectionsAcrossARoleDefaultChangeEachLiftTheirOwnDefault(t *testing.T) {
	// Not parallel: every subtest measures waits against 200 ms, 300 ms and 500 ms bounds.
	ctx := context.Background()
	s := openEmptyTestStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}

	const (
		beforeDefault = 200 * time.Millisecond
		afterDefault  = 300 * time.Millisecond
		waitPastBoth  = 500 * time.Millisecond
		ownBound      = 150 * time.Millisecond
		pastOwnBound  = 500 * time.Millisecond
		lockSQL       = `select pg_advisory_xact_lock(hashtext('dispatch-test-role-default-change'))`
	)
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, beforeDefault)); err != nil {
		t.Fatalf("give the role its first default statement_timeout of %s: %v", beforeDefault, err)
	}
	firstOpened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open the pool before the role default changes: %v", err)
	}
	t.Cleanup(firstOpened.Close)
	beforePool := NewPool(firstOpened)
	// Pin one connection open before the role default changes, so the pool already holds a live
	// session with the first default recorded.
	beforeConn, err := beforePool.Acquire(ctx)
	if err != nil {
		t.Fatalf("open a connection before the role default changes: %v", err)
	}
	t.Cleanup(beforeConn.Release)

	// Also test a connection opened when the role had no default (0), as on the boot that applies
	// the role-default migration: it recorded '0', and a bound a transaction sets on it is kept.
	zeroConn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection opened before any role default: %v", err)
	}
	t.Cleanup(zeroConn.Release)
	var zeroRecorded string
	if err := zeroConn.QueryRow(ctx, `select current_setting($1, true)`, defaultStatementTimeout).Scan(&zeroRecorded); err != nil {
		t.Fatalf("read %s on the pre-default connection: %v", defaultStatementTimeout, err)
	}
	if zeroRecorded != "0" {
		t.Fatalf("%s on a connection opened at 0 = %q, want \"0\"", defaultStatementTimeout, zeroRecorded)
	}

	// Change the role's default in this database, then open a second pool after the change.
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, afterDefault)); err != nil {
		t.Fatalf("give the role its second default statement_timeout of %s: %v", afterDefault, err)
	}
	secondOpened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open the pool after the role default changes: %v", err)
	}
	t.Cleanup(secondOpened.Close)
	afterPool := NewPool(secondOpened)
	afterConn, err := afterPool.Acquire(ctx)
	if err != nil {
		t.Fatalf("open a connection after the role default changes: %v", err)
	}
	t.Cleanup(afterConn.Release)

	t.Run("connection opened before the change lifts its own default", func(t *testing.T) {
		assertLockWaitLiftsDefault(t, s.Pool, beforeConn, lockSQL, beforeDefault, waitPastBoth)
	})
	t.Run("connection opened after the change lifts the new default", func(t *testing.T) {
		assertLockWaitLiftsDefault(t, s.Pool, afterConn, lockSQL, afterDefault, waitPastBoth)
	})
	t.Run("connection opened before the change keeps a transaction's own bound", func(t *testing.T) {
		assertLockWaitKeepsOwnBound(t, s.Pool, beforeConn, lockSQL, beforeDefault, ownBound, pastOwnBound)
	})
	t.Run("connection opened at 0 before the migration keeps a transaction's own bound", func(t *testing.T) {
		assertLockWaitKeepsOwnBound(t, s.Pool, zeroConn, lockSQL, 0, ownBound, pastOwnBound)
	})
}

type lockWaitBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func assertLockWaitLiftsDefault(t *testing.T, holderPool *Pool, waiterConn lockWaitBeginner, lockSQL string, wantDefault, waitPast time.Duration) {
	t.Helper()
	ctx := context.Background()
	holder, err := holderPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, lockSQL); err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	waiter, err := waiterConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's transaction: %v", err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	if before := lockWaitTimeoutIn(t, waiter); before != wantDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want %s", before, wantDefault)
	}
	var pid uint32
	if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the waiter's backend: %v", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- ExecLockWait(ctx, waiter, lockSQL) }()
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
	testwait.Span(t, waitPast, lockWaitSpanWhy)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	if err := testwait.Receive(t, "the wait to answer once the lock was let go", waited); err != nil {
		t.Fatalf("the wait answered %v after waiting %s past %s, want nil", err, waitPast, wantDefault)
	}
	if after := lockWaitTimeoutIn(t, waiter); after != wantDefault {
		t.Fatalf("statement_timeout = %s after the wait, want %s back", after, wantDefault)
	}
}

func assertLockWaitKeepsOwnBound(t *testing.T, holderPool *Pool, waiterConn lockWaitBeginner, lockSQL string, wantDefault, ownBound, pastBound time.Duration) {
	t.Helper()
	ctx := context.Background()
	holder, err := holderPool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, lockSQL); err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	waiter, err := waiterConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's transaction: %v", err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	if initial := lockWaitTimeoutIn(t, waiter); initial != wantDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want %s", initial, wantDefault)
	}
	if _, err := waiter.Exec(ctx, StatementTimeoutSetting(ownBound)); err != nil {
		t.Fatalf("set the waiter transaction's own bound: %v", err)
	}
	var pid uint32
	if err := waiter.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the waiter's backend: %v", err)
	}
	waited := make(chan error, 1)
	began := time.Now()
	go func() { waited <- ExecLockWait(ctx, waiter, lockSQL) }()
	var errWait error
	var answered bool
	testwait.Until(t, "the waiter to queue behind the held lock or answer", func() (bool, bool) {
		select {
		case errWait = <-waited:
			answered = true
			return true, true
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
	if !answered {
		select {
		case errWait = <-waited:
		case <-time.After(pastBound):
			_ = holder.Commit(ctx)
			errWait = testwait.Receive(t, "the wait to answer once the lock was let go", waited)
			t.Fatalf("the wait did not end within %s under the transaction's own %s bound (answered %v after release)", pastBound, ownBound, errWait)
		}
	}
	elapsed := time.Since(began)
	var pgErr *pgconn.PgError
	if !errors.As(errWait, &pgErr) || pgErr.Code != "57014" || !strings.Contains(pgErr.Message, "statement timeout") {
		t.Fatalf("the wait answered %v after %s, want SQLSTATE 57014 (statement timeout) at %s", errWait, elapsed, ownBound)
	}
	if elapsed < ownBound {
		t.Fatalf("the wait ended with 57014 after %s, before %s", elapsed, ownBound)
	}
}
