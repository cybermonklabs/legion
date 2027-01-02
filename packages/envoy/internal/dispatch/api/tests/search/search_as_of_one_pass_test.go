//go:build testhooks

package search_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const documentsOfIssues = `
	with owner as (
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		select $1 || '-' || n, $1, n, 'It holds a document', '{"kind":"user","id":"alice"}', 'V' || n, $3, $3
		from (select (select coalesce(max(number), 0) from issues where project_key = $1) + g as n from generate_series(1, $2::int) g) numbered
		returning key, number
	), told as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', jsonb_build_object('key', key, 'number', number, 'project', $1,
			'title', 'It holds a document', 'status', 'triage', 'rank', 'V' || number, 'created_at', $3::timestamptz, 'updated_at', $3::timestamptz), false, $3
		from owner
		returning id, created_at
	), told_delivery as (
		insert into event_delivery_state (id, published_at) select id, created_at from told
	), document as (
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select key, $1, 'deck', 'deck.md', 'doc', jsonb_build_object('kind', 'user', 'id', case when number % 2 = 0 then 'bob' else 'carol' end), $3
		from owner returning id, issue_key
	), numbered as (
		select id, split_part(issue_key, '-', 2)::int as n from document
	), deleted as (
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, $3, '{"kind":"user","id":"alice"}', 1 from numbered where n % 5 = 2
		returning artifact_id
	), told_deleted as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select document.issue_key, 2, 'artifact.removed', '{"kind":"user","id":"alice"}', jsonb_build_object('artifact', jsonb_build_object('id', document.id)), false, $3
		from deleted join document on document.id = deleted.artifact_id
		returning id, created_at
	), told_deleted_delivery as (
		insert into event_delivery_state (id, published_at) select id, created_at from told_deleted
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select id, 1, case when n % 5 = 0 then 'Anchor, beacon, buoy, compass, lantern, sextant. ' else '' end
		|| case when n = 10 then 'The capstan. ' else '' end || 'The marlinspike locker lies aft. ' || words.of_each, $3
	from numbered cross join (select string_agg(md5(g::text), ' ') as of_each from generate_series(1, 40) g) words`

