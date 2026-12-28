package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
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
// (WriteBatch.QueueLockWait), the search items lock, the BM25 counts fill's row lock, the snippet
// cache's publication lock and a pending GitHub link's row lock wait for their holder past the
// role's default statement_timeout and give their transaction back the bound in force before
// (lockOwnersAt, ExecLockWait): the owner's writer - a block-index pass over a large document
// among them - holds its lock through its whole transaction, as a search items batch, a BM25
// counts fill batch, a snippet publication and a link completion hold theirs. The role's default
// is lockWaitRoleDefault on the test's database; each row holds the lock in one transaction, runs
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
			b.QueueLockWait("take the test's lock", `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-write-phase'))`)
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
	var primaryBound int64
	for _, row := range []struct {
		name       string
		hold, wait func(context.Context, pgx.Tx) error
		between    *int64
	}{
		{name: "an owner (LockOwner)", hold: lock(owners.issueA), wait: func(ctx context.Context, tx pgx.Tx) error {
			return LockOwner(ctx, tx, owners.issueA)
		}},
		{name: "several owners (LockOwners)", hold: lock(owners.issueB), wait: lock(owners.all()...)},
		{name: "queued primary owners and their retake", hold: lock(owners.issueA), between: &primaryBound, wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueLockOwners(b, "", owners.issueB, owners.issueA, owners.issueB)
				b.Queue("read the bound after primary owners", `select setting::bigint from pg_settings where name = 'statement_timeout'`).QueryRow(func(row pgx.Row) error {
					return row.Scan(&primaryBound)
				})
				QueueLockOwner(b, owners.issueA)
				return nil
			})
		}},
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
		{name: "the snippet cache's publication (lockSnippetCachePublication)", hold: lockSnippetCachePublication, wait: lockSnippetCachePublication},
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
			if row.between != nil && *row.between != lockWaitRoleDefault.Milliseconds() {
				t.Fatalf("the statement after primary acquisition ran under %d ms, want %d", *row.between, lockWaitRoleDefault.Milliseconds())
			}
			if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, lockWaitRoleDefault)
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
//nolint:paralleltest // each wait that is to succeed has to end inside its transaction's own bound (keptBound), two thirds of the role's 30 s (RoleStatementTimeout), a wall-clock bound parallel tests' load could push past.
func TestALockWaitKeepsATransactionsOwnBound(t *testing.T) {
	ctx := context.Background()
	s, owners := openOwnerLockStore(t)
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
	if _, err := s.Pool.Exec(ctx, `
		alter function public.owner_lock(text, integer, text[], double precision, double precision) rename to owner_lock_itself;
		create function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
			legacy_window_secs double precision, mark_window_secs double precision)
		returns table (locked_key text, legacy_fleet boolean) language plpgsql as $$
		begin
			perform set_config('dispatch.test_owner_lock_bounds',
				coalesce(current_setting('dispatch.test_owner_lock_bounds', true), '') || '/' || setting, true)
			from pg_settings where name = 'statement_timeout';
			return query select * from public.owner_lock_itself(lock_mode, lock_namespace, lock_keys, legacy_window_secs, mark_window_secs);
		end $$
	`); err != nil {
		t.Fatalf("record the statement_timeout of each owner lock where it is taken: %v", err)
	}

	const lockSQL = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-kept-bound'))`
	const (
		ownBound  = 200 * time.Millisecond
		keptBound = RoleStatementTimeout * 2 / 3
	)
	for _, wait := range []struct {
		name string
		hold func(context.Context, pgx.Tx) error
		wait func(lockSQL string) func(context.Context, pgx.Tx) error
		want string
	}{
		{name: "ExecLockWait", wait: execLockWait},
		{name: "WriteBatch.QueueLockWait", wait: func(lockSQL string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				return RunWrite(ctx, tx, func(b *WriteBatch) error {
					b.QueueLockWait("take the test's lock", lockSQL)
					return nil
				})
			}
		}},
		{name: "queued primary owners and their retake", hold: func(ctx context.Context, tx pgx.Tx) error {
			return LockOwners(ctx, tx, owners.issueA)
		}, want: "record attribution: lock owners [issue:FLT-2 issue:FLT-1]: ", wait: func(string) func(context.Context, pgx.Tx) error {
			return func(ctx context.Context, tx pgx.Tx) error {
				return RunWrite(ctx, tx, func(b *WriteBatch) error {
					QueueLockOwners(b, "record attribution", owners.issueB, owners.issueA)
					QueueLockOwner(b, owners.issueA)
					return nil
				})
			}
		}},
	} {
		t.Run(wait.name+" ends at the transaction's own bound", func(t *testing.T) {
			if wait.hold == nil {
				assertLockWaitKeepsOwnBound(t, bounded.Pool, lockWaitConnection(t, bounded.Pool), lockSQL, wait.wait, RoleStatementTimeout, ownBound)
				return
			}
			_, waiter := beginLockWaitPair(t, bounded.Pool, wait.hold, lockWaitConnection(t, bounded.Pool), wait.wait(lockSQL))
			if initial := lockWaitTimeoutIn(t, waiter); initial != RoleStatementTimeout {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", initial, RoleStatementTimeout)
			}
			assertLockWaitEndsAtOwnBound(t, waiter, wait.wait(lockSQL), ownBound, wait.want)
		})
		t.Run(wait.name+" keeps the transaction's own bound after a wait that succeeds", func(t *testing.T) {
			hold := wait.hold
			if hold == nil {
				hold = execLock(lockSQL)
			}
			holder, waiter := beginLockWaitPair(t, bounded.Pool, hold, lockWaitConnection(t, bounded.Pool), wait.wait(lockSQL))
			if _, err := waiter.Exec(ctx, StatementTimeoutSetting(keptBound)); err != nil {
				t.Fatalf("set the waiter transaction's own bound: %v", err)
			}
			pid := waiter.Conn().PgConn().PID()
			waited := make(chan error, 1)
			go func() { waited <- wait.wait(lockSQL)(ctx, waiter) }()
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
			if wait.hold == nil {
				return
			}
			var ran string
			if err := waiter.QueryRow(ctx, `select coalesce(current_setting('dispatch.test_owner_lock_bounds', true), '')`).Scan(&ran); err != nil {
				t.Fatalf("read the statement_timeout the primary owners' lock ran under: %v", err)
			}
			if want := fmt.Sprintf("/%d", keptBound.Milliseconds()); ran != want {
				t.Fatalf("the primary owners' lock ran under statement_timeout %q (ms, one for each), want %q: the transaction's own bound", ran, want)
			}
		})
	}
}

