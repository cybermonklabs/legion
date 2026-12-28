package store

import "testing"

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. store_test holds the tests that import packages which import this one, such as
// api, and so cannot be tests of this package.

// The helpers this package's own tests migrate a database with.
var (
	OpenEmptyTestStore           = openEmptyTestStore
	OpenMigratedTestStoreForTest = openMigratedTestStore
	MigrateThrough               = migrateThrough
)

// MatchContentMigration compares a migration with what its sources render, or writes it.
var MatchContentMigration = matchContentMigration

// RankRevisionDatabaseForTest is a database with stored rank revisions of readable, hidden and missing subjects.
func RankRevisionDatabaseForTest(t *testing.T) *Store {
	t.Helper()
	database, _ := rankRevisionReaderFixture(t)
	return database
}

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

// GitHubTokenInSealedFormForTest reports whether value is in the sealed form a stored GitHub token
// takes, the one githubTokenSeal.open reads (sealedGitHubTokenBody).
func GitHubTokenInSealedFormForTest(value string) bool {
	_, ok := sealedGitHubTokenBody(value)
	return ok
}
