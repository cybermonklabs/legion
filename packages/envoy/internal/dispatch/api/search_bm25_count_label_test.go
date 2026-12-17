package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withoutCountLabel is statement, a statement of the present of scope, with its capped count's test
// of its row's project label taken out (searchBM25Label, searchBM25Totals), as the count was before
// it tested the label: the control the count's label tests compare against. It fails t unless the
// statement tests the label once, in its count (countedCTE): the rest of a statement of the present
// takes its keyword candidates from the bm25 read's answer and scans search_items for no match.
func withoutCountLabel(t *testing.T, statement string, scope searchProjectScope) string {
	t.Helper()
	label := searchBM25Label(scope) + " and "
	if labels, counted := strings.Count(statement, label), strings.Count(countedCTE(t, statement), label); labels != 1 || counted != 1 {
		t.Fatalf("the statement tests the project label %d times, %d of them in its count, want once, in its count:\n%s",
			labels, counted, countedCTE(t, statement))
	}
	return strings.Replace(statement, label, "", 1)
}

// countLabelStatement is the statement of the present a search of parameters runs, keyword or
// meaning, as runKeywordSearch and runMeaningSearch choose it for an unfiltered search on a
// database whose fill of the meaning labels is done, and the arguments it binds for read, the
// answer of a bm25 read: a meaning statement's query embedded to queryVector by an embedder no
// window was written by, so its meaning arms answer nothing and the count is the keyword half's.
func countLabelStatement(ctx context.Context, parameters searchParameters, meaning bool, read searchBM25Read) (string, []any) {
	statements := parameters.statements()
	several := parameters.projectScope() == searchSeveralProjects
	if !meaning {
		statement := statements.keyword
		if several {
			statement = statements.keywordSeveral
		}
		return statement, searchBM25StatementArguments(searchQueryArguments(ctx, parameters), read)
	}
	statement, _ := meaningStatementFor(statements, parameters.project, true, false)
	if several {
		statement, _ = meaningStatementForSeveral(statements, true, false)
	}
	return statement, searchBM25StatementArguments(searchMeaningQueryArguments(ctx, parameters, queryVector(), "count-label-test"), read)
}

// The capped count of a statement of the present tests each row's own project label before its
// match and its owner, access and visibility tests (searchBM25Totals), and the label drops no row
// the owner tests keep (TestNothingMovesASearchItemToAnotherProject), so the statement answers the
// same rows, total, reach and cap with it as without it, where OTHER holds many rows that match and
// SCOPE a few (newLabelWorld): for a search of one project, of another, of several, of every
// project and of conditions alone, in the count's GIN form and in its form over the fused hits
// alone while the GIN index is missing, and in the keyword statement and a meaning statement.
func TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, form := range []struct {
		name    string
		missing store.SearchIndexSet
	}{
		{"GIN count", 0},
		{"count of the fused hits", countIndexMissing(t)},
	} {
		for _, row := range []struct {
			name     string
			text     string
			project  string
			projects []string
			meaning  bool
		}{
			{"one project", "orrery", "SCOPE", nil, false},
			{"another project", "orrery", "OTHER", nil, false},
			{"several projects", "orrery", "", []string{"SCOPE", "THIRD"}, false},
			{"every project", "orrery", "", nil, false},
			{"conditions alone, one project", "-ferryboat", "SCOPE", nil, false},
			{"meaning, one project", "orrery", "SCOPE", nil, true},
			{"meaning, several projects", "orrery", "", []string{"SCOPE", "THIRD"}, true},
			{"meaning, every project", "orrery", "", nil, true},
		} {
			t.Run(form.name+", "+row.name, func(t *testing.T) {
				parameters := searchParameters{text: row.text, project: row.project, projects: row.projects, limit: searchDefaultLimit,
					who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
				statement, arguments := countLabelStatement(ctx, parameters, row.meaning,
					bm25ReadAnswerOf(t, ctx, database, bm25ReadOf(parameters), parameters))
				got := readStatementAnswer(t, ctx, database, statement, arguments, nil)
				want := readStatementAnswer(t, ctx, database, withoutCountLabel(t, statement, parameters.projectScope()), arguments, nil)
				if want.total == 0 {
					t.Fatalf("the statement without the count's label counts nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(got.rows, want.rows) {
					t.Errorf("with the count's label the statement answers total %d, reach %d, %v; without it total %d, reach %d, %v",
						got.total, got.reachable, got.rows, want.total, want.reachable, want.rows)
				}
			})
		}
	}
}

// The control of TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout: a label that
// disagrees with its owner, planted by relabelling one of SCOPE's issues OTHER, makes the count
// with the label lose that issue, which the count without it keeps, so the comparison can fail. The
// statements bind the answer of the bm25 read without its label (withoutLabel), which keeps the
// issue among the fused hits, so the count over them alone, while the GIN index is missing, meets
// it too, and neither form counts it among the hits no row matches.
func TestTheCappedCountComparisonSeesAStaleLabel(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	var stale string
	if err := database.Pool.QueryRow(ctx, `update search_items set project_key = 'OTHER'
		where (kind, id) = (select kind, id from search_items where kind = 'issue' and project_key = 'SCOPE' order by id limit 1)
		returning id`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name    string
		missing store.SearchIndexSet
	}{
		{"GIN count", 0},
		{"count of the fused hits", countIndexMissing(t)},
	} {
		t.Run(form.name, func(t *testing.T) {
			parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
			read := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, bm25ReadOf(parameters), parameters), parameters)
			if !slices.Contains(read.ids, stale) {
				t.Fatalf("the read without its label answers %v, want %s among them, which the control needs", read.ids, stale)
			}
			statement, arguments := countLabelStatement(ctx, parameters, false, read)
			got := readStatementAnswer(t, ctx, database, statement, arguments, nil)
			want := readStatementAnswer(t, ctx, database, withoutCountLabel(t, statement, searchOneProject), arguments, nil)
			if got.total != want.total-1 {
				t.Errorf("with %s relabelled OTHER, the count with the label answers total %d and without it %d; want one fewer with it",
					stale, got.total, want.total)
			}
		})
	}
}
