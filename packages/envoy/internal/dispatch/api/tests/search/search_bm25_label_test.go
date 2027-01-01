//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const labelCrowd = 30

func newLabelWorld(t *testing.T) *store.Store {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	scope := apitest.CreateInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	testserver.CreateProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	apitest.SearchComment(t, handler, scope.Key, "alice", "The orrery case is cracked.")
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Orrery crowd 0", "An orrery, one of many.")
	for i := 1; i < labelCrowd; i++ {
		testserver.CreateProjectIssue(t, handler, "OTHER", fmt.Sprintf("Orrery crowd %d", i), fmt.Sprintf("Orrery number %d of the crowd.", i))
	}
	apitest.CreateInteractionIssue(t, handler, "THIRD", "Orrery museum", "The museum's orrery.")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, context.Background(), database)
	return database
}

func withoutLabel(t *testing.T, read string, parameters searchkit.SearchParametersForTest) string {
	t.Helper()
	label := searchkit.SearchBM25LabelForTest(searchkit.SearchParametersProjectScopeForTest(parameters)) + " and "
	scans := strings.Count(read, "from search_items s\n")
	if labels := strings.Count(read, label); labels != scans || scans == 0 {
		t.Fatalf("the read tests the project label %d times in its %d candidate scans of search_items, want once in each: %s", labels, scans, read)
	}
	return strings.ReplaceAll(read, label, "")
}

func bm25ReadRows(read searchkit.SearchBM25ReadForTest) []string {
	rows := make([]string, len(searchkit.SearchBM25ReadIdsForTest(&read)))
	for i := range searchkit.SearchBM25ReadIdsForTest(&read) {
		rows[i] = searchkit.SearchBM25ReadListsForTest(&read)[i] + " " + searchkit.SearchBM25ReadKindsForTest(&read)[i] + " " + searchkit.SearchBM25ReadIdsForTest(&read)[i]
	}
	return rows
}

func TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t *testing.T) {
	t.Parallel()
	theBM25ReadRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t, kindLists)
}

// TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbesOnTheOneKeywordList counts the same probes with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheBM25ReadOfAProjectRejectsAnotherProjectsRowsBeforeItsOwnerProbesOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theBM25ReadRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t, oneList)
}

func theBM25ReadRejectsAnotherProjectsRowsBeforeItsOwnerProbes(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	database := newLabelWorld(t)
	ctx := context.Background()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists})
	for path := range searchkit.SearchBM25PathsForTest {
		parameters := authorOnItsPath(parameters, path, "alice")
		probes := func(read string) float64 {
			var loops float64
			for _, node := range explaintest.Nodes(t, testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
				if node.Relation == "issues" && (node.Alias == "i" || lists == oneList && strings.HasPrefix(node.Alias, "i_")) {
					loops += node.Loops
				}
			}
			return loops
		}
		read := testserver.Bm25ReadOn(parameters, path)
		if control := probes(withoutLabel(t, read, parameters)); control < labelCrowd {
			t.Fatalf("on path %d the read without the label probed issues' owners %v times, want at least OTHER's %d: the fixture reaches no probe", path, control, labelCrowd)
		}
		if got := probes(read); got >= labelCrowd {
			t.Errorf("on path %d the read probed issues' owners %v times, want fewer than OTHER's %d issues: another project's rows reach the probes", path, got, labelCrowd)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T) {
	t.Parallel()
	theBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t, kindLists)
}

// TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithoutOnTheOneKeywordList compares the same reads with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheBM25ReadAnswersTheSameWithTheProjectLabelAsWithoutOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t, oneList)
}

func theBM25ReadAnswersTheSameWithTheProjectLabelAsWithout(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	database := newLabelWorld(t)
	ctx := context.Background()
	for _, row := range []struct {
		name     string
		text     string
		project  string
		projects []string
	}{
		{"one project", "orrery", "SCOPE", nil},
		{"another project", "orrery", "OTHER", nil},
		{"several projects", "orrery", "", []string{"SCOPE", "THIRD"}},
		{"every project", "orrery", "", nil},
		{"conditions alone, one project", "-ferryboat", "SCOPE", nil},
	} {
		for path := range searchkit.SearchBM25PathsForTest {
			t.Run(fmt.Sprintf("%s on path %d", row.name, path), func(t *testing.T) {
				parameters := onLists(t, database, authorOnItsPath(*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: row.text, Project: row.project, Projects: row.projects, Limit: searchkit.SearchDefaultLimitForTest,
					Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}), path, "alice"), lists)
				read := testserver.Bm25ReadOn(parameters, path)
				got := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
				want := bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters)
				if len(searchkit.SearchBM25ReadIdsForTest(&want)) == 0 {
					t.Fatalf("the read without the label answers nothing for %q: the fixture tests no row", row.text)
				}
				if !slices.Equal(bm25ReadRows(got), bm25ReadRows(want)) {
					t.Errorf("with the label the read answers %v, without it %v", bm25ReadRows(got), bm25ReadRows(want))
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBM25ReadComparisonSeesAStaleLabel(t *testing.T) {
	t.Parallel()
	theBM25ReadComparisonSeesAStaleLabel(t, kindLists)
}

// TestTheBM25ReadComparisonSeesAStaleLabelOnTheOneKeywordList is the control of the comparison
// with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheBM25ReadComparisonSeesAStaleLabelOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theBM25ReadComparisonSeesAStaleLabel(t, oneList)
}

func theBM25ReadComparisonSeesAStaleLabel(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	database := newLabelWorld(t)
	ctx := context.Background()
	var stale string
	if err := database.Pool.QueryRow(ctx, `update search_items set project_key = 'OTHER'
		where (kind, id) = (select kind, id from search_items where kind = 'issue' and project_key = 'SCOPE' order by id limit 1)
		returning id`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists})
	holds := func(answer searchkit.SearchBM25ReadForTest) bool {
		return slices.ContainsFunc(bm25ReadRows(answer), func(row string) bool { return strings.HasSuffix(row, " issue "+stale) })
	}
	for path := range searchkit.SearchBM25PathsForTest {
		parameters := authorOnItsPath(parameters, path, "alice")
		read := testserver.Bm25ReadOn(parameters, path)
		if got, want := bm25ReadAnswerOf(t, ctx, database, read, path, parameters), bm25ReadAnswerOf(t, ctx, database, withoutLabel(t, read, parameters), path, parameters); holds(got) || !holds(want) {
			t.Errorf("on path %d, with %s relabelled OTHER, the read with the label holds it: %t, and without it: %t; want false and true", path, stale, holds(got), holds(want))
		}
	}
}
