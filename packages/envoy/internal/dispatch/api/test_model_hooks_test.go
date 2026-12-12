//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// The Dispatch-Test-Model header under the test hooks (test_model.go, TestHooks.Models): only the
// testhooks build holds a test model to name. The refusal of the header on a server without the
// hooks, which every server of the production build is, runs in both builds (test_model_test.go).

// Under the test hooks the header's model answers Define and a person's Rewrite, whose calls the
// ask's run keeps; with no header the group's model answers; and a name the list does not hold is
// refused before any call.
func TestTheTestModelHeaderNamesTheModelUnderTheTestHooks(t *testing.T) {
	t.Parallel()
	rig := newTestModelRig(t, true)
	define := map[string]any{"ask_id": rig.ask, "words": []string{"node"}}
	group := wantModels(t, rig, 0, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", define, "alice")
	}, http.StatusCreated, "chat reviewer")
	refused := wantModels(t, rig, group.seen, func() *httptest.ResponseRecorder {
		return testModelRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", define, "alice", "not-listed")
	}, http.StatusBadRequest)
	wantCode(t, refused.response, "TEST_MODEL_REFUSED")

	defined := wantModels(t, rig, refused.seen, func() *httptest.ResponseRecorder {
		return testModelRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions", define, "alice", testModelName)
	}, http.StatusCreated, "anthropic "+testModelName)
	if read := decodeBody[definitionRead](t, defined.response); len(read.Calls) != 1 || read.Calls[0].Deployment != testModelName ||
		read.Calls[0].InputTokens == 0 || read.Calls[0].OutputTokens == 0 {
		t.Errorf("the definition's calls = %+v, want the test model's, with its tokens", read.Calls)
	}

	if response := testModelRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.ask+"/rewrites", nil, "alice", testModelName); response.Code != http.StatusAccepted {
		t.Fatalf("alice's Rewrite naming the test model: %d %s", response.Code, response.Body.String())
	}
	var calls []reviewerCall
	deadline := time.Now().Add(20 * time.Second)
	for {
		var state string
		var encoded []byte
		if err := rig.database.Pool.QueryRow(context.Background(), `select state, calls from ask_rewrites where ask_id = $1::uuid`, rig.ask).Scan(&state, &encoded); err != nil {
			t.Fatal(err)
		}
		if state != "rewriting" {
			if state != "rewritten" || json.Unmarshal(encoded, &calls) != nil {
				t.Fatalf("the rewrite is %s with calls %s, want rewritten", state, encoded)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rewrite did not end")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := rig.modelsSince(defined.seen); len(got) != 1 || got[0] != "anthropic "+testModelName {
		t.Errorf("the rewrite's requests = %v, want one to the test model", got)
	}
	if len(calls) != 1 || calls[0].Purpose != reviewer.PurposeRewrite || calls[0].Deployment != testModelName || calls[0].InputTokens == 0 {
		t.Errorf("the ask's rewrite keeps calls %+v, want the rewrite's at the test model, with its tokens", calls)
	}
}