// A lock wait's prepare runs under its lift. pgx prepares each statement new to a connection in a
// round trip of its own, before the batch that holds it runs, so a lift queued in the lock's own
// batch is not yet in force while the lock's parse waits for a table lock. Each holder keeps
// its table in access exclusive mode for lockWaitPastTheDefault under a role default
// of lockWaitRoleDefault. Each transactional lock names that table in SQL no connection has
// prepared: ExecLockWait and a LockBatch's QueueLockWait sent through SendBatch. A write phase
// queues two table-naming locks in the same lifted part, whose prepares both outwait the default
// before either lock executes. An advisory wait before a row-lock wait does not protect that
// row-lock's prepare until its own lift ends the unlifted part. The session-level row names no
// relation and waits behind an advisory lock instead. Each wait answers nil, both write-phase
// rows are locked afterwards, and the bound afterwards is the role's default.
//
//nolint:paralleltest // every statement of each row runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestALockWaitsPrepareRunsUnderItsLift(t *testing.T) {
	ctx := context.Background()
	s, owners := openOwnerLockStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `
		create table lock_wait_prepare (id int primary key); insert into lock_wait_prepare values (1);
		create table lock_wait_prepare_second (id int primary key); insert into lock_wait_prepare_second values (1);
		create table public.text (hashtext pg_catalog.text);
		create function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.text) returns void language sql as $$
			select pg_catalog.pg_advisory_xact_lock($1, pg_catalog.hashtext($2)) $$`); err != nil {
		t.Fatalf("create the tables the holders lock: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, lockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", lockWaitRoleDefault, err)
	}
	opened, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool at the role's default: %v", err)
	}
	t.Cleanup(opened.Close)
	slow := NewPool(opened)

	const boundInForce = `select setting::bigint from pg_settings where name = 'statement_timeout'`
	warmHelpers := func(ctx context.Context, tx pgx.Tx) error {
		lockWaitTimeoutIn(t, tx)
		if err := ExecLockWait(ctx, tx, `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-prepare-warm'))`); err != nil {
			return err
		}
		return LockOwner(ctx, tx, owners.issueB)
	}
	holdTable := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `lock table lock_wait_prepare in access exclusive mode`)
		return err
	}
	rowLocked := func(t *testing.T, table string) bool {
		t.Helper()
		var free int
		if err := s.Pool.QueryRow(ctx, `select count(*) from (select from `+table+` where id = 1 for share skip locked) as free`).Scan(&free); err != nil {
			t.Fatalf("read whether a transaction holds the row of %s: %v", table, err)
		}
		return free == 0
	}
	for _, row := range []struct {
		name        string
		publicFirst bool
		hold        func(context.Context, pgx.Tx) error
		wait        func(context.Context, pgx.Tx) error
	}{
		{name: "ExecLockWait", wait: func(ctx context.Context, tx pgx.Tx) error {
			return ExecLockWait(ctx, tx, `select 1 from lock_wait_prepare where id = $1 for no key update`, 1)
		}},
		{name: "a lock batch's lock wait (QueueLockWait, SendBatch)", wait: func(ctx context.Context, tx pgx.Tx) error {
			batch := &LockBatch{}
			QueueLockWait(batch, "take the queued lock", `select 1 from lock_wait_prepare as queued_wait where id = $1 for no key update`, 1)
			return SendBatch(ctx, tx, batch)
		}},
		{name: "a qualified clause word before a comma-table", wait: func(ctx context.Context, tx pgx.Tx) error {
			return ExecLockWait(ctx, tx, `select pg_catalog.pg_advisory_xact_lock(t.id)
				from (values (1)) v("offset") join (values (1)) w(n)
					on v.offset = w.n, lock_wait_prepare t`)
		}},
		{name: "a record function's composite descriptor", wait: func(ctx context.Context, tx pgx.Tx) error {
			batch := &LockBatch{}
			QueueLockWait(batch, "", `select pg_catalog.pg_advisory_xact_lock(id)
				from pg_catalog.jsonb_populate_record(NULL::lock_wait_prepare, '{"id":1}')`)
			return SendBatch(ctx, tx, batch)
		}},
		{name: "a composite row's field descriptor", wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				b.QueueLockWait("", `select pg_catalog.pg_advisory_xact_lock((ROW(1)::lock_wait_prepare).id)`)
				return nil
			})
		}},
		{name: "an advisory lock before a write phase's row lock", wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				b.QueueLockWait("take the advisory lock", `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-advisory-before-row'))`)
				b.QueueLockWait("take the row lock", `select 1 from lock_wait_prepare as after_advisory where id = $1 for no key update`, 1)
				return nil
			})
		}},
		{name: "primary owners before a cold legacy retake", publicFirst: true, hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table public.text in access exclusive mode`)
			return err
		}, wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				owner := Owner{Kind: "(issue", Key: "cold-primary)"}
				QueueLockOwners(b, "", owner)
				QueueLockOwner(b, owner)
				b.Queue("read the restored bound", boundInForce).QueryRow(func(row pgx.Row) error {
					var bound int64
					if err := row.Scan(&bound); err != nil {
						return err
					}
					if bound != lockWaitRoleDefault.Milliseconds() {
						return fmt.Errorf("the legacy retake left statement_timeout at %d ms, want %d", bound, lockWaitRoleDefault.Milliseconds())
					}
					return nil
				})
				return nil
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			holding := lockWaitConnection(t, slow)
			config := slow.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			if row.publicFirst {
				config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
			}
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatalf("open a fresh pool for a cold prepare: %v", err)
			}
			t.Cleanup(opened.Close)
			waiting := lockWaitConnection(t, NewPool(opened))
			testdb.Warm(t, holding, func(_ context.Context, tx pgx.Tx) error {
				lockWaitQueued(t, tx, 0)
				return nil
			})
			testdb.Warm(t, waiting, warmHelpers)
			holder := beginLockWaitSide(t, holding, "hold the table")
			hold := row.hold
			if hold == nil {
				hold = holdTable
			}
			if err := hold(ctx, holder); err != nil {
				t.Fatalf("hold the table: %v", err)
			}
			waiter := beginLockWaitSide(t, waiting, "wait")
			if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
			}
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, waiter) }()
			waitPastTheDefault(t, holder, waiter.Conn().PgConn().PID(), waited)
			if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
				t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, lockWaitRoleDefault)
			}
		})
	}
	t.Run("a session-level lock wait (ExecSessionLockWait)", func(t *testing.T) {
		holding, waiting := lockWaitConnection(t, slow), lockWaitConnection(t, slow)
		testdb.Warm(t, holding, func(_ context.Context, tx pgx.Tx) error {
			lockWaitQueued(t, tx, 0)
			return nil
		})
		holder := beginLockWaitSide(t, holding, "hold the advisory lock")
		const lock = `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('dispatch-test-session-wait'))`
		const unlock = `select pg_advisory_unlock(hashtext('dispatch-test-session-wait'))`
		if _, err := holder.Exec(ctx, lock); err != nil {
			t.Fatalf("hold the session's lock: %v", err)
		}
		exited := make(chan struct{})
		waited := make(chan error, 1)
		go func() {
			defer close(exited)
			waited <- ExecSessionLockWait(ctx, waiting, lock)
		}()
		t.Cleanup(func() {
			_ = holding.Conn().Close(context.Background())
			<-exited
			_ = waiting.Conn().Close(context.Background())
		})
		testwait.Until(t, "the session-level waiter to queue behind the holder", func() (bool, bool) {
			select {
			case err := <-waited:
				t.Fatalf("the session-level wait answered %v before it queued behind the holder", err)
			default:
			}
			queued := lockWaitQueued(t, holder, waiting.Conn().PgConn().PID())
			return queued, queued
		})
		testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
		select {
		case err := <-waited:
			t.Fatalf("the session-level wait answered %v while its holder kept the lock past the role's default", err)
		default:
		}
		var unlocked bool
		if err := holder.QueryRow(ctx, unlock).Scan(&unlocked); err != nil || !unlocked {
			t.Fatalf("free the holder's session lock: %t, %v", unlocked, err)
		}
		if err := testwait.Receive(t, "the session-level wait to take the freed lock", waited); err != nil {
			t.Fatalf("take the session's lock after its holder released it: %v", err)
		}
		if err := waiting.QueryRow(ctx, unlock).Scan(&unlocked); err != nil || !unlocked {
			t.Fatalf("free the waiter's session lock: %t, %v", unlocked, err)
		}
		var milliseconds int64
		if err := waiting.QueryRow(ctx, boundInForce).Scan(&milliseconds); err != nil {
			t.Fatalf("read the session's statement_timeout after the wait: %v", err)
		}
		if after := time.Duration(milliseconds) * time.Millisecond; after != lockWaitRoleDefault {
			t.Fatalf("statement_timeout = %s on the session after the wait, want the role's default %s: the lift outlived the wait", after, lockWaitRoleDefault)
		}
	})
	t.Run("two lock waits of a write phase (WriteBatch.QueueLockWait)", func(t *testing.T) {
		holdingFirst, holdingSecond, waiting := lockWaitConnection(t, slow), lockWaitConnection(t, slow), lockWaitConnection(t, slow)
		for _, holding := range []*pgxpool.Conn{holdingFirst, holdingSecond} {
			testdb.Warm(t, holding, func(_ context.Context, tx pgx.Tx) error {
				lockWaitQueued(t, tx, 0)
				return nil
			})
		}
		testdb.Warm(t, waiting, warmHelpers)
		first := beginLockWaitSide(t, holdingFirst, "hold the first table")
		if err := holdTable(ctx, first); err != nil {
			t.Fatalf("hold the first table: %v", err)
		}
		second := beginLockWaitSide(t, holdingSecond, "hold the second table")
		if _, err := second.Exec(ctx, `lock table lock_wait_prepare_second in access exclusive mode`); err != nil {
			t.Fatalf("hold the second table: %v", err)
		}
		waiter := beginLockWaitSide(t, waiting, "wait")
		if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
			t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
		}
		var between int64
		waited := make(chan error, 1)
		go func() {
			waited <- RunWrite(ctx, waiter, func(b *WriteBatch) error {
				b.QueueLockWait("take the first lock", `select 1 from lock_wait_prepare as first_wait where id = $1 for no key update`, 1)
				b.Queue("read the bound in force", boundInForce).QueryRow(func(row pgx.Row) error { return row.Scan(&between) })
				b.QueueLockWait("take the second lock", `select 1 from lock_wait_prepare_second as second_wait where id = $1 for no key update`, 1)
				return nil
			})
		}()
		pid := waiter.Conn().PgConn().PID()
		releasePastTheDefault(t, first, pid, waited)
		testwait.Until(t, "the waiter to queue behind the second held table", func() (bool, bool) {
			select {
			case err := <-waited:
				t.Fatalf("the wait answered %v before it queued behind the second held table", err)
			default:
			}
			queued := lockWaitQueued(t, second, pid)
			return queued, queued
		})
		waitPastTheDefault(t, second, pid, waited)
		if got := time.Duration(between) * time.Millisecond; got != lockWaitRoleDefault {
			t.Fatalf("the statement between the two lock waits ran under statement_timeout %s, want the role's default %s back", got, lockWaitRoleDefault)
		}
		for _, table := range []string{"lock_wait_prepare", "lock_wait_prepare_second"} {
			if !rowLocked(t, table) {
				t.Fatalf("no transaction holds the row of %s after the wait answered, want the waiter's lock on it", table)
			}
		}
		if after := lockWaitTimeoutIn(t, waiter); after != lockWaitRoleDefault {
			t.Fatalf("statement_timeout = %s in the waiter's transaction after the wait, want the %s in force before it back", after, lockWaitRoleDefault)
		}
	})
}

// A GitHub GraphQL request waits for its installation's slot past the role's default
// statement_timeout (Pool.TakeGraphQLSlot): a request of another process keeps the slot until it
// has processed GitHub's response. Each side takes the slot through a pool of its own, as two
// processes do, since a second request of one pool waits at a local gate and sends no statement.
// The holder lets go lockWaitPastTheDefault after the other side's session queued behind it, and
// that side then holds the slot.
//
//nolint:paralleltest // each statement of both sides runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAGraphQLSlotWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	const installation = int64(7287)
	s := openEmptyTestStore(t)
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, lockWaitRoleDefault)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", lockWaitRoleDefault, err)
	}
	holding, waiting := legacyBindingPool(t, s, false), legacyBindingPool(t, s, false)
	lane, err := waiting.githubGraphQLPool(false)
	if err != nil {
		t.Fatalf("open the waiter's lane: %v", err)
	}
	var milliseconds int64
	if err := lane.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read the lane's statement_timeout: %v", err)
	}
	if before := time.Duration(milliseconds) * time.Millisecond; before != lockWaitRoleDefault {
		t.Fatalf("a session of the lane starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
	}

	release, err := holding.TakeGraphQLSlot(ctx, installation, false)
	if err != nil {
		t.Fatalf("hold the slot: %v", err)
	}
	letGo := sync.OnceFunc(release)
	t.Cleanup(letGo)
	waited := make(chan error, 1)
	go func() {
		taken, err := waiting.TakeGraphQLSlot(ctx, installation, false)
		if err == nil {
			taken()
		}
		waited <- err
	}()
	testwait.UntilBeforeAnswer(t, "the other side to queue behind the held slot", "TakeGraphQLSlot", waited, func() (bool, bool) {
		var queued bool
		if err := s.Pool.QueryRow(ctx, `
			select exists (select from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database()))
		`).Scan(&queued); err != nil {
			t.Fatalf("read whether the other side queued behind the held slot: %v", err)
		}
		return queued, queued
	})
	testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
	letGo()
	if err := testwait.Receive(t, "the other side to take the slot once it was let go", waited); err != nil {
		t.Fatalf("TakeGraphQLSlot answered %v after waiting %s past the role's default of %s, want nil: the wait lifts the session's default statement_timeout",
			err, lockWaitPastTheDefault, lockWaitRoleDefault)
	}
}

func beginLockWaitSide(t *testing.T, connection *pgxpool.Conn, side string) pgx.Tx {
	t.Helper()
	tx, err := connection.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that will %s: %v", side, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func waitPastTheDefault(t *testing.T, holder pgx.Tx, pid uint32, waited <-chan error) {
	t.Helper()
	releasePastTheDefault(t, holder, pid, waited)
	if err := testwait.Receive(t, "the wait to answer once the table was let go", waited); err != nil {
		t.Fatalf("the wait answered %v after waiting %s past the role's default of %s, want nil: its prepare ran under the role's default, not its lift",
			err, lockWaitPastTheDefault, lockWaitRoleDefault)
	}
}

func releasePastTheDefault(t *testing.T, holder pgx.Tx, pid uint32, waited <-chan error) {
	t.Helper()
	testwait.Until(t, "the waiter to queue behind the held table", func() (bool, bool) {
		select {
		case err := <-waited:
			t.Fatalf("the wait answered %v before it queued behind the held table", err)
		default:
		}
		queued := lockWaitQueued(t, holder, pid)
		return queued, queued
	})
	testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("let the table go: %v", err)
	}
}

func TestASessionLockStatementThatFailsLeavesNoLockOnThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `
		create function try_lock_then_fail(k bigint) returns boolean language plpgsql as $$
		begin
			perform pg_try_advisory_lock(k);
			raise exception 'failed after taking the lock';
		end $$`); err != nil {
		t.Fatalf("create the function that tries a lock and then fails: %v", err)
	}
	config := s.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(opened.Close)
	single := NewPool(opened)
	for _, row := range []struct {
		name string
		key  int64
		take func(*testing.T, context.Context, *pgxpool.Conn, int64) error
	}{
		{name: "a wait (ExecSessionLockWait)", key: 41001, take: func(t *testing.T, ctx context.Context, conn *pgxpool.Conn, key int64) error {
			t.Helper()
			if _, err := conn.Exec(ctx, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key); err != nil {
				t.Fatalf("take the first session advisory lock: %v", err)
			}
			holding := lockWaitConnection(t, s.Pool)
			if _, err := holding.Exec(ctx, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key+1); err != nil {
				t.Fatalf("hold the second advisory lock: %v", err)
			}
			defer func() { _, _ = holding.Exec(ctx, `select pg_catalog.pg_advisory_unlock($1::pg_catalog.int8)`, key+1) }()
			waited := make(chan error, 1)
			raw := conn.Conn()
			pid := raw.PgConn().PID()
			t.Cleanup(func() { _ = raw.Close(context.Background()) })
			go func() {
				waited <- ExecSessionLockWait(ctx, conn, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key+1)
			}()
			testwait.Until(t, "the session to hold the first lock and wait for the second", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the session answered %v before its first lock was granted", err)
				default:
				}
				var granted, queued bool
				if err := s.Pool.QueryRow(ctx, `select
					exists (select 1 from pg_catalog.pg_locks where pid = $1::pg_catalog.int4 and locktype = 'advisory'
						and classid = 0 and objid = $2::pg_catalog.int8 and objsubid = 1 and granted),
					exists (select 1 from pg_catalog.pg_locks where pid = $1::pg_catalog.int4 and locktype = 'advisory'
						and classid = 0 and objid = $3::pg_catalog.int8 and objsubid = 1 and not granted)
						and $4::pg_catalog.int4 = any(pg_catalog.pg_blocking_pids($1::pg_catalog.int4))`,
					pid, key, key+1, holding.Conn().PgConn().PID()).Scan(&granted, &queued); err != nil {
					t.Fatalf("read the granted and waiting session locks: %v", err)
				}
				return granted && queued, granted && queued
			})
			var canceled bool
			if err := s.Pool.QueryRow(ctx, `select pg_catalog.pg_cancel_backend($1::pg_catalog.int4)`, pid).Scan(&canceled); err != nil || !canceled {
				t.Fatalf("cancel backend %d from an independent session: sent %t, error %v", pid, canceled, err)
			}
			err := testwait.Receive(t, "the granted session lock's statement to fail on the backend cancel", waited)
			t.Logf("backend %d held its first lock and waited for its second; pg_cancel_backend sent, client context live", pid)
			return err
		}},
		{name: "a try (TrySessionLock)", key: 41002, take: func(_ *testing.T, ctx context.Context, conn *pgxpool.Conn, key int64) error {
			_, err := TrySessionLock(ctx, conn, `select try_lock_then_fail($1::pg_catalog.int8)`, key)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, err := single.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection: %v", err)
			}
			t.Cleanup(conn.Release)
			pid := conn.Conn().PgConn().PID()
			err = row.take(t, ctx, conn, row.key)
			var pgErr *pgconn.PgError
			if row.key == 41001 {
				if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || errors.Is(err, context.Canceled) {
					t.Fatalf("the statement answered %v, want PostgreSQL SQLSTATE 57014 with the client context live", err)
				}
				if ctx.Err() != nil {
					t.Fatalf("the client context ended: %v, want it live after PostgreSQL SQLSTATE 57014", ctx.Err())
				}
			} else if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "failed after taking the lock") {
				t.Fatalf("the statement answered %v, want the function's own failure", err)
			}
			t.Logf("backend %d's lock statement failed with PostgreSQL SQLSTATE %s", pid, ReadSQLState(err).PgError().Code)
			conn.Release()
			if idle := single.Stat().IdleConns(); idle != 0 {
				t.Errorf("release retained failed backend %d idle in the pool (idle=%d), want immediate retirement", pid, idle)
			}
			holders := func() []int32 {
				var pids []int32
				if err := s.Pool.QueryRow(ctx, `
					select coalesce(array_agg(pid), '{}') from pg_locks
					where locktype = 'advisory' and granted and classid = 0 and objid = $1 and objsubid = 1
						and database = (select oid from pg_database where datname = current_database())
				`, row.key).Scan(&pids); err != nil {
					t.Fatalf("read who holds the lock: %v", err)
				}
				return pids
			}
			next, err := single.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection again: %v", err)
			}
			again := next.Conn().PgConn().PID()
			next.Release()
			if again == pid {
				t.Fatalf("the pool handed out backend %d again, the session whose statement failed, and backends %v hold its lock: want that session closed", pid, holders())
			}
			aborttest.RequireBackendGone(t, s.Pool, pid)
			testwait.Until(t, "no backend to hold the failed statement's lock", func() (string, bool) {
				held := holders()
				return fmt.Sprintf("backends %v hold it", held), len(held) == 0
			})
		})
	}
}

func TestASessionLockWaitRefusesASessionInsideATransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	conn, wire := openSessionSenderPool(t, s.Pool.Config())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction on the connection: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const key = 41003
	const before = `select 41003`
	if _, err := tx.Exec(ctx, before); err != nil {
		t.Fatalf("leave a known last statement in the transaction: %v", err)
	}
	wire.reset()
	if err := ExecSessionLockWait(ctx, conn, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key); err == nil || len(wire.snapshot()) != 0 || conn.Conn().IsClosed() {
		t.Fatalf("the transactional session must refuse without sending or closing: error=%v, wire=%x, closed=%t", err, wire.snapshot(), conn.Conn().IsClosed())
	}
	var last string
	if err := s.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`,
		conn.Conn().PgConn().PID()).Scan(&last); err != nil || last != before {
		t.Fatalf("the refused session last sent %q, error %v; want %q unchanged", last, err, before)
	}
	var held bool
	if err := s.Pool.QueryRow(ctx, `
		select exists (select 1 from pg_locks where locktype = 'advisory' and classid = 0 and objid = $1 and objsubid = 1)
	`, key).Scan(&held); err != nil {
		t.Fatalf("read whether the lock is held: %v", err)
	}
	if held {
		t.Fatal("the refused wait left its lock held")
	}
	var still uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&still); err != nil || still != conn.Conn().PgConn().PID() {
		t.Fatalf("the refused connection no longer runs its transaction on the same backend: pid %d, error %v", still, err)
	}
}

