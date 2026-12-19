package storetest

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// LeasePoolSize is the size of the lease pool a test opens (LeaseCallers): the server's own,
// duty.LeasePoolSize, which this package cannot import, since duty's tests import this package. A
// test reserves whatever it needs, so the count only bounds the connections its reservations take
// at once, as the server's pool bounds its callers'.
const LeasePoolSize = 36

// testLeaseCallers numbers test reservations because the lease pool refuses a name used twice.
var testLeaseCallers atomic.Uint64

// LeaseCallers opens a lease pool of LeasePoolSize beside pool, as the server opens its own
// (duty.LeasePoolName, store.NewLeaseCallers), closed after t ends, and returns the registry of its
// callers. A test that wires the server's callers itself reserves them here and may check them
// (store.LeaseCallers.Complete).
func LeaseCallers(t testing.TB, pool *store.Pool) *store.LeaseCallers {
	t.Helper()
	leases := store.NewPurposePool(pool, store.Purpose{Name: "test leases", Size: LeasePoolSize})
	testcleanup.Add(t, leases.Close)
	callers, err := store.NewLeaseCallers(leases, LeasePoolSize)
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	return callers
}

// Leases reserves one connection of a lease pool of its own beside pool (LeaseCallers) and returns
// the tracked pool for a duty.Exclusive pass. The server reserves one per caller that can be
// inside a lease or a hold statement at the same moment (store.LeaseCallers), and a test that
// takes a lease or a hold is such a caller; the count the server checks is the server's own
// wiring, so a test reserves whatever it needs.
func Leases(t testing.TB, pool *store.Pool) *store.LeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.For(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

// RawLeases reserves one connection of a lease pool of its own beside pool (LeaseCallers) and
// returns the underlying pool for hold or intake SQL.
func RawLeases(t testing.TB, pool *store.Pool) *pgxpool.Pool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.ForAll(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

// leaseCaller is a lease pool of its own beside pool (LeaseCallers) and a name no other
// reservation of the test binary takes.
func leaseCaller(t testing.TB, pool *store.Pool) (*store.LeaseCallers, string) {
	t.Helper()
	return LeaseCallers(t, pool), t.Name() + " " + strconv.FormatUint(testLeaseCallers.Add(1), 10)
}

// listenerPurpose is the listener pool a test dials its LISTEN and dedicated connections from
// (ListenerPool, Listener, Dedicated), as a serving process dials its own from cmd/dispatch's
// listenPurpose, which no test package can import: one connection, hijacked as soon as it is
// opened, so the pool holds none between dials.
var listenerPurpose = store.Purpose{Name: "test listener", Size: 1}

// ListenerPool opens a listener pool beside pool, as the server opens its own, closed after t
// ends: the pool an API server takes (api.Deps.Listen).
func ListenerPool(t testing.TB, pool *store.Pool) *store.PurposePool {
	t.Helper()
	listen := store.NewPurposePool(pool, listenerPurpose)
	testcleanup.Add(t, listen.Close)
	return listen
}

// Listener opens a listener pool beside pool (ListenerPool) and returns the dial a
// pglisten.Listener or pglisten.Hub takes: each call is a connection of its own, hijacked from that
// pool (store.Hijack), so it holds none of pool's.
func Listener(t testing.TB, pool *store.Pool) func(ctx context.Context) (*pgx.Conn, error) {
	t.Helper()
	listen := ListenerPool(t, pool)
	return func(ctx context.Context) (*pgx.Conn, error) {
		return store.Hijack(ctx, pool, listen)
	}
}

// Dedicated is Listener for a connection pg_stat_activity names applicationName
// (store.Dedicated): the dial a document service's room sync sender takes (docs.Deps.Dedicated),
// and, named for the listener as cmd/dispatch names its own, the dial of a listener hub that room
// sync registers on; a hub with no room sync takes Listener's.
func Dedicated(t testing.TB, pool *store.Pool) func(ctx context.Context, applicationName string) (*pgx.Conn, error) {
	t.Helper()
	listen := ListenerPool(t, pool)
	return func(ctx context.Context, applicationName string) (*pgx.Conn, error) {
		return store.Dedicated(ctx, pool, listen, applicationName)
	}
}
