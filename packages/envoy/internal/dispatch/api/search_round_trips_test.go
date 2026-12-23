package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

func TestAnswererSearchFindsItsKeywordMatch(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{searchItemsWorkerRuns: true})
	issue := createInteractionIssue(t, handler, "ENGINE", "Outbox latency", "")
	drainSearchItems(t, context.Background(), database)
	// The answerer supplies the viewer directly rather than through a route.
	ctx := withHeldViewer(t.Context(), everyProjectViewer)
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil))
	response, err := served.runSearch(ctx, origin, searchParameters{
		text: "outbox latency", limit: searchDefaultLimit, keywordsOnly: true,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) == 0 || response.Results[0].ID != issue.Key {
		t.Fatalf("answerer search returned %+v, want %s", response.Results, issue.Key)
	}
}
