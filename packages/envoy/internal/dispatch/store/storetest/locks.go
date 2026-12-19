package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The waits below end on the fact each waits for, and their one bound is the test binary's
// deadline less testwait's margin (testwait.Until): a call that a loaded machine starts or
// queues late still ends the wait, and one that never queues fails the test by name, with what was
// last read, before go test's alarm. Each must run on the test's own goroutine, since it can fail
// the test.

// CountLockWaits counts the sessions of database waiting on a lock whose statement matches the LIKE
// pattern like, read from pg_locks (lockwaittest.Waiting, whose package comment says why not from
// the wait event). It reads through the pool, never through a transaction: a transaction's first
// read of pg_stat_activity freezes the view for the rest of it, and a poll inside one spins until
// it times out. It returns its error rather than failing the test, so a hook running off the
// test's goroutine, such as a settlement's, can report it and let the code under test go on.
func CountLockWaits(ctx context.Context, database *store.Store, like string) (int, error) {
	var waiting int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and query like $1
	`, like).Scan(&waiting); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return waiting, nil
}

// OwnerLockWaiters counts the backends of database waiting on an owner lock (the statements
// store.LockOwner and LockOwnersShared run, which name their result owner_lock), and how many of
// them hold a transaction id while they wait: every writer takes its owner's lock in its read
// phase, before its first write, so a waiter holding a transaction id is holding one open behind
// the lock. The caller's own backend is left out. It reads through the pool, as CountLockWaits
// does and for the same reason.
func OwnerLockWaiters(t testing.TB, database *store.Store) (waiting, holdingXid int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where backend_xid is not null)
		from pg_stat_activity
		where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		  and query like '%owner_lock%' and pid <> pg_backend_pid()
	`).Scan(&waiting, &holdingXid); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting, holdingXid
}

// AwaitOwnerLockWaiter waits for a backend to wait on an owner lock (OwnerLockWaiters) and answers
// how many of the waiters hold a transaction id. It returns the call's answer and true when the
// call under test answers on answered before any backend waited, as WaitForQueuedBehind does: such
// a call never waited for the lock the test holds, and the caller fails with what it answered.
// what names that call, for the failure when the test binary's deadline comes first.
func AwaitOwnerLockWaiter[T any](t testing.TB, database *store.Store, what string, answered <-chan T) (T, bool, int) {
	t.Helper()
	type seen struct {
		answer              T
		early               bool
		waiting, holdingXid int
	}
	got := testwait.Until(t, what+" to wait on an owner lock, or to answer (the owner-lock waiters last read)", func() (seen, bool) {
		select {
		case early := <-answered:
			return seen{answer: early, early: true}, true
		default:
		}
		waiting, holdingXid := OwnerLockWaiters(t, database)
		return seen{waiting: waiting, holdingXid: holdingXid}, waiting > 0
	})
	return got.answer, got.early, got.holdingXid
}

// HoldsTransactionID reports whether the backend pid holds a transaction id: the lock a
// transaction takes on its own id once it writes (a granted ExclusiveLock of pg_locks' locktype
// transactionid). Every writer takes its owner's lock in its read phase, before its first write,
// so a call under test that waits on an owner lock holding one wrote before it locked, and holds
// that transaction id open behind the lock. It names the one backend, the connection the call runs
// on, so a waiter of any other pool never answers for the call. It reads pg_locks through
// database's pool, a fresh read each time.
func HoldsTransactionID(ctx context.Context, database *store.Store, pid uint32) (bool, error) {
	var holds bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted
		)`, pid).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether backend %d holds a transaction id: %w", pid, err)
	}
	return holds, nil
}

// waitingBehind is the recursive CTE naming, as waiting(pid), every backend queued behind a lock
// the backend holder owns, directly or behind an earlier waiter. holder is an SQL expression for
// that backend's pid: pg_backend_pid() for the transaction that reads it (waitingBehindHolder), or
// a parameter for a backend the test names (QueuedBehindBackend).
func waitingBehind(holder string) string {
	return `
	with recursive waiting(pid) as (
		select pid from pg_locks
		where not granted and ` + holder + ` = any(pg_blocking_pids(pid))
		union
		select blocked.pid from pg_locks blocked, waiting
		where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
	)
