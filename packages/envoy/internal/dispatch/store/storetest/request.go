package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Request opens a request store beside the isolated system store and closes it after the test. It turns row security
// on, so the policies judge what a test reads and writes there while nothing is private too.
func Request(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	TurnRowSecurityOn(t, database)
	return RequestAsReleased(t, database)
}

// RequestAsReleased is Request with row security left as it stands: off, in a database that no test has changed.
func RequestAsReleased(t testing.TB, database *store.Store) *store.Store {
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
