package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Every issue read looks up the issue's decisions document through refs.DecisionsDocumentOf (api's
// issue read). It tests a retired document's versions by its newest version alone, one keyed row
// through (artifact_id, number), and never reads the document's history: a test of each version's
// created_at reads every version of every retired document, all 100 versions of each of this
// seed's ten.
//
// Ten retired decisions documents hold 100 versions each, the last written by the transaction that
// retired the document. In the analyzed plan of a read of each issue's decisions document, each
// scan of artifact_versions sits under a Limit, carries an index condition, filters no created_at
// and reads at most one version each time it runs, and the scans run ten times in all, once for
// each retirement.
func TestTheDecisionsDocumentReadReadsTheNewestVersionOfEachRetiredDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const documents, versions = 10, 100
	seedRetiredDecisionsHistory(t, database, "HIST", documents, versions)
	statement := `select i.key, (select a.id ` + refs.DecisionsDocumentOf("i.key", false) + `) from issues i where i.project_key = $1`
	plan, text := explaintest.AnalyzedPlan(t, ctx, database.Pool, statement, "HIST")
	nodes := explaintest.Nodes(t, plan)
	var loops float64
	for _, node := range nodes {
		if node.Relation != "artifact_versions" {
			continue
		}
		loops += node.Loops
		limited := node.Parent >= 0 && nodes[node.Parent].Type == "Limit"
		versionsRead := node.Rows + node.RowsRemovedByFilter
		if !limited || node.IndexCond == "" || strings.Contains(node.Filter, "created_at") || versionsRead > 1 {
			t.Errorf("the read of each issue's decisions document reads %s %v times, %v versions each (under a Limit: %t, index condition %q, filter %q), want the newest version of each retired document alone:\n%s",
				node, node.Loops, versionsRead, limited, node.IndexCond, node.Filter, text)
		}
	}
	if loops != documents {
		t.Errorf("the read of each issue's decisions document scans artifact_versions %v times in all over %d retired decisions documents of %d versions each, want once for each:\n%s",
			loops, documents, versions, text)
	}
}

// seedRetiredDecisionsHistory stores project and its issues <project>-1 to <project>-<documents>
// as rows alone, each with a retired decisions document of versions versions: the document, its
// versions 1 to versions a minute apart, and its artifact_retirements row, dated at its last
// version, with that version as its version mark, as docs' insertArtifactRetirement records it. Its
// update mark (updates_through 0) has no update or checkpoint above it, so no document is owed
// again. The tables are analyzed, so the planner reads these counts.
func seedRetiredDecisionsHistory(t *testing.T, database *store.Store, project string, documents, versions int) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, []any{project}},
		{"the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1::text || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 4, '0')
			from generate_series(1, $2::int) n`, []any{project, documents}},
		{"the decisions documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
			select $1::text || '-' || n, $1, $3, 'decisions.md', 'doc', '{"kind":"user","id":"alice"}', timestamptz '2026-11-01T00:00:00Z'
			from generate_series(1, $2::int) n`, []any{project, documents, refs.RetiredDecisionsSlug}},
		{"the versions", `
			insert into artifact_versions (artifact_id, number, markdown, created_at)
			select a.id, v, '# Decisions, version ' || v, a.created_at + make_interval(mins => v)
			from artifacts a, generate_series(1, $2::int) v where a.project_key = $1`, []any{project, versions}},
		{"the retirements", `
			insert into artifact_retirements (artifact_id, retired_at, last_retired_at, versions_through)
			select a.id, a.created_at + make_interval(mins => $2::int), a.created_at + make_interval(mins => $2::int), $2::int
			from artifacts a where a.project_key = $1`, []any{project, versions}},
		{"the statistics", `analyze artifacts, artifact_versions, artifact_retirements`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed %s of %s: %v", statement.what, project, err)
		}
	}
}
