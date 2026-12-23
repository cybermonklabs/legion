package store

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. store_test holds the tests that import packages which import this one, such as
// api, and so cannot be tests of this package.

// The helpers this package's own tests migrate a database with.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

// Helpers for placement tests that must register through processes.Register.
var (
	PlacementTestExec            = keyExec
	PlacementTestReadKeys        = readKeys
	PlacementTestCheckCensus     = checkCensusOf
	PlacementTestWithoutTriggers = placeWithNoTrigger
	PlacementTestCitation        = citationOf
	PlacementTestCommitBeside    = commitBeside
	PlacementTestStatements      = statements
	PlacementTestInTransaction   = inTransaction
)

func PlacementTestEventCensus() []string {
	for _, f := range keyFills {
		if f.Table == "outbox_role_copy_expiries" {
			return []string{eventsCensus, f.Census}
		}
	}
	panic("copy expiry fill missing")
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
