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

// resumeListener is an Envoy whose session s1 holds the role reviewer.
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

func strandStoredAttempt(t *testing.T, database *store.Store, table, column, id, claimed, created string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update `+table+`
		set state = 'pending', envelope_id = null, error = null, duplicate = false,
		    claimed_at = now() - `+claimed+`::interval, created_at = now() - `+created+`::interval
		where `+column+` = $1 and attempt = 1
	`, id); err != nil {
		t.Fatalf("strand attempt 1 of %s %s: %v", table, id, err)
	}
}

// The urgency a targeted message was sent with lives on its attempt row
// (message_deliveries.urgency, migration 0158), and the send that takes the attempt reads it
// from there. The relay therefore carries no urgency of its own - it is handed the intent and
// the attempt's number and nothing else - and a stranded urgent message it takes still reaches
// its session as urgent, not as a plain steer. The delivery sweep sends nothing at all now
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
	strandStoredAttempt(t, database, "message_deliveries", "message_id", stranded.ID, "'2 minutes'", "'2 minutes'")
	listener.forget()

	testserver.RelaySeededIntents(t, served, database, stranded.ID)

	want := apitest.ResumeSend{Key: stranded.ID + ":steer", Target: "s1", Urgency: "high"}
	if sends := listener.Answered(); len(sends) != 1 || sends[0] != want {
		t.Fatalf("the relay sent %#v, want exactly %#v: the urgency the attempt recorded", sends, want)
	}
	if states := apitest.AttemptStates(t, database, "message_deliveries", "message_id", stranded.ID); !slices.Equal(states, []string{"1:sent"}) {
		t.Fatalf("attempts = %v, want attempt 1 alone, sent", states)
	}
}

// A person's Retry in the same mode, once the claim on a stranded attempt has lapsed, resumes that
// attempt under its own number and key - the send the delivery sweep would have made - so it must
// carry the urgency the attempt recorded, as the sweep's does. A Retry that opens an attempt of
// its own instead - in another mode, or beside a sender still holding the stranded one - is a new
// send of the person's, which asked for no urgency.
func TestARetryCarriesTheUrgencyOfTheAttemptItResumesAndNoneOnANewAttempt(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Urgent retries", "before")
	urgent := func(body string) model.Message {
		t.Helper()
		return apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
			"body": body, "target": "session:s1", "delivery": "steer", "urgency": "high",
		}, "alice")
	}
	for _, test := range []struct {
		name, claimed, delivery string
		wantAttempt             int
		wantSend                func(model.Message) apitest.ResumeSend
	}{
		{
			name: "a same-mode Retry of a lapsed attempt resumes it", claimed: "'2 minutes'", delivery: "steer",
			wantAttempt: 1,
			wantSend: func(m model.Message) apitest.ResumeSend {
				return apitest.ResumeSend{Key: m.ID + ":steer", Target: "s1", Urgency: "high"}
			},
		},
		{
			name: "a Retry in another mode opens a new attempt", claimed: "'2 minutes'", delivery: "btw",
			wantAttempt: 2,
			wantSend: func(m model.Message) apitest.ResumeSend {
				return apitest.ResumeSend{Key: m.ID + ":btw", Target: "s1"}
			},
		},
		{
			name: "a Retry beside a live claim opens a new attempt", claimed: "'0 seconds'", delivery: "steer",
			wantAttempt: 2,
			wantSend: func(m model.Message) apitest.ResumeSend {
				return apitest.ResumeSend{Key: m.ID + ":steer", Target: "s1"}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := urgent(test.name)
			testserver.AwaitIntentsSettled(t, database, message.ID)
			strandStoredAttempt(t, database, "message_deliveries", "message_id", message.ID, test.claimed, "'2 minutes'")
			apitest.StrandIntentsForARetry(t, database, message.ID)
			listener.forget()

			retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": test.delivery}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
			}
			apitest.WakeTheRelay(t, database)
			if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != test.wantAttempt {
				t.Fatalf("retry = attempt %d, want attempt %d", attempt.Attempt, test.wantAttempt)
			}
			if state := testserver.AwaitAttemptSettled(t, database, message.ID, "", test.wantAttempt); state != "sent" {
				t.Fatalf("retry = attempt %d %s, want attempt %d sent", test.wantAttempt, state, test.wantAttempt)
			}
			if test.wantAttempt == 2 && testserver.ReadMessageDelivery(t, database, message.ID, 2).Duplicate {
				t.Fatal("attempt 2 is marked duplicate, want a send of its own")
			}
			want := test.wantSend(message)
			if sends := listener.Answered(); len(sends) != 1 || sends[0] != want {
				t.Fatalf("retry sent %#v, want exactly %#v", sends, want)
			}
		})
	}
}
