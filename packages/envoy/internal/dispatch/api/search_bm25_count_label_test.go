package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withoutCountLabel is count, a capped count of scope (the count statement, or the counted CTE of
// a page statement that counts inside itself), with its test of its row's project label taken
// out (searchBM25Label, searchBM25Counted), as the count was before it tested the label: the
// control the count's label tests compare against. It fails t unless count tests the label once.
func withoutCountLabel(t *testing.T, count string, scope searchProjectScope) string {
	t.Helper()
	label := searchBM25Label(scope) + " and "
	if labels := strings.Count(count, label); labels != 1 {
		t.Fatalf("the count tests the project label %d times, want once:\n%s", labels, count)
	}
	return strings.Replace(count, label, "", 1)
}

// countLabelAnswer is the answer of the page statement a search of parameters runs, keyword or
// meaning (presentPageStatement), for read, the answer of a bm25 read, with its capped count as a
// search counts, or without the count's project label where unlabel: through the count statement
// (countBM25's), whose answer the page binds, or, while the count's GIN index is missing, inside
// the page statement, whose counted CTE (countedCTE) holds the count. It fails t unless the page
// statement tests the label in the one form and not in the other: the rest of a statement of the
// present takes its keyword candidates from the bm25 read's answer and scans search_items for no
// match.
func countLabelAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, meaning bool,
	read searchBM25Read, unlabel bool) statementAnswer {
	t.Helper()
	scope := parameters.projectScope()
	page := presentPageStatement(parameters, meaning)
	count := parameters.bm25Count()
	labels := strings.Count(page, searchBM25Label(scope)+" and ")
	if count == "" {
		if labels != 1 || !strings.Contains(countedCTE(t, page), searchBM25Label(scope)) {
			t.Fatalf("the page statement that counts inside itself tests the project label %d times, want once, in its count:\n%s", labels, page)
		}
		if unlabel {
			page = strings.Replace(page, countedCTE(t, page), withoutCountLabel(t, countedCTE(t, page), scope), 1)
		}
		return readStatementAnswer(t, ctx, database, page, withMeaningVectorChoiceWhere(t, ctx, database, parameters, meaning,
			searchBM25StatementArguments(presentPageArguments(ctx, parameters, meaning), read)), nil)
	}
	if labels != 0 {
		t.Fatalf("the page statement whose count is a statement of its own tests the project label %d times, want none:\n%s", labels, page)
	}
	if unlabel {
		count = withoutCountLabel(t, count, scope)
	}
	var matched int64
	if err := database.Pool.QueryRow(ctx, count, searchBM25CountArguments(parameters, read.engine)...).Scan(&matched); err != nil {
		t.Fatalf("run the count statement: %v", err)
	}
	read.matched = &matched
	return readStatementAnswer(t, ctx, database, page, withMeaningVectorChoiceWhere(t, ctx, database, parameters, meaning,
		searchBM25StatementArguments(presentPageArguments(ctx, parameters, meaning), read)), nil)
}

// The capped count of a statement of the present tests each row's own project label before its
// match and its owner, access and visibility tests (searchBM25Counted), and the label drops no row
// the owner tests keep (nothing moves an item or its owner to another project: the code-rule
// analyzer searchlabel, and TestNoMigrationOrScriptMovesASearchItemToAnotherProject), so the page
// statement answers the same rows, total, reach and cap with it as without it, where OTHER holds
// many rows that match and SCOPE a few (newLabelWorld): for a search of one project, of another,
// of several, of every project and of conditions alone, in the count statement and in the page
// statement's count over the fused hits alone while the GIN index is missing (countLabelAnswer),
// and in the keyword statement and a meaning statement.
func TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, form := range countForms(t) {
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
				text, path := bm25ReadOf(t, database, parameters)
				read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
				got := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, false)
				want := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, true)
				if want.total == 0 {
					t.Fatalf("the count without its label counts nothing for %q: the fixture tests no row", row.text)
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
	for _, form := range countForms(t) {
		t.Run(form.name, func(t *testing.T) {
			parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
			text, path := bm25ReadOf(t, database, parameters)
			read := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, text, parameters), path, parameters)
			if !slices.Contains(read.ids, stale) {
				t.Fatalf("the read without its label answers %v, want %s among them, which the control needs", read.ids, stale)
			}
			got := countLabelAnswer(t, ctx, database, parameters, false, read, false)
			want := countLabelAnswer(t, ctx, database, parameters, false, read, true)
			if got.total != want.total-1 {
				t.Errorf("with %s relabelled OTHER, the count with the label answers total %d and without it %d; want one fewer with it",
					stale, got.total, want.total)
			}
		})
	}
}