`
}

// waitingBehindHolder is waitingBehind for the current transaction: every backend queued behind a
// lock it owns.
var waitingBehindHolder = waitingBehind("pg_backend_pid()")

// WaitForLockWaiters waits for want backends to queue behind a lock holder's transaction owns,
// directly or behind an earlier waiter (a second row-lock waiter is blocked by the first, which
// holds the tuple lock), and returns how many it saw then, at least want. It polls through
// holder's own connection: the code under test can drain the shared pool while it waits on that
// lock, and a poll that needed a pool connection of its own would deadlock with it once the pool is
// exhausted. It reads pg_locks, not pg_stat_activity, whose view is frozen for the rest of a
// transaction once read. It counts every backend behind the holder, a background document
// settlement's among them; a test that must know the call under test is the one waiting watches
// that call's backend instead (QueuedBehind, WaitForEachQueuedBehind), or counts the backends of
// the pools it named alone (LockWaitersFrom).
func WaitForLockWaiters(t testing.TB, holder pgx.Tx, want int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d backends to queue behind the held lock (the count last read)", want), func() (int, bool) {
		count, err := LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return count, count >= want
	})
}

// LockWaiters counts the backends queued behind a lock holder's transaction owns, as
// WaitForLockWaiters counts them, through holder's own connection. It fails no test, so a
// goroutine other than the test's can read it and hand the count to the test's goroutine.
func LockWaiters(ctx context.Context, holder pgx.Tx) (int, error) {
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select count(*) from waiting`).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

// LockWaitersFrom counts the backends queued behind a lock holder's transaction owns, directly or
// behind an earlier waiter, whose application_name is application or one of more: the backends of
// the pools or connections a test opened for its calls under test and named, through the
// configuration's RuntimeParams["application_name"] as Planned names its pools
// (PlannedApplication). A backend of any other pool queued behind the same lock - a document
// settlement of the server's own, which takes an issue's owner lock exclusively and so queues
// among calls that hold it shared - is never counted, so what else the server runs cannot change
// the count. It reads through holder's own connection, as QueuedBehind does, and first clears that
// transaction's snapshot of pg_stat_activity (pg_stat_clear_snapshot), which a transaction
// otherwise takes at its first read and keeps. It fails no test.
func LockWaitersFrom(ctx context.Context, holder pgx.Tx, application string, more ...string) (int, error) {
	if _, err := holder.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return 0, fmt.Errorf("clear the transaction's snapshot of pg_stat_activity: %w", err)
	}
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`
		select count(*) from waiting join pg_stat_activity activity using (pid)
		where activity.application_name = any($1)`, append([]string{application}, more...)).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

