//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow holds a status comment that a person who sees
// every project finds by its words to the block of its own nearest window.
func TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Child in another status", nil)
	status := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.EmbedWindowsAs(t, rig.Database, embedder, "comment_block", "comment/"+status, apitest.AngledVector(0.97, 3))
	apitest.ProcessAllPending(t, rig.Database, embedder)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	response := rig.AsPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
	apitest.RequireTaken(t, "search comments by a word", response, http.StatusOK)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if len(answer.Results) != 1 || answer.Results[0].ID != status || answer.Degraded != "" {
		t.Fatalf("the search answers %+v, marked %q; want the status comment %s alone", answer.Results, answer.Degraded, status)
	}
	if answer.Results[0].BlockID == nil {
		t.Errorf("the status comment names no block, so its own window was not read")
	}
}

// TestATotalCountsOnlyTheCommentsItsReaderCanPageTo holds the total and the reach of a search to the
// hits its reader is answered, for a status comment that the reader finds by the text it is shown,
// whether the count reads its index or the hits.
func TestATotalCountsOnlyTheCommentsItsReaderCanPageTo(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	status := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	testserver.WindowOwedOwners(t, rig.Deps)
	apitest.ProcessAllPending(t, rig.Database, embedder)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	read, err := searchkit.ServerSearchReadForTest(rig.Served.Server, t.Context(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read how the server searches: %v", err)
	}

	const path = "/api/v1/search/results?kind=comment&q=" + word
	counts := func(who string, search func() *httptest.ResponseRecorder) {
		t.Helper()
		for _, form := range countForms(t) {
			counted := read
			counted.Missing |= form.missing
			rig.Served.SearchReadSettled.Store(&counted)
			response := search()
			apitest.RequireTaken(t, "search comments", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			var ids []string
			for _, hit := range answer.Results {
				ids = append(ids, hit.ID)
			}
			if !slices.Equal(ids, []string{status}) || answer.Total != 1 || answer.Reachable != 1 {
				t.Errorf("%s: %s is answered %v with total %d and reachable %d, want the status comment %s alone and both counts 1",
					form.name, who, ids, answer.Total, answer.Reachable, status)
			}
		}
	}
	counts("a person who sees every project", func() *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodGet, path, nil)
	})
	rig.MakePrivate(t)
	counts("a reader of "+apitest.BrokerTestProject+" alone", func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	})
}
