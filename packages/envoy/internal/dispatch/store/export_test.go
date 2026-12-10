package store

import (
	"testing"
	"testing/fstest"
)

// This package's external tests (package store_test) import packages that import this one, so they
// cannot be tests of this package; the forwarders below give them its internal test helpers.

func MigrationsThrough(t *testing.T, version int) fstest.MapFS {
	t.Helper()
	return migrationsThrough(t, version)
}

func CensusCount(t *testing.T, store *Store, version int) int64 {
	t.Helper()
	return censusCount(t, store, version)
}

func ReadText(t *testing.T, database *Store, query string) string {
	t.Helper()
	return readText(t, database, query)
}

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
