//go:build testhooks

package inbox_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func acceptedSendAnswered(t *testing.T, body, reply, outcome string) (http.Handler, string) {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": body, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", created.Code, created.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, created)
	if accepted := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1"); accepted.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", accepted.Code, accepted.Body.String())
	}
	input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": reply}
	if outcome != "" {
		input["command_outcome"] = outcome
	}
	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", input)
	if answered.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", answered.Code, answered.Body.String())
	}
	return handler, root.ID
}

func TestLiveViewCommandReceiptIsNoInboxRow(t *testing.T) {
	t.Parallel()
	handler, root := acceptedSendAnswered(t, "/model claude-sonnet", "Model: claude-sonnet", "ran")
	for _, state := range []string{"unread", "inbox"} {
		page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent&state="+state)
		if apitest.ListsThreadV2(page, root) {
			t.Errorf("state=%s: the live view's /model command receipt %s is an Inbox row: total=%d", state, root, apitest.ThreadsTotalV2(t, page))
		}
	}
}

func TestAcceptedSendAnswerIsAnInboxRow(t *testing.T) {
	t.Parallel()
	handler, root := acceptedSendAnswered(t, "Why are you flooded?", "Because of the fan-out.", "")
	for _, state := range []string{"unread", "inbox"} {
		page := apitest.GetMyThreadsV2(t, handler, "alice", "?kind=reply,agent&state="+state)
		if !apitest.ListsThreadV2(page, root) {
			t.Errorf("state=%s: the accepted Send's answer %s is not an Inbox row: total=%d", state, root, apitest.ThreadsTotalV2(t, page))
		}
	}
}