// QueuedBehind reports whether the backend pid waits on a lock holder's transaction owns,
// directly or behind an earlier waiter, as WaitForLockWaiters counts them, and reads through
// holder's own connection for the same reason. Watching one backend rather than counting them is
// what tells the call under test from any other session queued on the same lock: an issue's
// document settlement locks the issue's row too (docs/solutions/testing/a-lock-wait-test-watches-
// the-pid-of-the-call-under-test-and-its-mutant-fires-only-on-that-call-INFRA-260.md).
func QueuedBehind(ctx context.Context, holder pgx.Tx, pid uint32) (bool, error) {
	var queued bool
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

// QueuedBehindBackend reports whether the backend pid waits on a lock the backend holderPID owns,
// directly or behind an earlier waiter, as QueuedBehind does for a transaction of the test's own.
// It is for a lock held by a call under test rather than by the test - a request held inside its
// read phase on a connection of its own (SingleConnection) - whose transaction the test cannot
// read through. It reads pg_locks through database's pool: pg_blocking_pids reads the lock table
// live, so no transaction's snapshot freezes it.
func QueuedBehindBackend(ctx context.Context, database *store.Store, holderPID, pid uint32) (bool, error) {
	var queued bool
	if err := database.Pool.QueryRow(ctx, waitingBehind("$1::integer")+`select exists (select 1 from waiting where pid = $2)`, holderPID, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

// WaitForQueuedBehind waits until the backend pid, the one connection a call under test runs on,
// queues behind a lock holder's transaction owns (QueuedBehind), polling through holder's own
// connection. It returns the call's answer and true if the call answers on answered before its
// backend has queued: such a call never waited on the lock, and the caller fails with what it
// answered. It fails the test if neither ever happens, naming the locks the caller's backend
// waited for at the last try and the backends that blocked each (LockWaitsOf).
func WaitForQueuedBehind[T any](t testing.TB, holder pgx.Tx, pid uint32, answered <-chan T) (T, bool) {
	t.Helper()
	ctx := context.Background()
	return waitForQueued(t, fmt.Sprintf("backend %d to queue behind the lock, or its call to answer", pid), "the holder", pid, answered,
		func() (bool, error) { return QueuedBehind(ctx, holder, pid) },
		func() (string, error) { return LockWaitsOf(ctx, holder, pid) })
}

// WaitForEachQueuedBehind waits until the backend pid and every backend of more queue behind a lock
// holder's transaction owns, directly or behind an earlier waiter (QueuedBehind), polling through
// holder's own connection: the backends of the calls under test, each the one connection its call
// runs on (SingleConnection), so no other backend queued behind the same lock ends the wait. It
// fails the test if they have not all queued by the wait's bound, naming each that had not at the
// last try and the locks it waited for (LockWaitsOf).
func WaitForEachQueuedBehind(t testing.TB, holder pgx.Tx, pid uint32, more ...uint32) {
	t.Helper()
	ctx := context.Background()
	pids := append([]uint32{pid}, more...)
	testwait.Until(t, fmt.Sprintf("backends %v to queue behind the held lock (each not yet queued, and the locks it waits for)", pids), func() ([]string, bool) {
		var unqueued []string
		for _, pid := range pids {
			queued, err := QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				continue
			}
			waits, err := LockWaitsOf(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			unqueued = append(unqueued, fmt.Sprintf("backend %d waits for: %s", pid, waits))
		}
		return unqueued, len(unqueued) == 0
	})
}

// WaitForQueuedBehindBackend waits until the backend pid, the one connection a call under test
// runs on, queues behind a lock the backend holderPID owns (QueuedBehindBackend), reading through
// database's pool. It returns the call's answer and true if the call answers on answered before
// its backend has queued: such a call never waited on the lock, and the caller fails with what it
// answered. It fails the test if neither ever happens, naming the locks the call's backend waited
// for at the last try and the backends that blocked each, as WaitForQueuedBehind does.
func WaitForQueuedBehindBackend[T any](t testing.TB, database *store.Store, holderPID, pid uint32, answered <-chan T) (T, bool) {
	t.Helper()
	ctx := context.Background()
	return waitForQueued(t, fmt.Sprintf("backend %d to queue behind backend %d, or its call to answer", pid, holderPID), fmt.Sprintf("backend %d", holderPID), pid, answered,
		func() (bool, error) { return QueuedBehindBackend(ctx, database, holderPID, pid) },
		func() (string, error) {
			var waits string
			if err := database.Pool.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
				return "", fmt.Errorf("inspect database locks: %w", err)
			}
			return waits, nil
		})
}

// waitForQueued is the wait WaitForQueuedBehind and WaitForQueuedBehindBackend share: queued reads
// whether the call's backend pid has queued behind holder, and waits names the locks pid waits for
// while it has not.
func waitForQueued[T any](t testing.TB, what, holder string, pid uint32, answered <-chan T, queued func() (bool, error), waits func() (string, error)) (T, bool) {
	t.Helper()
	var answer T
	var early bool
	testwait.Until(t, what, func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		behind, err := queued()
		if err != nil {
			t.Fatal(err)
		}
		if behind {
			return "queued", true
		}
		locks, err := waits()
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("not queued behind %s and not answered; backend %d waits for: %s", holder, pid, locks), false
	})
	return answer, early
}

// lockWaitsOf is the read LockWaitsOf makes, with the backend's pid as $1.
const lockWaitsOf = `
	select coalesce(string_agg(format('%s %s, blocked by backends %s', locktype, mode, pg_blocking_pids(pid)), '; '), 'no lock')
	from pg_locks where pid = $1 and not granted
`

// LockWaitsOf names each lock the backend pid waits for, by its type and mode, and the backends
// that block it (pg_blocking_pids), or answers "no lock". It reads pg_locks through holder's own
// connection, as WaitForLockWaiters does and for the reason it gives.
func LockWaitsOf(ctx context.Context, holder pgx.Tx, pid uint32) (string, error) {
	var waits string
	if err := holder.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
		return "", fmt.Errorf("inspect database locks: %w", err)
	}
	return waits, nil
}

