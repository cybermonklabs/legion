package store

import "testing"

// The helpers this package's own tests migrate a database with, for its external tests
// (package store_test), which import packages that import this one - graphcensus, whose census
// reads what a migration wrote - and so cannot be tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

// OpenMigratedForTest is openMigratedTestStore at the latest migration, for this package's
// external tests (package store_test): a test that imports a package which imports store
// (graphcensus) cannot be one of its internal tests.
func OpenMigratedForTest(t *testing.T) *Store { return openMigratedTestStore(t, latestVersion) }

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
