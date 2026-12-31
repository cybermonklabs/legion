//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// The committed intent lets its recipient accept a pending attempt before the relay pins it.
// The first PUT pins the recipient. Repeating it neither rewrites the accept nor appends an
// event (dispatch://INFRA-4071/spec R8).
func TestTheV2AcceptRepeatedWhileTheAttemptNamesItsSessionChangesNothing(t *testing.T) {
	t.Parallel()
	const recipient = "ses_v2_accept_pending"
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	created := apitest.PostAgentMessage(t, handler, recipient, map[string]any{
		"body": "Take this as your turn.", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("a direct message to %s: status=%d body=%s", recipient, created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if got := message.Deliveries; len(got) != 1 || got[0].SessionID != "" || got[0].State != "pending" {
		t.Fatalf("the direct message's deliveries = %#v, want attempt 1 pending and naming no session", got)
	}

	path := "/api/v2/messages/" + message.ID + "/deliveries/1/state"
	acceptAs := func(session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPut, path, map[string]any{
			"state": "accepted", "actor": map[string]any{"kind": "session", "id": session},
		})
	}
	refused := acceptAs("ses_v2_accept_other")
	if refused.Code != http.StatusForbidden || apitest.ResponseCode(t, refused) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("PUT %s as a session other than the intent's recipient: status=%d body=%s, want 403 ACCEPT_FORBIDDEN",
			path, refused.Code, refused.Body.String())
	}
	if len(apitest.AcceptedEvents(t, database, message.ID)) != 0 {
		t.Fatal("the refused accept appended an event")
	}
	first := acceptAs(recipient)
	if first.Code != http.StatusOK {
		t.Fatalf("PUT %s: status=%d body=%s, want 200", path, first.Code, first.Body.String())
	}
	accepted := apitest.DecodeBody[apitest.AcceptedAttempt](t, first)
	if accepted.SessionID != recipient || accepted.State != "pending" ||
		accepted.AcceptedAt == nil || accepted.AcceptedAs == nil || *accepted.AcceptedAs != conversations.AcceptedAsUserTurnForTest {
		t.Fatalf("the accepted attempt = %+v, want a pending attempt pinned to %s and accepted as its turn", accepted, recipient)
	}
	if n := len(apitest.AcceptedEvents(t, database, message.ID)); n != 1 {
		t.Fatalf("the first accept appended %d message.accepted events, want one", n)
	}

	again := acceptAs(recipient)
	if again.Code != http.StatusOK {
		t.Fatalf("the same PUT again: status=%d body=%s, want 200 with the attempt", again.Code, again.Body.String())
	}
	if repeated := apitest.DecodeBody[apitest.AcceptedAttempt](t, again); repeated.AcceptedAt == nil ||
		!repeated.AcceptedAt.Equal(*accepted.AcceptedAt) {
		t.Fatalf("the repeat answered accepted_at %v, want the first accept's %v, unwritten", repeated.AcceptedAt, accepted.AcceptedAt)
	}
	if after := len(apitest.AcceptedEvents(t, database, message.ID)); after != 1 {
		t.Fatalf("the repeat left %d message.accepted events, want the one from the first accept", after)
	}
}
