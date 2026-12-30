//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAReplyIsSentAsItsThreadWasWhenTheThreadsAttemptIsHidden(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "PUB", "Server review", "Review the server.")
	apitest.CreateInteractionIssue(t, handler, "VAULT", "Private review", "Review the vault.")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	storetest.TurnRowSecurityOn(t, database)
	const hiddenAgent = "agent-of-the-vault"
	apitest.SeedExec(t, database, "an agent of VAULT", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, 'VAULT', true)`, hiddenAgent)

	replyInAThreadThatFailed := func(t *testing.T, bobSeesTheAttempt bool) string {
		t.Helper()
		root := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "Please check the server.", "target": "session:s1", "delivery": "btw",
		}, "alice")
		testserver.AwaitIntentsSettled(t, database, root.ID)
		apitest.SeedExec(t, database, "the hidden agent's error", `
			update message_deliveries set state = 'failed', error = 'The command failed.',
			       error_author = jsonb_build_object('kind', 'session', 'id', $2::text)
			where message_id = $1
		`, root.ID, hiddenAgent)
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages/"+root.ID, nil, "bob")
		if read.Code != http.StatusOK {
			t.Fatalf("read the thread: status=%d body=%s", read.Code, read.Body)
		}
		if shown := len(apitest.DecodeBody[api.MessageReadForTest](t, read).Message.Deliveries) == 1; shown != bobSeesTheAttempt {
			t.Fatalf("bob sees the failed attempt: %t, want %t: %s", shown, bobSeesTheAttempt, read.Body)
		}
		reply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Try once more.", "in_reply_to": root.ID}, "bob")
		if len(reply.Deliveries) != 1 {
			t.Fatalf("the reply has the attempts %+v, want one", reply.Deliveries)
		}
		return reply.Deliveries[0].Delivery
	}

	if got := replyInAThreadThatFailed(t, true); got != "btw" {
		t.Errorf("while VAULT is public, a reply is sent as %q, want the thread's btw", got)
	}
	testserver.MakeMessageProjectPrivate(t, deps)
	if got := replyInAThreadThatFailed(t, false); got != "btw" {
		t.Errorf("a reader who may not see the thread's attempt sends a reply as %q, want the thread's btw", got)
	}
}
