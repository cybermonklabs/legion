//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const testModelName = "candidate-x"

func testModelRequest(t *testing.T, handler http.Handler, method, target string, body any, login, model string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, method, target, body, login)
	request.Header.Set(graphkit.TestModelHeader, model)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type testModelRig struct {
	handler  http.Handler
	database *store.Store
	stand    *modeltest.Model
	ask      string
}

func newTestModelRig(t *testing.T, hooks bool) *testModelRig {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits.","links":[]}]}`}},
	)
	candidate := reviewer.Model{Model: agentloop.Model{Endpoint: agentloop.Endpoint{
		Kind: agentloop.AnthropicMessages, BaseURL: stand.URL,
		Token: func(context.Context) (string, error) { return "stand-in", nil },
	}, ID: testModelName, Effort: "off"}}
	listenerURL, _ := testserver.NewRewriteListener(t)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks:     hooks,
		TestModels:    map[string]reviewer.Model{testModelName: candidate},
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
		EnvoyURL:      listenerURL, EnvoyTimeout: 2 * time.Second,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TMH", "Test model issue", "The store holds the held texts.\n").Key
	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": apitest.RewriteQuestion,
		"options":  []map[string]string{{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."}},
		"actor":    map[string]any{"kind": "session", "id": apitest.AskWriter},
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("the writer's ask: %d %s", response.Code, response.Body.String())
	}
	return &testModelRig{handler: handler, database: database, stand: stand, ask: apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID}
}

func (rig *testModelRig) modelsSince(from int) []string {
	var models []string
	for _, request := range rig.stand.Requests()[from:] {
		models = append(models, request.Protocol+" "+request.Model)
	}
	return models
}

// Without the test hooks the header is refused on each route that asks the model, before any call: a
// deployment's own model never answers a request that names another.
func TestTheTestModelHeaderIsRefusedWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	rig := newTestModelRig(t, false)
	define := map[string]any{"ask_id": rig.ask, "words": []string{"node"}}
	for _, route := range []struct {
		method, target string
		body           any
	}{
		{http.MethodPost, "/api/v2/definitions", define},
		{http.MethodPut, "/api/v2/asks/" + rig.ask + "/rewrite", nil},
		{http.MethodPost, "/api/v2/asks/" + rig.ask + "/rewrites", nil},
		{http.MethodPost, "/api/v2/asks/" + rig.ask + "/instructed-rewrites", nil},
	} {
		refused := wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
			return testModelRequest(t, rig.handler, route.method, route.target, route.body, "alice", testModelName)
		}, http.StatusBadRequest)
		wantTestModelRefused(t, refused.response)
	}
	old := wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
		return testModelRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.ask+"/instructed-rewrites", nil, "alice", testModelName)
	}, http.StatusBadRequest)
	if body := strings.TrimSpace(old.response.Body.String()); body != `{"code":"TEST_MODEL_REFUSED","error":"the Dispatch-Test-Model header names a test model, and this server runs without its test hooks: only dispatchd-test, built with -tags testhooks, serves one"}` {
		t.Errorf("an address of /api/v1 answered %s, want its own code and no member input", body)
	}
	wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/definitions", define, "alice")
	}, http.StatusCreated, "chat reviewer")
}

func TestATestModelThatTheServerDoesNotListIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTestModelRig(t, true)
	refused := wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
		return testModelRequest(t, rig.handler, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": rig.ask, "words": []string{"node"}}, "alice", "candidate-y")
	}, http.StatusBadRequest)
	wantTestModelRefused(t, refused.response)
}

func wantTestModelRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	refusal := apitest.DecodeBody[routing.InputRefusedBody](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || refusal.Input != "Dispatch-Test-Model" || !strings.Contains(refusal.Error, "the Dispatch-Test-Model header names ") {
		t.Errorf("a test model that is not served: answered %d %s, want 400 INVALID_INPUT, and the header in the words and in input", response.Code, response.Body)
	}
}

type seenRequest struct {
	response *httptest.ResponseRecorder
	seen     int
}

func wantModels(t *testing.T, rig *testModelRig, from int, send func() *httptest.ResponseRecorder, status int, want ...string) seenRequest {
	t.Helper()
	response := send()
	if response.Code != status {
		t.Fatalf("status %d %s, want %d", response.Code, response.Body.String(), status)
	}
	if len(want) != 0 {
		apitest.WaitUntil(t, "the model receives the request", func() bool {
			return len(rig.modelsSince(from)) >= len(want)
		})
	}
	got := rig.modelsSince(from)
	if len(got) != len(want) {
		t.Fatalf("requests to the model = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("request %d went by %s, want %s", i, got[i], want[i])
		}
	}
	return seenRequest{response: response, seen: from + len(got)}
}
