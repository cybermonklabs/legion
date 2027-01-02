//go:build testhooks

package requests_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The committed intent lets its recipient accept a pending attempt before the relay pins it.
// The first PUT pins the recipient. Repeating it is refused, and neither rewrites the accept nor
// appends an event.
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

	path := "/api/v2/comments/" + message.ID + "/deliveries/1/state"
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
		t.Fatalf("the first accept appended %d comment.accepted events, want one", n)
	}

	again := acceptAs(recipient)
	if again.Code != http.StatusConflict || apitest.ResponseCode(t, again) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("the same PUT again: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	var acceptedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select accepted_at from comment_deliveries where comment_id = $1 and attempt = 1`, message.ID).Scan(&acceptedAt); err != nil || !acceptedAt.Equal(*accepted.AcceptedAt) {
		t.Fatalf("after the repeat the attempt is accepted at %v (%v), want the first accept's %v, unwritten", acceptedAt, err, accepted.AcceptedAt)
	}
	if after := len(apitest.AcceptedEvents(t, database, message.ID)); after != 1 {
		t.Fatalf("the repeat left %d comment.accepted events, want the one from the first accept", after)
	}
}

func commandTo(t *testing.T, handler http.Handler, recipient, command string) (model.Message, func(session, key string, more map[string]any) *httptest.ResponseRecorder) {
	t.Helper()
	created := apitest.PostAgentMessage(t, handler, recipient, map[string]any{"body": command, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("a command to %s: status=%d body=%s", recipient, created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	return message, func(session, key string, more map[string]any) *httptest.ResponseRecorder {
		body := map[string]any{"state": "accepted", "actor": map[string]any{"kind": "session", "id": session}}
		maps.Copy(body, more)
		return apitest.KeyedSessionRequest(t, handler, http.MethodPut, "/api/v2/comments/"+message.ID+"/deliveries/1/state", body, key)
	}
}

func TestAV2AcceptUnderAnotherKeySaysThatTheAttemptWasAccepted(t *testing.T) {
	t.Parallel()
	const recipient, command = "ses_v2_accept_command", "!deploy staging"
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	message, accept := commandTo(t, handler, recipient, command)

	first := accept(recipient, "accept-one", nil)
	if first.Code != http.StatusOK || apitest.DecodeBody[apitest.AcceptedAttempt](t, first).Body != command {
		t.Fatalf("the first accept: status=%d body=%s, want 200 with the command", first.Code, first.Body.String())
	}
	for key, more := range map[string]map[string]any{
		"accept-two":   nil,
		"accept-three": {"first_handling": "ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		"accept-four":  {"envoy_stored_at": "2026-12-31T17:30:00Z", "plugin_receipt_to_accept_ms": 12},
	} {
		other := accept(recipient, key, more)
		if other.Code != http.StatusConflict || apitest.ResponseCode(t, other) != "ACCEPT_ALREADY_ACCEPTED" {
			t.Fatalf("an accept under %s with %v: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", key, more, other.Code, other.Body.String())
		}
	}
	if refused := accept("ses_v2_accept_command_other", "accept-other", nil); refused.Code != http.StatusForbidden ||
		apitest.ResponseCode(t, refused) != "ACCEPT_FORBIDDEN" || strings.Contains(refused.Body.String(), command) {
		t.Fatalf("another session's accept: status=%d body=%s, want 403 ACCEPT_FORBIDDEN without the command", refused.Code, refused.Body.String())
	}
	if again := accept(recipient, "accept-one", nil); again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("the first accept again under its key: status=%d body=%s (replayed %v), want a replay of %s",
			again.Code, again.Body.String(), apitest.Replayed(again), first.Body.String())
	}
	if n := len(apitest.AcceptedEvents(t, database, message.ID)); n != 1 {
		t.Fatalf("the accepts appended %d comment.accepted events, want one", n)
	}
}

func TestOneOfTwoV2AcceptsAtTheSameMomentIsTheFirst(t *testing.T) {
	t.Parallel()
	const recipient, command = "ses_v2_accept_race", "!deploy staging"
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	message, accept := commandTo(t, handler, recipient, command)

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(t.Context())
	if _, err := holder.Exec(t.Context(), `select 1 from comments where id = $1 for no key update`, message.ID); err != nil {
		t.Fatalf("lock the message: %v", err)
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, key := range []string{"race-one", "race-two"} {
		go func() { answers <- accept(recipient, key, nil) }()
	}
	apitest.WaitForDatabaseLocks(t, holder, 2)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release the message: %v", err)
	}

	firsts := 0
	for range 2 {
		answer := apitest.AwaitResponse(t, answers)
		if answer.Code == http.StatusOK {
			firsts++
		} else if answer.Code != http.StatusConflict || apitest.ResponseCode(t, answer) != "ACCEPT_ALREADY_ACCEPTED" {
			t.Fatalf("an accept at the same moment: status=%d body=%s, want 200 or 409 ACCEPT_ALREADY_ACCEPTED", answer.Code, answer.Body.String())
		}
	}
	if firsts != 1 {
		t.Fatalf("%d of the two accepts took the attempt, want one", firsts)
	}
	if n := len(apitest.AcceptedEvents(t, database, message.ID)); n != 1 {
		t.Fatalf("the two accepts appended %d comment.accepted events, want one", n)
	}
}
