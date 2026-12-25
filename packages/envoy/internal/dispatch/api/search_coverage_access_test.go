package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestSearchCoverageRefusesAViewerMissingOneProject(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "COVEROPEN")
	f.project(t, "COVERHIDE")
	f.makePrivate(t, "COVERHIDE")
	fillCoverageCounts(t, f.database)
	for _, path := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
		wantAccess(t, "a complete viewer's report", f.send(t, http.MethodGet, path, nil, accessOwner), http.StatusOK, apicode.Code{})
		wantAccess(t, "an incomplete viewer's report", f.send(t, http.MethodGet, path, nil, accessFull), http.StatusNotFound, apicode.NotFound)
	}
	requests, err := store.OpenRequestStore(t.Context(), f.database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(context.Background(), store.Viewer{Sees: []string{"COVEROPEN"}, Person: accessFull, Open: true})
	if _, err := embedqueue.Coverage(ctx, requests, ""); err != embedqueue.ErrCoverageOutOfReach {
		t.Fatalf("direct protected report: %v, want incomplete-viewer refusal", err)
	}
}
