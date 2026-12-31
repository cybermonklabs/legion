//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LEGION-271, acceptance 7's other half. A timeout resolving the target sent nothing, so its
// text must not tell a human the message may already have been delivered; only the send half
// carries that promise. deliveryErrorText is shared between the two, which is why this is its
// own test rather than a line in the one above. The lookup's window runs on the server's clock,
// which the test moves to the window's end once the stand-in holds the lookup. The relay is what
// makes that lookup, after the write, and tries it again until the day it gives a transport
// failure runs out, so the attempt is read once the test has run those tries out
// (relayOutOfItsRetriesOn, dispatch://INFRA-7343).
func TestResolutionTimeoutDoesNotClaimTheMessageMayHaveLanded(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	var calls apitest.ListenerCalls
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/registry/s1" || r.URL.Path == "/v1/sessions") {
			defer calls.Holding()()
			select {
			case <-held:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer func() {
		close(held)
		listener.Close()
	}()
	clock := clocktest.New(time.Now())
	calls.On(clock)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A resolution that timed out", "before")

	sent := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		sent <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The listener never answered the lookup.", "target": "session:s1", "delivery": "steer",
		}, "alice")
	}()
	created := apitest.AnswerWhileCallsAreHeld(t, clock, &calls, sent)
	if created.Code != http.StatusCreated {
		t.Fatalf("create targeted message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	relayOutOfItsRetriesOn(t, database, clock, &calls, message.ID)
	settled := testserver.SettledMessageDeliveryOn(t, database, message.ID, 1, clock, &calls)
	if settled.State != "failed" {
		t.Fatalf("attempt = %#v, want it recorded failed", settled)
	}
	failure := ""
	if settled.Error != nil {
		failure = *settled.Error
	}
	if strings.Contains(failure, "may already have been delivered") {
		t.Fatalf("resolution-timeout error = %q, but nothing was sent", failure)
	}
	if failure == "" {
		t.Fatalf("resolution-timeout attempt recorded no error at all")
	}
}

// A mention whose send landed and then missed the listener client's window is recorded failed. Every
// try of that attempt goes under its one key, so the stream recognises each repeat, and the Retry's
// attempt has a key of its own and is a fresh delivery. The listener client's window, and the
// take-over's tries, run on the server's clock, a fake the test moves through each held call's window
// (settledCommentDeliveriesOn), so no answer the stand-in gives in time is cut by a window a loaded
// machine ran out. The mention's first send's window ends CallWindow past its start on that clock,
// past the test server's take-over window (testTakeoverWindow), so the take-over makes no second try
// under the same key and the attempt is recorded failed at once
// (TestAListenerTakeOverIsWaitedOutAndARefusalSettlesAtOnce covers the same-key tries).
func TestARetryOfAMentionWhoseReceiptWasMissedIsDeliveredAgain(t *testing.T) {
	t.Parallel()
	var calls apitest.ListenerCalls
	var listenerState struct {
		sync.Mutex
		keys      []string
		delivered map[string]struct{}
		answering bool
	}
	listenerState.delivered = map[string]struct{}{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	clock := clocktest.New(time.Now())
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			listenerState.Lock()
			listenerState.keys = append(listenerState.keys, request.IdempotencyKey)
			missing := !listenerState.answering
			key := request.IdempotencyKey + "@" + request.TargetSession
			_, held := listenerState.delivered[key]
			listenerState.delivered[key] = struct{}{}
			listenerState.Unlock()
			if missing {
				done := calls.Holding()
				<-r.Context().Done()
				done()
				return
			}
			if held {
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope-2","recipient":"s1","duplicate":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	calls.On(clock)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention that landed then timed out", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The mention landed; the answer did not.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	deliveries := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(deliveries) != 1 || deliveries[0].State != "failed" {
		t.Fatalf("first attempt = %#v, want it recorded failed once every try missed its receipt", deliveries)
	}
	listenerState.Lock()
	listenerState.answering = true
	listenerState.Unlock()

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the failed mention: status=%d body=%s", retry.Code, retry.Body.String())
	}

	listenerState.Lock()
	keys := append([]string(nil), listenerState.keys...)
	delivered := len(listenerState.delivered)
	listenerState.Unlock()
	original := comment.ID + ":session:s1:steer"
	if len(keys) < 2 || keys[len(keys)-1] != original+":2" ||
		slices.ContainsFunc(keys[:len(keys)-1], func(key string) bool { return key != original }) {
		t.Fatalf("mention send keys = %#v, want every send of attempt 1 under %q and the Retry's under that and its number", keys, original)
	}
	if delivered != 2 {
		t.Fatalf("the listener delivered %d distinct keys %#v, want the first attempt and the Retry", delivered, keys)
	}

	var state string
	var duplicate bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state, duplicate from comment_deliveries
		where comment_id = $1 and target = 'session:s1' order by attempt desc limit 1
	`, comment.ID).Scan(&state, &duplicate); err != nil {
		t.Fatalf("read the retried mention attempt: %v", err)
	}
	if state != "sent" || duplicate {
		t.Fatalf("retried mention attempt = %s/duplicate=%v, want sent and no duplicate", state, duplicate)
	}
}

func answeredMention(t *testing.T) (http.Handler, *store.Store, string, func(path, key string) *httptest.ResponseRecorder) {
	t.Helper()
	listener, _ := apitest.ClosedIssueListener(t)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An answer sent again", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("the mention's attempts = %#v, want attempt 1 sent", settled)
	}
	return handler, database, comment.ID, func(path, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedSessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "target": "session:s1", "body": "Looked.",
		}, key)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerOnACommentSentAgainToItsNewRouteUnderAKeyOfItsOwnIsStoredOnce(t *testing.T) {
	t.Parallel()
	handler, _, comment, answer := answeredMention(t)
	const key = "5f0c1c1e-7f0b-4d0e-9a51-0b1c2d3e4f50"
	first := answer("/api/v1/comments/"+comment+"/reply", key)
	if first.Code != http.StatusCreated {
		t.Fatalf("the answer at its old route: status=%d body=%s, want 201", first.Code, first.Body.String())
	}
	stored := apitest.DecodeBody[model.Comment](t, first).ID

	again := "/api/v2/comments/" + comment + "/replies"
	if same := answer(again, key); same.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, same) != "KEY_REUSED" {
		t.Fatalf("the answer at its new route under the old route's key: status=%d body=%s, want 422 KEY_REUSED", same.Code, same.Body.String())
	}
	for range 2 {
		response := answer(again, key+":v2")
		if response.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, response).ID != stored {
			t.Fatalf("the answer at its new route under a key of its own: status=%d body=%s, want 200 and reply %s", response.Code, response.Body.String(), stored)
		}
	}
	if thread := apitest.ReadCommentThread(t, handler, comment); len(thread.Replies) != 1 || thread.Replies[0].ID != stored {
		t.Fatalf("the comment's replies = %+v, want the one stored reply %s", thread.Replies, stored)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerRefusedForItsQueryKeyUsesUpNoIdempotencyKey(t *testing.T) {
	t.Parallel()
	handler, database, comment, answer := answeredMention(t)
	const key = "5f0c1c1e-7f0b-4d0e-9a51-0b1c2d3e4f50"
	path := "/api/v2/comments/" + comment + "/replies"
	if refused := answer(path+"?no_such_key=true", key); refused.Code != http.StatusBadRequest || apitest.ResponseCode(t, refused) != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("the answer with an unknown query key: status=%d body=%s, want 400 QUERY_KEY_UNKNOWN", refused.Code, refused.Body.String())
	}
	if held := apitest.CountRows(t, database, "select count(*) from request_keys where idempotency_key = $1", key); held != 0 {
		t.Fatalf("the refused answer holds its Idempotency-Key in %d rows, want none", held)
	}
	if thread := apitest.ReadCommentThread(t, handler, comment); len(thread.Replies) != 0 {
		t.Fatalf("the refused answer left the replies %+v, want none", thread.Replies)
	}
	if taken := answer(path, key); taken.Code != http.StatusCreated {
		t.Fatalf("the same answer without the unknown key: status=%d body=%s, want 201", taken.Code, taken.Body.String())
	}
}
