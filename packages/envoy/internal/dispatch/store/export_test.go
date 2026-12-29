package store

import "testing"

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. store_test holds the tests that import packages which import this one, such as
// storetest, and so cannot be tests of this package.

// The helpers this package's own tests migrate a database with.
var (
	OpenTestStore                = openTestStore
	OpenEmptyTestStore           = openEmptyTestStore
	OpenMigratedTestStoreForTest = openMigratedTestStore
	MigrateThrough               = migrateThrough
)

func LatestMigrationVersionForTest() int { return latestVersion }

func MigrationBeforeIssueSessionsForTest(t *testing.T) int {
	t.Helper()
	return migrationBefore(t, issueSessionsTable)
}

const HealthApplicationName = healthApplicationName
const HealthRetirementAllowance = healthRetirementAllowance

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