// TestASearchAtACutDoesNoStepAgainForEachDocument: PostgreSQL runs one side of a nested loop again for each row of the
// other, and it takes a nested loop where it expects one row. It expects one for words that stand together, whose shares
// it multiplies, and for a filter it has no statistics of, as an author. So the part of the statement that reads the
// documents may have no such loop to choose, whatever the filters are: with one, its work grows with the square of the
// documents.
//
// A search for documents alone holds the question in place, so PostgreSQL knows its words while it plans. With
// keywords_only it reads the question first and knows them not. Each step is held to a few rows for each document by the
// plan that PostgreSQL takes. The steps after the choice of the documents are held to it by nested loops alone too, since
// they join nothing. The choice itself joins the documents with the projects and the deletions, and nested loops alone go
// through those again for each document whatever PostgreSQL expects.
func TestASearchAtACutDoesNoStepAgainForEachDocument(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASOP", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASOQ")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	saved := cut.Time().Add(-10 * time.Minute)
	const documents, kept = 600, 480
	for _, project := range []string{"ASOP", "ASOQ"} {
		apitest.SeedExec(t, w.database, "documents of the issues of "+project, documentsOfIssues, project, documents/2, saved)
	}
	apitest.SeedExec(t, w.database, "six hundred projects", `insert into projects (key, name, default_assignee, created_at)
		select 'ASOR' || n, 'Other ' || n, 'alice', $1 from generate_series(1, 600) n`, saved)
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	type filters []string
	value := map[string]string{"project": "ASOQ", "author": "bob", "status": "triage", "updated_since": saved.Add(-time.Minute).Format(time.RFC3339)}
	const common, together = "marlinspike locker", "anchor beacon buoy compass lantern sextant"
	for _, question := range []struct {
		name, words   string
		found, rows   int
		questionFirst bool
		sets          []filters
	}{
		{"common words", common, kept, 2 * documents, false,
			[]filters{{}, {"project"}, {"author"}, {"status"}, {"updated_since"}, {"project", "author"}, {"author", "status"}}},
		{"common words, the question read first", common, kept, 2 * documents, true, []filters{{}, {"author"}, {"author", "status"}}},
		{"words that stand together", together, documents / 5, 6 * documents / 5, false, []filters{{}, {"updated_since"}, {"author", "status"}}},
		{"words that stand together, the question read first", together, documents / 5, 6 * documents / 5, true, []filters{{}}},
		{"a phrase and a word", `"marlinspike locker" aft`, kept, 3 * documents, false, []filters{{}, {"author", "status"}}},
		{"a rare word", "capstan", 2, documents, false, []filters{{}}},
		{"everything but a word", "-quiet", kept, documents, false, []filters{{"project"}, {"author", "status"}}},
	} {
		for _, set := range question.sets {
			query, name, found := url.Values{"q": {question.words}, "kind": {"document"}}, question.name, question.found
			if question.questionFirst {
				query.Set("keywords_only", "true")
			}
			for _, filter := range set {
				query.Set(filter, value[filter])
				name += ", " + filter
				if filter == "project" || filter == "author" {
					found /= 2
				}
			}
			sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
				func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
				func(answer displaymodel.SearchResponse) string {
					if answer.Total != found {
						return fmt.Sprintf("finds %d items, want %d", answer.Total, found)
					}
					return ""
				})
			choosing := func(tree apitest.SearchPlanTree, at int) bool {
				isChoice := func(at int) bool { return tree.Nodes[at].SubplanName == "CTE hits" }
				return isChoice(at) || tree.Above(at, isChoice)
			}
			for way, off := range map[string][]string{"by the plan that PostgreSQL takes": nil, "by nested loops alone": {"set local enable_hashjoin = off", "set local enable_mergejoin = off"}} {
				plan := searchPlanAtTheCut(t, w.database, sent, append(slices.Clone(*searchkit.SearchKeywordScanForTest), off...), "analyze")
				tree := apitest.NewSearchPlanTree(t, plan)
				arms := armsOfTheDocuments(tree)
				if len(arms) == 0 {
					t.Fatalf("a search for %s, %s, has no part that reads the documents\n%s", name, way, explaintest.Outline(t, plan))
				}
				for arm := range arms {
					for _, at := range explaintest.Subtree(tree.Nodes, arm) {
						if off != nil && choosing(tree, at) {
							continue
						}
						node := tree.Nodes[at]
						if handled := explaintest.RowsHandled([]explaintest.Node{node}); handled > float64(2*question.rows) {
							t.Errorf("a search for %s, %s: %s handles %.0f rows in %.0f runs, over %d, where %d documents stand\n%s", name, way, node, handled, node.Loops, 2*question.rows, documents, explaintest.Outline(t, plan))
							break
						}
					}
				}
			}
		}
	}
}

func armsOfTheDocuments(tree apitest.SearchPlanTree) map[int]struct{} {
	arms := map[int]struct{}{}
	for at, node := range tree.Nodes {
		if node.Relation != "document_search" {
			continue
		}
		from := at
		tree.Above(at, func(above int) bool {
			if tree.Nodes[above].SubplanName != "CTE hits" {
				return false
			}
			from = tree.Nodes[above].Parent
			return true
		})
		for arm, input := from, from; tree.Nodes[arm].Parent >= 0 && tree.Nodes[arm].SubplanName == ""; arm, input = tree.Nodes[arm].Parent, arm {
			if parent := tree.Nodes[tree.Nodes[arm].Parent].Type; parent == "Append" || parent == "Merge Append" {
				if tree.Nodes[arm].Type == "Subquery Scan" {
					arm = input
				}
				arms[arm] = struct{}{}
				break
			}
		}
	}
	return arms
}
