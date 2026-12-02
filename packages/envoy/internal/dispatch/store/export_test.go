package store

import "testing"

func OpenMigratedTestStoreForTest(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, latestVersion)
}
