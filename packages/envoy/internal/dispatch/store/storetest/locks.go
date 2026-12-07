package storetest

import (
	"context"
	"fmt"
	"strings"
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
// on, so a waiter of any other pool never answers for the call, as one does for OwnerLockWaiters,
// which counts every waiter. It reads pg_locks through database's pool, a fresh read each time.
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
// that call's backend instead (QueuedBehind, WaitForEachQueuedBehind, WaitForRunningQueuedBehind
// for a backend only a statement of the call names, or WaitForSessionBehind for a call that runs in
// another process), or counts the backends of the pools it named alone (LockWaitersFrom).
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

// LockWaitersFrom counts the backends queued behind a lock holder's transaction owns, as
// LockWaiters counts them, whose application_name is one of applications: the backends of the
// pools or connections a test opened for its calls under test and named, through the
// configuration's RuntimeParams["application_name"] as Planned names its pools
// (PlannedApplication). A backend of any other pool queued behind the same lock - a document
// settlement of the server's own, which takes an issue's owner lock exclusively and so queues
// among calls that hold it shared - is never counted, so what else the server runs cannot change
// the count. It reads through holder's own connection, as LockWaiters does, and first clears that
// transaction's snapshot of pg_stat_activity (pg_stat_clear_snapshot), which a transaction
// otherwise takes at its first read and keeps. It fails no test.
func LockWaitersFrom(ctx context.Context, holder pgx.Tx, applications ...string) (int, error) {
	if _, err := holder.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return 0, fmt.Errorf("clear the transaction's snapshot of pg_stat_activity: %w", err)
	}
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`
		select count(*) from waiting join pg_stat_activity activity using (pid)
		where activity.application_name = any($1)`, applications).Scan(&count); err != nil {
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
	var answer T
	var early bool
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind the lock, or its call to answer", pid), func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		queued, err := QueuedBehind(context.Background(), holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return "queued", true
		}
		waits, err := LockWaitsOf(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("not queued behind the holder and not answered; backend %d waits for: %s", pid, waits), false
	})
	return answer, early
}

// WaitForEachQueuedBehind waits until every backend of pids queues behind a lock holder's
// transaction owns, directly or behind an earlier waiter (QueuedBehind), polling through holder's
// own connection: the backends of the calls under test, each the one connection its call runs on
// (SingleConnection), so no other backend queued behind the same lock ends the wait. It fails the
// test if they have not all queued by the wait's bound, naming each that had not at the last try
// and the locks it waited for (LockWaitsOf).
func WaitForEachQueuedBehind(t testing.TB, holder pgx.Tx, pids ...uint32) {
	t.Helper()
	ctx := context.Background()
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
	var answer T
	var early bool
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind backend %d, or its call to answer", pid, holderPID), func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		queued, err := QueuedBehindBackend(ctx, database, holderPID, pid)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return "queued", true
		}
		var waits string
		if err := database.Pool.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return fmt.Sprintf("not queued behind backend %d and not answered; backend %d waits for: %s", holderPID, pid, waits), false
	})
	return answer, early
}

// RunningQueuedBehind reports a backend that runs one of running's statements now
// (RunningStatements) and waits on a lock holder's transaction owns, directly or behind an earlier
// waiter (QueuedBehind), reading through holder's own connection for the reason WaitForLockWaiters
// gives: the backend of the call under test that sent the statement, named by that statement while
// it runs, so no other backend queued behind the same lock answers for the call. It answers false
// while none has queued. It fails no test, so a wait of the test's own can read it beside what
// else it checks.
func RunningQueuedBehind(ctx context.Context, holder pgx.Tx, running *RunningStatements) (uint32, bool, error) {
	for _, pid := range running.Backends() {
		queued, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return 0, false, err
		}
		if queued {
			return pid, true, nil
		}
	}
	return 0, false, nil
}

