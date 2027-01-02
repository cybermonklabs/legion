//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A timeout resolving the target sent nothing, so its
// text must not tell a human the message may already have been delivered; only the send half
// carries that promise. deliveryErrorText is shared between the two, which is why this is its
// own test rather than a line in the one above. The lookup's window runs on the server's clock,
// which the test moves to the window's end once the stand-in holds the lookup. The relay is what
// makes that lookup, after the write, and tries it again until the day it gives a transport
// failure runs out, so the attempt is read once the test has run those tries out
// (relayOutOfItsRetriesOn).
func TestResolutionTimeoutDoesNotClaimTheMessageMayHaveLanded(t *testing.T) {
	t.Parallel()
	var calls apitest.ListenerCalls
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	listener.Around(calls.Took)
	listener.Before(func(ctx context.Context, call envoytest.Call) error {
		if !call.LooksUp("s1") {
			return nil
		}
		defer calls.Holding()()
		<-ctx.Done()
		return ctx.Err()
	})
	clock := clocktest.New(time.Now())
	calls.On(clock)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A resolution that timed out", "before")

	sent := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		sent <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Envoy never answered the lookup.", "target": "session:s1", "delivery": "steer",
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

// A mention whose send landed and then missed the window of its receipt is recorded failed. Every
// try of that attempt goes under its one key, so the stream recognises each repeat, and the Retry's
// attempt has a key of its own and is a fresh delivery. The window of a send, and the
// take-over's tries, run on the server's clock, a fake the test moves through each held call's window
// (settledCommentDeliveriesOn), so no answer the stand-in gives in time is cut by a window a loaded
// machine ran out. The mention's first send's window ends CallWindow past its start on that clock,
// past the test server's take-over window (testTakeoverWindow), so the take-over makes no second try
// under the same key and the attempt is recorded failed at once
// (TestAListenerTakeOverIsWaitedOutAndARefusalSettlesAtOnce covers the same-key tries).
func TestARetryOfAMentionWhoseReceiptWasMissedIsDeliveredAgain(t *testing.T) {
	t.Parallel()
	var calls apitest.ListenerCalls
	var answering atomic.Bool
	clock := clocktest.New(time.Now())
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
	listener.Around(calls.Took)
	listener.Landed(func(ctx context.Context, _ envoytest.Send) error {
		if answering.Load() {
			return nil
		}
		defer calls.Holding()()
		<-ctx.Done()
		return ctx.Err()
	})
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
	answering.Store(true)

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the failed mention: status=%d body=%s", retry.Code, retry.Body.String())
	}

	var keys []string
	delivered := 0
	for _, send := range listener.Sends() {
		keys = append(keys, send.Key)
		if !send.Duplicate {
			delivered++
		}
	}
	original := comment.ID + ":session:s1:steer"
	if len(keys) < 2 || keys[len(keys)-1] != original+":2" ||
		slices.ContainsFunc(keys[:len(keys)-1], func(key string) bool { return key != original }) {
		t.Fatalf("mention send keys = %#v, want every send of attempt 1 under %q and the Retry's under that and its number", keys, original)
	}
	if delivered != 2 {
		t.Fatalf("Envoy delivered %d distinct keys %#v, want the first attempt and the Retry", delivered, keys)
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
