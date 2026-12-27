package duty_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldSessionLock(t *testing.T, leases duty.Leases, key int64) *pgxpool.Conn {
	t.Helper()
	conn, err := leases.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a lease connection: %v", err)
	}
	var held bool
	if err := conn.QueryRow(context.Background(), `select pg_try_advisory_lock($1)`, key).Scan(&held); err != nil || !held {
		conn.Release()
		t.Fatalf("take lock %d: held %t, error %v", key, held, err)
	}
	return conn
}

func requireLockFree(t *testing.T, pool *store.Pool, key int64) {
	t.Helper()
	ctx := context.Background()
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection of the shared pool: %v", err)
	}
	defer other.Release()
	testwait.Until(t, fmt.Sprintf("lock %d to be free for another session once FreeSessionLock returned", key), func() (bool, bool) {
		var taken bool
		if err := other.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&taken); err != nil {
			t.Fatalf("try lock %d from another session: %v", key, err)
		}
		return taken, taken
	})
	if _, err := other.Exec(ctx, `select pg_advisory_unlock($1)`, key); err != nil {
		t.Fatalf("give back lock %d: %v", key, err)
	}
}

func requireConnections(t *testing.T, leases interface{ Stat() *pgxpool.Stat }, total, idle int32, why string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the pool after FreeSessionLock to hold total %d, idle %d: %s", total, idle, why), func() (string, bool) {
		stat := leases.Stat()
		return fmt.Sprintf("total %d, idle %d", stat.TotalConns(), stat.IdleConns()), stat.TotalConns() == total && stat.IdleConns() == idle
	})
}

func TestFreeSessionLockReturnsTheConnectionOnceItsUnlockAnsweredTrue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn := heldSessionLock(t, leases, 7001)

	if err := duty.FreeSessionLock(conn, advisorystore.LockStoretestRun(7001).Unlock()); err != nil {
		t.Fatalf("FreeSessionLock of a held lock: %v", err)
	}
	requireConnections(t, leases, 1, 1, "a confirmed unlock returns the connection")
	requireLockFree(t, database.Pool, 7001)
}

func TestFreeSessionLockClosesTheConnectionWhenItsUnlockAnsweredFalse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn := heldSessionLock(t, leases, 7002)

	err := duty.FreeSessionLock(conn, advisorystore.LockStoretestRun(7099).Unlock())
	if !errors.Is(err, duty.ErrLockNotHeld) {
		t.Fatalf("FreeSessionLock of a lock the session never took answered %v, want errLockNotHeld", err)
	}
	requireConnections(t, leases, 0, 0, "a connection whose unlock answered false is closed")
	requireLockFree(t, database.Pool, 7002)
}

func TestFreeSessionLockBoundsAnUnlockThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases, socket := stallingLeasePool(t, testwait.Context(t), database, "free-session-unlock-warmup")
	conn := heldSessionLock(t, leases, 7003)
	socket.stall.Store(true)

	fake := clocktest.New(tickDue)
	answered := make(chan error, 1)
	go func() {
		answered <- duty.FreeSessionLockOn(fake, conn, advisorystore.LockStoretestRun(7003).Unlock())
	}()
	testwait.Receive(t, "the unlock to enter its socket write", socket.entered)
	fake.AwaitArmedAt(t, "the stalled unlock's deadline", tickDue.Add(duty.LeaseCallTimeout))
	select {
	case err := <-answered:
		t.Fatalf("FreeSessionLockOn returned %v before the unlock's deadline", err)
	default:
	}
	fake.Advance(duty.LeaseCallTimeout)
	if err := testwait.Receive(t, "the stalled unlock to return at its deadline", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("FreeSessionLockOn of an unlock that never answers answered %v, want its deadline", err)
	}
	requireConnections(t, leases, 0, 0, "a connection whose unlock reached its bound is closed")
	requireLockFree(t, database.Pool, 7003)
}

func TestFreeSessionLockAnswersErrSessionClosedForAConnectionAlreadyClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn := heldSessionLock(t, leases, 7004)
	if err := conn.Conn().Close(context.Background()); err != nil {
		t.Fatalf("close the lock's connection: %v", err)
	}

	if err := duty.FreeSessionLock(conn, advisorystore.LockStoretestRun(7004).Unlock()); !errors.Is(err, duty.ErrSessionClosed) {
		t.Fatalf("FreeSessionLock of a closed connection answered %v, want ErrSessionClosed", err)
	}
	requireConnections(t, leases, 0, 0, "a closed connection is destroyed, not returned")
	requireLockFree(t, database.Pool, 7004)
}
