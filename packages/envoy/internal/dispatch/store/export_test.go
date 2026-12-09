package store

import (
	"testing"
	"testing/fstest"
)

// The helpers this package's own tests migrate a database and count its census with, for its
// external tests (package store_test), which import packages that import this one - storetest,
// graphstore, and reporename, whose rename pass rewrites what a migration wrote - and so cannot be
// tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

func OpenMigratedTestStore(t *testing.T, version int) *Store {
	return openMigratedTestStore(t, version)
}

func MigrationsThrough(t *testing.T, version int) fstest.MapFS { return migrationsThrough(t, version) }

func CensusCount(t *testing.T, store *Store, version int) int64 {
	return censusCount(t, store, version)
}

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
