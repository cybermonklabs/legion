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
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lockWaitRoleDefault    = 200 * time.Millisecond
	lockWaitPastTheDefault = 500 * time.Millisecond
	lockWaitSpanWhy        = "no state shows whether the role's default statement_timeout will cut a wait that queued behind the lock, since the waiter stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's release, ends the wait, so the holder keeps the lock past that default before it lets go"
)

// Each owner lock that waits, the machine-login approvals' lock, a write phase's lock wait
// (WriteBatch.QueueLockWait), the search items lock, the BM25 counts fill's row lock, the
// priority_members lock, the snippet cache's publication lock and a pending GitHub link's row
// lock wait for their holder past the role's default statement_timeout and give their transaction
// back the bound in force before (lockOwnersAt, ExecLockWait): the owner's writer - a block-index
// pass over a large document among them - holds its lock through its whole transaction, as a
// search items batch, a BM25 counts fill batch, a priority_members recompute or fill batch, a
// snippet publication and a link completion hold
// theirs. The role's default is lockWaitRoleDefault on the test's database; each row holds the
// lock in one transaction, runs
// the wait in another and lets the lock go lockWaitPastTheDefault after the waiter's backend
// queued behind it. The wait answers nil, and its transaction reads the role's default again. A
// shared wait waits behind an exclusive hold.
//
//nolint:paralleltest // every statement of each row runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestTheOwnerLocksWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	s, owners := openOwnerLockStore(t)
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
	if _, err := s.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('message', 'lock-wait', now(), 'message', 'lock-wait', 'small', ''::tsvector)`); err != nil {
		t.Fatalf("record the search item whose row the BM25 fill's lock waits on: %v", err)
	}
	searchItemRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from search_items where (kind, id) = ('message', 'lock-wait') for update`)
		return err
	}
	bm25FillRows := func(ctx context.Context, tx pgx.Tx) error {
		return lockBM25CountsFillRows(ctx, tx, []string{"message"}, []string{"lock-wait"})
	}
	snippetCache := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockGitHubSnippetCache().Exec(ctx, tx)
		return err
	}
	for _, row := range []struct {
		name       string
		hold, wait func(context.Context, pgx.Tx) error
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
		{name: "the BM25 fill batch's rows (lockBM25CountsFillRows)", hold: searchItemRow, wait: bm25FillRows},
		{name: "the priority_members lock (lockPriorityMembers)", hold: lockPriorityMembers, wait: lockPriorityMembers},
		{name: "the snippet cache's publication (advisorystore.LockGitHubSnippetCache)", hold: snippetCache, wait: snippetCache},
		{name: "a pending GitHub link's row (lockPendingLink)", hold: pendingLink, wait: pendingLink},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, waiter := beginLockWaitPair(t, slow.Pool, row.hold, lockWaitConnection(t, slow.Pool), row.wait)
			if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
			}
			pid := waiter.Conn().PgConn().PID()
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, waiter) }()
			testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the wait answered %v before it queued behind the held lock", err)
				default:
				}
				queued := lockWaitQueued(t, holder, pid)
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
//
//nolint:paralleltest // every statement of each row runs under the role's default of 200 ms.
func TestALockWaitWhosePrepareQueuesBehindATableLockWaitsPastTheRolesDefault(t *testing.T) {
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
		name   string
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
//
//nolint:paralleltest // its ends-at-the-bound subtests hold a wait to ending within 500 ms (pastBound) of queuing under the transaction's own 200 ms bound, a wall-clock bound parallel tests' load could push past.
func TestALockWaitKeepsATransactionsOwnBound(t *testing.T) {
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
			holder, waiter := beginLockWaitPair(t, bounded.Pool, execLock(lockSQL), lockWaitConnection(t, bounded.Pool), wait.wait)
			if initial := lockWaitTimeoutIn(t, waiter); initial != RoleStatementTimeout {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", initial, RoleStatementTimeout)
			}
			if _, err := waiter.Exec(ctx, StatementTimeoutSetting(ownBound)); err != nil {
				t.Fatalf("set the waiter transaction's own bound: %v", err)
			}
			pid := waiter.Conn().PgConn().PID()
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
				queued := lockWaitQueued(t, holder, pid)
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
			holder, waiter := beginLockWaitPair(t, bounded.Pool, execLock(lockSQL), lockWaitConnection(t, bounded.Pool), wait.wait)
			if _, err := waiter.Exec(ctx, StatementTimeoutSetting(keptBound)); err != nil {
				t.Fatalf("set the waiter transaction's own bound: %v", err)
			}
			pid := waiter.Conn().PgConn().PID()
			waited := make(chan error, 1)
			go func() { waited <- wait.wait(ctx, waiter) }()
			testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the wait answered %v before it queued behind the held lock", err)
				default:
				}
				queued := lockWaitQueued(t, holder, pid)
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
//
//nolint:paralleltest // every statement runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), and its keeps-a-bound subtests hold a wait to ending within 600 ms (pastBound) of queuing under a 300 ms bound (assertLockWaitKeepsOwnBound): wall-clock bounds parallel tests' load could push past.
func TestALockWaitFallsBackToPgSettingsWhenTheRecordedDefaultIsAbsent(t *testing.T) {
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
//
//nolint:paralleltest // its connections run under role defaults of 200 ms and 300 ms (testdb.WithRoleStatementTimeout), and its keeps-a-bound subtests hold a wait to ending within 500 ms (pastOwnBound) of queuing under a 150 ms bound (assertLockWaitKeepsOwnBound): wall-clock bounds parallel tests' load could push past.
func TestConnectionsAcrossARoleDefaultChangeEachLiftTheirOwnDefault(t *testing.T) {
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
	beforeConn, err := beforePool.Acquire(ctx)
	if err != nil {
		t.Fatalf("open a connection before the role default changes: %v", err)
	}
	t.Cleanup(beforeConn.Release)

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

// In the first two subtests, a statement a lock wait prepared under its lift, whose result type a
// migration then changed, fails at most one statement on its connection
// (advisorystore.RefreshLiftedPrepares, which PoolConfig and Connect install). The keyword spec
// vector restore locks the keyword fill's cursor through ExecLockWaitTag, and the fill reads that
// cursor with the same text bare: pgx runs the statement the lift prepared for both, and once a
// column it returns changed type, the server answers each run of it SQLSTATE 0A000 (cached plan
// must not change result type). Those two subtests run such a lock wait, of a statement that reads
// a row's varchar column, change that column to text from another session, and then send the same
// text bare. On a pool of PoolConfig's with one connection, the first bare read may answer 0A000,
// and the next bare read and the next lock wait answer the row. On a connection of Connect's, a
// bare read that answers 0A000 leaves the connection closed. Without the hook, every later
// statement of that text on the connection answers 0A000. The last three see a statement of another
// text whose plan changed answer 0A000 as pgx answers it and leave the connection open, so its
// caller goes on: on a connection of Connect's that prepared a lock wait under its lift, a read of
// another table whose column changed type answers 0A000, and the connection stays open and answers
// the next read. So it does when that read is bare, when it runs in a batch between the save and
// the restore of a bound, texts the lock wait prepared under its lift, and when it runs outside
// pgx's queries and batches, as a statement prepared and run through the PgConn, which the
// registry's tracer does not see.
func TestAStatementALockWaitPreparedFailsOnceOnAConnectionAfterItsResultTypeChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openEmptyTestStore(t)
	staleTable := func(t *testing.T, table string) (lockSQL string, change func()) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `create table `+table+` (id int primary key, name varchar(20)); insert into `+table+` values (1, 'one')`); err != nil {
			t.Fatalf("create the table the lock statement reads: %v", err)
		}
		return `select name from ` + table + ` where id = 1 for update`, func() {
			if _, err := s.Pool.Exec(ctx, `alter table `+table+` alter column name type text`); err != nil {
				t.Fatalf("change the column's type: %v", err)
			}
		}
	}
	wait := func(t *testing.T, on lockWaitBeginner, lockSQL string) error {
		t.Helper()
		tx, err := on.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the lock wait's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		tag, err := ExecLockWaitTag(ctx, tx, lockSQL)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("ExecLockWaitTag answered the tag " + tag.String() + ", not the lock statement's one row")
		}
		return err
	}
	read := func(t *testing.T, on lockWaitBeginner, lockSQL string) (string, error) {
		t.Helper()
		tx, err := on.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the bare read's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var name string
		err = tx.QueryRow(ctx, lockSQL).Scan(&name)
		return name, err
	}
	cachedPlanChanged := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "0A000"
	}
	t.Run("a pool of PoolConfig's", func(t *testing.T) {
		lockSQL, change := staleTable(t, "lifted_stale_pool")
		config := s.Pool.Config()
		config.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a pool of one connection: %v", err)
		}
		t.Cleanup(pool.Close)
		if err := wait(t, pool, lockSQL); err != nil {
			t.Fatalf("the lock wait before the change answered %v, want nil", err)
		}
		change()
		if _, err := read(t, pool, lockSQL); err != nil && !cachedPlanChanged(err) {
			t.Fatalf("the first bare read after the change answered %v, want nil or SQLSTATE 0A000", err)
		}
		if name, err := read(t, pool, lockSQL); err != nil || name != "one" {
			t.Fatalf("the second bare read after the change answered %q, %v, want %q, nil: a statement a lock wait prepared fails one statement on its connection", name, err, "one")
		}
		if err := wait(t, pool, lockSQL); err != nil {
			t.Fatalf("the lock wait after the change answered %v, want nil", err)
		}
	})
	t.Run("a connection of Connect's", func(t *testing.T) {
		lockSQL, change := staleTable(t, "lifted_stale_connect")
		conn, err := Connect(ctx, s.Pool.Config().ConnString(), "dispatch-test-lifted-stale")
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		if err := wait(t, conn, lockSQL); err != nil {
			t.Fatalf("the lock wait before the change answered %v, want nil", err)
		}
		change()
		if _, err := read(t, conn, lockSQL); err != nil {
			if !cachedPlanChanged(err) {
				t.Fatalf("the bare read after the change answered %v, want nil or SQLSTATE 0A000", err)
			}
			if !conn.IsClosed() {
				t.Fatal("the bare read answered SQLSTATE 0A000 and left its connection open, where every later statement of that text answers 0A000")
			}
		}
	})
	for _, tc := range []struct {
		name, table string
		// prime prepares the statement that send runs, where send does not prepare it.
		prime, send func(t *testing.T, conn *pgx.Conn, otherSQL string) error
	}{
		{name: "another text", table: "lifted_kept_bare", send: func(t *testing.T, conn *pgx.Conn, otherSQL string) error {
			_, err := read(t, conn, otherSQL)
			return err
		}},
		{name: "another text in a bounded batch", table: "lifted_kept_batch", send: func(t *testing.T, conn *pgx.Conn, otherSQL string) error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the bounded batch's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var batch pgx.Batch
			restore := queueAround(func(sql string) { batch.Queue(sql) }, StatementTimeoutConfig(time.Minute))
			var name string
			batch.Queue(otherSQL).QueryRow(func(row pgx.Row) error { return row.Scan(&name) })
			restore()
			return tx.SendBatch(ctx, &batch).Close()
		}},
		{name: "another text outside pgx's queries and batches", table: "lifted_kept_untraced", prime: func(t *testing.T, conn *pgx.Conn, otherSQL string) error {
			_, err := conn.PgConn().Prepare(ctx, "lifted_kept_untraced", otherSQL, nil)
			return err
		}, send: func(t *testing.T, conn *pgx.Conn, otherSQL string) error {
			return conn.PgConn().ExecPrepared(ctx, "lifted_kept_untraced", nil, nil, nil).Read().Err
		}},
	} {
		t.Run(tc.name+" on a connection of Connect's", func(t *testing.T) {
			lockSQL, _ := staleTable(t, tc.table+"_lock")
			otherSQL, change := staleTable(t, tc.table+"_other")
			conn, err := Connect(ctx, s.Pool.Config().ConnString(), "dispatch-test-"+strings.ReplaceAll(tc.table, "_", "-"))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			if err := wait(t, conn, lockSQL); err != nil {
				t.Fatalf("the lock wait answered %v, want nil", err)
			}
			if tc.prime != nil {
				if err := tc.prime(t, conn, otherSQL); err != nil {
					t.Fatalf("the other text's preparation answered %v, want nil", err)
				}
			}
			if err := tc.send(t, conn, otherSQL); err != nil {
				t.Fatalf("the other text before the change answered %v, want nil", err)
			}
			change()
			if err := tc.send(t, conn, otherSQL); !cachedPlanChanged(err) {
				t.Fatalf("the other text after the change answered %v, want SQLSTATE 0A000", err)
			}
			if conn.IsClosed() {
				t.Fatal("a statement of a text no lock wait prepared answered SQLSTATE 0A000 and closed its connection")
			}
			if name, err := read(t, conn, otherSQL); err != nil || name != "one" {
				t.Fatalf("the next read answered %q, %v, want %q, nil", name, err, "one")
			}
		})
	}
}

type lockWaitBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func lockWaitConnection(t *testing.T, pool *Pool) *pgxpool.Conn {
	t.Helper()
	connection, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take a connection for the lock-wait test: %v", err)
	}
	t.Cleanup(connection.Release)
	return connection
}

func lockWaitQueued(t *testing.T, holder pgx.Tx, pid uint32) bool {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), `
		select exists (select 1 from pg_locks where pid = $1 and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))
	`, pid).Scan(&queued); err != nil {
		t.Fatalf("read whether the waiter queued behind the holder: %v", err)
	}
	return queued
}

func execLock(lockSQL string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, lockSQL)
		return err
	}
}

func execLockWait(lockSQL string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error { return ExecLockWait(ctx, tx, lockSQL) }
}

func beginLockWaitPair(t *testing.T, holderPool *Pool, hold func(context.Context, pgx.Tx) error, waiterConn lockWaitBeginner, wait func(context.Context, pgx.Tx) error) (holder, waiter pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	holding := lockWaitConnection(t, holderPool)
	testdb.Warm(t, holding, func(ctx context.Context, tx pgx.Tx) error {
		if err := hold(ctx, tx); err != nil {
			return err
		}
		lockWaitQueued(t, tx, 0)
		return nil
	})
	testdb.Warm(t, waiterConn, func(ctx context.Context, tx pgx.Tx) error {
		lockWaitTimeoutIn(t, tx)
		return wait(ctx, tx)
	})
	holder, err := holding.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the lock: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := hold(ctx, holder); err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	waiter, err = waiterConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the waiter's transaction: %v", err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	return holder, waiter
}

