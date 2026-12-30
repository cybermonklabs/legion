//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheResultsRoutesAreTaggedResultsForTheWholeHandler(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	key := testserver.CreateTestIssue(t, handler, "RTAG", "Results route caller tags")
	mux := http.NewServeMux()
	var caller string
	for _, route := range api.ServerRoutesForTest(served) {
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			caller = githubrate.CallerOf(r.Context())
			w.WriteHeader(http.StatusNoContent)
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
	}
	for _, row := range []struct{ path, want string }{
		{"/api/v1/issues/" + key + "/results", "results"},
		{"/api/v2/issues/" + key + "/checks", "results"},
		{"/api/v1/issues/" + key, "api"},
	} {
		caller = ""
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, row.path, nil, "alice"))
		if response.Code != http.StatusNoContent || caller != row.want {
			t.Errorf("GET %s: status %d, handler started with caller %q; want 204 and %q: %s", row.path, response.Code, caller, row.want, response.Body.String())
		}
	}
}
