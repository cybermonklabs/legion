package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countLabelAnswer answers the page statement and the count it holds. The page's total adds each of its hits that the
// count left out, so it can hide a label that is wrong.
func countLabelAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, meaning bool,
	read searchBM25Read, unlabel bool) (answer statementAnswer, counted int64) {
	t.Helper()
	page, count := presentPageStatement(parameters, meaning), parameters.bm25Count()
	if unlabel {
		page = expandSearchCandidateStatements(t, ctx, database.Pool, withSourceProjects(page, parameters))
		if count != "" {
			count = expandSearchCandidateStatements(t, ctx, database.Pool, withSourceProjects(count, parameters))
		}
	}
	if count != "" {
		var matched int64
		runSearchStatement(t, ctx, database, count, searchBM25CountArguments(parameters, read.engine), nil,
			func(row pgx.CollectableRow) error { return row.Scan(&matched) })
		read.matched = &matched
	}
	const total = "select p.total, p.reachable"
	countedCTE(t, page)
	if totals := strings.Count(page, total); totals != 1 {
		t.Fatalf("the page statement answers its total %d times, want once:\n%s", totals, page)
	}
	arguments := searchBM25StatementArguments(presentPageArguments(ctx, parameters, meaning), read, true)
	counts := strings.Replace(page, total, "select (select matched from counted), p.reachable", 1)
	return readStatementAnswer(t, ctx, database, page, arguments, nil), readStatementAnswer(t, ctx, database, counts, arguments, nil).total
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
				parameters := searchParameters{text: row.text, project: row.project, projects: row.projects, limit: searchDefaultLimit,
					who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
				text, path := bm25ReadOf(t, database, parameters)
				read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
				got, gotCounted := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, false)
				want, wantCounted := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, true)
				if want.total == 0 || wantCounted == 0 {
					t.Fatalf("the count without its label counts nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(got.rows, want.rows) || gotCounted != wantCounted {
					t.Errorf("with the count's label the statement answers count %d, total %d, reach %d, %v; without it count %d, total %d, reach %d, %v",
						gotCounted, got.total, got.reachable, got.rows, wantCounted, want.total, want.reachable, want.rows)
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
			parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
			text, path := bm25ReadOf(t, database, parameters)
			read := bm25ReadAnswerOf(t, ctx, database, withSourceProjects(text, parameters), path, parameters)
			if !slices.Contains(read.ids, stale) {
				t.Fatalf("the read without its label answers %v, want %s among them, which the control needs", read.ids, stale)
			}
			_, got := countLabelAnswer(t, ctx, database, parameters, false, read, false)
			_, want := countLabelAnswer(t, ctx, database, parameters, false, read, true)
			if got != want-1 {
				t.Errorf("with %s relabelled OTHER, the count with the label counts %d and without it %d; want one fewer with it", stale, got, want)
			}
		})
	}
}
