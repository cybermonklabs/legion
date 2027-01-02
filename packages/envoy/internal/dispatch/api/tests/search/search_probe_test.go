//go:build testhooks

package search_test

import (
	"fmt"
	"net/url"
	"regexp"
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

const probeDocuments = `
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
		select id, now(), '{"kind":"user","id":"alice"}', 1 from numbered where n % 5 = 2
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select id, 1, case when n % 5 = 0 then 'Anchor, beacon, buoy, compass, lantern, sextant. ' else '' end
		|| case when n = 10 then 'The capstan. ' else '' end || 'The marlinspike locker lies aft. ' || words.of_each, $3
	from numbered cross join (select string_agg(md5(g::text), ' ') as of_each from generate_series(1, 40) g) words`

func TestProbeOfTheDocumentsPart(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASPP", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASPQ")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	saved := cut.Time().Add(-10 * time.Minute)
	const documents, kept = 6000, 4800
	for _, project := range []string{"ASPP", "ASPQ"} {
		apitest.SeedExec(t, w.database, "documents of the issues of "+project, probeDocuments, project, documents/2, saved)
	}
	apitest.SeedExec(t, w.database, "six hundred projects", `insert into projects (key, name, default_assignee, created_at)
		select 'ASPR' || n, 'Other ' || n, 'alice', $1 from generate_series(1, 600) n`, saved)
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	type filters []string
	value := map[string]string{"project": "ASPQ", "author": "bob", "status": "triage", "updated_since": saved.Add(-time.Minute).Format(time.RFC3339)}
	const common, together = "marlinspike locker", "anchor beacon buoy compass lantern sextant"
	for _, question := range []struct {
		name, words   string
		found, rows   int
		questionFirst bool
		sets          []filters
	}{
		{"place", common, kept, 2 * documents, false, []filters{{}, {"status"}, {"author"}, {"updated_since"}, {"author", "status"}, {"project"}, {"project", "status"}}},
		{"first", common, kept, 2 * documents, true, []filters{{}, {"status"}, {"author"}, {"updated_since"}, {"author", "status"}}},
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
			for range 3 {
				plan := searchPlanAtTheCut(t, w.database, sent, *searchkit.SearchKeywordScanForTest, "analyze")
				tree := apitest.NewSearchPlanTree(t, plan)
				var most, projects float64
				var step string
				for arm := range armsOfTheDocuments(tree) {
					for _, at := range explaintest.Subtree(tree.Nodes, arm) {
						node := tree.Nodes[at]
						handled := explaintest.RowsHandled([]explaintest.Node{node})
						if node.Relation == "projects" {
							projects += handled
						}
						if handled > most {
							most, step = handled, node.String()
						}
					}
				}
				t.Errorf("PROBE|%s|%.0f|%.0f|%s|%s", name, projects, most, step, regexp.MustCompile(`"(?:Execution|Planning) Time": [0-9.]+`).FindAllString(string(plan), -1))
			}
		}
	}
}
