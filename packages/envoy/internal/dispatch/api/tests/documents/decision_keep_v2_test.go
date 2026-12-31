//go:build testhooks

package documents_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func keepersOf(t *testing.T, tour *testserver.RouteTour, block string, documents ...string) map[string]string {
	t.Helper()
	keepers := map[string]string{}
	for _, document := range documents {
		rows, err := tour.Database.Pool.Query(t.Context(),
			`select kept_by from decision_keeps where artifact_id = $1::uuid and block_id = $2`, document, block)
		if err != nil {
			t.Fatalf("read the keep of %s in %s: %v", block, document, err)
		}
		for rows.Next() {
			var keeper string
			if err := rows.Scan(&keeper); err != nil {
				t.Fatalf("scan the keep of %s in %s: %v", block, document, err)
			}
			keepers[document] = keeper
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the keep of %s in %s: %v", block, document, err)
		}
	}
	return keepers
}

func TestTheKeepOfADocumentsDecisionNamesItsDocument(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	const block = "shared"
	const decision = ":::decision{#shared}\nUse the same transport.\n:::\n"
	first := tour.IssueDocument(t, issue.Key, "first.md", decision).ID
	second := tour.IssueDocument(t, issue.Key, "second.md", decision).ID
	var sum string
	held := 0
	for _, read := range testserver.ReadIssueDecisions(t, tour.Handler, issue.Key).Decisions {
		if read.BlockID == block {
			sum = read.TextSHA256
			held++
		}
	}
	if held != 2 || sum == "" {
		t.Fatalf("the issue holds %d decisions at block %s with the sum %q, want one in each of two documents", held, block, sum)
	}
	requireKeepers := func(step string, want map[string]string) {
		t.Helper()
		if got := keepersOf(t, tour, block, first, second); !maps.Equal(got, want) {
			t.Fatalf("%s: the documents' keepers are %v, want %v", step, got, want)
		}
	}
	keep := func(path, login string) model.DecisionKeep {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, path, map[string]string{"state": "kept", "text_sha256": sum}, login)
		if response.Code != http.StatusOK {
			t.Fatalf("PUT %s by %s: %d %s, want 200", path, login, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.DecisionKeep](t, response)
	}
	inSecond := "/api/v2/artifacts/" + second + "/decisions/" + block + "/state"

	kept := keep(inSecond, "alice")
	if kept.ArtifactID != second || kept.BlockID != block || kept.KeptBy != "alice" {
		t.Fatalf("the keep answers %+v, want alice's keep of %s in %s", kept, block, second)
	}
	requireKeepers("alice keeps the second document's decision", map[string]string{second: "alice"})

	events := tour.EventCount(t, issue.Key, "decision.kept")
	if again := keep(inSecond, "alice"); again != kept {
		t.Fatalf("the same keep again answers %+v, want the standing keep %+v", again, kept)
	}
	if after := tour.EventCount(t, issue.Key, "decision.kept"); after != events {
		t.Fatalf("the same keep again appended %d decision.kept events, want none", after-events)
	}

	if moved := keep(inSecond, "bob"); moved.ArtifactID != second || moved.KeptBy != "bob" {
		t.Fatalf("bob's keep answers %+v, want the keep of the second document moved to bob", moved)
	}
	requireKeepers("bob keeps it too", map[string]string{second: "bob"})

	if oldest := keep("/api/v2/issues/"+issue.Key+"/decisions/"+block+"/state", "alice"); oldest.ArtifactID != first {
		t.Fatalf("the keep that names the issue answers %+v, want the oldest document %s", oldest, first)
	}
	requireKeepers("alice keeps the issue's decision", map[string]string{first: "alice", second: "bob"})
}

