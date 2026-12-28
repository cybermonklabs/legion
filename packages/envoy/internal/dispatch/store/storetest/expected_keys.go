package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequireExpectedKeys fails t for each table of store.RowSecurityClasses in which a row of database holds other
// protection keys than its sources give it, or no complete key. The failure shows the row and the keys that it should hold.
func RequireExpectedKeys(t testing.TB, database *store.Store) {
	t.Helper()
	found, err := database.MisKeyedRowsForTest(t.Context(), store.KeyedTablesForTest()...)
	if err != nil {
		t.Fatalf("check the protection keys of every table: %v", err)
	}
	for _, rows := range found {
		t.Error(rows)
	}
}
