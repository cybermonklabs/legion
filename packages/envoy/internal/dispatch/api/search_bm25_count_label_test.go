package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func withoutCountLabel(t *testing.T, count string, scope searchroutes.SearchProjectScope) string {
	t.Helper()
	label := searchroutes.SearchBM25Label(scope) + " and "
	if labels := strings.Count(count, label); labels != 1 {
		t.Fatalf("the count tests the project label %d times, want once:\n%s", labels, count)
	}
	return strings.Replace(count, label, "", 1)
}

func countLabelAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchroutes.SearchParameters, meaning bool,
	read searchBM25Read, unlabel bool) statementAnswer {
	t.Helper()
	scope := parameters.ProjectScope()
	page := presentPageStatement(parameters, meaning)
	count := parameters.Bm25Count()
	labels := strings.Count(page, searchroutes.SearchBM25Label(scope)+" and ")
	if count == "" {
		if labels != 1 || !strings.Contains(countedCTE(t, page), searchroutes.SearchBM25Label(scope)) {
			t.Fatalf("the page statement that counts inside itself tests the project label %d times, want once, in its count:\n%s", labels, page)
		}
		if unlabel {
			page = strings.Replace(page, countedCTE(t, page), withoutCountLabel(t, countedCTE(t, page), scope), 1)
		}
		return readStatementAnswer(t, ctx, database, page, searchBM25StatementArguments(presentPageArguments(ctx, parameters, meaning), read), nil)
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
	return readStatementAnswer(t, ctx, database, page, searchBM25StatementArguments(presentPageArguments(ctx, parameters, meaning), read), nil)
}

// If this test fails because it is brittle, delete it.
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
				parameters := searchroutes.SearchParameters{Text: row.text, Project: row.project, Projects: row.projects, Limit: searchroutes.SearchDefaultLimit,
					Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer, MissingIndexes: form.missing}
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

// If this test fails because it is brittle, delete it.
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
			parameters := searchroutes.SearchParameters{Text: "orrery", Project: "SCOPE", Limit: searchroutes.SearchDefaultLimit,
				Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: sqltest.EveryProjectViewer, MissingIndexes: form.missing}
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
