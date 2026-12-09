package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The owed issues' migration (20261209213003) reads and rewrites no existing row: it creates
// embeddings_issue_owed and an index on it, and replaces the issue-spec trigger's function and
// search_coverage_issue_refresh without running either. So the census exempts it from the table
// limit as catalog-only work, with the limit at one byte, above which every table its bodies name
// is, and its census answers 0.
func TestCensusAdmitsTheIssueOwedMigrationAtAnyTableSize(t *testing.T) {
	t.Parallel()
	const version = 20261209213003
	report, _, entry := pendingCensus(t, version-1, version, version, pgmigrate.CensusOptions{TableLimit: 1})
	if len(report.Pending) != 1 {
		t.Fatalf("want the owed issues' migration alone; report:\n%s", reportText(report))
	}
	if entry.TableSizeExemption != "create table and create index and create function" || report.Refused() {
		t.Fatalf("owed issues' migration not exempt: %+v; report:\n%s", entry, reportText(report))
	}
	if entry.Count == nil || *entry.Count != 0 {
		t.Fatalf("the owed issues' census answered %v, want 0; report:\n%s", entry.Count, reportText(report))
	}
}