func TestASessionLockWaitRefusesAStatementThatMayDependOnARelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table session_lock_relation (k bigint);
		insert into session_lock_relation values (41008);
		create function session_lock_key() returns bigint language sql as 'select 41008::bigint'`); err != nil {
		t.Fatalf("create the relation and function the refused statements name: %v", err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the table holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table session_lock_relation in access exclusive mode`); err != nil {
		t.Fatalf("hold the relation against cold prepares: %v", err)
	}
	for _, row := range []struct {
		name string
		sql  string
	}{
		{"a named table", `select pg_catalog.pg_advisory_lock(k) from session_lock_relation`},
		{"a qualified clause word", `select pg_catalog.pg_advisory_lock(t.k)
			from (values (1)) v("offset") join (values (1)) w(n)
				on v.offset = w.n, session_lock_relation t`},
		{"a record function's composite descriptor", `select pg_catalog.pg_advisory_lock(k)
			from pg_catalog.jsonb_populate_record(NULL::session_lock_relation, '{"k":41008}')`},
		{"a composite row's field descriptor", `select pg_catalog.pg_advisory_lock((ROW(41008)::session_lock_relation).k)`},
		{"an unknown function", `select pg_catalog.pg_advisory_lock(session_lock_key())`},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := s.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.RuntimeParams["statement_timeout"] = "200ms"
			wire := observeSessionLockWire(config)
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatalf("open a fresh pool with a bounded cold prepare: %v", err)
			}
			defer opened.Close()
			conn, err := opened.Acquire(ctx)
			if err != nil {
				t.Fatalf("open the cold session: %v", err)
			}
			defer conn.Release()
			pid := conn.Conn().PgConn().PID()
			const before = `select 41008`
			if _, err := conn.Exec(ctx, before); err != nil {
				t.Fatalf("leave a known last statement on the session: %v", err)
			}
			wire.reset()
			err = ExecSessionLockWait(ctx, conn, row.sql)
			var pgErr *pgconn.PgError
			if err == nil || errors.As(err, &pgErr) {
				t.Errorf("the unsafe session lock answered %v, want a pre-send refusal", err)
			}
			if sent := wire.snapshot(); len(sent) != 0 {
				t.Errorf("the refused statement sent protocol bytes: %x", sent)
			}
			var last string
			var locks int
			if err := s.Pool.QueryRow(ctx, `select query,
				(select count(*) from pg_locks where pid = $1 and locktype = 'advisory')
				from pg_stat_activity where pid = $1`, pid).Scan(&last, &locks); err != nil {
				t.Fatalf("read what the refused session sent and locked: %v", err)
			}
			if last != before || locks != 0 {
				t.Errorf("the refused session last sent %q and holds %d advisory locks, want %q and none", last, locks, before)
			}
			var still uint32
			if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&still); err != nil || still != pid {
				t.Fatalf("the refusal closed its session: pid %d, error %v; want backend %d still usable", still, err, pid)
			}
		})
	}
}

