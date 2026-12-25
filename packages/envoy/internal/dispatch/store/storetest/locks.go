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

func LockWaiters(ctx context.Context, holder pgx.Tx) (int, error) {
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select count(*) from waiting`).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

// pg_stat_activity otherwise keeps the holder transaction's first snapshot.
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

func QueuedBehind(ctx context.Context, holder pgx.Tx, pid uint32) (bool, error) {
	var queued bool
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

func QueuedBehindBackend(ctx context.Context, database *store.Store, holderPID, pid uint32) (bool, error) {
	var queued bool
	if err := database.Pool.QueryRow(ctx, waitingBehind("$1::integer")+`select exists (select 1 from waiting where pid = $2)`, holderPID, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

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

const lockWaitsOf = `
	select coalesce(string_agg(format('%s %s, blocked by backends %s', locktype, mode, pg_blocking_pids(pid)), '; '), 'no lock')
	from pg_locks where pid = $1 and not granted
`

func LockWaitsOf(ctx context.Context, holder pgx.Tx, pid uint32) (string, error) {
	var waits string
	if err := holder.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
		return "", fmt.Errorf("inspect database locks: %w", err)
	}
	return waits, nil
}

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
