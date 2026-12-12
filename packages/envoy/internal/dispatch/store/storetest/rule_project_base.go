package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OpenRuleProjectBase returns a store migrated over the pinned required base alone,
// retaining its request-role setup and excluding every feature migration.
func OpenRuleProjectBase(t testing.TB) *store.Store {
	t.Helper()
	set, err := sourcetest.RuleProjectMigrationSets(store.Migrations())
	if err != nil {
		t.Fatalf("partition rule-project migrations: %v", err)
	}
	return OpenFrom(t, set.TemplateKey("base"), func(databaseURL string) error {
		return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
			return database.MigrateSet(ctx, set.Base)
		})
	})
}
