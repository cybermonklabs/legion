package store

import "testing"

func OpenMigratedTestStoreForTest(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, latestVersion)
}

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
