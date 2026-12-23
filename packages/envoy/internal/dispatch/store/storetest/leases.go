package storetest

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// RawLeases reserves one connection and returns the untracked pool for hold or intake SQL, opened:
// the lease pool opens on its first use and lives until its store closes, so a test that counts
// the goroutines of a run on it does not count the pool's own.
func RawLeases(t testing.TB, pool *store.Pool) *store.RawLeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.ForAll(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	// Stat opens the pool and dials no connection (store.LeasePool.Stat), so no idle connection
	// waits in it for the test's first statement.
	if leases.Stat() == nil {
		t.Fatal("the lease pool did not open")
	}
	return leases
}

func leaseCaller(t testing.TB, pool *store.Pool) (*store.LeaseCallers, string) {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("read the lease pool's callers: %v", err)
	}
	return callers, t.Name() + " " + strconv.FormatUint(testLeaseCallers.Add(1), 10)
}
