package store

// The helpers this package's own tests migrate a database with, for its external tests
// (package store_test), which import packages that import this one - graphcensus, whose census
// reads what a migration wrote - and so cannot be tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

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
