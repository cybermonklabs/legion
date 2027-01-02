//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type resumeListener struct {
	*envoytest.Envoy
	forgotten int
}

func startResumeListener(t *testing.T) *resumeListener {
	t.Helper()
	session := envoytest.Live("s1", "planner", "btw", "aside", "steer")
	session.Roles = []string{"reviewer"}
	listener := &resumeListener{Envoy: envoytest.New(t, session)}
	listener.Hold("reviewer", "s1")
	return listener
}

func (l *resumeListener) Answered() []apitest.ResumeSend {
	sends := []apitest.ResumeSend{}
	for _, send := range l.Sends()[l.forgotten:] {
		sends = append(sends, apitest.ResumeSend{Key: send.Key, Target: send.Session, Urgency: send.Urgency})
	}
	return sends
}

func (l *resumeListener) forget() { l.forgotten = len(l.Sends()) }

func strandStoredAttempt(t *testing.T, database *store.Store, id, claimed, created string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, duplicate = false,
		    claimed_at = now() - `+claimed+`::interval, created_at = now() - `+created+`::interval
		where comment_id = $1 and attempt = 1
	`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("strand attempt 1 of %s: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// The urgency a targeted message was sent with lives on its attempt row
// (comment_deliveries.urgency), and the send that takes the attempt reads it from there. The
// relay therefore carries no urgency of its own - it is handed the intent and the attempt's
// number and nothing else - and a stranded urgent message it takes still reaches its session as
// urgent, not as a plain steer. The delivery sweep sends nothing at all now
// (settleOwedDeliveries): the attempts that can be sent are the relay's (dispatch://INFRA-7343,
// W6), so what this row drives is that relay.
func TestTheRelaySendsAStrandedAttemptWithTheUrgencyItRecorded(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stranded and urgent", "before")
	stranded := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Stranded, and urgent", "target": "session:s1", "delivery": "steer", "urgency": "high",
	}, "alice")
	strandStoredAttempt(t, database, stranded.ID, "'2 minutes'", "'2 minutes'")
	listener.forget()

	testserver.RelaySeededIntents(t, served, database, stranded.ID)

	want := apitest.ResumeSend{Key: model.CommentMentionIdempotencyKey(stranded.ID, "session:s1", "steer", 1), Target: "s1", Urgency: "high"}
	if sends := listener.Answered(); len(sends) != 1 || sends[0] != want {
		t.Fatalf("the relay sent %#v, want exactly %#v: the urgency the attempt recorded", sends, want)
	}
	if states := apitest.AttemptStates(t, database, stranded.ID); !slices.Equal(states, []string{"1:sent"}) {
		t.Fatalf("attempts = %v, want attempt 1 alone, sent", states)
	}
}

// A person's Retry is a new send of the person's, which asked for no urgency, whatever urgency the
// attempt before it recorded and whether or not that one still waits.
func TestARetryOfAnUrgentAttemptCarriesNoUrgency(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.server.URL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Urgent retries", "before")
	urgent := func(body string) model.Message {
		t.Helper()
		return apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": body, "target": "session:s1", "delivery": "steer", "urgency": "high",
		}, "alice")
	}
	for _, test := range []struct{ name, claimed, delivery string }{
		{name: "a Retry over an attempt whose claim lapsed", claimed: "'2 minutes'", delivery: "steer"},
		{name: "a Retry in another mode", claimed: "'2 minutes'", delivery: "btw"},
		{name: "a Retry beside a live claim", claimed: "'0 seconds'", delivery: "steer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := urgent(test.name)
			testserver.AwaitIntentsSettled(t, database, message.ID)
			strandStoredAttempt(t, database, message.ID, test.claimed, "'2 minutes'")
			apitest.StrandIntentsForARetry(t, database, message.ID)
			listener.forget()

			retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": test.delivery}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
			}
			apitest.WakeTheRelay(t, database)
			if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 {
				t.Fatalf("retry = attempt %d, want attempt 2", attempt.Attempt)
			}
			if state := testserver.AwaitAttemptSettled(t, database, message.ID, "", 2); state != "sent" {
				t.Fatalf("retry = attempt 2 %s, want it sent", state)
			}
			if testserver.ReadMessageDelivery(t, database, message.ID, 2).Duplicate {
				t.Fatal("attempt 2 is marked duplicate, want a send of its own")
			}
			want := apitest.ResumeSend{Key: model.CommentMentionIdempotencyKey(message.ID, "session:s1", "steer", 2), Target: "s1"}
			if sends := listener.Answered(); len(sends) != 1 || sends[0] != want {
				t.Fatalf("retry sent %#v, want exactly %#v", sends, want)
			}
		})
	}
}
