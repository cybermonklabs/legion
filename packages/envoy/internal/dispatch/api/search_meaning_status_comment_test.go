package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow holds a status comment that a person who sees
// every project finds by its words to the block of its own nearest window.
func TestAStatusCommentFoundByItsWordsKeepsItsOwnWindow(t *testing.T) {
	t.Parallel()
	const word = "moved"
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	child := rig.issue(t, brokerTestProject, "Child in another status", nil)
	status := storeLegacyStatusComment(t, rig, parent, "- "+child+" moved from `triage` to `done` (`include_children`)")
	windowOwedOwners(t, rig.deps)
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+status, angledVector(0.97, 3))
	processAllPending(t, rig.database, embedder)
	drainSearchItems(t, t.Context(), rig.database)
	response := rig.asPerson(t, http.MethodGet, "/api/v1/search/results?kind=comment&q="+word, nil)
	requireTaken(t, "search comments by a word", response, http.StatusOK)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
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
	embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	status := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)")
	windowOwedOwners(t, rig.deps)
	processAllPending(t, rig.database, embedder)
	drainSearchItems(t, t.Context(), rig.database)
	read, err := rig.served.searchRead(t.Context(), rig.database.Pool)
	if err != nil {
		t.Fatalf("read how the server searches: %v", err)
	}

	const path = "/api/v1/search/results?kind=comment&q=" + word
	counts := func(who string, search func() *httptest.ResponseRecorder) {
		t.Helper()
		for _, form := range countForms(t) {
			counted := read
			counted.Missing |= form.missing
			rig.served.searchReadSettled.Store(&counted)
			response := search()
			requireTaken(t, "search comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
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
		return rig.asPerson(t, http.MethodGet, path, nil)
	})
	rig.makePrivate(t)
	counts("a reader of "+brokerTestProject+" alone", func() *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodGet, path, nil)
	})
}
