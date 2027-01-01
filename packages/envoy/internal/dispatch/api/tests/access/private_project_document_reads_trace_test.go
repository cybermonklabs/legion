//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
)

// If this test fails because it is brittle, delete it.
func TestAHiddenDocumentWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &api.ServerForTest{Server: &core.Server{}}
	answered := map[string]string{}
	visits := apptest.VisitsOf(t, false, func(route core.ApiRouteForTest) bool {
		return requestkit.ReadsDocumentByIDForTest(route, testserver.DocumentPathOf(route))
	})
	for _, route := range apptest.Table(false) {
		of := testserver.DocumentPathOf(route)
		if !requestkit.ReadsDocumentByIDForTest(route, of) {
			continue
		}
		ran := 0
		hidden := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, api.ServerHiddenDocumentAnswerForTest(s, route, of, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}))
		request := httptest.NewRequest(route.Method, "/", nil)
		request.SetPathValue("id", "no-document-id")
		response := httptest.NewRecorder()
		hidden(response, request)
		visits.Add(route)
		answered[route.Method+" "+route.Pattern] = strings.TrimSpace(response.Body.String())
		if body := response.Body.String(); ran != 0 || response.Code != http.StatusNotFound {
			t.Errorf("%s %s: an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and a 404",
				route.Method, route.Pattern, ran, response.Code, strings.TrimSpace(body))
		}
	}
	for route, want := range map[string]string{
		"GET /api/v1/artifacts/{id}/text": `{"code":"ARTIFACT_TEXT_NOT_FOUND","error":"` + documents.TextNotFoundMessageForTest + `"}`,
		"GET /api/v1/artifacts/{id}":      `{"code":"ARTIFACT_NOT_FOUND","error":"artifact not found"}`,
	} {
		if got := answered[route]; got != want {
			t.Errorf("%s: an {id} Postgres reads as no uuid answered %s, want %s", route, got, want)
		}
	}
	if len(answered) == 0 {
		t.Fatal("walked no route whose handler reads a document by its id")
	}
	t.Logf("sent %d routes whose handler reads a document by its id an {id} Postgres reads as no uuid", len(answered))
}
