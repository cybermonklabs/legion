//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func withoutCountLabel(t *testing.T, count, label string) string {
	t.Helper()
	label += " and "
	if labels := strings.Count(count, label); labels != 1 {
		t.Fatalf("the count tests the project label %d times, want once:\n%s", labels, count)
	}
	return strings.Replace(count, label, "", 1)
}

func countLabelAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest, meaning bool,
	read searchkit.SearchBM25ReadForTest, unlabel bool) apitest.StatementAnswer {
	t.Helper()
	scope := searchkit.SearchParametersProjectScopeForTest(parameters)
	page := presentPageStatement(parameters, meaning)
	count := searchkit.SearchParametersBm25CountForTest(parameters)
	labels := strings.Count(page, searchkit.SearchBM25LabelForTest(scope)+" and ")
	if count == "" {
		if labels != 1 || !strings.Contains(countedCTE(t, page), searchkit.SearchBM25LabelForTest(scope)) {
			t.Fatalf("the page statement that counts inside itself tests the project label %d times, want once, in its count:\n%s", labels, page)
		}
		if unlabel {
			page = strings.Replace(page, countedCTE(t, page), withoutCountLabel(t, countedCTE(t, page), searchkit.SearchBM25LabelForTest(scope)), 1)
		}
		return apitest.ReadStatementAnswer(t, ctx, database, page, searchkit.SearchBM25StatementArgumentsForTest(presentPageArguments(ctx, parameters, meaning), read, true), nil)
	}
	if labels != 0 {
		t.Fatalf("the page statement whose count is a statement of its own tests the project label %d times, want none:\n%s", labels, page)
	}
	if unlabel {
		count = withoutCountLabel(t, count, searchkit.SearchBM25CountLabelForTest(scope, *searchkit.SearchParametersListsForTest(&parameters)))
	}
	var matched int64
	if err := database.Pool.QueryRow(ctx, count, searchkit.SearchBM25CountArgumentsForTest(parameters, searchkit.SearchBM25ReadEngineForTest(&read))...).Scan(&matched); err != nil {
		t.Fatalf("run the count statement: %v", err)
	}
	(*searchkit.SearchBM25ReadMatchedForTest(&read)) = &matched
	return apitest.ReadStatementAnswer(t, ctx, database, page, searchkit.SearchBM25StatementArgumentsForTest(presentPageArguments(ctx, parameters, meaning), read, true), nil)
}

// If this test fails because it is brittle, delete it.
func TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	theCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t, kindLists)
}

// TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithoutOnTheOneKeywordList compares the same
// counts with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheCappedCountAnswersTheSameWithTheProjectLabelAsWithoutOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t, oneList)
}

func theCappedCountAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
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
				parameters := onLists(t, database, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: row.text, Project: row.project, Projects: row.projects, Limit: searchkit.SearchDefaultLimitForTest,
					Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: form.missing}), lists)
				text, path := testserver.Bm25ReadOf(t, database, parameters)
				read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
				got := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, false)
				want := countLabelAnswer(t, ctx, database, parameters, row.meaning, read, true)
				if want.Total == 0 {
					t.Fatalf("the count without its label counts nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(got.Rows, want.Rows) {
					t.Errorf("with the count's label the statement answers total %d, reach %d, %v; without it total %d, reach %d, %v",
						got.Total, got.Reachable, got.Rows, want.Total, want.Reachable, want.Rows)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCappedCountComparisonSeesAStaleLabel(t *testing.T) {
	t.Parallel()
	theCappedCountComparisonSeesAStaleLabel(t, kindLists)
}

// TestTheCappedCountComparisonSeesAStaleLabelOnTheOneKeywordList is the control of the comparison
// with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheCappedCountComparisonSeesAStaleLabelOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theCappedCountComparisonSeesAStaleLabel(t, oneList)
}

func theCappedCountComparisonSeesAStaleLabel(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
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
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: searchkit.SearchDefaultLimitForTest,
				Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: form.missing, Lists: lists})
			text, path := testserver.Bm25ReadOf(t, database, parameters)
			read := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, text, parameters), path, parameters)
			if !slices.Contains(searchkit.SearchBM25ReadIdsForTest(&read), stale) {
				t.Fatalf("the read without its label answers %v, want %s among them, which the control needs", searchkit.SearchBM25ReadIdsForTest(&read), stale)
			}
			got := countLabelAnswer(t, ctx, database, parameters, false, read, false)
			want := countLabelAnswer(t, ctx, database, parameters, false, read, true)
			if got.Total != want.Total-1 {
				t.Errorf("with %s relabelled OTHER, the count with the label answers total %d and without it %d; want one fewer with it",
					stale, got.Total, want.Total)
			}
		})
	}
}
