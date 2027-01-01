//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// If this test fails because it is brittle, delete it.
func TestEveryPathKeyedBehaviourHoldsOnV2(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)

	t.Run("an upload to a closed issue is refused before its body is parsed", func(t *testing.T) {
		const unreadable = `{"name": "late.md", "content": `
		upload := func(key string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+key+"/artifacts", strings.NewReader(unreadable))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			response := httptest.NewRecorder()
			tour.Handler.ServeHTTP(response, request)
			return response
		}
		open := tour.Issue(t)
		if read := upload(open.Key); read.Code != http.StatusBadRequest {
			t.Fatalf("the unreadable upload to an open issue answered %d %s, want 400: the route reads the body", read.Code, read.Body.String())
		}
		issue := tour.Issue(t)
		if closed := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
			t.Fatalf("close %s: %d %s", issue.Key, closed.Code, closed.Body.String())
		}
		refused := upload(issue.Key)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
			t.Fatalf("the unreadable upload to a closed issue answered %d %s, want 409 ISSUE_CLOSED, made before the body is parsed",
				refused.Code, refused.Body.String())
		}
	})

	t.Run("a refusal names the route of the version that answers", func(t *testing.T) {
		issue := tour.Issue(t)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, version+"/artifacts/"+issue.Document+"/asks", nil, "alice")
			code, message := testserver.RefusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != "ARTIFACT_LINKED" || !strings.Contains(message, version+"/issues/"+issue.Key+"/") {
				t.Errorf("%s: an issue document's asks answered %d %s, want 400 ARTIFACT_LINKED naming %s/issues/%s/",
					version, response.Code, response.Body.String(), version, issue.Key)
			}
		}
	})

	t.Run("a project-scoped write reaches another public project's object and no private one's", func(t *testing.T) {
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-scoped-to-one-project"
		tour.BrokerTokens.Says(token, apitest.LiveNamedToken(caller.Jkt))
		present := func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			response := httptest.NewRecorder()
			tour.Handler.ServeHTTP(response, caller.Presenting(t, method, path, token, body))
			return response
		}
		type write struct {
			resolver, method, path string
			body                   any
		}
		writesOf := func(issue apitest.TourIssue) []write {
			project := tour.ProjectOf(t, issue)
			return []write{
				{"issue", http.MethodPatch, "/api/v2/issues/" + issue.Key, map[string]any{"title": "Retitled by a scoped token"}},
				{"project", http.MethodPost, "/api/v2/projects/" + project + "/artifacts", map[string]any{"name": "scoped.md", "content": "# Scoped"}},
				{"artifact", http.MethodPost, "/api/v2/artifacts/" + issue.Document + "/comments", map[string]any{"body": "A scoped remark."}},
				{"ask", http.MethodPatch, "/api/v2/asks/" + tour.Ask(t, issue), map[string]any{"question": "Which way now?"}},
				{"comment", http.MethodPut, "/api/v2/comments/" + tour.Comment(t, issue) + "/state", map[string]any{"state": "resolved"}},
				{"message", http.MethodPost, "/api/v2/messages/" + tour.TargetedMessage(t, issue) + "/deliveries", map[string]any{"delivery": "btw"}},
				{"result", http.MethodPut, "/api/v2/results/" + tour.Result(t, issue) + "/state", map[string]any{"state": "retracted", "reason": "Scoped."}},
			}
		}

		public := tour.Issue(t)
		for _, write := range writesOf(public) {
			response := present(write.method, write.path, write.body)
			if code, _ := testserver.RefusalOf(t, response); code == apicode.ProjectScope.Name() || response.Code >= http.StatusInternalServerError {
				t.Errorf("%s %s (its %s's public project %s) under a token scoped to %s: %d %s, want the handler's answer",
					write.method, write.path, write.resolver, tour.ProjectOf(t, public), apitest.BrokerTestProject, response.Code, response.Body.String())
			}
		}

		private := tour.Issue(t)
		privateProject := tour.ProjectOf(t, private)
		privateWrites := writesOf(private)
		apitest.SeedExec(t, tour.Database, "the other project made private", `
			update projects set owner = 'alice', visibility = 'private' where key = $1
		`, privateProject)
		want := core.OutsideProjectScopeErrorForTest(apitest.BrokerTestProject).Message
		for _, write := range privateWrites {
			response := present(write.method, write.path, write.body)
			if code, message := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() || message != want {
				t.Errorf("%s %s (its %s's private project %s) under a token scoped to %s: %d %s, want 403 %s %q",
					write.method, write.path, write.resolver, privateProject, apitest.BrokerTestProject, response.Code, response.Body.String(),
					apicode.ProjectScope.Name(), want)
			}
		}

		if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/projects",
			map[string]string{"key": apitest.BrokerTestProject, "name": "The token's project"}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", apitest.BrokerTestProject, created.Code, created.Body.String())
		}
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
			map[string]string{"project": apitest.BrokerTestProject, "title": "The token's own issue"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create an issue in %s: %d %s", apitest.BrokerTestProject, created.Code, created.Body.String())
		}
		own := apitest.DecodeBody[apitest.TourIssue](t, created)
		if answered := present(http.MethodPatch, "/api/v2/issues/"+own.Key, map[string]any{"title": "Retitled by a scoped token"}); answered.Code != http.StatusOK {
			t.Fatalf("the same write to %s in the token's own project: %d %s, want 200", own.Key, answered.Code, answered.Body.String())
		}
	})

	t.Run("the handoff write is held to its own body limit", func(t *testing.T) {
		issue := tour.Issue(t)
		route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPost, Pattern: "/issues/{key}/handoffs"})
		response := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": issue.Key},
			Body: map[string]any{"phase": "plan", "body": strings.Repeat("a", int(issues.HandoffRequestLimitForTest))},
			As:   testserver.TourBearer("agent-token"),
		}, "")
		if code, message := testserver.RefusalOf(t, response); response.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" ||
			!strings.Contains(message, "a handoff body is at most") {
			t.Fatalf("a handoff past its limit answered %d %s, want 413 REQUEST_TOO_LARGE naming the handoff's bound",
				response.Code, response.Body.String())
		}
	})

	t.Run("the markdown round trip is held to its own body limit", func(t *testing.T) {
		const path = "/api/v2/markdown-round-trips"
		if above := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, path,
			map[string]any{"markdown": strings.Repeat("a", int(core.MaxJSONRequestBytesForTest))}, "alice"); above.Code != http.StatusOK {
			t.Fatalf("a text past a JSON body's bound answered %d %s, want 200 within the route's own", above.Code, above.Body.String())
		}
		past := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, path,
			map[string]any{"markdown": strings.Repeat("a", int(graph.MarkdownRoundTripLimitForTest))}, "alice")
		if code, _ := testserver.RefusalOf(t, past); past.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
			t.Fatalf("a body past the route's own bound answered %d %s, want 413 REQUEST_TOO_LARGE", past.Code, past.Body.String())
		}
	})
}
