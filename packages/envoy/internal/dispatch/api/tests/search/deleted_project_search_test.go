//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

// The two searches that the server makes inside another request name nothing of a deleted project: the search behind an answer of the
// command bar, and the check of a new text against the answered questions of other projects.
func TestNoSearchInsideAnotherRequestNamesADeletedProject(t *testing.T) {
	t.Parallel()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, Clock: clocktest.Held(), RelatedBound: apitest.MeaningVerdictBound(t),
	})
	testserver.CrossProjectAsker(t, handler, database, embedder, "XASK")
	apitest.CreateSuggestionProject(t, handler, "XOTH")
	issue := apitest.CreateSearchIssue(t, handler, "XOTH", "Backlog runbook", "What to do when the backlog grows.")
	answered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, issue,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	search := api.ServerGoingSearchForTest(served, searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)),
		"", model.Actor{}, model.BrowserActor("alice"))

	wantNamed := func(when string, want bool) {
		t.Helper()
		found, err := search(t.Context(), "backlog runbook")
		if err != nil {
			t.Fatalf("%s: the command bar's search: %v", when, err)
		}
		if named := slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.ID == issue }); named != want {
			t.Errorf("%s: the command bar's search names %s: %t, want %t", when, issue, named, want)
		}
		offered := apitest.CrossRouteSuggestions(t, "POST related", apitest.DispatchRequest(t, handler, http.MethodPost,
			"/api/v1/projects/XASK/related", map[string]any{"title": apitest.CrossProjectQuestion}, "alice"))
		if named := slices.Contains(apitest.CrossProjectItemIDs(offered.OtherProjects), answered); named != want {
			t.Errorf("%s: the check of a new question offers %s: %t, want %t", when, answered, named, want)
		}
	}
	wantNamed("before the delete", true)
	apitest.RequireTaken(t, "delete XOTH", apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/XOTH", nil, "alice"), http.StatusNoContent)
	wantNamed("after the delete", false)
	apitest.RequireTaken(t, "restore XOTH", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/XOTH/restores", nil, "alice"), http.StatusOK)
	wantNamed("after the restore", true)
}
