package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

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

// GitHubTokenInSealedFormForTest reports whether value is in the sealed form a stored GitHub token
// takes, the one githubTokenSeal.open reads (sealedGitHubTokenBody).
func GitHubTokenInSealedFormForTest(value string) bool {
	_, ok := sealedGitHubTokenBody(value)
	return ok
}

// ClassedTextKept is the bound of the texts whose class a process keeps.
const ClassedTextKept = classedTextKept

// ClassCacheForTest is a class cache of a test's own.
type ClassCacheForTest struct{ cache classCache }

func NewClassCacheForTest() *ClassCacheForTest {
	return &ClassCacheForTest{cache: classCache{kept: make(map[string]statementClass)}}
}

func (c *ClassCacheForTest) Class(sql string) Class { return c.cache.of(sql).class }

func (c *ClassCacheForTest) Bytes() int { return c.cache.bytes }

// InnerTxForTest is the transaction of pgx under tx. Its Rollback gives back the connection of a tx
// that lost it, without which the pool of the failed test never closes.
func InnerTxForTest(tx pgx.Tx) pgx.Tx { return tx.(*classedTx).inner }

// FailedTxResultsForTest is what a transaction answers for a batch that it could not send for err.
func FailedTxResultsForTest(err error) pgx.BatchResults {
	return reader{inTransaction: true}.results(errBatchResults{err: err})
}