func TestTheKeepOfADocumentsDecisionAdmitsWhomTheOldKeepAdmits(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, rig.Handler, "KDC")
	issue := apitest.CreateSpecIssue(t, rig.Handler, "KDC", "A spec to decide about.\n")
	uploaded := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "actor": apitest.SessionActor(), "content": ":::decision{#d1}\nKeep one store.\n:::\n",
	})
	apitest.RequireAgentWrite(t, "the agent's decision", uploaded, http.StatusCreated)
	document := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, uploaded).Artifact.ID
	sum := decisionAtBlock(t, testserver.ReadIssueDecisions(t, rig.Handler, issue.Key), "d1").TextSHA256
	const agent, readOnly = "an-agents-named-token", "a-read-only-token"
	rig.Broker.Says(agent, apitest.LiveNamedToken(rig.Caller.Jkt))
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	withToken := func(token string) func(method, path string, body any) *httptest.ResponseRecorder {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}
	}
	for _, caller := range []struct {
		name   string
		send   func(method, path string, body any) *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"a person", func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
		}, http.StatusOK, ""},
		{"an approve-only token", withToken(rig.ApproveOnly), http.StatusOK, ""},
		{"an agent's token", withToken(agent), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
		{"a token with the person scope alone", withToken(rig.Person), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
		{"a read-only token", withToken(readOnly), http.StatusForbidden, "READ_ONLY_TOKEN"},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for route, response := range map[string]*httptest.ResponseRecorder{
				"the old keep": caller.send(http.MethodPost, "/api/v1/artifacts/"+document+"/blocks/d1/keep", map[string]any{"text_sha256": sum}),
				"the new keep": caller.send(http.MethodPut, "/api/v2/artifacts/"+document+"/decisions/d1/state", map[string]any{"state": "kept", "text_sha256": sum}),
			} {
				if response.Code != caller.status {
					t.Fatalf("%s: %d %s, want %d", route, response.Code, response.Body.String(), caller.status)
				}
				if caller.code == "" {
					continue
				}
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Code != caller.code {
					t.Fatalf("%s: the code %s, want %s", route, refusal.Code, caller.code)
				}
			}
		})
	}
}

func TestTheKeepOfADocumentsDecisionRefusesAsTheOldKeepDoes(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	const decision = ":::decision{#d1}\nUse this transport.\n:::\n"
	inIssue := tour.IssueDocument(t, issue.Key, "choice.md", decision).ID
	inProject := testserver.CreateProjectDocument(t, tour.Handler, tour.ProjectOf(t, issue), "project-choice.md", decision).ID
	ofSession := tour.AgentFile(t, "session-keep-"+uuid.NewString()[:8]).ID
	for _, row := range []struct {
		name, document, block, sum string
		status                     int
		code                       apicode.Code
	}{
		{"no such document", uuid.NewString(), "d1", "digest", http.StatusNotFound, apicode.ArtifactNotFound},
		{"a document of a project", inProject, "d1", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"a file of a session", ofSession, "d1", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"no such decision", inIssue, "absent", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"a decision that changed", inIssue, "d1", "stale", http.StatusConflict, apicode.DecisionChanged},
		{"no digest", inIssue, "d1", "", http.StatusBadRequest, apicode.InvalidKeep},
	} {
		t.Run(row.name, func(t *testing.T) {
			old := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+row.document+"/blocks/"+row.block+"/keep",
				map[string]string{"text_sha256": row.sum}, "alice")
			current := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/artifacts/"+row.document+"/decisions/"+row.block+"/state",
				map[string]string{"state": "kept", "text_sha256": row.sum}, "alice")
			if code, _ := testserver.RefusalOf(t, old); old.Code != row.status || code != row.code.V1Name() {
				t.Errorf("the old keep: %d %s, want %d %s", old.Code, old.Body.String(), row.status, row.code.V1Name())
			}
			if code, _ := testserver.RefusalOf(t, current); current.Code != row.status || code != row.code.Name() {
				t.Errorf("the new keep: %d %s, want %d %s", current.Code, current.Body.String(), row.status, row.code.Name())
			}
		})
	}
	unknown := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/artifacts/"+inIssue+"/decisions/d1/state",
		map[string]string{"state": "replaced", "text_sha256": "digest"}, "alice")
	if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != apicode.StateInvalid.Name() {
		t.Errorf("a state other than kept: %d %s, want 400 %s", unknown.Code, unknown.Body.String(), apicode.StateInvalid.Name())
	}
	if count := tour.EventCount(t, issue.Key, "decision.kept"); count != 0 {
		t.Fatalf("the refused keeps appended %d decision.kept events, want none", count)
	}
}