func assertLockWaitLiftsDefault(t *testing.T, holderPool *Pool, waiterConn lockWaitBeginner, lockSQL string, wantDefault, waitPast time.Duration) {
	t.Helper()
	ctx := context.Background()
	holder, waiter := beginLockWaitPair(t, holderPool, execLock(lockSQL), waiterConn, execLockWait(lockSQL))
	if before := lockWaitTimeoutIn(t, waiter); before != wantDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want %s", before, wantDefault)
	}
	pid := waiter.Conn().PgConn().PID()
	waited := make(chan error, 1)
	go func() { waited <- ExecLockWait(ctx, waiter, lockSQL) }()
	testwait.Until(t, "the waiter to queue behind the held lock", func() (bool, bool) {
		select {
		case err := <-waited:
			t.Fatalf("the wait answered %v before it queued behind the held lock", err)
		default:
		}
		queued := lockWaitQueued(t, holder, pid)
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
	holder, waiter := beginLockWaitPair(t, holderPool, execLock(lockSQL), waiterConn, execLockWait(lockSQL))
	if initial := lockWaitTimeoutIn(t, waiter); initial != wantDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want %s", initial, wantDefault)
	}
	if _, err := waiter.Exec(ctx, StatementTimeoutSetting(ownBound)); err != nil {
		t.Fatalf("set the waiter transaction's own bound: %v", err)
	}
	pid := waiter.Conn().PgConn().PID()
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
		queued := lockWaitQueued(t, holder, pid)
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
