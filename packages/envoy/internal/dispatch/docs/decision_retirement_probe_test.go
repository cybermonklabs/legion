package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The retirement probe (retiredDecisionsOwed) runs on each tick that keeps a count of zero, every
// 30 s on every process, and every issue read looks up the issue's decisions document through
// refs.DecisionsDocumentOf (api's issue read). Both test a retired document's versions by its
// newest version alone, one keyed row through (artifact_id, number), and never read the
// document's history: a test of each version's created_at reads every version of every retired
// document, all 100 versions of each of this seed's ten.
//
// Ten retired decisions documents hold 100 versions each, the last written by the transaction that
// retired the document, and owe nothing. The probe answers false, and in the analyzed plan of the
// probe and of a read of each issue's decisions document, each scan of artifact_versions sits
// under a Limit, carries an index condition, filters no created_at and reads at most one version
// each time it runs, and the scans run ten times in all, once for each retirement.
func TestTheRetirementProbeReadsTheNewestVersionOfEachRetiredDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const documents, versions = 10, 100
	seedRetiredDecisionsHistory(t, database, "HIST", documents, versions)
	var owed bool
	if err := database.Pool.QueryRow(ctx, retiredDecisionsOwed).Scan(&owed); err != nil {
		t.Fatalf("run the retirement probe: %v", err)
	}
	if owed {
		t.Fatal("the retirement probe answers a retired decisions document owed again, want none: every version is at or below its retirement's version mark")
	}
	for _, read := range []struct {
		name, statement string
		arguments       []any
	}{
		{name: "the retirement probe", statement: retiredDecisionsOwed},
		{
			name:      "the read of each issue's decisions document",
			statement: `select i.key, (select a.id ` + refs.DecisionsDocumentOf("i.key", false) + `) from issues i where i.project_key = $1`,
			arguments: []any{"HIST"},
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			plan, text := explaintest.AnalyzedPlan(t, ctx, database.Pool, read.statement, read.arguments...)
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
					t.Errorf("%s reads %s %v times, %v versions each (under a Limit: %t, index condition %q, filter %q), want the newest version of each retired document alone:\n%s",
						read.name, node, node.Loops, versionsRead, limited, node.IndexCond, node.Filter, text)
				}
			}
			if loops != documents {
				t.Errorf("%s scans artifact_versions %v times in all over %d retired decisions documents of %d versions each, want once for each:\n%s",
					read.name, loops, documents, versions, text)
			}
		})
	}
}

// seedRetiredDecisionsHistory stores project and its issues <project>-1 to <project>-<documents>
// as rows alone, each with a decisions document that the step retired after versions versions of
// it: the document, its versions 1 to versions a minute apart, and its artifact_retirements row,
// dated at its last version, as the step's own version and retirement share their transaction's
// time, with that version as its version mark, as docs' insertArtifactRetirement records it. Its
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
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed %s of %s: %v", statement.what, project, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze artifacts, artifact_versions, artifact_retirements`); err != nil {
		t.Fatalf("seed the statistics of %s: %v", project, err)
	}
}

// The retirement probe (retiredDecisionsOwed) spells decisions_documents()' rule for a retired
// decisions document a second time, so a tick that keeps a count of zero reads it without counting
// every document. The two agree on each way a retired decisions document is owed again, and on
// the ways it is not. Each case retires one decisions document, with the version the step writes
// in the retiring transaction as its version mark, in a transaction of its own that it rolls back,
// and the probe answers owed exactly where decisions_documents() lists the document. A version, an
// update and a checkpoint each at its mark owe nothing, so a test that drifts from `>` to `>=`
// fails, and so does one that answers a document with no version owed. The test names each
// expected answer, so agreement on nothing owed is not enough.
func TestTheRetirementProbeAnswersAsDecisionsDocumentsDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const updatesThrough = 1
	retired := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		// noVersion is whether the document holds no version, so its version mark is 0; every
		// other document holds version 1, written by the retiring transaction at the retirement's
		// time, its version mark.
		noVersion bool
		// later is when version 2, numbered after the retirement, is dated, from the retirement,
		// or nil for no such version.
		later *time.Duration
		// update is the version of a stored update, 0 for none, and content whether it changed
		// the document's content.
		update  int64
		content bool
		// checkpoint is the ceiling of a prune checkpoint, 0 for none.
		checkpoint int64
		want       bool
	}{
		{name: "a version numbered after the retirement", later: new(time.Microsecond), want: true},
		{name: "a version numbered after the retirement and dated before it", later: new(-time.Second), want: true},
		{name: "the version at the version mark, and nothing above either mark"},
		{name: "a retired document with no version", noVersion: true},
		{name: "a content-changing update above the mark", update: updatesThrough + 1, content: true, want: true},
		{name: "a content-changing update at the mark", update: updatesThrough, content: true},
		{name: "an update above the mark that changes no content", update: updatesThrough + 1},
		{name: "a checkpoint above the mark", checkpoint: updatesThrough + 1, want: true},
		{name: "a checkpoint at the mark", checkpoint: updatesThrough},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the case's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			exec := func(what, sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			exec("store the project", `insert into projects (key, name, default_assignee) values ('OWED', 'OWED', 'alice')`)
			exec("store the issue", `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('OWED-1', 'OWED', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
			var id string
			if err := tx.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				values ('OWED-1', 'OWED', $1, 'decisions.md', 'doc', '{"kind":"user","id":"alice"}')
				returning id::text
			`, refs.RetiredDecisionsSlug).Scan(&id); err != nil {
				t.Fatalf("store the decisions document: %v", err)
			}
			versionsThrough := 0
			if !c.noVersion {
				exec("write the retiring transaction's version", `
					insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 1, '# Decisions', $2)`, id, retired)
				versionsThrough = 1
			}
			exec("retire the document", `
				insert into artifact_retirements (artifact_id, retired_at, last_retired_at, updates_through, versions_through) values ($1, $2, $2, $3, $4)`,
				id, retired, updatesThrough, versionsThrough)
			if c.later != nil {
				exec("write a version numbered after the retirement", `
					insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 2, 'A rollback edit.', $2)`,
					id, retired.Add(*c.later))
			}
			if c.update != 0 {
				exec("store the update", `
					insert into doc_updates (artifact_id, version, update, content_changed, created_at)
					values ($1, $2, $3, $4, $5::timestamptz + interval '1 second')`,
					id, c.update, crdt.EncodeStateAsUpdateV1(crdt.New(), nil), c.content, retired)
			}
			if c.checkpoint != 0 {
				exec("store the checkpoint", `insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)`, id, c.checkpoint)
			}
			var owed, listed bool
			if err := tx.QueryRow(ctx, retiredDecisionsOwed).Scan(&owed); err != nil {
				t.Fatalf("run the retirement probe: %v", err)
			}
			if err := tx.QueryRow(ctx, `select exists (select 1 from decisions_documents() d where d.id = $1::uuid)`, id).Scan(&listed); err != nil {
				t.Fatalf("read decisions_documents(): %v", err)
			}
			switch {
			case owed != listed:
				t.Errorf("the retirement probe answers owed %t and decisions_documents() lists the document %t: the two copies of the rule differ", owed, listed)
			case owed != c.want:
				t.Errorf("both answer %t, want %t: the case holds no document of its shape", owed, c.want)
			}
		})
	}
}
