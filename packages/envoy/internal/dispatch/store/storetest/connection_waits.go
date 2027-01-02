package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const boundedConnections = 6

var (
	connectionWaits = connwait.Bounds{First: 24 * time.Hour, Later: 24 * time.Hour}
	openedAhead     sync.Map
)

// WithConnectionWaits opens a second store on database's database, closed after t ends, that refuses
// a request's wait for a connection past bounds. Its shared pool is small, so that a test holds all of
// it at once (HoldConnections). That pool and the safe horizon's have opened their connections, so that
// no bounded wait is the time that a slow machine takes to open one. So has a store that Reopened opens
// from this one. The stores that Open gives refuse no wait.
func WithConnectionWaits(t testing.TB, database *store.Store, bounds connwait.Bounds) *store.Store {
	t.Helper()
	shared := boundedConnections + store.LivePoolSize + store.IndexBuildConnections
	bounded, err := store.Open(testwait.Context(t), database.Pool.Config().ConnString(),
		store.WithDecorator(defaultDecorators...), store.WithConnectionWaits(bounds), store.WithPoolSizes(store.PoolSizes{Shared: &shared}))
	if err != nil {
		t.Fatalf("open the store that bounds a request's waits: %v", err)
	}
	bounded.FileSearch = database.FileSearch
	closeThroughTheSharedWait(t, "the pool that bounds a request's waits", bounded.Pool)
	openAhead(t, bounded.Pool)
	return withTestDeadline(t, bounded)
}

func openAhead(t testing.TB, pool *store.Pool) {
	t.Helper()
	horizon, err := pool.Horizon()
	if err != nil {
		t.Fatalf("open the pool of the safe horizon: %v", err)
	}
	HoldConnections(t, pool, 0)()
	HoldConnections(t, horizon, 0)()
	openedAhead.Store(pool, true)
	testcleanup.Add(t, func() { openedAhead.Delete(pool) })
}

// HoldConnections takes the connections of pool, all but spare of them, and gives them back once
// release is called or t has ended. It gives them back as new, since the store closes a connection that
// its holder only released, and opens another in its place.
func HoldConnections(t testing.TB, pool interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
	Config() *pgxpool.Config
}, spare int) (release func()) {
	t.Helper()
	held := make([]*pgxpool.Conn, 0, pool.Config().MaxConns)
	release = sync.OnceFunc(func() {
		for _, connection := range held {
			store.ReleaseAsNew(context.Background(), connection)
		}
	})
	testcleanup.Add(t, release)
	for range int(pool.Config().MaxConns) - spare {
		connection, err := pool.Acquire(testwait.Context(t))
		if err != nil {
			t.Fatalf("hold a connection of the pool: %v", err)
		}
		held = append(held, connection)
	}
	return release
}

// HoldRequestConnections holds every connection of pool that a request can use: those of the shared pool
// and those of the requests' safe horizon. The live pages' pool stays free.
func HoldRequestConnections(t testing.TB, pool *store.Pool) (release func()) {
	t.Helper()
	horizon, err := pool.Horizon()
	if err != nil {
		t.Fatalf("open the pool of the requests' safe horizon: %v", err)
	}
	shared, observations := HoldConnections(t, pool, 0), HoldConnections(t, horizon, 0)
	return func() { shared(); observations() }
}
