package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Request is the request store of database, the test's own system store: a copy of *database, so
// its test clock, lock discipline and margins carry over, whose Pool is a request pool
// (store.OpenRequestPoolForTest) beside database's pool, closed after t ends
// (closeThroughTheSharedWait). Its statements run as dispatch_app under the viewer the context
// carries (store.WithViewer), and database stays the system store. The request pool holds no more
// connections than database's own pool, so a test that pins database to one connection
// (SingleConnection, a pool under a forced plan) gets a request store pinned to one too.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	pool, err := store.OpenRequestPoolForTest(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("storetest.Request: open the request pool beside the test's database: %v", err)
	}
	closeThroughTheSharedWait(t, "the request pool beside the test's database", pool)
	request := *database
	request.Pool = pool
	return &request
}

// RequestAsOwner is Request with no role: a request store that runs the same wrapper and sends the
// same viewer settings, but as the owner, so no policy is met
// (store.OpenRequestPoolAsOwnerForTest). It is sized as Request is.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	pool, err := store.OpenRequestPoolAsOwnerForTest(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("storetest.RequestAsOwner: open the owner's request pool beside the test's database: %v", err)
	}
	closeThroughTheSharedWait(t, "the owner's request pool beside the test's database", pool)
	request := *database
	request.Pool = pool
	return &request
}