type sessionLockBatchTrace struct {
	queries int
	batches []*pgx.Batch
}

func (trace *sessionLockBatchTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	trace.queries++
	return ctx
}

func (*sessionLockBatchTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *sessionLockBatchTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	trace.batches = append(trace.batches, data.Batch)
	return ctx
}

func (*sessionLockBatchTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sessionLockBatchTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestASessionLockWaitTakesTheCallSitesLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	trace := &sessionLockBatchTrace{}
	if _, err := s.Pool.Exec(ctx, `
		create table public.text (k bigint);
		create function public.pg_advisory_lock(bigint) returns void language plpgsql as $$
			begin raise exception 'shadow advisory lock called'; end $$;
		create function public.hashtext(pg_catalog.text) returns integer language plpgsql as $$
			begin raise exception 'shadow hashtext called'; end $$;
		create function public.hashtextextended(pg_catalog.text, bigint) returns bigint language plpgsql as $$
			begin raise exception 'shadow hashtextextended called'; end $$;
		create function public.set_config(pg_catalog.text, pg_catalog.text, boolean)
			returns setof public.text language sql as 'select k from public.text';
		create function public.current_setting(pg_catalog.text) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow current_setting called'; end $$;
		create function public.current_setting(pg_catalog.text, boolean) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow current_setting called'; end $$;
		create function public.shadow_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow concatenation called'; end $$;
		create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text,
			function = public.shadow_concat)`); err != nil {
		t.Fatalf("create shadow functions, operator and composite type: %v", err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the composite type's table hold: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.text in access exclusive mode`); err != nil {
		t.Fatalf("hold the shadow type's table against cold prepares: %v", err)
	}
	config := s.Pool.Config()
	config.ConnConfig.Tracer = trace
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "5s"
	wire := observeSessionLockWire(config)
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool with the session-lock tracer: %v", err)
	}
	pool := NewPool(opened)
	t.Cleanup(opened.Close)
	legacyConfig := config.Copy()
	legacyConfig.ConnConfig.RuntimeParams["search_path"] = "pg_catalog, public"
	legacyOpened, err := pgxpool.NewWithConfig(ctx, legacyConfig)
	if err != nil {
		t.Fatalf("open a pool with ordinary catalog resolution: %v", err)
	}
	legacyPool := NewPool(legacyOpened)
	t.Cleanup(legacyOpened.Close)
	for _, row := range []struct {
		name string
		sql  string
		args []any
		pool *Pool
	}{
		{"the decision step", `select pg_advisory_lock($1)`, []any{int64(41009)}, legacyPool},
		{"a document room", `select pg_advisory_lock(hashtext($1))`, []any{"dispatch-test-session-room"}, legacyPool},
		{"a GraphQL slot", `select pg_advisory_lock(` + graphQLSlotSQLKey + `)`, []any{int64(41010), false}, legacyPool},
		{"a qualified decision step bypasses public shadows", `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, []any{int64(41009)}, pool},
		{"a qualified room bypasses public shadows", `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.text))`, []any{"dispatch-test-session-room"}, pool},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := lockWaitConnection(t, row.pool)
			defer func() { _, _ = conn.Exec(ctx, `select pg_advisory_unlock_all()`) }()
			trace.queries, trace.batches = 0, nil
			if err := ExecSessionLockWait(ctx, conn, row.sql, row.args...); err != nil {
				t.Fatalf("take the session-level lock: %v", err)
			}
			if trace.queries != 0 || len(trace.batches) != 1 {
				t.Fatalf("the session lock sent %d individual queries and %d batches, want one batch", trace.queries, len(trace.batches))
			}
			queries := trace.batches[0].QueuedQueries
			if len(queries) != 2 || queries[0].SQL != LiftDefaultStatementTimeout || queries[1].SQL != row.sql ||
				len(queries[0].Arguments) != 0 || !slices.Equal(queries[1].Arguments, row.args) {
				t.Fatalf("the session lock batch = %v, want the lift then %q with arguments %v", queries, row.sql, row.args)
			}
			var held int
			if err := s.Pool.QueryRow(ctx, `select count(*) from pg_locks
				where pid = $1 and locktype = 'advisory' and granted`, conn.Conn().PgConn().PID()).Scan(&held); err != nil {
				t.Fatalf("read the session's advisory lock: %v", err)
			}
			if held != 1 {
				t.Fatalf("the session holds %d advisory locks, want the one its statement took", held)
			}
		})
	}
	t.Run("shadowed names refuse without sending", func(t *testing.T) {
		conn := lockWaitConnection(t, pool)
		pid := conn.Conn().PgConn().PID()
		for _, sql := range []string{
			`select pg_advisory_lock(41011::pg_catalog.int8)`,
			`select pg_catalog.pg_advisory_lock(hashtext($1::pg_catalog.text))`,
			`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::text))`,
			`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' || $1::pg_catalog.text))`,
			`select pg_catalog.pg_advisory_lock(` + graphQLSlotSQLKey + `)`,
		} {
			wire.reset()
			var args []any
			if strings.Contains(sql, "$1") {
				args = []any{"shadowed"}
			}
			err := ExecSessionLockWait(ctx, conn, sql, args...)
			if sent := wire.snapshot(); err == nil || len(sent) != 0 {
				t.Fatalf("shadowed SQL %q answered %v and sent protocol bytes: %x", sql, err, sent)
			}
		}
		var still uint32
		if err := conn.QueryRow(ctx, `select pg_catalog.pg_backend_pid()`).Scan(&still); err != nil || still != pid {
			t.Fatalf("the shadow-name refusal lost backend %d: pid %d, error %v", pid, still, err)
		}
	})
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
//nolint:paralleltest // each transaction runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout) until it sets a bound of its own, a wall-clock bound parallel tests' load could push past.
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

	const lockSQL = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-fallback-lift'))`
	const ownBound = 300 * time.Millisecond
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
			assertLockWaitKeepsOwnBound(t, slow.Pool, waiterConn, lockSQL, execLockWait, lockWaitRoleDefault, ownBound)
		})
	}
}

