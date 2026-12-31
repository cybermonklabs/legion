package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
	holding, waiting := lanePool(t, s), lanePool(t, s)
	lane, err := waiting.githubGraphQLPool(false)
	if err != nil {
		t.Fatalf("open the waiter's lane: %v", err)
	}
	conn, err := lane.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the lane's connection: %v", err)
	}
	testdb.Warm(t, conn, func(_ context.Context, tx pgx.Tx) error {
		lockWaitTimeoutIn(t, tx)
		return nil
	})
	reading := beginLockWaitSide(t, conn, "read the lane's default")
	before := lockWaitTimeoutIn(t, reading)
	if err := reading.Rollback(ctx); err != nil {
		t.Fatalf("end the read of the lane's default: %v", err)
	}
	conn.Release()
	if before != lockWaitRoleDefault {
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

// A session-level take whose statement fails after it took a lock leaves no lock on the pool: its
// caller closes the session (duty.CloseSession), as TakeGraphQLSlot and a meaning graph build's
// session do after their take fails.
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
	const key = int64(41002)
	conn, err := single.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection: %v", err)
	}
	t.Cleanup(conn.Release)
	pid := conn.Conn().PgConn().PID()
	var locked bool
	err = conn.QueryRow(ctx, `select try_lock_then_fail($1::pg_catalog.int8)`, key).Scan(&locked)
	if err == nil {
		t.Fatalf("the try answered %t, want its failure after it took the lock", locked)
	}
	err = duty.CloseSession(conn.Conn(), err)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "failed after taking the lock") {
		t.Fatalf("the statement answered %v, want the function's own failure", err)
	}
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
		`, key).Scan(&pids); err != nil {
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
}

// A GraphQL slot take that fails on a live connection closes its session (Pool.TakeGraphQLSlot):
// here the session's own lock_timeout ends its wait behind another process's slot. The lane keeps
// no idle connection and hands that backend out to no later take, the backend ends, and no
// connection the lane keeps holds an advisory lock.
func TestAGraphQLSlotTakeThatFailsClosesItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const installation = int64(7288)
	s := openEmptyTestStore(t)
	holding := lanePool(t, s)
	waiting := NewPool(lockTimeoutPool(t, s, 4))
	t.Cleanup(waiting.Close)
	lane, err := waiting.githubGraphQLPool(false)
	if err != nil {
		t.Fatalf("open the waiter's lane: %v", err)
	}
	conn, err := lane.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the lane's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()

	release, err := holding.TakeGraphQLSlot(ctx, installation, false)
	if err != nil {
		t.Fatalf("hold the slot: %v", err)
	}
	t.Cleanup(release)
	_, err = waiting.TakeGraphQLSlot(ctx, installation, false)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
		t.Fatalf("the take behind the held slot answered %v, want its session's lock_timeout (%s)", err, pgerrcode.LockNotAvailable)
	}
	requireSessionClosed(t, s, lane, pid)
}

// A meaning graph build's session whose shared take fails on a live connection is closed
// (readyMeaningGraphBuildSession): here the session's own lock_timeout ends its wait behind an
// exclusive holder of MeaningGraphBuildsKey. The pool keeps no idle connection and hands that
// backend out to no later acquire, the backend ends, and no connection the pool keeps holds an
// advisory lock. A graph pass's launch closes the session of a failed readiness as well
// (endGraphBuildSession), so the test readies the session itself.
func TestAMeaningGraphBuildSessionWhoseTakeFailsIsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	single := lockTimeoutPool(t, s, 1)
	holder, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection to hold the graph builds' key: %v", err)
	}
	t.Cleanup(holder.Release)
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, MeaningGraphBuildsKey); err != nil {
		t.Fatalf("hold the graph builds' key exclusive: %v", err)
	}
	t.Cleanup(func() { _, _ = holder.Exec(context.Background(), `select pg_advisory_unlock_all()`) })

	conn, err := single.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	err = readyMeaningGraphBuildSession(ctx, conn.Conn())
	conn.Release()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
		t.Fatalf("the session's take behind the exclusive holder answered %v, want its session's lock_timeout (%s)", err, pgerrcode.LockNotAvailable)
	}
	requireSessionClosed(t, s, single, pid)
}

func lockTimeoutPool(t *testing.T, database *Store, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = maxConns, 0, 0
	config.ConnConfig.RuntimeParams["lock_timeout"] = "100ms"
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool whose sessions wait for a lock at most 100 ms: %v", err)
	}
	t.Cleanup(opened.Close)
	return opened
}

func requireSessionClosed(t *testing.T, database *Store, pool *pgxpool.Pool, pid uint32) {
	t.Helper()
	if idle := pool.Stat().IdleConns(); idle != 0 {
		t.Fatalf("the pool keeps %d idle connections after the take on backend %d failed, want that session closed", idle, pid)
	}
	next, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take a connection of the pool again: %v", err)
	}
	again := next.Conn().PgConn().PID()
	next.Release()
	if again == pid {
		t.Fatalf("the pool handed out backend %d again, the session whose take failed", pid)
	}
	aborttest.RequireBackendGone(t, database.Pool, pid)
	if kept := aborttest.KeptLockHolders(t, pool, database.Pool); len(kept) != 0 {
		t.Errorf("the pool keeps backends %v that hold an advisory lock", kept)
	}
}

func lanePool(t *testing.T, database *Store) *Pool {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool of its own: %v", err)
	}
	pool := NewPool(opened)
	t.Cleanup(pool.Close)
	return pool
}
