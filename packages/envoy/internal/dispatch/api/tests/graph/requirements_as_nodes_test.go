//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func markRequirementsAsNodes(handler http.Handler, key string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+key+"/requirements-as-nodes", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	handler.ServeHTTP(response, request)
	return response
}

func agentMarksRequirementsAsNodes(handler http.Handler, key string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+key+"/requirements-as-nodes", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	handler.ServeHTTP(response, request)
	return response
}

func requireMarkRead(t *testing.T, handler http.Handler, database *store.Store, key string, want bool) {
	t.Helper()
	for _, target := range []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key, "/api/v2/issues/" + key + "?exclude=artifacts"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		got, held := apitest.DecodeBody[map[string]json.RawMessage](t, response)["requirements_as_nodes"]
		if wantText := map[bool]string{true: "true", false: "false"}[want]; !held || string(got) != wantText {
			t.Fatalf("GET %s answers requirements_as_nodes %s (held %t), want %s", target, got, held, wantText)
		}
	}
	marked, err := graphstore.RequirementsAsNodes(context.Background(), database.Pool, key)
	if err != nil || marked != want {
		t.Fatalf("graphstore.RequirementsAsNodes(%s) = %t, %v; want %t", key, marked, err, want)
	}
}

func markTuples(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples where from_kind = 'issue' and from_id = $1 and kind = $2
	`, key, graphstore.AttributeRequirementsAsNodes).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// A person marks an issue whose documents hold no requirement or check block, and the mark reads back
// true on both issue reads; the answer is the issue as GET /api/v2/issues/{key} answers it, with the
// write_recipients every write answers.
func TestAPersonMarksAnIssueRequirementsAsNodes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "MARK", "Marked by a person", "A spec with no typed block.\n")
	requireMarkRead(t, handler, database, issue.Key, false)

	marked := markRequirementsAsNodes(handler, issue.Key)
	if marked.Code != http.StatusOK {
		t.Fatalf("alice marks %s: status=%d body=%s, want 200", issue.Key, marked.Code, marked.Body.String())
	}
	requireMarkRead(t, handler, database, issue.Key, true)
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key, nil, "alice")
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, marked)
	delete(answer, "write_recipients")
	if issueAnswer, err := json.Marshal(answer); err != nil || !apitest.JsonEqual(t, issueAnswer, read.Body.String()) {
		t.Fatalf("the mark answers %s, want the issue as GET /api/v2/issues/{key} answers it: %s", marked.Body.String(), read.Body.String())
	}
	if missing := markRequirementsAsNodes(handler, "MARK-999"); missing.Code != http.StatusNotFound {
		t.Fatalf("mark an issue that does not exist: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}
}

// A credential that does not hold approve, such as an agent's, does not mark an issue.
func TestTheMarkNeedsApprove(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "MARKA", "Marked by an agent", "A spec with no typed block.\n")
	apitest.ExpectRefusal(t, "an agent marks the issue", agentMarksRequirementsAsNodes(handler, issue.Key),
		http.StatusForbidden, "SETTLE_NOT_PERMITTED", "approve")
	requireMarkRead(t, handler, database, issue.Key, false)
	if tuples := markTuples(t, database, issue.Key); tuples != 0 {
		t.Fatalf("the refused mark wrote %d tuples, want none", tuples)
	}
}

// While any current document of the issue holds a requirement or a check block, the mark is refused 409
// naming each block; once none is left, the mark is written.
func TestTheMarkIsRefusedWhileARequirementOrCheckBlockIsLeft(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "MARKB", "Blocks left", "Intro.\n\n:::requirement{#r1}\nKeep the order.\n:::\n")
	checks := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "checks.md",
		":::check{#c1}\nRead the order back.\n:::\n")
	check := "dispatch://" + issue.Key + "/artifact/" + checks.Artifact.Slug + "#b-c1"
	apitest.ExpectRefusal(t, "mark an issue whose documents hold blocks", markRequirementsAsNodes(handler, issue.Key),
		http.StatusConflict, "ISSUE_HOLDS_REQUIREMENT_BLOCKS", "dispatch://"+issue.Key+"/spec#b-r1", check)
	requireMarkRead(t, handler, database, issue.Key, false)

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "r1"}})
	apitest.ExpectRefusal(t, "mark an issue whose other document holds a check", markRequirementsAsNodes(handler, issue.Key),
		http.StatusConflict, "ISSUE_HOLDS_REQUIREMENT_BLOCKS", check)
	if edited := apitest.ApplyOp(t, handler, checks.Artifact.ID, map[string]any{"op": "delete", "block": "c1"}); edited.Code != http.StatusOK {
		t.Fatalf("take c1 out of checks.md: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if marked := markRequirementsAsNodes(handler, issue.Key); marked.Code != http.StatusOK {
		t.Fatalf("mark the issue once no block is left: status=%d body=%s, want 200", marked.Code, marked.Body.String())
	}
	requireMarkRead(t, handler, database, issue.Key, true)
}

// A second mark answers 200 with the same issue and writes nothing.
func TestTheMarkIsIdempotent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "MARKI", "Marked twice", "A spec with no typed block.\n")
	first := markRequirementsAsNodes(handler, issue.Key)
	if first.Code != http.StatusOK || markTuples(t, database, issue.Key) != 1 {
		t.Fatalf("the first mark: status=%d body=%s, tuples %d; want 200 and one tuple", first.Code, first.Body.String(), markTuples(t, database, issue.Key))
	}
	second := markRequirementsAsNodes(handler, issue.Key)
	if second.Code != http.StatusOK || !apitest.JsonEqual(t, second.Body.Bytes(), first.Body.String()) {
		t.Fatalf("the second mark: status=%d body=%s, want 200 and %s", second.Code, second.Body.String(), first.Body.String())
	}
	if tuples := markTuples(t, database, issue.Key); tuples != 1 {
		t.Fatalf("after the second mark the log holds %d tuples of the mark, want the first alone", tuples)
	}
}

// No route takes the mark away: no other method of its path, and an issue patch naming it leaves it.
func TestTheMarkNeverGoesBack(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "MARKN", "Marked for good", "A spec with no typed block.\n")
	if marked := markRequirementsAsNodes(handler, issue.Key); marked.Code != http.StatusOK {
		t.Fatalf("mark the issue: status=%d body=%s", marked.Code, marked.Body.String())
	}
	path := "/api/v2/issues/" + issue.Key + "/requirements-as-nodes"
	for _, method := range []string{http.MethodDelete, http.MethodPut, http.MethodPatch} {
		if response := apitest.DispatchRequest(t, handler, method, path, nil, "alice"); response.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status=%d body=%s, want 405", method, path, response.Code, response.Body.String())
		}
	}
	for _, version := range []string{"v1", "v2"} {
		apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/"+version+"/issues/"+issue.Key,
			map[string]any{"requirements_as_nodes": false}, "alice")
		requireMarkRead(t, handler, database, issue.Key, true)
	}
}
