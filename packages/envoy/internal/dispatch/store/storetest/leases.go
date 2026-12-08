package storetest

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// testLeaseCallers numbers test reservations because the lease pool refuses a name used twice.
var testLeaseCallers atomic.Uint64

// Leases reserves one connection of pool's lease pool and returns the tracked pool for a
// duty.Exclusive pass. Only the server checks its total reservations against the pool's size.
func Leases(t testing.TB, pool *store.Pool) *store.LeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.For(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

// RawLeases reserves one connection and returns the underlying pool for hold or intake SQL.
func RawLeases(t testing.TB, pool *store.Pool) *pgxpool.Pool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.ForAll(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

func leaseCaller(t testing.TB, pool *store.Pool) (*store.LeaseCallers, string) {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	return callers, t.Name() + " " + strconv.FormatUint(testLeaseCallers.Add(1), 10)
}
