//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A server built with no store answers 503 DATABASE_UNAVAILABLE, and no route that reads no store
// is refused for it: the index answers 200, and each route whose store read goes through a store
// helper answers 503, with no violation of its route's declared set, whether its handler or a gate
// in front of it met the helper. Each helper construction a request of a server with no store
// reaches first has a route of its own.
func TestAStoreLessServerAnswersDatabaseUnavailable(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })

	const unavailable = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"
	const unavailableProblem = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#database_unavailable",` +
		`"title":"Service Unavailable","status":503,"detail":"database unavailable",` +
		`"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"

	t.Run("the index answers 200 with its printed routes", func(t *testing.T) {
		t.Parallel()
		routes := slices.Concat(api.Bindings(core.Deps{}), api.V1LegacyBindings(core.Deps{}))
		if faults := api.StampRoutes(routes); len(faults) > 0 {
			t.Fatal(strings.Join(faults, "; "))
		}
		var printed strings.Builder
		if err := api.WriteRouteIndexOf(&printed, int(core.ApiV2ForTest), routes); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2", nil))
		if response.Code != http.StatusOK || response.Body.String() != printed.String() {
			t.Errorf("GET /api/v2 on a server with no store answered %d, want 200 and the printed index", response.Code)
		}
	})

	for _, row := range []struct {
		name, helper, method, target string
		body                         any
	}{
		{"a comment", "begin", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{"body": "A comment.", "actor": map[string]any{"kind": "session", "id": "session-a"}}},
		{"a comment that mentions", "refuseOwnerBeforeLocking", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{
				"body": "A comment that names a session.", "actor": map[string]any{"kind": "session", "id": "session-a"},
				"mentions": []map[string]string{{"target": "session:session-b"}},
			}},
		{"coverage", "requireIssueExists", http.MethodGet, "/api/v1/issues/ACME-1/coverage", nil},
		{"labels, which are read on the request pool,", "requireProject", http.MethodGet, "/api/v2/projects/ACME/labels", nil},
	} {
		t.Run(row.name+" reaches "+row.helper, func(t *testing.T) {
			t.Parallel()
			response := apitest.TokenRequest(t, mux, row.method, row.target, row.body, "agent-token", "")
			if response.Code != http.StatusServiceUnavailable || response.Body.String() != unavailable {
				t.Errorf("%s %s on a server with no store answered %d %s, want 503 %s",
					row.method, row.target, response.Code, response.Body.String(), unavailable)
			}
		})
	}

	t.Run("a status change answers it with what it changed", func(t *testing.T) {
		t.Parallel()
		response := apitest.TokenRequest(t, mux, http.MethodPost, "/api/v1/issues/ACME-1/status-change",
			map[string]any{"status": "in_progress", "actor": map[string]any{"kind": "session", "id": "session-a"}}, "agent-token", "")
		const want = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable","changed":[]}` + "\n"
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != want {
			t.Errorf("POST /api/v1/issues/ACME-1/status-change on a server with no store answered %d %s, want 503 %s",
				response.Code, response.Body.String(), want)
		}
	})

	t.Run("an issue upload is refused by the upload gate before the handler", func(t *testing.T) {
		t.Parallel()
		const route = "POST /api/v2/issues/{key}/artifacts"
		response := apitest.TokenRequest(t, mux, http.MethodPost, "/api/v2/issues/ACME-1/artifacts", map[string]any{"name": "notes.md"},
			"agent-token", "upload-to-a-store-less-server")
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != unavailableProblem {
			t.Errorf("POST /api/v2/issues/ACME-1/artifacts on a server with no store answered %d %s, want 503 %s",
				response.Code, response.Body.String(), unavailableProblem)
		}
		if got := apitest.TakeRoutePolicyViolations(route); len(got) != 0 {
			t.Errorf("%s: the upload gate's answer of the missing store recorded %+v, want none", route, got)
		}
	})
}
