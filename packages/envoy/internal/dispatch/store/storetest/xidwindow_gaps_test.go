//go:build !race

package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// These tests are of the rig's judgment of gaps, which the race build does not make, so they are
// out of it: //packages/envoy/internal/dispatch/store/storetest:storetest_alone_test runs them,
// the package without the race detector, and storetest_host_test and storetest_quota_test, also
// plain, the host and quota rows among them (go_name_lists.py holds that a plain target runs
// each).

// openEmpty returns a store on a database of its own that carries no migration (Empty), its pool
// closed after t ends: for a rig row whose statements read no table of the migrated schema - select
// pg_current_xact_id(), select 1, tables of the row's own - so the row pays for no migration of a
// schema it never reads.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}
