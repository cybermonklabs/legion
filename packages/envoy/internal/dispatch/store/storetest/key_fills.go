package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReopenKeyFills leaves the database as one that has its migrations and none of its key fills. No template of this
// release holds an ended fill, so the call changes nothing there. It is for a test of a fill whose suite also runs on a
// database where the next release has ended them.
func ReopenKeyFills(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `delete from key_fills`); err != nil {
		t.Fatalf("reopen the key fills: %v", err)
	}
}
