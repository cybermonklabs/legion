package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Request returns the request store beside database, a test's system store: a copy of database
// whose statements run as store.RequestRole under the viewer their context carries. Its pool holds
// no more connections than database's own, and closes after t ends.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return RequestClosedBy(t, database, func(step func()) { testcleanup.Add(t, step) })
}

// RequestClosedBy is Request whose pool closes in the step it hands atEnd, for a server that must
// leave no session on its database before the test ends.
func RequestClosedBy(t testing.TB, database *store.Store, atEnd func(func())) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolForTest, atEnd)
}

// RequestAsOwner is Request on connections that run as the tables' owner, so its statements carry
// the same viewer and meet no policy.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolAsOwnerForTest, func(step func()) { testcleanup.Add(t, step) })
}

func beside(t testing.TB, database *store.Store, open func(context.Context, *store.Pool) (*store.Pool, error), atEnd func(func())) *store.Store {
	t.Helper()
	pool, err := open(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("storetest: open the request pool beside the test's database: %v", err)
	}
	atEnd(func() { closeAtTheSharedWait(t, "the request pool beside the test's database", pool) })
	request := *database
	request.Pool = pool
	return &request
}
