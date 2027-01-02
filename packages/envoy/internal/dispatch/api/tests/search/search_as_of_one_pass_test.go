//go:build testhooks

package search_test

import (
	"fmt"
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
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select id, 1, case when n % 5 = 0 then 'Anchor, beacon, buoy, compass, lantern, sextant. ' else '' end
		|| case when n = 10 then 'The capstan. ' else '' end || 'The marlinspike locker lies aft. ' || words.of_each, $3
	from numbered cross join (select string_agg(md5(g::text), ' ') as of_each from generate_series(1, 40) g) words`

// TestASearchAtACutDoesNoStepAgainForEachDocument: PostgreSQL runs one side of a nested loop again for each row of the
// other, and it takes a nested loop where it expects one row. It expects one for words that stand together, whose shares
// it multiplies, and for a filter it has no statistics of, as an author. So no step of a search at a past time may have
// such a loop to choose, whatever its filters are: with one, its work grows with the square of the documents.
//
// Every document here holds the common words. No step of the statement may handle more rows than a few for each document,
// by the plan that PostgreSQL takes and by nested loops alone.
func TestASearchAtACutDoesNoStepAgainForEachDocument(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASOP", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASOQ")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	const ofEachProject = 300
	saved := cut.Time().Add(-10 * time.Minute)
	for _, project := range []string{"ASOP", "ASOQ"} {
		apitest.SeedExec(t, w.database, "documents of the issues of "+project, documentsOfIssues, project, ofEachProject, saved)
	}
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	const documents = 2 * ofEachProject
	filters := [][2]string{{"project", "ASOQ"}, {"author", "bob"}, {"status", "triage"}, {"updated_since", saved.Add(-time.Minute).Format(time.RFC3339)}}
	sets := [][]int{{}}
	for first := range filters {
		sets = append(sets, []int{first})
		for second := first + 1; second < len(filters); second++ {
			sets = append(sets, []int{first, second})
		}
	}
	for _, question := range []struct {
		name, words string
		found, rows int
	}{
		{"a rare word", "capstan", 2, documents},
		{"common words", "marlinspike locker", documents, 2 * documents},
		{"a phrase and a word", `"marlinspike locker" aft`, documents, 3 * documents},
		{"words that stand together", "anchor beacon buoy compass lantern sextant", documents / 5, 6 * documents / 5},
	} {
		for _, set := range sets {
			query, name, found := apitest.Keywords(question.words), question.name, question.found
			for _, filter := range set {
				query.Set(filters[filter][0], filters[filter][1])
				name += ", " + filters[filter][0]
				if filter < 2 {
					found /= 2
				}
			}
			sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
				func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
				func(answer displaymodel.SearchResponse) string {
					if answer.Total != found && question.found > 2 {
						return fmt.Sprintf("finds %d items, want %d", answer.Total, found)
					}
					return ""
				})
			for way, off := range map[string][]string{"by the plan that PostgreSQL takes": nil, "by nested loops alone": {"set local enable_hashjoin = off", "set local enable_mergejoin = off"}} {
				plan := searchPlanAtTheCut(t, w.database, sent, append(slices.Clone(*searchkit.SearchKeywordScanForTest), off...), "analyze")
				for _, node := range explaintest.Nodes(t, plan) {
					if handled := explaintest.RowsHandled([]explaintest.Node{node}); handled > float64(2*question.rows) {
						t.Errorf("a search for %s, %s: %s handles %.0f rows in %.0f runs, over %d, where %d documents stand\n%s", name, way, node, handled, node.Loops, 2*question.rows, documents, explaintest.Outline(t, plan))
						break
					}
				}
			}
		}
	}
}
