package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Package store's tests cannot import storetest, which imports store, so this file holds their
// forms of storetest's lock-wait helpers.

// The runner holds the migration key, session-level, on the connection it applies a migration on,
// for as long as that migration waits for a lock; no other session of a test's database holds it.
const runnerBackend = "select pid " + migrationKeyRows + " and granted"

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

// A second session that asks for a row the holder has locked waits on the first waiter's tuple
// lock, so its pg_blocking_pids names the first waiter and not the holder: the walk follows the
// queue past it.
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

func pidQueuedBehind(t *testing.T, holder pgx.Tx, pid int32) bool {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), waitingBehind("pg_backend_pid()")+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		t.Fatalf("inspect database locks for pid %d: %v", pid, err)
	}
	return queued
}

func waitForPIDQueuedBehind(t *testing.T, holder pgx.Tx, pid int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to queue behind the held lock", pid), func() (bool, bool) {
		queued := pidQueuedBehind(t, holder, pid)
		return queued, queued
	})
}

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
