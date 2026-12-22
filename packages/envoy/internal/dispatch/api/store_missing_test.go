package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A server built with no store answers 503 DATABASE_UNAVAILABLE, and no route that reads no store
// is refused for it: the index answers 200, and each route whose store read goes through a store
// helper answers 503, with no violation of its route's declared set, whether its handler or a gate
// in front of it met the helper. Each helper construction a request of a server with no store
// reaches first has a route of its own, and the one an earlier guard stops every such request
// before is held by a call of its own.
func TestAStoreLessServerAnswersDatabaseUnavailable(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	// The /api/v2 rows are bound by the rules of /api/v2, so they answer it as a problem.
	const unavailable = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"
	const unavailableProblem = `{"type":"https://cybermonklabs.github.io/legion/dispatch/reference/problems/#database_unavailable",` +
		`"title":"Service Unavailable","status":503,"detail":"database unavailable",` +
		`"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}` + "\n"

	t.Run("the index answers 200 with its printed routes", func(t *testing.T) {
		t.Parallel()
		var printed strings.Builder
		if err := WriteRouteIndex(&printed, int(apiV2)); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2", nil))
		if response.Code != http.StatusOK || response.Body.String() != printed.String() {
			t.Errorf("GET /api/v2 on a server with no store answered %d, want 200 and the printed index", response.Code)
		}
	})

	// Each row names the helper its route reaches first, which returns errDatabaseUnavailable on a
	// server with no store.
	for _, row := range []struct {
		name, helper, method, target string
		body                         any
		route                        string
	}{
		{"deploys", "currentDeploysIn", http.MethodGet, "/api/v2/deploys?repo=acme/widgets", nil,
			"GET /api/v2/deploys"},
		{"a deploy", "recordDeploy", http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": "acme/widgets", "program": "web", "commit": strings.Repeat("a", 40)},
			"POST /api/v2/deploys"},
		{"near-copy checks", "readyPool", http.MethodGet, "/api/v2/projects/ACME/near-copy-checks", nil,
			"GET /api/v2/projects/{key}/near-copy-checks"},
		{"a comment", "begin", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{"body": "A comment.", "actor": map[string]any{"kind": "session", "id": "session-a"}},
			"POST /api/v1/issues/{key}/comments"},
		{"a comment that mentions", "refuseOwnerBeforeResolving", http.MethodPost, "/api/v1/issues/ACME-1/comments",
			map[string]any{
				"body": "A comment that names a session.", "actor": map[string]any{"kind": "session", "id": "session-a"},
				"mentions": []map[string]string{{"target": "session:session-b"}},
			},
			"POST /api/v1/issues/{key}/comments"},
		{"coverage", "requireIssueExists", http.MethodGet, "/api/v1/issues/ACME-1/coverage", nil,
			"GET /api/v1/issues/{key}/coverage"},
	} {
		t.Run(row.name+" reaches "+row.helper, func(t *testing.T) {
			t.Parallel()
			response := tokenRequest(t, mux, row.method, row.target, row.body, "agent-token", "")
			want := unavailable
			if strings.HasPrefix(row.target, "/api/v2/") {
				want = unavailableProblem
			}
			if response.Code != http.StatusServiceUnavailable || response.Body.String() != want {
				t.Errorf("%s %s on a server with no store answered %d %s, want 503 %s",
					row.method, row.target, response.Code, response.Body.String(), want)
			}
			// Only a /api/v2 row has a route policy to record a violation (refusalPolicy is nil
			// for a /api/v1 mount), so the check holds for those rows alone.
			if !strings.HasPrefix(row.target, "/api/v2/") {
				return
			}
			if got := routePolicyViolationsOf(row.route); len(got) != 0 {
				t.Errorf("%s: the answer of the missing store recorded %+v, want none", row.route, got)
			}
		})
	}

	t.Run("a status change answers it with what it changed", func(t *testing.T) {
		t.Parallel()
		// The handler meets the helper (readyPool) as it plans the change, before any step ran, and
		// answers it as it answers each of its refusals, with changed beside it.
		response := tokenRequest(t, mux, http.MethodPost, "/api/v1/issues/ACME-1/status-change",
			map[string]any{"status": "in_progress", "actor": map[string]any{"kind": "session", "id": "session-a"}}, "agent-token", "")
		const want = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable","changed":[]}` + "\n"
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != want {
			t.Errorf("POST /api/v1/issues/ACME-1/status-change on a server with no store answered %d %s, want 503 %s",
				response.Code, response.Body.String(), want)
		}
	})

	t.Run("readCommentRoutes returns the helper's error", func(t *testing.T) {
		t.Parallel()
		// A comment create reaches readCommentRoutes only after refuseOwnerBeforeResolving has
		// passed, and a server with no store never passes it, so the helper is held by a call.
		_, _, err := directServer(Deps{}).readCommentRoutes(t.Context(), issueOwner("ACME-1"), nil)
		if !errors.Is(err, errDatabaseUnavailable) {
			t.Errorf("readCommentRoutes on a server with no store returned %v, want errDatabaseUnavailable", err)
		}
	})

	t.Run("an issue upload is refused by the upload gate before the handler", func(t *testing.T) {
		t.Parallel()
		// The one row that refuses an upload to a closed issue (RefusesClosedOwner) meets the helper
		// in the gate, which wraps the keyed layer and the handler, and answers it as a layer.
		const route = "POST /api/v2/issues/{key}/artifacts"
		response := tokenRequest(t, mux, http.MethodPost, "/api/v2/issues/ACME-1/artifacts", map[string]any{"name": "notes.md"},
			"agent-token", "upload-to-a-store-less-server")
		if response.Code != http.StatusServiceUnavailable || response.Body.String() != unavailableProblem {
			t.Errorf("POST /api/v2/issues/ACME-1/artifacts on a server with no store answered %d %s, want 503 %s",
				response.Code, response.Body.String(), unavailableProblem)
		}
		if got := routePolicyViolationsOf(route); len(got) != 0 {
			t.Errorf("%s: the upload gate's answer of the missing store recorded %+v, want none", route, got)
		}
	})
}
