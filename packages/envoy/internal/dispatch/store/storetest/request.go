package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// Request opens a request store beside the isolated system store and closes it after the test.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return RequestClosedBy(t, database, func(step func()) { testcleanup.Add(t, step) })
}

// RequestClosedBy closes the request pool through atEnd before a server destroys its database.
func RequestClosedBy(t testing.TB, database *store.Store, atEnd func(func())) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPool, atEnd)
}

func beside(t testing.TB, database *store.Store, open func(context.Context, *store.Pool, int) (*store.Pool, error), atEnd func(func())) *store.Store {
	t.Helper()
	request, _ := database.Pool.SharedParts()
	pool, err := open(context.Background(), database.Pool, min(request, int(database.Pool.Config().MaxConns)))
	if err != nil {
		t.Fatalf("storetest: open request pool: %v", err)
	}
	atEnd(func() { closeAtTheSharedWait(t, "the request pool beside the test's database", pool) })
	return database.RequestStore(pool)
}
