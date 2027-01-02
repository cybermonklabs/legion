//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stream refusal settles the comment's delivery at its first try, as the listener's own answer,
// rather than as a take-over or an outage that the relay sends through again.
func TestACommentDeliveryTheStreamRefusesIsRecordedAsTheListenersRefusal(t *testing.T) {
	t.Parallel()
	const refusal = "envoy: the message bus stream refused the message, and refuses it however often it is sent: nats: invalid operation on sealed stream"
	lookup, _ := apitest.NewMentionListener(t)
	var sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			sends.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"stream_refused","error":"` + refusal + `"}`))
			return
		}
		lookup.Config.Handler.ServeHTTP(w, r)
	}))
	defer listener.Close()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(), Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A stream refuses a comment", "before")
	post := func(body string) string {
		return apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
		})).ID
	}
	comment := post("This comment cannot be stored.")
	tried := testwait.Until(t, "the relay's first try of the refused comment", func() ([]model.DeliveryIntent, bool) {
		intents := testserver.IntentsOf(t, database, comment)
		return intents, len(intents) == 1 && (intents[0].LastError != nil || intents[0].State != model.IntentPending)
	})
	if intent := tried[0]; intent.State != model.IntentFailed {
		t.Fatalf("the stream-refused intent = %+v, want it settled failed at its first try", intent)
	}
	attempts := testserver.SettledCommentDeliveries(t, database, comment)
	if len(attempts) != 1 {
		t.Fatalf("the refused comment has %d attempts, want one: %+v", len(attempts), attempts)
	}
	attempt := attempts[0]
	if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != refusal || attempt.EnvelopeID != nil {
		t.Fatalf("the stream-refused attempt = %+v (error %v), want failed with exactly the listener's refusal %q and no envelope", attempt, attempt.Error, refusal)
	}

	ageAttempts(t, database, comment)
	apitest.WakeTheRelay(t, database)
	testserver.SettledCommentDeliveries(t, database, post("The next comment to the same session."))
	if got := sends.Load(); got != 2 {
		t.Fatalf("the listener received %d sends, want the refused comment's one try and the next comment's, with no resend", got)
	}
	if after := testserver.SettledCommentDeliveries(t, database, comment); len(after) != 1 || after[0].State != "failed" {
		t.Fatalf("attempts after the relay's next pass = %+v, want the original failed attempt alone", after)
	}
}
