package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const testModelName = "candidate-x"

func testModelRequest(t *testing.T, handler http.Handler, method, target string, body any, login, model string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(TestModelHeader, model)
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
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table where a held text waits.","links":[]}]}`}},
	)
	candidate := reviewer.Model{Model: agentloop.Model{Endpoint: agentloop.Endpoint{
		Kind: agentloop.AnthropicMessages, BaseURL: stand.URL,
		Token: func(context.Context) (string, error) { return "stand-in", nil },
	}, ID: testModelName, Effort: "off"}}
	listenerURL, _ := newRewriteListener(t)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		testHooks:     hooks,
		testModels:    map[string]reviewer.Model{testModelName: candidate},
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		envoyURL:      listenerURL, envoyTimeout: 2 * time.Second,
	})
	issue := createInteractionIssue(t, handler, "TMH", "Test model issue", "The store holds the held texts.\n").Key
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": rewriteQuestion,
		"options":  []map[string]string{{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."}},
		"actor":    map[string]any{"kind": "session", "id": askWriter},
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("the writer's ask: %d %s", response.Code, response.Body.String())
	}
	return &testModelRig{handler: handler, database: database, stand: stand, ask: decodeBody[struct {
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

// Without the test hooks the header is refused on each of the two routes, before any call, though
// the rig offers the model it names: a deployment's own model never answers a request that names
// another. In the production build, which holds no test hook and no test model, this is the
// refusal of every request that carries the header; in the testhooks build it is a server whose
// hooks are off, which reads none of TestHooks.Models.
func TestTheTestModelHeaderIsRefusedWithoutTheTestHooks(t *testing.T) {
	t.Parallel()
	rig := newTestModelRig(t, false)
	define := map[string]any{"ask_id": rig.ask, "words": []string{"node"}}
	for _, route := range []struct {
		target string
		body   any
	}{
		{"/api/v1/definitions", define},
		{"/api/v1/asks/" + rig.ask + "/rewrites", nil},
	} {
		refused := wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
			return testModelRequest(t, rig.handler, http.MethodPost, route.target, route.body, "alice", testModelName)
		}, http.StatusBadRequest)
		wantCode(t, refused.response, "TEST_MODEL_REFUSED")
	}
	wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", define, "alice")
	}, http.StatusCreated, "chat reviewer")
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
		pollUntil(t, 10*time.Second, "the model receives the request", func() bool {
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

func wantCode(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Code != code {
		t.Errorf("answer %s, want the code %s", response.Body.String(), code)
	}
}
