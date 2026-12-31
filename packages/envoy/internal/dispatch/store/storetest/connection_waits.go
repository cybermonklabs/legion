package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var connectionWaits = connwait.Bounds{First: 24 * time.Hour, Later: 24 * time.Hour}

// WithConnectionWaits opens a second store on database's database, closed after t ends, that refuses
// a request's wait for a connection past bounds. Its shared pool holds the connections given, or its
// default where that is 0. The stores that Open gives refuse no wait, however slow the machine is.
func WithConnectionWaits(t testing.TB, database *store.Store, bounds connwait.Bounds, connections int) *store.Store {
	t.Helper()
	var sizes store.PoolSizes
	if connections != 0 {
		setting := connections + store.IndexBuildConnections
		sizes.Shared = &setting
	}
	bounded, err := store.Open(testwait.Context(t), database.Pool.Config().ConnString(),
		store.WithDecorator(defaultDecorators...), store.WithConnectionWaits(bounds), store.WithPoolSizes(sizes))
	if err != nil {
		t.Fatalf("open the store that bounds a request's waits: %v", err)
	}
	bounded.FileSearch = database.FileSearch
	closeThroughTheSharedWait(t, "the pool that bounds a request's waits", bounded.Pool)
	return withTestDeadline(t, bounded)
}

// HoldConnections takes the connections of pool, all but spare of them, and gives them back once
// release is called or t has ended.
func HoldConnections(t testing.TB, pool interface {
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
	Config() *pgxpool.Config
}, spare int) (release func()) {
	t.Helper()
	held := make([]*pgxpool.Conn, 0, pool.Config().MaxConns)
	release = sync.OnceFunc(func() {
		for _, connection := range held {
			connection.Release()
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
