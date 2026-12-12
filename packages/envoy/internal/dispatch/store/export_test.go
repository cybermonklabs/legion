package store

// The helpers this package's own tests migrate a database with, for its external tests
// (package store_test), which import packages that import this one - graphcensus, whose census
// reads what a migration wrote - and so cannot be tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}

// RefsOneSourceSeedKindsForTest is the kind of each arm of the one-source seed's walk, the kinds
// WalkRefsOneSourceSeed writes to refs_one_source_owed.
func RefsOneSourceSeedKindsForTest() []string {
	kinds := make([]string, len(refsOneSourceSeedArms))
	for i, arm := range refsOneSourceSeedArms {
		kinds[i] = arm.kind
	}
	return kinds
}
