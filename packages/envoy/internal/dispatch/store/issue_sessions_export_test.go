package store

import "testing"

// Exported test-only helpers for external store_test tests in this package directory (which import
// events and storetest without creating an import cycle in package store).

func OpenMigratedTestStoreForTest(t *testing.T, version int) *Store {
	t.Helper()
	return openMigratedTestStore(t, version)
}

func MigrationBeforeIssueSessionsForTest(t *testing.T) int {
	t.Helper()
	return migrationBefore(t, issueSessionsTable)
}

func LatestMigrationVersionForTest() int {
	return latestVersion
}
