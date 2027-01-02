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
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldSessionLock(t *testing.T, leases duty.Leases, lease string) (*pgxpool.Conn, advisorystore.Take) {
	t.Helper()
	conn, err := leases.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a lease connection: %v", err)
	}
	take := advisorystore.LockDutyLease(lease)
	held, err := take.Try(context.Background(), conn)
	if err != nil || !held {
		conn.Release()
		t.Fatalf("take lease %s: held %t, error %v", lease, held, err)
	}
	return conn, take
}

func requireLockFree(t *testing.T, pool *store.Pool, lease string) {
	t.Helper()
	ctx := context.Background()
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection of the shared pool: %v", err)
	}
	defer other.Release()
	take := advisorystore.LockDutyLease(lease)
	testwait.Until(t, fmt.Sprintf("lease %s to be free for another session once the unlock returned", lease), func() (bool, bool) {
		taken, err := take.Try(ctx, other)
		if err != nil {
			t.Fatalf("try lease %s from another session: %v", lease, err)
		}
		return taken, taken
	})
	if _, err := take.Unlock().Try(ctx, other); err != nil {
		t.Fatalf("give back lease %s: %v", lease, err)
	}
}

func requireConnections(t *testing.T, leases *pgxpool.Pool, total, idle int32, why string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the pool after the unlock to hold total %d, idle %d: %s", total, idle, why), func() (string, bool) {
		stat := leases.Stat()
		return fmt.Sprintf("total %d, idle %d", stat.TotalConns(), stat.IdleConns()), stat.TotalConns() == total && stat.IdleConns() == idle
	})
}

func TestFreeSessionUnlockReturnsTheConnectionOnceItsUnlockAnsweredTrue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn, take := heldSessionLock(t, leases, "session-lock-7001")

	if err := duty.FreeSessionUnlock(conn, take.Unlock()); err != nil {
		t.Fatalf("FreeSessionUnlock of a held lock: %v", err)
	}
	requireConnections(t, storetest.OpenedLeases(t, leases), 1, 1, "a confirmed unlock returns the connection")
	requireLockFree(t, database.Pool, "session-lock-7001")
}

func TestFreeSessionUnlockClosesTheConnectionWhenItsUnlockAnsweredFalse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn, _ := heldSessionLock(t, leases, "session-lock-7002")

	err := duty.FreeSessionUnlock(conn, advisorystore.LockDutyLease("session-lock-7099").Unlock())
	if !errors.Is(err, duty.ErrLockNotHeld) {
		t.Fatalf("FreeSessionUnlock of a lock the session never took answered %v, want errLockNotHeld", err)
	}
	requireConnections(t, storetest.OpenedLeases(t, leases), 0, 0, "a connection whose unlock answered false is closed")
	requireLockFree(t, database.Pool, "session-lock-7002")
}

func TestFreeSessionUnlockBoundsAnUnlockThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn, _ := heldSessionLock(t, leases, "session-lock-7003")
	pid := conn.Conn().PgConn().PID()

	const unlock = `select pg_advisory_unlock($1, hashtext($2)) from pg_sleep(60)`

	fake := clocktest.New(tickDue)
	answered := make(chan error, 1)
	go func() {
		answered <- duty.FreeSessionQueryOn(fake, conn, unlock, duty.LeaseNamespace, "session-lock-7003")
	}()
	fake.AwaitArmedAt(t, "the stalled unlock's deadline", tickDue.Add(duty.LeaseCallTimeout))
	select {
	case err := <-answered:
		t.Fatalf("the unlock returned %v before its deadline", err)
	default:
	}
	ctx := testwait.Context(t)
	testwait.Until(t, "the backend to enter pg_sleep for the stalled unlock", func() (bool, bool) {
		var running bool
		if err := database.Pool.QueryRow(ctx, "select exists (select from pg_stat_activity where pid = $1 and state = 'active' and query = $2 and wait_event_type = 'Timeout' and wait_event = 'PgSleep')",
			pid, unlock).Scan(&running); err != nil {
			t.Fatalf("read whether the unlock is in pg_sleep: %v", err)
		}
		return running, running
	})
	fake.Advance(duty.LeaseCallTimeout)
	if err := testwait.Receive(t, "the stalled unlock to return at its deadline", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an unlock that never answers answered %v, want its deadline", err)
	}
	requireConnections(t, storetest.OpenedLeases(t, leases), 0, 0, "a connection whose unlock reached its bound is closed")
	requireLockFree(t, database.Pool, "session-lock-7003")
}

func TestFreeSessionUnlockAnswersErrSessionClosedForAConnectionAlreadyClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn, take := heldSessionLock(t, leases, "session-lock-7004")
	if err := conn.Conn().Close(context.Background()); err != nil {
		t.Fatalf("close the lock's connection: %v", err)
	}

	if err := duty.FreeSessionUnlock(conn, take.Unlock()); !errors.Is(err, duty.ErrSessionClosed) {
		t.Fatalf("FreeSessionUnlock of a closed connection answered %v, want ErrSessionClosed", err)
	}
	requireConnections(t, storetest.OpenedLeases(t, leases), 0, 0, "a closed connection is destroyed, not returned")
	requireLockFree(t, database.Pool, "session-lock-7004")
}

// CloseSession ends the holds that the registry recorded on the session it closes before its
// caller releases the connection, as a grant recorded before a later statement of the take's batch
// failed is otherwise never seen to end (advisorystore.ReportClosed).
//
//nolint:paralleltest // the lock timers are the process's own, so a parallel lease would count too.
func TestCloseSessionEndsTheHoldsOfTheSessionItCloses(t *testing.T) {
	met := metrics.New()
	advisorystore.Instrument(met)
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	conn, _ := heldSessionLock(t, leases, "session-lock-7005")
	before := leaseHolds(t, met)

	failed := errors.New("a later statement of the take's batch failed")
	if err := duty.CloseSession(conn.Conn(), failed); !errors.Is(err, failed) {
		t.Errorf("CloseSession answered %v, want the take's failure", err)
	}
	if got := leaseHolds(t, met) - before; got != 1 {
		t.Errorf("duty-lease holds ended once CloseSession returned: %d, want 1", got)
	}
	conn.Release()
	requireConnections(t, storetest.OpenedLeases(t, leases), 0, 0, "a closed session is destroyed, not returned")
	if got := leaseHolds(t, met) - before; got != 1 {
		t.Errorf("duty-lease holds ended after the release: %d, want 1", got)
	}
	requireLockFree(t, database.Pool, "session-lock-7005")
}
