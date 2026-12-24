package store

import (
	"context"
	"errors"
	"fmt"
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

// A lock wait's prepare runs under its lift. pgx prepares each statement new to a connection in a
// round trip of its own, before the batch that holds it runs, so a lift queued in the lock's own
// batch is not yet in force while the lock's parse waits for a table lock that DDL or `lock table`
// holds, and the role's default would end that parse. The holder here takes its table in access
// exclusive mode and keeps it lockWaitPastTheDefault past the waiter's queuing, under a role default
// of lockWaitRoleDefault. Each row's lock, or the owner lock's guarded read, names that table in a
// text no connection has prepared, the text of that row alone: ExecLockWait; a LockBatch's
// QueueLockWait sent through SendBatch; ExecSessionLockWait on a connection that holds no
// transaction; and LockOwnerAndRead, whose owner lock never waits on a parse, so its read's prepare
// is what waits. Each wait answers nil, and the bound in force afterwards is the role's default.
// Two lock waits of one write phase each name a table of their own, which a holder of their own
// holds, with a read of the bound in force between them, which reads the default: the second
// lock's prepare queues behind its holder only once the first lock holds its row, so it waits
// under the second lift, and once the wait answers the waiter holds both rows.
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
		create table lock_wait_prepare_second (id int primary key); insert into lock_wait_prepare_second values (1)`); err != nil {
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
		if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-test-prepare-warm'))`); err != nil {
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
		name string
		wait func(context.Context, pgx.Tx) error
	}{
		{name: "ExecLockWait", wait: func(ctx context.Context, tx pgx.Tx) error {
			return ExecLockWait(ctx, tx, `select 1 from lock_wait_prepare where id = $1 for no key update`, 1)
		}},
		{name: "a lock batch's lock wait (QueueLockWait, SendBatch)", wait: func(ctx context.Context, tx pgx.Tx) error {
			batch := &LockBatch{}
			QueueLockWait(batch, "take the queued lock", `select 1 from lock_wait_prepare as queued_wait where id = $1 for no key update`, 1)
			return SendBatch(ctx, tx, batch)
		}},
		{name: "an owner lock's guarded read (LockOwnerAndRead)", wait: func(ctx context.Context, tx pgx.Tx) error {
			var id int
			return LockOwnerAndRead(ctx, tx, owners.issueA, `select id from lock_wait_prepare as owner_read where id = $1`, []any{1}, &id)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			holding, waiting := lockWaitConnection(t, slow), lockWaitConnection(t, slow)
			testdb.Warm(t, holding, func(_ context.Context, tx pgx.Tx) error {
				lockWaitQueued(t, tx, 0)
				return nil
			})
			testdb.Warm(t, waiting, warmHelpers)
			holder := beginLockWaitSide(t, holding, "hold the table")
			if err := holdTable(ctx, holder); err != nil {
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
		holder := beginLockWaitSide(t, holding, "hold the table")
		if err := holdTable(ctx, holder); err != nil {
			t.Fatalf("hold the table: %v", err)
		}
		const unlock = `select pg_advisory_unlock(hashtext('dispatch-test-session-prepare'))`
		waited := make(chan error, 1)
		go func() {
			waited <- ExecSessionLockWait(ctx, waiting, `select pg_advisory_lock(hashtext('dispatch-test-session-prepare')) from lock_wait_prepare where id = $1`, 1)
		}()
		waitPastTheDefault(t, holder, waiting.Conn().PgConn().PID(), waited)
		var unlocked bool
		if err := waiting.QueryRow(ctx, unlock).Scan(&unlocked); err != nil || !unlocked {
			t.Fatalf("free the session's lock: %t, %v; want the lock the wait took freed", unlocked, err)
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
		if !rowLocked(t, "lock_wait_prepare") {
			t.Fatal("the waiter queued behind the second table before its first lock held the first table's row: the second lock was prepared in the first lock's part, before the second lift ran")
		}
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

// A session-level lock's wait (ExecSessionLockWait) or try (TrySessionLock) whose statement takes
// its lock and then fails closes its session, so the pool destroys the connection once the caller
// releases it, and the lock ends with the session: the server can grant a lock while the statement
// that asked for it still fails, as when a cancel races the grant. Each row's statement calls a
// function that takes the lock, or tries it, and then raises.
func TestASessionLockStatementThatFailsLeavesNoLockOnThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `
		create function lock_then_fail(k bigint) returns boolean language plpgsql as $$
		begin
			perform pg_advisory_lock(k);
			raise exception 'failed after taking the lock';
		end $$;
		create function try_lock_then_fail(k bigint) returns boolean language plpgsql as $$
		begin
			perform pg_try_advisory_lock(k);
			raise exception 'failed after taking the lock';
		end $$`); err != nil {
		t.Fatalf("create the functions that take a lock and then fail: %v", err)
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
		take func(context.Context, *pgxpool.Conn, int64) error
	}{
		{name: "a wait (ExecSessionLockWait)", key: 41001, take: func(ctx context.Context, conn *pgxpool.Conn, key int64) error {
			return ExecSessionLockWait(ctx, conn, `select lock_then_fail($1)`, key)
		}},
		{name: "a try (TrySessionLock)", key: 41002, take: func(ctx context.Context, conn *pgxpool.Conn, key int64) error {
			_, err := TrySessionLock(ctx, conn, `select try_lock_then_fail($1)`, key)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, err := single.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection: %v", err)
			}
			pid := conn.Conn().PgConn().PID()
			err = row.take(ctx, conn, row.key)
			conn.Release()
			if err == nil || !strings.Contains(err.Error(), "failed after taking the lock") {
				t.Fatalf("the statement answered %v, want the function's own failure", err)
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
			testwait.Until(t, "no backend to hold the failed statement's lock", func() (string, bool) {
				held := holders()
				return fmt.Sprintf("backends %v hold it", held), len(held) == 0
			})
		})
	}
}

// ExecSessionLockWait refuses a connection inside a transaction, where its lift would hold to the
// transaction's end and its lock to the session's: it answers an error and takes no lock.
func TestASessionLockWaitRefusesASessionInsideATransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction on the connection: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const key = 41003
	if err := ExecSessionLockWait(ctx, conn, `select pg_advisory_lock($1)`, key); err == nil {
		t.Fatal("ExecSessionLockWait took a session-level lock inside a transaction, want a refusal")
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
