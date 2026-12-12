package store

import "testing"

// The helpers this package's own tests migrate a database with, for its external tests
// (package store_test), which import packages that import this one - graphcensus, whose census
// reads what a migration wrote - and so cannot be tests of this package.
var (
	OpenEmptyTestStore = openEmptyTestStore
	MigrateThrough     = migrateThrough
)

// OpenMigratedForTest is openMigratedTestStore at the latest migration, for this package's
// external tests (package store_test): a test that imports a package which imports store
// (graphcensus) cannot be one of its internal tests.
func OpenMigratedForTest(t *testing.T) *Store { return openMigratedTestStore(t, latestVersion) }

// RuleProjectRenameStatement is one generated rename step, not a copy of its SQL template.
type RuleProjectRenameStatement struct {
	Table, Kind, SQL, Reason string
}

// RuleProjectRenameStatementsForTest builds every line with the same sample pair. The two
// owed-row exceptions share at most one row with a head's cascade, and the pass serializes its
// lines with repoRenameLockNamespace, so they need no multi-row lock order (plan section 5).
func RuleProjectRenameStatementsForTest() []RuleProjectRenameStatement {
	pair := RepoRename{From: "example/old", To: "example/new"}
	rename := repoRename{RepoRename: pair, url: NewRepoURLRule(pair.From, pair.To)}
	var statements []RuleProjectRenameStatement
	for _, line := range repoRenameLines {
		for _, step := range line.steps(rename) {
			kind := "update"
			if step.deletes {
				kind = "delete"
			}
			reason := ""
			if step.table == "pull_request_reads_owed" {
				reason = "a head cascade sets one (repo, number) row; the pass's lines serialize under repoRenameLockNamespace"
			}
			statements = append(statements, RuleProjectRenameStatement{Table: step.table, Kind: kind, SQL: step.sql, Reason: reason})
		}
	}
	return statements
}

// SearchItemKindsForTest is the kind of each search item source, the kinds Go writes to search_items.
func SearchItemKindsForTest() []string {
	kinds := make([]string, len(searchItemSources))
	for i, source := range searchItemSources {
		kinds[i] = source.kind
	}
	return kinds
}
