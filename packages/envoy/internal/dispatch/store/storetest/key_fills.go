package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReopenKeyFills leaves the database as one that this release has migrated and not filled yet. The template of Open has
// ended its key fills (migrateWithThisTree), so a test of a fill has to open them again.
func ReopenKeyFills(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `delete from key_fills`); err != nil {
		t.Fatalf("reopen the key fills: %v", err)
	}
}
