package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Request opens a request store beside the isolated system store and closes it after the test.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return RequestClosedBy(t, database, func(step func()) { testcleanup.Add(t, step) })
}

// RequestClosedBy closes the request pool through atEnd before a server destroys its database.
func RequestClosedBy(t testing.TB, database *store.Store, atEnd func(func())) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolForTest, atEnd)
}

// RequestAsOwner carries request viewer settings on owner-authorized connections for differential tests.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolAsOwnerForTest, func(step func()) { testcleanup.Add(t, step) })
}

func beside(t testing.TB, database *store.Store, open func(context.Context, *store.Pool) (*store.Pool, error), atEnd func(func())) *store.Store {
	t.Helper()
	pool, err := open(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("storetest: open request pool: %v", err)
	}
	atEnd(func() { closeAtTheSharedWait(t, "the request pool beside the test's database", pool) })
	return database.RequestStore(pool)
}

// SharedPoolStats is the connection counts of database's system pool and of each request pool beside it.
func SharedPoolStats(database *store.Store) []*pgxpool.Stat {
	var stats []*pgxpool.Stat
	for _, pool := range database.Pool.Stats() {
		if pool.Name == "system" || pool.Name == "requests" {
			stats = append(stats, pool.Stat)
		}
	}
	return stats
}

// AcquiredConns is how many connections of the pools of SharedPoolStats are in use.
func AcquiredConns(database *store.Store) int32 {
	var acquired int32
	for _, pool := range SharedPoolStats(database) {
		acquired += pool.AcquiredConns()
	}
	return acquired
}
