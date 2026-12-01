package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// spareAcquireWithin is how long each spare acquire below may take: far past a dial of the test's
// server, which takes milliseconds, and short of nothing, since no connection the callers hold is
// given back while it runs, so an acquire that found the pool full would wait it out and fail.
const spareAcquireWithin = 5 * time.Second

// With each lease caller holding one connection of the lease pool - leaseCallerConnections of them
// at once - two more acquires still get a connection at once: the pool's two spare
// (leaseSpareConnections). They are for what holds a connection without being a caller's
// statement - a pass whose unlock failed, holding its connection until its session closes, and
// pgxpool's own ping or replacement of an idle connection - so such a holder never leaves a
// leased pass or a hold's renewal waiting for a connection (review BG-5). The pool is then full.
func TestTheLeasePoolServesTwoAcquiresAtOnceBeyondOneConnectionPerCaller(t *testing.T) {
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	reserveLeaseCallers(t, callers, leaseCallerConnections)
	if err := callers.Complete(); err != nil {
		t.Fatalf("the callers reserved are not the pool's callers: %v", err)
	}
	leases := callers.pool
	for range leaseCallerConnections {
		holdOne(t, leases.Acquire)
	}
	if acquired := leases.Stat().AcquiredConns(); acquired != leaseCallerConnections {
		t.Fatalf("the lease pool has %d connections taken, want one for each of its %d callers", acquired, leaseCallerConnections)
	}

	for spare := range 2 {
		acquiring, cancel := context.WithTimeout(ctx, spareAcquireWithin)
		started := time.Now()
		conn, err := leases.Acquire(acquiring)
		cancel()
		if err != nil {
			t.Fatalf("acquire %d past one connection per caller: %v after %v, want a spare connection at once", spare+1, err, time.Since(started))
		}
		t.Cleanup(conn.Release)
	}
	if stat := leases.Stat(); stat.AcquiredConns() != LeasePoolSize || stat.MaxConns() != LeasePoolSize {
		t.Fatalf("the lease pool has %d of %d connections taken, want all %d (LeasePoolSize)", stat.AcquiredConns(), stat.MaxConns(), LeasePoolSize)
	}
}
