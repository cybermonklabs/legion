//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAStopWithdrawsTheLatestDirectPostAttempt: a Stop whose answer names a direct post records
// the withdrawal on the post's latest attempt to the session at the press, not an earlier one,
// and appends one quiet comment.withdrawn of the conversation's session, settled at its insert,
// as a message's withdrawal is; the Stop's answer names the post. A withdrawal written on the
// message side, or on the first attempt, fails.
func TestAStopWithdrawsTheLatestDirectPostAttempt(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t), Relay: true})
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.InterruptTestSession+"/comments",
		map[string]any{"body": "Do not log these words", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the direct post: status=%d body=%s", created.Code, created.Body.String())
	}
	post := apitest.DecodeBody[model.Comment](t, created).ID
	retried := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"target": "session:" + apitest.InterruptTestSession, "delivery": "steer"}, "alice")
	if retried.Code != http.StatusCreated || apitest.DecodeBody[model.CommentDelivery](t, retried).Attempt != 2 {
		t.Fatalf("alice's retry: status=%d body=%s, want attempt 2", retried.Code, retried.Body.String())
	}
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, post)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{post}, "")

	var marks []bool
	if err := database.Pool.QueryRow(context.Background(), `
		select array_agg(withdrawn_at is not null order by attempt) from comment_deliveries where comment_id = $1`, post).Scan(&marks); err != nil {
		t.Fatalf("read the withdrawal marks: %v", err)
	}
	if !slices.Equal(marks, []bool{false, true}) {
		t.Errorf("withdrawal marks on attempts 1 and 2 = %v, want attempt 2 alone", marks)
	}
	events := commentEvents(t, database, "comment.withdrawn", post)
	want := map[string]any{
		"comment_id": post, "attempt": float64(2), "session_id": apitest.InterruptTestSession, "target": "session:" + apitest.InterruptTestSession,
		"turn_id": "turn", "direct_session_id": apitest.InterruptTestSession,
	}
	if len(events) != 1 || !maps.Equal(events[0].payload, want) || events[0].issue != nil || events[0].seq != 0 ||
		events[0].notify || !events[0].published || len(events[0].eventTopic) != 0 || events[0].actorID != "alice" {
		t.Errorf("the Stop appended %+v, want one quiet comment.withdrawn %v by alice, settled with no destination", events, want)
	}
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "again"), "again", agentstream.Stopped, []string{post}, "")
	if again := commentEvents(t, database, "comment.withdrawn", post); len(again) != 1 {
		t.Errorf("a second Stop naming the post appended %d withdrawals in all, want the first alone", len(again))
	}
}

