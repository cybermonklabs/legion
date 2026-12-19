package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A wait for a lock wait in this package's tests reads the backend of the call under test alone:
// its pid, read from the one connection the call runs on (singleConnection), or, for the
// migration runner, the session that holds the migration key (runnerBackend). The tests beside it
// run in databases of their own, but within a test's database another session can queue behind the
// same lock (a write the test holds, a pass the code under test starts), and a wait that counted
// every waiter would end on it. Package store's own tests cannot import storetest, which imports
// store (package store_test's can), so this file holds their forms of storetest's helpers:
// singleConnection is SingleConnection; pidQueuedBehind and waitForPIDQueuedBehind are QueuedBehind
// and WaitForEachQueuedBehind of one backend, for a lock the test's transaction holds; and
// awaitBlockedBy is WaitForQueuedBehindBackend, for a lock another backend holds. The waits walk
// the lock queue as storetest's do (waitingBehind)
// (docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md).

// runnerBackend selects the migration runner's backend pid, with migrationLockKey as $1: the
// session of the test's database that holds the key (migrationKeyRows). The runner takes the key,
// session-level, on the connection it then applies a migration on, and keeps it while that
// migration waits for a lock (inMigrationLockTx, applyNonTransactionalMigration); no other session
// of a test that waits on the runner holds it.
const runnerBackend = "select pid " + migrationKeyRows + " and granted"

// singleConnection is a copy of s whose pool holds one connection, opened from the configuration
// s's pool was opened with, and that connection's backend pid: every call a test makes on the copy
// runs on that one backend, so a wait for the call's lock wait reads that backend alone, and no
// other session waiting on the same lock is taken for it. It is storetest.SingleConnection for
// this package's own tests. The copy keeps every other field of s as it holds it when the test
// calls this, its lock discipline and its fill sizes among them. The pool closes when t ends, once
// its connection has come back. A call that holds two connections at once cannot run on it.
func singleConnection(t *testing.T, s *Store) (*Store, uint32) {
	t.Helper()
	config := s.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the connection of the one-connection pool to come back, so the pool closes", pool.Close)
	})
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take out the one connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	one := *s
	one.Pool = NewPool(pool)
	return &one, pid
}

// waitingBehind is storetest's recursive CTE naming, as waiting(pid), every backend queued behind a
// lock the backend holder owns, directly or behind an earlier waiter: of two sessions that ask for
// a row the holder has locked, the second waits on the first, which holds the row's tuple lock, so
// pg_blocking_pids of the second names the first and not the holder. holder is an SQL expression
// for that backend's pid: pg_backend_pid() for the transaction that reads it (pidQueuedBehind), or
// a parameter for a backend the test names (awaitBlockedBy).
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

// pidQueuedBehind reports whether the backend pid is queued behind a lock holder's transaction
// owns, directly or behind an earlier waiter, read through holder's own connection as
// storetest.QueuedBehind reads it.
func pidQueuedBehind(t *testing.T, holder pgx.Tx, pid int32) bool {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), waitingBehind("pg_backend_pid()")+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		t.Fatalf("inspect database locks for pid %d: %v", pid, err)
	}
	return queued
}

// waitForPIDQueuedBehind waits until the backend pid, the one connection a call under test runs
// on, is queued behind a lock holder's transaction owns (pidQueuedBehind), so no other session
// queued behind the same lock ends the wait. Its one bound is the test binary's deadline less
// testwait's margin (testwait.Until).
func waitForPIDQueuedBehind(t *testing.T, holder pgx.Tx, pid int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind the held lock", pid), func() (bool, bool) {
		queued := pidQueuedBehind(t, holder, pid)
		return queued, queued
	})
}

// awaitBlockedBy waits until the backend pid, the one connection a call under test runs on
// (singleConnection), is queued behind a lock the backend holder owns, directly or behind an
// earlier waiter (waitingBehind), reading through s's pool: pg_blocking_pids reads the lock table
// live, so no transaction's snapshot freezes it. It returns the call's answer and true if the call
// answers on answered before its backend queues: such a call never waited on the lock, and the
// caller fails with what it answered. Its one bound is the test binary's deadline less testwait's
// margin (testwait.Until), where it fails naming the backends pid last waited on.
func awaitBlockedBy[T any](t *testing.T, s *Store, holder, pid uint32, answered <-chan T) (T, bool) {
	t.Helper()
	var answer T
	var early bool
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind a lock backend %d holds, or its call to answer (the backends it last waited on)", pid, holder), func() ([]int32, bool) {
		select {
		case answer = <-answered:
			early = true
			return nil, true
		default:
		}
		var queued bool
		var blockers []int32
		if err := s.Pool.QueryRow(context.Background(), waitingBehind("$1::integer")+`
			select exists (select 1 from waiting where pid = $2), pg_blocking_pids($2)`, int32(holder), int32(pid)).Scan(&queued, &blockers); err != nil {
			t.Fatalf("read whether backend %d is queued behind backend %d: %v", pid, holder, err)
		}
		return blockers, queued
	})
	return answer, early
}
