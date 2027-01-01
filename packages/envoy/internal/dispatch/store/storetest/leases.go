package storetest

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

var testLeaseCallers atomic.Uint64

func Leases(t testing.TB, pool *store.Pool) *store.LeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.For(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

func RawLeases(t testing.TB, pool *store.Pool) *store.RawLeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.ForAll(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	OpenedLeases(t, Leases(t, pool))
	return leases
}

// OpenedLeases answers the pool that leases lends from, and opens it when nothing has.
func OpenedLeases(t testing.TB, leases *store.LeasePool) *pgxpool.Pool {
	t.Helper()
	pool, err := leases.Pool()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	return pool
}

func leaseCaller(t testing.TB, pool *store.Pool) (*store.LeaseCallers, string) {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("read the lease pool's callers: %v", err)
	}
	return callers, t.Name() + " " + strconv.FormatUint(testLeaseCallers.Add(1), 10)
}
