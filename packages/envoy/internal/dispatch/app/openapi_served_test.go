package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheServedDocumentHoldsTheOperationsTheServerRegistered reads GET /api/v2/openapi from a
// server with the test-hooks flag and from one without it: each states the scratch module's
// operations that it serves, and a refusal it serves is the schema the document gives it.
func TestTheServedDocumentHoldsTheOperationsTheServerRegistered(t *testing.T) {
	t.Parallel()
	const hook, paint = "/api/v2/_test/scratch/strip", "/api/v2/scratch/paints/{name}"
	for _, serving := range []struct {
		why     string
		options []apptest.Option
		hook    bool
	}{
		{"with the flag", []apptest.Option{apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations)}, true},
		{"without the flag", []apptest.Option{apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations), apptest.WithoutTestHooks()}, false},
	} {
		server := apptest.New(t, serving.options...)
		get := func(target, person string) *httptest.ResponseRecorder {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
			if person != "" {
				request.Header.Set(identity.UserHeader, person)
			}
			answer := httptest.NewRecorder()
			server.Mux.ServeHTTP(answer, request)
			return answer
		}
		answer := get("/api/v2/openapi", "")
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: the document answered %d %s", serving.why, answer.Code, answer.Body)
		}
		document := readDocument(t, answer.Body.Bytes())
		if document.Paths[paint]["get"] == nil {
			t.Errorf("%s: the served document states no %s", serving.why, paint)
		}
		if held := document.Paths[hook] != nil; held != serving.hook {
			t.Errorf("%s: the served document states the test hook: %t, want %t", serving.why, held, serving.hook)
		}
		refused := json.NewDecoder(get("/api/v2/scratch/paints/red", "").Body)
		refused.DisallowUnknownFields()
		var refusal routing.ErrorBody
		if err := refused.Decode(&refusal); err != nil || refusal.Code != "NO_IDENTITY" || refusal.Error == "" {
			t.Errorf("%s: the served refusal is %+v (%v), want the ErrorBody the document states", serving.why, refusal, err)
		}
	}
}
