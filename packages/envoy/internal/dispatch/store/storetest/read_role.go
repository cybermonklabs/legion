package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// OpenWithReadRole is Open for a database that keeps the grants the migrations give
// dispatch_reader, as a deployment's does: Open's template revokes them.
func OpenWithReadRole(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, "this tree's runner with the read role's grants kept (storetest.OpenWithReadRole)", func(databaseURL string) error {
		return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
			return database.Migrate(ctx)
		})
	})
}