// WaitForRunningQueuedBehind waits until a backend that runs one of running's statements queues
// behind a lock holder's transaction owns (RunningQueuedBehind), polling through holder's own
// connection, and returns that backend's pid. It returns the call's answer and true if the call
// answers on answered before such a backend has queued: such a call never waited on the lock, and
// the caller fails with what it answered. It fails the test if neither ever happens, naming each
// backend that ran one of the statements at the last try and the locks it waited for
// (LockWaitsOf).
func WaitForRunningQueuedBehind[T any](t testing.TB, holder pgx.Tx, running *RunningStatements, answered <-chan T) (uint32, T, bool) {
	t.Helper()
	var answer T
	var early bool
	var pid uint32
	ctx := context.Background()
	testwait.Until(t, "a backend running the call's statement to queue behind the lock, or the call to answer", func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		queuedPID, queued, err := RunningQueuedBehind(ctx, holder, running)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			pid = queuedPID
			return fmt.Sprintf("backend %d queued", pid), true
		}
		backends := running.Backends()
		if len(backends) == 0 {
			return "no backend runs the call's statement, and the call has not answered", false
		}
		waits := make([]string, 0, len(backends))
		for _, backend := range backends {
			lock, err := LockWaitsOf(ctx, holder, backend)
			if err != nil {
				t.Fatal(err)
			}
			waits = append(waits, fmt.Sprintf("backend %d waits for: %s", backend, lock))
		}
		return "none queued behind the holder, and the call has not answered; " + strings.Join(waits, "; "), false
	})
	return pid, answer, early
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

// SessionsBehind answers, in pid order, each session of database queued behind a lock holder's
// transaction owns, directly or behind an earlier waiter (QueuedBehind), whose application_name is
// application and whose current statement holds fragment: the backends of a call under test that
// runs in another process, whose connections a test cannot give a pool of its own. The test names
// that process's connections with an application_name of their own, which every pool the process
// opens from its configuration keeps, while a pool that names itself, or a transaction that names
// itself as a document settlement does under the test hooks, shows its own; the statement then
// names the call among that process's work. An empty application or fragment leaves that
// condition out. It reads pg_stat_activity through database's pool, a fresh view on each read, as
// WaitForStatementBehind does, and each session's place in the queue through holder's own
// connection. It fails no test, so a wait of the test's own can read it beside what else it
// checks, and a test can require that no such session still waits.
func SessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, fragment string) ([]uint32, error) {
	running, err := sessionsRunning(ctx, database, application, fragment)
	if err != nil {
		return nil, err
	}
	var queued []uint32
	for _, pid := range running {
		behind, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return nil, err
		}
		if behind {
			queued = append(queued, pid)
		}
	}
	return queued, nil
}

// WaitForSessionBehind waits until a session of database whose application_name is application,
// and whose current statement holds fragment, queues behind a lock holder's transaction owns
// (SessionsBehind), and returns that session's pid. It fails the test if none ever does, naming
// each such session at the last try and the locks it waited for (LockWaitsOf).
func WaitForSessionBehind(t testing.TB, database *store.Store, holder pgx.Tx, application, fragment string) uint32 {
	t.Helper()
	ctx := context.Background()
	var pid uint32
	testwait.Until(t, fmt.Sprintf("a session of application %q running a statement that holds %q to queue behind the lock", application, fragment), func() (string, bool) {
		running, err := sessionsRunning(ctx, database, application, fragment)
		if err != nil {
			t.Fatal(err)
		}
		waits := make([]string, 0, len(running))
		for _, backend := range running {
			queued, err := QueuedBehind(ctx, holder, backend)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				pid = backend
				return fmt.Sprintf("backend %d queued", pid), true
			}
			lock, err := LockWaitsOf(ctx, holder, backend)
			if err != nil {
				t.Fatal(err)
			}
			waits = append(waits, fmt.Sprintf("backend %d waits for: %s", backend, lock))
		}
		if len(waits) == 0 {
			return "no such session runs the statement", false
		}
		return "none queued behind the holder; " + strings.Join(waits, "; "), false
	})
	return pid
}

// sessionsRunning answers, in pid order, the sessions of database but the reader's own whose
// application_name is application, any where it is empty, and whose current statement holds
// fragment, read from pg_stat_activity through database's pool.
func sessionsRunning(ctx context.Context, database *store.Store, application, fragment string) ([]uint32, error) {
	rows, err := database.Pool.Query(ctx, `
		select pid from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
		  and ($1::text = '' or application_name = $1::text) and position($2::text in query) > 0
		order by pid
	`, application, fragment)
	if err != nil {
		return nil, fmt.Errorf("read the sessions of application %q running a statement that holds %q: %w", application, fragment, err)
	}
	pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, fmt.Errorf("read the sessions of application %q running a statement that holds %q: %w", application, fragment, err)
	}
	return pids, nil
}
