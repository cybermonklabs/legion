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