// TestATakeOfAWithdrawnAttemptIsRefused: once a Stop of S records the withdrawal of a direct
// post's attempt, S's take of that attempt at each take route (the comment take at /api/v1 and
// /api/v2, the message accept of /api/v1 and the message state of /api/v2) is answered 409
// ACCEPT_WITHDRAWN, and the attempt keeps its withdrawn_at and no accepted_at, with no
// comment.accepted. Every earlier refusal keeps its code: S's repeat of a take the Stop followed is
// answered as a repeat is (409 ACCEPT_ALREADY_ACCEPTED, but 200 with nothing written at the message
// state of /api/v2), and a withdrawn attempt a Retry superseded is 409 ACCEPT_SUPERSEDED. A take
// that does not read withdrawn_at fails the first row of each route; one that reads it before the
// other checks fails the other two.
func TestATakeOfAWithdrawnAttemptIsRefused(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t), Relay: true})
	actor := apitest.SessionActorOf(apitest.InterruptTestSession)
	turns := 0
	stop := func(t *testing.T, post string) {
		t.Helper()
		turns++
		turn := fmt.Sprintf("turn-%d", turns)
		apitest.SetStopped(t, stream, apitest.InterruptTestSession, post)
		testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, turn), turn, agentstream.Stopped, []string{post}, "")
	}
	written := func(t *testing.T, post string, attempt int) string {
		t.Helper()
		var withdrawn, accepted bool
		if err := database.Pool.QueryRow(context.Background(), `
			select withdrawn_at is not null, accepted_at is not null from comment_deliveries where comment_id = $1 and attempt = $2`,
			post, attempt).Scan(&withdrawn, &accepted); err != nil {
			t.Fatalf("read attempt %d: %v", attempt, err)
		}
		return fmt.Sprintf("withdrawn %t, accepted %t, %d comment.accepted", withdrawn, accepted,
			len(commentEvents(t, database, "comment.accepted", post)))
	}
	for _, route := range []struct {
		name, method, path string
		body               map[string]any
		repeat             apitest.DirectAnswer
	}{
		{"the comment take of /api/v1", http.MethodPut, "/api/v1/comments/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, apitest.DirectAnswer{Status: http.StatusConflict, Code: "ACCEPT_ALREADY_ACCEPTED"}},
		{"the comment take of /api/v2", http.MethodPut, "/api/v2/comments/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, apitest.DirectAnswer{Status: http.StatusConflict, Code: "ACCEPT_ALREADY_ACCEPTED"}},
		{"the message accept of /api/v1", http.MethodPost, "/api/v1/messages/%s/deliveries/%d/accept",
			map[string]any{"actor": actor}, apitest.DirectAnswer{Status: http.StatusConflict, Code: "ACCEPT_ALREADY_ACCEPTED"}},
		{"the message state of /api/v2", http.MethodPut, "/api/v2/messages/%s/deliveries/%d/state",
			map[string]any{"state": "accepted", "actor": actor}, apitest.DirectAnswer{Status: http.StatusOK, Code: ""}},
	} {
		take := func(t *testing.T, post string, attempt int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.BearerRequest(t, handler, route.method, fmt.Sprintf(route.path, post, attempt), route.body)
		}
		post := func(t *testing.T) string {
			t.Helper()
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+apitest.InterruptTestSession+"/comments",
				map[string]any{"body": apitest.DirectText("A Send S's Stop withdrew: " + route.name), "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("the direct post: status=%d body=%s", created.Code, created.Body.String())
			}
			id := apitest.DecodeBody[model.Comment](t, created).ID
			testserver.AwaitIntentsSettled(t, database, id)
			return id
		}
		t.Run(route.name, func(t *testing.T) {
			withdrawn := post(t)
			stop(t, withdrawn)
			if took := take(t, withdrawn, 1); !(apitest.DirectAnswer{Status: http.StatusConflict, Code: "ACCEPT_WITHDRAWN"}).Holds(took) {
				t.Errorf("S's take after its Stop: status=%d body=%s, want 409 ACCEPT_WITHDRAWN", took.Code, took.Body.String())
			}
			if state, want := written(t, withdrawn, 1), "withdrawn true, accepted false, 0 comment.accepted"; state != want {
				t.Errorf("the refused take left %s, want %s", state, want)
			}
		})
		t.Run(route.name+", repeated after the Stop that followed it", func(t *testing.T) {
			taken := post(t)
			if took := take(t, taken, 1); took.Code != http.StatusOK {
				t.Fatalf("S's take: status=%d body=%s, want 200", took.Code, took.Body.String())
			}
			stop(t, taken)
			if again := take(t, taken, 1); !route.repeat.Holds(again) {
				t.Errorf("S's repeat after its Stop: status=%d body=%s, want %d %s", again.Code, again.Body.String(), route.repeat.Status, route.repeat.Code)
			}
			if state, want := written(t, taken, 1), "withdrawn true, accepted true, 1 comment.accepted"; state != want {
				t.Errorf("the repeat left %s, want %s", state, want)
			}
		})
		t.Run(route.name+", of a withdrawn attempt a Retry superseded", func(t *testing.T) {
			superseded := post(t)
			stop(t, superseded)
			retried := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+superseded+"/deliveries",
				map[string]any{"target": "session:" + apitest.InterruptTestSession, "delivery": "steer"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("alice's retry: status=%d body=%s", retried.Code, retried.Body.String())
			}
			testserver.AwaitIntentsSettled(t, database, superseded)
			if took := take(t, superseded, 1); !(apitest.DirectAnswer{Status: http.StatusConflict, Code: "ACCEPT_SUPERSEDED"}).Holds(took) {
				t.Errorf("S's take of the superseded attempt: status=%d body=%s, want 409 ACCEPT_SUPERSEDED", took.Code, took.Body.String())
			}
			if state, want := written(t, superseded, 1), "withdrawn true, accepted false, 0 comment.accepted"; state != want {
				t.Errorf("the refused take left %s, want %s", state, want)
			}
		})
	}
}