// A connection opened before the role's default statement_timeout changes keeps lifting its own
// default (the one it opened with and recorded in defaultStatementTimeout), and one opened after
// lifts the new default - as on the boot that applies the role-default migration, where the pool
// opened before the migration starts at 0 and connections opened after start at the role's default.
//
//nolint:paralleltest // its connections run under role defaults of 200 ms and 300 ms (testdb.WithRoleStatementTimeout), wall-clock bounds parallel tests' load could push past.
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
		lockSQL       = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-role-default-change'))`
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
		assertLockWaitKeepsOwnBound(t, s.Pool, beforeConn, lockSQL, execLockWait, beforeDefault, ownBound)
	})
	t.Run("connection opened at 0 before the migration keeps a transaction's own bound", func(t *testing.T) {
		assertLockWaitKeepsOwnBound(t, s.Pool, zeroConn, lockSQL, execLockWait, 0, ownBound)
	})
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

func assertLockWaitKeepsOwnBound(t *testing.T, holderPool *Pool, waiterConn lockWaitBeginner, lockSQL string, wait func(lockSQL string) func(context.Context, pgx.Tx) error, wantDefault, ownBound time.Duration) {
	t.Helper()
	ctx := context.Background()
	_, waiter := beginLockWaitPair(t, holderPool, execLock(lockSQL), waiterConn, wait(lockSQL))
	if initial := lockWaitTimeoutIn(t, waiter); initial != wantDefault {
		t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the session's default %s, or this test reads nothing", initial, wantDefault)
	}
	for _, readBound := range []time.Duration{RoleStatementTimeout / 3, time.Hour} {
		if _, err := waiter.Exec(ctx, StatementTimeoutSetting(readBound)); err != nil {
			t.Fatalf("set the waiter transaction's own bound: %v", err)
		}
		if err := wait(`select set_config('dispatch.test_lock_wait_bound', setting, true) from pg_settings where name = 'statement_timeout'`)(ctx, waiter); err != nil {
			t.Fatalf("run a statement in the lock's place that keeps the statement_timeout it runs under: %v", err)
		}
		var milliseconds int64
		if err := waiter.QueryRow(ctx, `select current_setting('dispatch.test_lock_wait_bound')::bigint`).Scan(&milliseconds); err != nil {
			t.Fatalf("read the statement_timeout the statement in the lock's place ran under: %v", err)
		}
		if inPlace := time.Duration(milliseconds) * time.Millisecond; inPlace != readBound {
			t.Fatalf("a statement in the lock's place runs under statement_timeout %s, want the transaction's own bound of %s", inPlace, readBound)
		}
	}
	assertLockWaitEndsAtOwnBound(t, waiter, wait(lockSQL), ownBound, "")
}

func assertLockWaitEndsAtOwnBound(t *testing.T, waiter pgx.Tx, wait func(context.Context, pgx.Tx) error, ownBound time.Duration, wantPrefix string) {
	t.Helper()
	if _, err := waiter.Exec(context.Background(), StatementTimeoutSetting(ownBound)); err != nil {
		t.Fatalf("set the waiter transaction's own bound: %v", err)
	}
	began := time.Now()
	errWait := wait(testwait.Context(t), waiter)
	elapsed := time.Since(began)
	var pgErr *pgconn.PgError
	if !errors.As(errWait, &pgErr) || pgErr.Code != "57014" || !strings.Contains(pgErr.Message, "statement timeout") {
		t.Fatalf("the wait answered %v after %s, want SQLSTATE 57014 (statement timeout) at the transaction's own bound of %s", errWait, elapsed, ownBound)
	}
	if wantPrefix != "" && !strings.HasPrefix(errWait.Error(), wantPrefix) {
		t.Fatalf("the queued lock answered %v, want its owner-named prefix %q", errWait, wantPrefix)
	}
	if elapsed < ownBound {
		t.Fatalf("the wait ended with 57014 after %s, before the transaction's own bound of %s", elapsed, ownBound)
	}
}
