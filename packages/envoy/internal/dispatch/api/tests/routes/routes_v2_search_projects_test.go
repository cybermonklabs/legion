//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func searchedIssues(results []displaymodel.SearchResult) []string {
	var keys []string
	for _, result := range results {
		if result.Kind == "issue" {
			keys = append(keys, result.ID)
		}
	}
	slices.Sort(keys)
	return keys
}

// GET /api/v2/search-results narrows every leg to each project project= names, repeated, and to
// the items written within [from, to): a search of two projects of three answers the issues of
// those two, echoing both; one of a window that ends before the issues were written answers none;
// and one project alone answers that project's issue, as /api/v1's one-project search does.
func TestTheV2SearchNarrowsToTheProjectsAndTheWindowItNames(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	var keys []string
	for _, project := range []string{"SEVA", "SEVB", "SEVC"} {
		keys = append(keys, apitest.CreateInteractionIssue(t, handler, project, "Zebraquill "+project, "Body text.").Key)
	}
	search := func(query url.Values) apiMoveSearch.SearchResultsV2ForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("search %v: %d %s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
	}
	two := search(url.Values{"q": {"zebraquill"}, "project": {"SEVA", "SEVB"}})
	if got := searchedIssues(two.Items); !slices.Equal(got, keys[:2]) || !slices.Equal(two.Filters.Project, []string{"SEVA", "SEVB"}) {
		t.Fatalf("a search of SEVA and SEVB answered %v, filters %+v; want %v", got, two.Filters, keys[:2])
	}
	earlier := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	before := search(url.Values{"q": {"zebraquill"}, "to": {earlier}})
	if before.Total != 0 || len(before.Items) != 0 || before.Filters.To == "" {
		t.Fatalf("a search of a window ending an hour ago answered %d of %d, filters %+v; want none", len(before.Items), before.Total, before.Filters)
	}
	within := search(url.Values{"q": {"zebraquill"}, "from": {earlier}, "to": {time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}})
	if got := searchedIssues(within.Items); !slices.Equal(got, keys) {
		t.Fatalf("a search of the window the issues were written in answered %v, want %v", got, keys)
	}
	one := search(url.Values{"q": {"zebraquill"}, "project": {"SEVC"}})
	if got := searchedIssues(one.Items); !slices.Equal(got, keys[2:]) || !slices.Equal(one.Filters.Project, []string{"SEVC"}) {
		t.Fatalf("a search of SEVC answered %v, filters %+v; want %v", got, one.Filters, keys[2:])
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?q=zebraquill&from="+url.QueryEscape(earlier)+
		"&to="+url.QueryEscape(earlier), nil, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("a from not before to answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
	}
}

// The meaning statements of a search of several projects keep the items of those projects
// and no other: each meaning leg, on the candidate row's own column and on the owner each arm
// joins, answers the issues of the two projects named out of three whose vectors all stand near
// the query.
func TestTheSeveralProjectMeaningStatementsKeepTheProjectsNamed(t *testing.T) {
	t.Parallel()
	const spec = "Body text."
	titles := map[string]string{"MSVA": "Astrolabe calibration", "MSVB": "Sextant calibration", "MSVC": "Quadrant calibration"}
	vectors := map[string][]float32{}
	axis := 2
	for _, title := range titles {
		vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.9, axis)
		axis++
	}
	embedder := &apitest.FakeEmbedder{Vectors: vectors}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	keys := map[string]string{}
	for project, title := range titles {
		keys[project] = apitest.CreateInteractionIssue(t, handler, project, title, spec).Key
	}
	apitest.ProcessAllPending(t, database, embedder)
	want := []string{keys["MSVA"], keys["MSVB"]}
	slices.Sort(want)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "unmatched words", Projects: []string{"MSVA", "MSVB"}, Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	present := searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0))
	for name, statement := range map[string]string{"column": searchkit.SearchStatementsMeaningSeveralForTest(present), "joined": searchkit.SearchStatementsMeaningSeveralJoinedForTest(present)} {
		rows, err := database.Pool.Query(context.Background(), statement,
			testserver.PresentMeaningArguments(t, context.Background(), database, parameters, apitest.QueryVector(), embedder.Identity())...)
		if err != nil {
			t.Fatalf("%s: run the statement: %v", name, err)
		}
		found, err := searchkit.ScanSearchRowsForTest(rows, (*searchkit.SearchParametersTextForTest(&parameters)), (*searchkit.SearchParametersLimitForTest(&parameters)), 0, false)
		rows.Close()
		if err != nil {
			t.Fatalf("%s: read the rows: %v", name, err)
		}
		if got := searchedIssues(found.Results); !slices.Equal(got, want) {
			t.Errorf("the %s statement over MSVA and MSVB answered %v, want %v", name, got, want)
		}
	}
}