// WaitForStatementBehind waits until a session of database whose current statement is exactly
// statement queues behind a lock holder's transaction owns (QueuedBehind), and returns that
// session's backend process id. It is for a call under test that runs in another process, whose
// connection a test cannot give a pool of its own: the statement names the call's backend, and a
// session queued behind the same lock with any other statement is never taken for it. It reads
// pg_stat_activity through the pool, a fresh view on each read. It fails the test, naming the
// sessions running statement it last saw, when none ever queues.
func WaitForStatementBehind(t testing.TB, database *store.Store, holder pgx.Tx, statement string) uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Running []uint32
		Queued  uint32
	}
	return testwait.Until(t, fmt.Sprintf("a session running %q to queue behind the lock", statement), func() (reading, bool) {
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and query = $1
		`, statement)
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		for _, pid := range pids {
			queued, err := QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return reading{Running: pids, Queued: pid}, true
			}
		}
		return reading{Running: pids}, false
	}).Queued
}

// SessionsBehind returns the sessions of database with exactly application as their
// application_name and statement as their current statement that queue behind holder's lock,
// directly or behind an earlier waiter (QueuedBehind). It reads pg_stat_activity through the pool
// for a fresh view, and the queue through holder's connection. The result has no promised order.
func SessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) ([]uint32, error) {
	_, queued, err := sessionsBehind(ctx, database, holder, application, statement)
	return queued, err
}

func sessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) (candidates, queued []uint32, err error) {
	rows, err := database.Pool.Query(ctx, `
		select pid from pg_stat_activity
		where datname = current_database() and application_name = $1 and query = $2
	`, application, statement)
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	candidates, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	for _, pid := range candidates {
		behind, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return nil, nil, err
		}
		if behind {
			queued = append(queued, pid)
		}
	}
	return candidates, queued, nil
}

// WaitForSessionBehind waits for a session with exactly application as its application_name and
// statement as its current statement to queue behind holder's lock, excluding every PID in except.
// It returns a matching PID without relying on row order. Its shared-wait give-up records both the
// candidate and queued PIDs, including excluded ones, so a wait that finds only those explains why.
func WaitForSessionBehind(t testing.TB, database *store.Store, holder pgx.Tx, application, statement string, except ...uint32) uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Candidates []uint32
		Queued     []uint32
		Selected   uint32
	}
	return testwait.Until(t, fmt.Sprintf("a session named %q running %q to queue behind the lock", application, statement), func() (reading, bool) {
		candidates, queued, err := sessionsBehind(ctx, database, holder, application, statement)
		if err != nil {
			t.Fatal(err)
		}
		last := reading{Candidates: candidates, Queued: queued}
		for _, pid := range queued {
			if !slices.Contains(except, pid) {
				last.Selected = pid
				break
			}
		}
		return last, last.Selected != 0
	}).Selected
}
