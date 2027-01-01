package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
// cache's publication lock, a pending GitHub link's row lock, the stale meaning vector sweep's
// progress row, a meaning graph build's session lock, a person's passkey links and passkey account
// locks (the address's, then the person's people row), an enrollment's passkey link row lock and a
// new link's lock of the email's unused link rows wait for their holder past the role's default
// statement_timeout and give their transaction back the bound in force before (lockOwnersAt,
// ExecLockWait): the owner's writer - a block-index pass over a large document among them - holds
// its lock through its whole transaction, as a search items batch, a BM25 counts fill batch, a
// snippet publication, a link completion, a stale sweep batch, a new passkey link, a passkey
// enrollment (whose settlement takes its link's row before the person's sessions' lock,
// LockPasskeyLink), an access write that withdraws a link and an owner write that holds the new
// owner's people row for share (access.OwnerAllowed) hold theirs. The role's default is
// lockWaitRoleDefault on the test's database; each row holds the lock in one transaction, runs the
// wait in another and lets the lock go lockWaitPastTheDefault after the waiter's backend queued
// behind it. The wait answers nil, and its transaction reads the role's default again. A shared
// wait waits behind an exclusive hold.
//
//nolint:paralleltest // every statement of each row runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestTheOwnerLocksWaitPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	s, owners := openOwnerLockStore(t)
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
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
	passkeyLink := func(token byte) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := MakeLinkTx(ctx, tx, [32]byte{token}, "waiter@example.test", "admin@example.test")
			return err
		}
	}
	passkeyAccount := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := lockPasskeyAccountTx(ctx, tx, "waiter@example.test")
		return err
	}
	recordTestPerson(t, s, "waiter@example.test")
	ownerWriteRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from people where email = 'waiter@example.test' for share`)
		return err
	}
	const enrollee = "enrollee@example.test"
	recordTestPerson(t, s, enrollee)
	enrolleeLink := makeTestPasskeyLink(t, s, enrollee)
	linkRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from passkey_links where token_sha256 = $1 for no key update`, enrolleeLink[:])
		return err
	}
	enrollment := func(ctx context.Context, tx pgx.Tx) error {
		_, err := NewPgPasskeys(slow.Pool).EnrollTx(ctx, tx, enrolleeLink, enrollee, testPasskeyCredential("lock-wait"))
		return err
	}
	const replaced = "replaced@example.test"
	replacedLink := makeTestPasskeyLink(t, s, replaced)
	enrollingLink := func(ctx context.Context, tx pgx.Tx) error { return LockPasskeyLink(ctx, tx, replacedLink) }
	replacement := func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := MakeLinkTx(ctx, tx, [32]byte{3}, replaced, "admin@example.test")
		return err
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
		{name: "a person's passkey links (MakeLinkTx)", hold: passkeyLink(1), wait: passkeyLink(2)},
		{name: "a person's passkey account (lockPasskeyAccountTx)", hold: passkeyAccount, wait: passkeyAccount},
		{name: "a person's passkey account behind an owner write's share of their row (lockPasskeyAccountTx)", hold: ownerWriteRow, wait: passkeyAccount},
		{name: "a passkey link's row behind its withdrawal (EnrollTx)", hold: linkRow, wait: enrollment},
		{name: "an email's unused passkey link behind its enrollment (MakeLinkTx)", hold: enrollingLink, wait: replacement},
		{name: "the stale meaning vector sweep's progress row (lockStaleSweepProgress)", hold: lockStaleSweepProgress, wait: lockStaleSweepProgress},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, waiter := beginLockWaitPair(t, slow.Pool, row.hold, lockWaitConnection(t, slow.Pool), row.wait)
			if before := lockWaitTimeoutIn(t, waiter); before != lockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
			}
			pid := BackendPID(waiter)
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
	setLockWaitRoleDefault(t, s, RoleStatementTimeout)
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
			pid := BackendPID(waiter)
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
	if _, err := s.Pool.Exec(ctx, `
		create table lock_wait_prepare (id int primary key); insert into lock_wait_prepare values (1);
		create table lock_wait_prepare_second (id int primary key); insert into lock_wait_prepare_second values (1);
		create table public.text (hashtext pg_catalog.text);
		create function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.text) returns void language sql as $$
			select pg_catalog.pg_advisory_xact_lock($1, pg_catalog.hashtext($2)) $$`); err != nil {
		t.Fatalf("create the tables the holders lock: %v", err)
	}
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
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
	const sessionLock = `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('dispatch-test-session-wait'))`
	for _, row := range []struct {
		name, hold, letGo, unlock string
		wait                      func(context.Context, *pgx.Conn) error
	}{
		{
			name: "a session-level lock wait (ExecSessionLockWait)", hold: sessionLock,
			letGo:  `select pg_advisory_unlock(hashtext('dispatch-test-session-wait'))`,
			unlock: `select pg_advisory_unlock(hashtext('dispatch-test-session-wait'))`,
			wait:   func(ctx context.Context, conn *pgx.Conn) error { return ExecSessionLockWait(ctx, conn, sessionLock) },
		},
		{
			name: "a meaning graph build's session lock (readyMeaningGraphBuildSession)", hold: fmt.Sprintf(`select pg_advisory_lock(%d)`, MeaningGraphBuildsKey),
			letGo:  fmt.Sprintf(`select pg_advisory_unlock(%d)`, MeaningGraphBuildsKey),
			unlock: fmt.Sprintf(`select pg_advisory_unlock_shared(%d)`, MeaningGraphBuildsKey),
			wait:   readyMeaningGraphBuildSession,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			holding, waiting := lockWaitConnection(t, slow), lockWaitConnection(t, slow)
			testdb.Warm(t, holding, func(_ context.Context, tx pgx.Tx) error {
				lockWaitQueued(t, tx, 0)
				return nil
			})
			holder := beginLockWaitSide(t, holding, "hold the advisory lock")
			if _, err := holder.Exec(ctx, row.hold); err != nil {
				t.Fatalf("hold the session's lock: %v", err)
			}
			exited := make(chan struct{})
			waited := make(chan error, 1)
			go func() {
				defer close(exited)
				waited <- row.wait(ctx, waiting.Conn())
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
			if err := holder.QueryRow(ctx, row.letGo).Scan(&unlocked); err != nil || !unlocked {
				t.Fatalf("free the holder's session lock: %t, %v", unlocked, err)
			}
			if err := testwait.Receive(t, "the session-level wait to take the freed lock", waited); err != nil {
				t.Fatalf("take the session's lock after its holder released it: %v", err)
			}
			if err := waiting.QueryRow(ctx, row.unlock).Scan(&unlocked); err != nil || !unlocked {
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
	}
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

func setLockWaitRoleDefault(t *testing.T, s *Store, d time.Duration) {
	t.Helper()
	ctx := context.Background()
	var name string
	if err := s.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, d)); err != nil {
		t.Fatalf("give the role a default statement_timeout of %s: %v", d, err)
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
//nolint:paralleltest // each transaction runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout) until it sets a bound of its own, a wall-clock bound parallel tests' load could push past.
func TestALockWaitFallsBackToPgSettingsWhenTheRecordedDefaultIsAbsent(t *testing.T) {
	ctx := context.Background()
	s := openEmptyTestStore(t)
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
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
	const (
		beforeDefault = 200 * time.Millisecond
		afterDefault  = 300 * time.Millisecond
		waitPastBoth  = 500 * time.Millisecond
		ownBound      = 150 * time.Millisecond
		lockSQL       = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-role-default-change'))`
	)
	setLockWaitRoleDefault(t, s, beforeDefault)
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

	setLockWaitRoleDefault(t, s, afterDefault)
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
	pid := BackendPID(waiter)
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
	if state := ReadSQLState(errWait); !state.Is(pgerrcode.QueryCanceled) || !strings.Contains(state.PgError().Message, "statement timeout") {
		t.Fatalf("the wait answered %v after %s, want SQLSTATE %s (statement timeout) at the transaction's own bound of %s", errWait, elapsed, pgerrcode.QueryCanceled, ownBound)
	}
	if wantPrefix != "" && !strings.HasPrefix(errWait.Error(), wantPrefix) {
		t.Fatalf("the queued lock answered %v, want its owner-named prefix %q", errWait, wantPrefix)
	}
	if elapsed < ownBound {
		t.Fatalf("the wait ended with %s after %s, before the transaction's own bound of %s", pgerrcode.QueryCanceled, elapsed, ownBound)
	}
}
