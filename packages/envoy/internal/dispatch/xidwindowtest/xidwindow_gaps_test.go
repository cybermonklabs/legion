//go:build !race

package xidwindowtest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The race build does not judge gaps. xidwindowtest_alone_test and xidwindowtest_host_test
// run the gap judgment tests without the race detector.
// go_name_lists.py checks that a plain target runs each test.

// openEmpty returns a store on a database of its own that carries no migration (storetest.Empty),
// its pool closed after t ends: for a rig row whose statements read no table of the migrated schema
// - select pg_current_xact_id(), select 1, tables of the row's own - so the row pays for no
// migration of a schema it never reads.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), storetest.Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}
