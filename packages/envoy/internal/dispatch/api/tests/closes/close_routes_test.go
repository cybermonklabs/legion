//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type closeRoute int

const (
	patchRoute closeRoute = iota
	stateRoute
)

func (r closeRoute) send(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	if r == stateRoute {
		return apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]string{"state": status}, "alice")
	}
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, "alice")
}

type stateAddress struct{ name, method, below string }

var stateAddresses = []stateAddress{
	{"the state route", http.MethodPut, "/state"},
	{"the change of an issue", http.MethodPatch, ""},
}

func (a stateAddress) path(issue string) string { return "/api/v2/issues/" + issue + a.below }

func (a stateAddress) requireAnswer(t *testing.T, response *httptest.ResponseRecorder, issue, status string) {
	t.Helper()
	if a.method == http.MethodPut {
		requireIssueStateAnswer(t, response, issue, status)
		return
	}
	apitest.RequireTaken(t, "the state of "+issue+" by "+a.name, response, http.StatusOK)
	if answer := apitest.DecodeBody[model.Issue](t, response); answer.Key != issue || answer.Status != status {
		t.Fatalf("the change answers %s, want %s in %s", response.Body, issue, status)
	}
}

func closeByChange(t *testing.T, rig testserver.CloseRig, request string, revision int) *httptest.ResponseRecorder {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v2/issues/" + rig.Issue}})
	return rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon, Body: map[string]any{
		"state": "done", "request_id": request, "expected_revision": revision,
	}}, ""))
}

func wantClosedByChange(t *testing.T, rig testserver.CloseRig, response *httptest.ResponseRecorder, request string) {
	t.Helper()
	apitest.RequireTaken(t, "the close of "+rig.Issue+" by a change", response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Key, Status string
		Close       struct {
			Request struct {
				RequestID string `json:"request_id"`
				Outcome   string
			}
		}
	}](t, response)
	if answer.Key != rig.Issue || answer.Status != "done" || answer.Close.Request.RequestID != request || answer.Close.Request.Outcome != core.CloseOutcomeClosedForTest {
		t.Fatalf("the change answers %s, want %s closed by request %s", response.Body, rig.Issue, request)
	}
}

func question(id, words string) string {
	return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- Yes: Now.\n- No: Later.\n:::\n", id, words)
}

func insertAtTheEnd(t *testing.T, handler http.Handler, document, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	return edit(t, handler, document, map[string]string{"op": "insert", "after": "end", "markdown": markdown})
}

func edit(t *testing.T, handler http.Handler, document string, op map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{op},
	})
}

func storedState(t *testing.T, database *store.Store, document, block string) string {
	t.Helper()
	tree, err := docs.StoredTreeForTest(context.Background(), database, document)
	if err != nil {
		t.Fatalf("read document %s: %v", document, err)
	}
	state := "no block " + block
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == block {
			shown, _ := pmdoc.AskOf(node).State()
			state = string(shown)
		}
		return true
	})
	return state
}
