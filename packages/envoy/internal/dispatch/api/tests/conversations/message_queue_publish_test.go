//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func publishedBy(t *testing.T, deps core.Deps) []contracts.Envelope {
	t.Helper()
	recorder, ok := deps.AgentPublisher.(*conversations.AgentPublishRecorder)
	if !ok {
		t.Fatalf("the test server publishes through %T, not a recorder", deps.AgentPublisher)
	}
	return recorder.Published()
}

func assertQueuedEnvelope(
	t *testing.T, envelope contracts.Envelope, session string, message model.Message, attempt int, mode string,
) {
	t.Helper()
	wantKey := contracts.AgentSendDedupeKey(session, message.ID+":"+mode)
	if envelope.Topic != contracts.LegacyAgentSubject(session) || envelope.DedupeKey != wantKey || envelope.Source != "dispatch" {
		t.Fatalf("queued envelope on %q under %q from %q, want %q under %q from dispatch",
			envelope.Topic, envelope.DedupeKey, envelope.Source, contracts.LegacyAgentSubject(session), wantKey)
	}
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	if frame.Event.Type != "message.created" || frame.Event.Payload.ID != message.ID ||
		frame.Delivery.Attempt != attempt || frame.Delivery.Mode != mode {
		t.Fatalf("queued frame = %s, want message %s's attempt %d in %s", envelope.Payload, message.ID, attempt, mode)
	}
}

// A person's direct message to a session the listener's registry answers 404 for, and its
// known-session store does not hold either, is queued: Dispatch makes no send, publishes the
// message on the session's own subject once, and records the attempt queued with that envelope,
// in its row and in the receipt the conversation renders.
func TestATargetedMessageToASessionNoStoreHoldsIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})

	created := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Anyone there?\nThe deploy waits on you.", "delivery": "steer",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if settled := testserver.QueuedAttempt(t, database, message.ID); settled.State != "queued" ||
		settled.Error != nil || settled.SessionID != "ghost" {
		t.Fatalf("the settled attempt = %#v, want one queued attempt pinned to ghost", settled)
	}
	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("Dispatch published %d envelopes, want exactly one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if published[0].PayloadSummary != "Anyone there?" || published[0].ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q, want the message's first line and optional",
			published[0].PayloadSummary, published[0].ExpectsReply)
	}
	attempts := testserver.MessageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != "queued" || attempts[0].Duplicate ||
		attempts[0].EnvelopeID == nil || *attempts[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the stored attempts = %#v, want one queued attempt naming the envelope %s", attempts, published[0].EventID)
	}
	if sends := listener.SentTo("ghost"); len(sends) != 0 {
		t.Fatalf("the listener took %d sends for a session it does not know, want none", len(sends))
	}
	if receipts := apitest.MessageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 1 ||
		receipts[0].State != "queued" {
		t.Fatalf("the delivery receipts = %#v, want one carrying queued", receipts)
	}
}

// A message the exiting process's relay could not queue before the exit deadline is left pending
// with its delivery intent, and the next process's relay queues it under the same key: one
// publish, the attempt queued with its envelope, and one receipt.
func TestASuccessorsRelayQueuesAMessageTheExitingProcessLeftPending(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, deps, exiting := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow,
	})
	core.NatsExitWaitArmForTest(api.ServerNatsExitForTest(exiting), time.Now().Add(-time.Second))

	response := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice")
	message := requireCreatedMessage(t, response)
	if err := testserver.RelayOnce(t, exiting, database, message.ID); !errors.Is(err, conversations.ErrQueuedPublishNotStartedAtExitForTest) {
		t.Fatalf("the exiting process's relay answered %v, want the exit cutoff %v", err, conversations.ErrQueuedPublishNotStartedAtExitForTest)
	}
	if got := testserver.MessageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStatePending || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].EnvelopeID != nil {
		t.Fatalf("the try at the cutoff left %#v, want pending attempt 1 pinned to ghost with no envelope or error", got)
	}
	requireIntentPendingAndClaimed(t, database, message.ID)
	if got := apitest.MessageDeliveryReceiptRows(t, database, message.ID); len(got) != 0 {
		t.Fatalf("receipts at the cutoff = %#v, want none", got)
	}
	if got := publishedBy(t, deps); len(got) != 0 {
		t.Fatalf("the publish started after the cutoff: %#v", got)
	}

	ctx := t.Context()
	successor := api.RegisterForTest(http.NewServeMux(), ctx, deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, successor) })
	if err := testserver.RelayOnce(t, successor, database, message.ID); err != nil {
		t.Fatalf("the successor's relay of the attempt the exiting process left: %v", err)
	}

	published := publishedBy(t, deps)
	if len(published) != 1 {
		t.Fatalf("the successor published %d envelopes, want one", len(published))
	}
	assertQueuedEnvelope(t, published[0], "ghost", message, 1, "steer")
	if got := published[0]; got.PayloadSummary != message.Body || got.ExpectsReply != contracts.ExpectsReplyOptional {
		t.Fatalf("queued envelope summary %q, expects_reply %q; want %q and optional", got.PayloadSummary, got.ExpectsReply, message.Body)
	}
	if got := testserver.MessageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStateQueued || got[0].SessionID != "ghost" || got[0].Error != nil ||
		got[0].Duplicate || got[0].EnvelopeID == nil || *got[0].EnvelopeID != published[0].EventID {
		t.Fatalf("the successor's relay stored %#v, want attempt 1 queued for ghost with envelope %s", got, published[0].EventID)
	}
	if got := apitest.MessageDeliveryReceiptRows(t, database, message.ID); len(got) != 1 ||
		got[0].Attempt != 1 || got[0].State != model.DeliveryStateQueued {
		t.Fatalf("receipts after the successor's relay = %#v, want one for attempt 1 queued", got)
	}
}

// A send the registry let through and the listener answered 404 is the same fact as the registry's
// own 404, so it is queued too, as the very envelope the listener's route would have stored had
// it held the record, and a repeat under the same key is the duplicate the stream reports rather
// than a second copy. A publish that is refused queues nothing: the attempt fails with the publish's
// own error after the listener's, so the person can retry it.
func TestATargetedMessageWhoseSendFindsNoLiveSessionIsQueuedByDispatch(t *testing.T) {
	t.Parallel()
	t.Run("queued as the envelope the send would have stored", func(t *testing.T) {
		listener, sends := sendFindsNoSessionListener(t)
		handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true})
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A send that finds no session", "before")

		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Can this ship?\nThe canary is green.", "target": "session:s1", "delivery": "btw", "urgency": "high",
		}, "alice")
		message := requireCreatedMessage(t, created)
		attempt := testserver.QueuedAttempt(t, database, message.ID)
		if attempt.State != "queued" || attempt.Error != nil || attempt.SessionID != "s1" {
			t.Fatalf("delivery whose send was answered 404 = %#v, want it queued for s1 with no error", attempt)
		}
		published := publishedBy(t, deps)
		asked := sends()
		if len(published) != 1 || len(asked) == 0 {
			t.Fatalf("published %d envelopes after %d sends, want one after the sends the listener refused",
				len(published), len(asked))
		}
		assertQueuedEnvelope(t, published[0], "s1", message, 1, "btw")
		if want := asked[len(asked)-1].storedBy(t, published[0]); !reflect.DeepEqual(published[0], want) {
			t.Fatalf("queued envelope = %#v, want the one the listener stores for Dispatch's own send %#v", published[0], want)
		}
		if attempt.EnvelopeID == nil || *attempt.EnvelopeID != published[0].EventID || attempt.Duplicate {
			t.Fatalf("queued attempt names envelope %v (duplicate %v), want the published envelope %s",
				attempt.EnvelopeID, attempt.Duplicate, published[0].EventID)
		}

		retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/messages/"+message.ID+"/deliveries",
			map[string]any{"delivery": "btw"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("same-mode retry: status=%d body=%s", retry.Code, retry.Body.String())
		}
		if repeated := apitest.DecodeBody[model.MessageDelivery](t, retry); repeated.Attempt != 2 {
			t.Fatalf("same-mode retry = %#v, want its own attempt 2", repeated)
		}
		testserver.RelayOutOfItsRetries(t, database, message.ID)
		repeated := testserver.SettledMessageDelivery(t, database, message.ID, 2)
		if repeated.State != "queued" || !repeated.Duplicate || repeated.EnvelopeID != nil {
			t.Fatalf("same-mode retry = %#v, want attempt 2 queued as a duplicate naming no envelope", repeated)
		}
		if got := len(publishedBy(t, deps)); got != 1 {
			t.Fatalf("the recorder holds %d envelopes after a repeat, want the one", got)
		}
	})

	t.Run("a publish that is refused settles failed with both reasons", func(t *testing.T) {
		listener, _ := sendFindsNoSessionListener(t)
		refusal := &envoybustest.MessageTooLargeError{Size: 2 << 20, MaxPayload: 1 << 20}
		handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{
			EnvoyURL: listener.URL, AgentPublisher: failingAgentPublisher{err: refusal}, Relay: true,
		})
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A queue that fails", "before")

		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Can this ship?", "target": "session:s1", "delivery": "steer",
		}, "alice")
		message := requireCreatedMessage(t, created)
		attempt := testserver.QueuedAttempt(t, database, message.ID)
		if attempt.State != "failed" || attempt.Error == nil ||
			!strings.HasPrefix(*attempt.Error, "no live session s1") ||
			!strings.Contains(*attempt.Error, refusal.Error()) || attempt.EnvelopeID != nil {
			t.Fatalf("delivery whose publish was refused = %#v, want it failed naming no live session and the publish's error", attempt)
		}
	})
}

func TestAQueuedCopyWithNoAnswerAndTheListenersLaterSendAreStoredOnce(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	subject := contracts.LegacyAgentSubject("ghost")
	stored := func() (copies uint64, last *natsgo.RawStreamMsg) {
		t.Helper()
		info, err := js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if last, err = js.GetLastMsg(testnatsstream.NotificationsStream, subject); err != nil {
			t.Fatalf("read the newest copy on %s: %v", subject, err)
		}
		return info.State.Subjects[subject], last
	}

	var live atomic.Bool
	var publishes, sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case live.Load() && r.Method == http.MethodGet && r.URL.Path == "/v1/registry/ghost":
			_, _ = w.Write([]byte(`{"session_id":"ghost","title":"planner","capabilities":["aside","btw","steer"]}`))
		case live.Load() && r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			var sent struct {
				listenerSendBody
				DirectSend listenerwire.DirectSend `json:"direct_send"`
			}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			item, err := sent.envelope()
			if err != nil {
				t.Error(err)
			}
			ack, err := client.PublishEnrolledDirectSend(r.Context(), item.Topic, item, envoybustest.StoredMsgID(item), sent.DirectSend, "epoch")
			if err != nil {
				t.Errorf("store the listener's send: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": item.EventID, "recipient": "ghost", "duplicate": ack.Duplicate})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session ghost","state":"gone"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow,
		AgentPublisher: agentPublisherFunc(func(ctx context.Context, envelope contracts.Envelope) (bool, error) {
			publishes.Add(1)
			if _, err := client.PublishReportingDuplicateWithin(ctx, envelope); err != nil {
				t.Errorf("store Dispatch's own copy: %v", err)
			}
			return false, envoybustest.ErrUnacknowledged
		}),
	})
	message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "ghost", map[string]any{"body": "Anyone there?", "delivery": "steer"}, "alice"))

	if err := testserver.RelayOnce(t, served, database, message.ID); err != nil {
		t.Fatalf("the try whose publish got no answer: %v", err)
	}
	copies, first := stored()
	if attempt := testserver.ReadMessageDelivery(t, database, message.ID, 1); copies != 1 || attempt.State != model.DeliveryStatePending {
		t.Fatalf("after the publish with no answer the stream holds %d copies and the attempt is %#v, want one copy and the attempt pending", copies, attempt)
	}
	live.Store(true)
	if err := testserver.RelayOnce(t, served, database, message.ID); err != nil {
		t.Fatalf("the try that finds the session live: %v", err)
	}
	if copies, last := stored(); copies != 1 || last.Sequence != first.Sequence {
		t.Fatalf("the stream holds %d copies on %s, stored under %q and %q; want the message once", copies, subject,
			first.Header.Get(natsgo.MsgIdHdr), last.Header.Get(natsgo.MsgIdHdr))
	}
	if publishes.Load() != 1 || sends.Load() != 1 {
		t.Fatalf("the relay made %d publishes and %d sends, want one of each", publishes.Load(), sends.Load())
	}
	if attempt := testserver.ReadMessageDelivery(t, database, message.ID, 1); attempt.State != model.DeliveryStateSent || !attempt.Duplicate || attempt.Error != nil {
		t.Fatalf("the attempt the listener's send settled = %#v, want it sent as the duplicate of the first copy", attempt)
	}
}

// Dispatch queues a message only on the subject of the session its target names. A listener that
// answers the read of s1 with another session's record puts that session on the attempt, whether
// the record reads gone or the send to it then finds none; queued, the message would go onto that
// other session's subject. So it is not queued, and the attempt settles failed with the answer.
func TestATargetedMessageWhoseAttemptNamesAnotherSessionIsNotQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		registry string
	}{
		{name: "the read answers another session gone",
			registry: `{"session_id":"s2","title":"planner","state":"gone","capabilities":["aside","btw","steer"]}`},
		{name: "the read answers another session whose send finds none",
			registry: `{"session_id":"s2","title":"planner","capabilities":["aside","btw","steer"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
					_, _ = w.Write([]byte(tc.registry))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s2","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"not found"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})

			created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := testserver.QueuedAttempt(t, database, apitest.DecodeBody[model.Message](t, created).ID)
			if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "no live session s2" {
				t.Fatalf("delivery whose attempt names s2 = %#v, want it failed with the listener's answer", attempt)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %#v for a message to s1, want nothing: the attempt names another session", published)
			}
		})
	}
}

// A sender queues a message only while it still holds the attempt. Here the session answers the
// attempt inside the relay's renew, on the renew's own read of the registry, after the renew
// began and before it takes the claim again, so the renew finds the attempt no longer its own: it
// publishes nothing, since the session already has the message, and the attempt reads as the
// session's answer made it. The server runs production's take-over window, so the relay's second
// try, after its first backoff, is where the renew begins.
func TestATargetedMessageAnsweredBetweenItsTriesIsNotQueued(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	var database *store.Store
	var mu sync.Mutex
	var reads int
	var replied *httptest.ResponseRecorder
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/s1" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if reads++; reads == 2 {
			var messageID string
			if err := database.Pool.QueryRow(context.Background(), `
				select message_id::text from message_deliveries where session_id = 's1' and state = 'pending'
			`).Scan(&messageID); err != nil {
				t.Errorf("read the attempt the session was handed: %v", err)
			} else {
				replied = apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+messageID+"/replies", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Already on it.",
				})
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
	}))
	testcleanup.Add(t, listener.Close)
	var deps core.Deps
	handler, database, deps = testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})

	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	settled := testserver.SettledMessageDelivery(t, database, apitest.DecodeBody[model.Message](t, created).ID, 1)
	mu.Lock()
	reply := replied
	mu.Unlock()
	if reply == nil || reply.Code != http.StatusCreated {
		t.Fatalf("the session's answer between the tries = %v, want it posted", reply)
	}
	if settled.State != "sent" || settled.ReplyID == nil {
		t.Fatalf("delivery the session answered between its tries = %#v, want it sent with the answer", settled)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for an attempt its session already answered, want none", len(published))
	}
}

// A sender re-checks its claim immediately before it queues, as it does before each try. Here the
// message's author deletes it while its one try waits on the listener, whose send then answers
// that it holds no live session for s1. The delete settled the attempt meanwhile, so the sender
// publishes nothing - a copy queued now would hold the deleted body for s1 to read when it
// registers again - and the attempt reads as the delete left it, with the one receipt the delete
// appended.
func TestATargetedMessageDeletedDuringItsLastTryIsNotQueued(t *testing.T) {
	t.Parallel()
	landed := make(chan string, 1)
	release := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			select {
			case landed <- body.IdempotencyKey:
			default:
			}
			<-release
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clock.Real(), TakeoverWindow: time.Nanosecond, Relay: true,
	})
	answerSend := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, answerSend)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A message deleted during its last try", "before")

	created := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		created <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The text its author withdraws.", "target": "session:s1", "delivery": "btw",
		}, "alice")
	}()
	key := testwait.Receive(t, "the message's send at the listener", landed)
	messageID, _, _ := strings.Cut(key, ":")
	apitest.DeleteIssueMessage(t, handler, messageID, "alice")
	answerSend()

	if answer := testwait.Receive(t, "the message's answer once its held send was answered", created); answer.Code != http.StatusCreated {
		t.Fatalf("the message: status=%d body=%s", answer.Code, answer.Body.String())
	}
	testserver.AwaitIntentsSettled(t, database, messageID)
	var backedOff int
	if err := database.Pool.QueryRow(t.Context(), `
		select attempt_count from delivery_intents where post_kind = 'message' and post_id = $1 and attempt = 1
	`, messageID).Scan(&backedOff); err != nil || backedOff != 0 {
		t.Fatalf("%d tries of the deleted message backed off (%v), want none: its one try is its last", backedOff, err)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a message deleted during its last try, want none: the queued copy "+
			"holds the body the delete withdrew", len(published))
	}
	if attempts := testserver.MessageAttempts(t, database, messageID); len(attempts) != 1 ||
		attempts[0].State != model.DeliveryStateFailed || core.DerefForTest(attempts[0].Error) != endedByThePostsDelete ||
		attempts[0].EnvelopeID != nil {
		t.Fatalf("the stored attempts = %#v, want attempt 1 failed %q as the delete left it", attempts, endedByThePostsDelete)
	}
	if receipts := apitest.MessageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 ||
		receipts[0] != (apitest.DeliveryReceipt{Attempt: 1, State: model.DeliveryStateFailed}) {
		t.Fatalf("the delivery receipts = %#v, want the one failed receipt the delete appended", receipts)
	}
}

// A message to a role keeps its failure when the role's holder is gone: the role names no session
// to queue for, and a session that held the role once is not where a role's message goes. That
// holds when the role read refuses for a holder that is gone, and when it named a holder whose
// send then found no live session.
func TestAMessageToARoleWhoseHolderIsGoneStillFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		waitsOutTakeover bool
		role             func(w http.ResponseWriter)
	}{
		{name: "the role read finds its holder gone", waitsOutTakeover: false, role: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"role legion-planner holder s1 lapsed; claim retained",` +
				`"reason":"holder_lapsed","holder":"s1","holder_state":"gone","claim_released":false}`))
		}},
		{name: "the holder's send finds no live session", waitsOutTakeover: true, role: func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"role":"legion-planner","holder":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/legion-planner":
					tc.role(w)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A role whose holder is gone", "before")

			var created *httptest.ResponseRecorder
			testwait.Returns(t, "the message's answer for a role whose holder is gone", func() {
				created = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{
					"body": "Who is planning?", "target": "role:legion-planner", "delivery": "steer",
				}, "alice")
			})
			message := requireCreatedMessage(t, created)
			attempt := testserver.QueuedAttempt(t, database, message.ID)
			if attempt.State != "failed" || attempt.Error == nil {
				t.Fatalf("delivery to a role whose holder is gone = %#v, want it failed", attempt)
			}
			if published := publishedBy(t, deps); len(published) != 0 {
				t.Fatalf("published %d envelopes for a role's message, want none", len(published))
			}
		})
	}
}

// A model or thinking switch asks for a session running now on every send of it, so it is never
// stored for a session that is not running: one no store of the listener's holds keeps its
// failure, and Dispatch publishes nothing for it.
func TestASwitchToASessionNoStoreHoldsIsNotQueued(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})

	created := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
		"body": "/model claude-opus", "delivery": "steer", "connected_only": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("the switch: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if settled := testserver.QueuedAttempt(t, database, message.ID); settled.State != "failed" || settled.Error == nil ||
		*settled.Error != "no live session ghost" {
		t.Fatalf("the switch's attempt = %#v, want one failed attempt reading \"no live session ghost\"", settled)
	}
	if published := publishedBy(t, deps); len(published) != 0 {
		t.Fatalf("published %d envelopes for a switch, want none", len(published))
	}
}

func TestRelayIntentReportsEachSuccessfulSend(t *testing.T) {
	t.Parallel()
	t.Run("direct session send emits once at HTTP return and preserves OnAnswered", func(t *testing.T) {
		t.Parallel()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
				_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
			case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		testcleanup.Add(t, listener.Close)
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})

		created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Direct send", "delivery": "steer"}, "alice")
		message := requireCreatedMessage(t, created)
		intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
		if err != nil || len(intents) != 1 {
			t.Fatalf("pending intents = %+v (%v), want one", intents, err)
		}

		var observed []string
		answered := 0
		fence := model.Fence{
			OnDelivered: func(destination string) {
				if answered != 0 {
					t.Errorf("OnDelivered fired after OnAnswered")
				}
				observed = append(observed, destination)
			},
			FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
		}
		outcome, err := api.ServerBackgroundForTest(served).RelayIntent(context.Background(), intents[0], nil, fence)
		if err != nil || !outcome.Settled {
			t.Fatalf("RelayIntent = %+v, %v; want settled", outcome, err)
		}
		if answered != 1 {
			t.Fatalf("OnAnswered fired %d times, want 1", answered)
		}
		if len(observed) != 1 || observed[0] != "session" {
			t.Fatalf("reported %q, want one session delivery", observed)
		}

		observed, answered = nil, 0
		if _, err := api.ServerBackgroundForTest(served).RelayIntent(context.Background(), intents[0], nil, fence); err != nil {
			t.Fatalf("repeat RelayIntent on settled intent: %v", err)
		}
		if len(observed) != 0 || answered != 0 {
			t.Fatalf("already-settled intent fired OnDelivered=%+v OnAnswered=%d, want none", observed, answered)
		}
	})

	t.Run("successful send remains observed when settlement fails", func(t *testing.T) {
		t.Parallel()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/registry/s1":
				_, _ = w.Write([]byte(`{"session_id":"s1","capabilities":["aside","btw","steer"]}`))
			case "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		testcleanup.Add(t, listener.Close)
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
		message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Sent before failed settlement", "delivery": "steer"}, "alice"))
		intents, err := testserver.ReadDeliveryIntents(t.Context(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
		if err != nil || len(intents) != 1 {
			t.Fatalf("pending intents = %+v (%v), want one", intents, err)
		}
		refusal := errors.New("settlement refused")
		observations, answered := 0, 0
		_, err = api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intents[0], nil, model.Fence{
			Hold: func(context.Context, pgx.Tx) error { return refusal },
			OnDelivered: func(destination string) {
				observations++
				if destination != "session" {
					t.Errorf("destination = %q, want session", destination)
				}
			},
			FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
		})
		if !errors.Is(err, refusal) || observations != 1 || answered != 1 {
			t.Fatalf("RelayIntent: err=%v observations=%d answered=%d, want settlement refusal and one of each callback", err, observations, answered)
		}
	})

	for _, tc := range []struct {
		name              string
		handoff           bool
		listenerDuplicate bool
		duplicate         bool
		err               error
		noPublisher       bool
		retry             bool
		pastBound         bool
		settleErr         error
		wantCount         int
		wantState         string
		wantFailure       string
	}{
		{name: "unknown-session fresh queue preserves acknowledgement time", wantCount: 1, wantState: model.IntentQueued},
		{name: "unknown-session duplicate queue preserves acknowledgement time", duplicate: true, wantCount: 1, wantState: model.IntentQueued},
		{name: "unknown-session failed queue emits nothing", err: errors.New("nats unavailable"), wantState: model.IntentFailed,
			wantFailure: "no live session ghost; Dispatch could not queue it for the session: nats unavailable"},
		{name: "stopped handoff and fresh secondary queue preserve both acknowledgement times", handoff: true, wantCount: 2, wantState: model.IntentQueued},
		{name: "duplicate stopped handoff and fresh secondary queue preserve both acknowledgement times",
			handoff: true, listenerDuplicate: true, wantCount: 2, wantState: model.IntentQueued},
		{name: "stopped handoff and duplicate secondary queue preserve both acknowledgement times",
			handoff: true, duplicate: true, wantCount: 2, wantState: model.IntentQueued},
		{name: "stopped handoff remains observed when secondary queue fails", handoff: true, err: errors.New("nats unavailable"),
			wantCount: 1, wantState: model.IntentFailed,
			wantFailure: "no live session ghost; Dispatch could not queue it for the session: nats unavailable"},
		{name: "stopped handoff without secondary publisher stays refused and is observed once",
			handoff: true, noPublisher: true, wantCount: 1, wantState: model.IntentFailed, wantFailure: "no live session ghost"},
		{name: "stopped handoff remains observed while application refusal retries",
			handoff: true, retry: true, wantCount: 1, wantState: model.IntentPending, wantFailure: "no live session ghost"},
		{name: "stopped handoff whose secondary queue would come past the bound stays refused and is observed once",
			handoff: true, pastBound: true, wantCount: 1, wantState: model.IntentFailed, wantFailure: "no live session ghost"},
		{name: "both acknowledgements remain observed when settlement fails", handoff: true, settleErr: errors.New("settlement refused"),
			wantCount: 2, wantState: model.IntentPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sends := make(chan listenerwire.SendRequest, 1)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/ghost":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": "no live session ghost", "state": "gone", "handoff": tc.handoff,
					})
				case tc.handoff && r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var sent listenerwire.SendRequest
					if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
						t.Errorf("decode stopped handoff send: %v", err)
					}
					select {
					case sends <- sent:
					default:
						t.Error("the relay sent the handoff more than once")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"event_id": "stored-1", "recipient": "ghost", "recipient_state": "gone",
						"state": "stopped", "duplicate": tc.listenerDuplicate,
					})
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					t.Errorf("unknown-session relay sent %s %s, want only Dispatch's queue publish", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"not found"}`))
				}
			}))
			testcleanup.Add(t, listener.Close)
			answered := 0
			published := make(chan contracts.Envelope, 1)
			publisher := agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
				if answered != 1 {
					t.Errorf("secondary publish started with OnAnswered count %d, want 1", answered)
				}
				select {
				case published <- envelope:
				default:
					t.Error("the relay queued the message more than once")
				}
				return tc.duplicate, tc.err
			})
			window := time.Nanosecond
			if tc.retry {
				window = time.Hour
			}
			options := testserver.TestServerOptions{
				EnvoyURL:         listener.URL,
				TakeoverWindow:   window,
				AgentPublisher:   publisher,
				NoAgentPublisher: tc.noPublisher,
			}
			fake := apitest.NewFixedStartFake()
			if tc.pastBound {
				options.Clock = fake
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)

			created := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{"body": "Queue me", "delivery": "steer"}, "alice")
			message := requireCreatedMessage(t, created)
			intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("pending intents = %+v (%v), want one", intents, err)
			}

			var observed []string
			fence := model.Fence{
				OnDelivered: func(destination string) {
					wantAnswered := 0
					if len(observed) != 0 || !tc.handoff {
						wantAnswered = 1
					}
					if answered != wantAnswered {
						t.Errorf("delivery observation %d fired with OnAnswered count %d, want %d", len(observed)+1, answered, wantAnswered)
					}
					observed = append(observed, destination)
				},
				FenceHooks: model.FenceHooks{OnAnswered: func() {
					answered++
					fake.Set(intents[0].DayEnd().Add(time.Minute))
				}},
			}
			fake.Set(intents[0].DayEnd().Add(-time.Minute))
			if tc.settleErr != nil {
				fence.Hold = func(context.Context, pgx.Tx) error { return tc.settleErr }
			}
			outcome, err := api.ServerBackgroundForTest(served).RelayIntent(context.Background(), intents[0], nil, fence)
			if !errors.Is(err, tc.settleErr) {
				t.Fatalf("RelayIntent = %+v, %v; want error %v", outcome, err, tc.settleErr)
			}
			if tc.settleErr != nil {
				if outcome.Settled || outcome.Retry {
					t.Fatalf("RelayIntent = %+v after failed settlement, want neither settled nor retry recorded", outcome)
				}
			} else if tc.retry {
				if !outcome.Retry || outcome.Settled || outcome.Error != tc.wantFailure {
					t.Fatalf("RelayIntent = %+v, want retry with refusal %q", outcome, tc.wantFailure)
				}
			} else if !outcome.Settled || outcome.Retry || outcome.State != tc.wantState {
				t.Fatalf("RelayIntent = %+v, want settled as %q", outcome, tc.wantState)
			}
			if len(observed) != tc.wantCount || answered != 1 {
				t.Fatalf("OnDelivered=%+v OnAnswered=%d, want %d and 1", observed, answered, tc.wantCount)
			}
			for i, observation := range observed {
				if observation != "session" {
					t.Errorf("delivery %d was reported as %q, want session", i+1, observation)
				}
			}
			if tc.handoff {
				if len(sends) != 1 {
					t.Fatalf("stopped handoff sends = %d, want one", len(sends))
				}
				sent := <-sends
				if sent.TargetSession != "ghost" || sent.Role != "" || sent.IdempotencyKey != intents[0].DedupeID {
					t.Fatalf("stopped handoff send = %+v, want ghost without a role under %q", sent, intents[0].DedupeID)
				}
			} else if len(sends) != 0 {
				t.Fatalf("unknown-session sends = %d, want none", len(sends))
			}
			wantPublishes := 1
			if tc.noPublisher || tc.retry || tc.pastBound {
				wantPublishes = 0
			}
			if len(published) != wantPublishes {
				t.Fatalf("secondary publish calls = %d, want %d", len(published), wantPublishes)
			}
			var queued contracts.Envelope
			if wantPublishes != 0 {
				queued = <-published
				assertQueuedEnvelope(t, queued, "ghost", message, 1, "steer")
			}
			attempt := testserver.ReadMessageDelivery(t, database, message.ID, 1)
			wantAttemptFailure := tc.wantFailure
			if tc.wantState == model.IntentPending {
				wantAttemptFailure = ""
			}
			if attempt.State != tc.wantState || attempt.Duplicate != (tc.duplicate && tc.wantState == model.IntentQueued) ||
				core.DerefForTest(attempt.Error) != wantAttemptFailure {
				t.Fatalf("attempt = %+v, want state %q, duplicate %v, error %q",
					attempt, tc.wantState, tc.duplicate && tc.wantState == model.IntentQueued, wantAttemptFailure)
			}
			if tc.wantState == model.IntentQueued && !tc.duplicate {
				if attempt.EnvelopeID == nil || *attempt.EnvelopeID != queued.EventID {
					t.Fatalf("queued attempt envelope = %v, want secondary publish %q", attempt.EnvelopeID, queued.EventID)
				}
			} else if attempt.EnvelopeID != nil {
				t.Fatalf("attempt envelope = %q, want none for a duplicate, refusal or pending settlement", *attempt.EnvelopeID)
			}
			recorded, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid`, message.ID)
			if err != nil || len(recorded) != 1 || recorded[0].State != tc.wantState ||
				core.DerefForTest(recorded[0].LastError) != tc.wantFailure {
				t.Fatalf("recorded intents = %+v (%v), want one %q with failure %q", recorded, err, tc.wantState, tc.wantFailure)
			}
		})
	}

	t.Run("deleted post and failed listener send emit no delivery observation", func(t *testing.T) {
		t.Parallel()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1" {
				_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"listener boom"}`))
		}))
		testcleanup.Add(t, listener.Close)
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			EnvoyURL:         listener.URL,
			NoAgentPublisher: true,
		})

		failedMsg := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Will fail", "delivery": "steer"}, "alice"))
		deletedMsg := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Will delete", "delivery": "steer"}, "alice"))
		if _, err := database.Pool.Exec(context.Background(), `update messages set deleted_at = now() where id = $1`, deletedMsg.ID); err != nil {
			t.Fatalf("delete message: %v", err)
		}

		for _, tc := range []struct {
			name         string
			messageID    string
			wantAnswered int
		}{
			{name: "listener failure", messageID: failedMsg.ID, wantAnswered: 1},
			{name: "deleted post", messageID: deletedMsg.ID, wantAnswered: 0},
		} {
			intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, tc.messageID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("%s: pending intents = %+v (%v), want one", tc.name, intents, err)
			}
			var observed []string
			answered := 0
			fence := model.Fence{
				OnDelivered: func(destination string) {
					observed = append(observed, destination)
				},
				FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
			}
			if _, err := api.ServerBackgroundForTest(served).RelayIntent(context.Background(), intents[0], nil, fence); err != nil {
				t.Fatalf("%s: RelayIntent: %v", tc.name, err)
			}
			if len(observed) != 0 || answered != tc.wantAnswered {
				t.Fatalf("%s: OnDelivered=%+v OnAnswered=%d, want 0 and %d", tc.name, observed, answered, tc.wantAnswered)
			}
		}
	})
}

func TestAQueuedMessageRefusedForItsSizeIsQueuedWithoutItsPayload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		refusals int
		want     string
	}{
		{name: "the small copy is taken", refusals: 1, want: model.DeliveryStateQueued},
		{name: "the small copy is refused too", refusals: 2, want: model.DeliveryStateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			copies := make(chan contracts.Envelope, 3)
			handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Url,
				AgentPublisher: agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
					copies <- envelope
					if len(copies) <= tc.refusals {
						return false, fmt.Errorf("a queued copy: %w", envoybustest.ErrTooLarge)
					}
					return false, nil
				}),
			})
			message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
				"body": strings.Repeat("a", 2*model.StandInFieldBytes), "delivery": "steer",
			}, "alice"))
			attempt := testserver.QueuedAttempt(t, database, message.ID)
			if attempt.State != tc.want {
				t.Fatalf("the attempt settled %#v, want %s", attempt, tc.want)
			}
			if len(copies) != 2 {
				t.Fatalf("Dispatch published %d copies, want the whole one and the small one", len(copies))
			}
			whole, small := <-copies, <-copies
			assertQueuedEnvelope(t, whole, "ghost", message, 1, "steer")
			assertQueuedEnvelope(t, small, "ghost", message, 1, "steer")
			want := whole
			want.Payload = model.StandInFrame(whole.Payload)
			if !reflect.DeepEqual(small, want) || small.Payload == whole.Payload {
				t.Fatalf("the second copy is %#v, want the first with its payload left out", small)
			}
			if tc.want == model.DeliveryStateQueued && (attempt.EnvelopeID == nil || *attempt.EnvelopeID != whole.EventID) {
				t.Errorf("the attempt names envelope %v, want %s", attempt.EnvelopeID, whole.EventID)
			}
		})
	}
}

// A targeted message's relay reads its clock again after its fallback renews the attempt's claim,
// and queues the message only inside the intent's bound. Here the send finds no live session, and
// the renewal waits on a transaction that holds the attempt's row until the bound has passed: the
// relay publishes nothing, and the attempt and its intent settle failed with the listener's answer,
// as they do with no publisher.
func TestAQueueFallbackWhoseRenewalWaitsPastTheBoundPublishesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var sent atomic.Bool
	answer := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sent.Store(true)
			<-answer
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	fake := apitest.NewFixedStartFake()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: fake, TakeoverWindow: time.Nanosecond,
	})
	answerSend := sync.OnceFunc(func() { close(answer) })
	testcleanup.Add(t, answerSend)
	message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice"))
	intents, err := testserver.ReadDeliveryIntents(ctx, database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("the message's delivery intents = %+v (%v), want one pending", intents, err)
	}
	bound := intents[0].CreatedAt.Add(model.IntentMaxRetryAge)
	fake.Set(bound.Add(-time.Minute))

	relayed := make(chan error, 1)
	go func() {
		_, err := api.ServerBackgroundForTest(served).RelayIntent(ctx, intents[0], nil, model.Fence{})
		relayed <- err
	}()
	testwait.UntilBeforeAnswer(t, "the relay's send at the listener", "the relay", relayed, func() (bool, bool) {
		return sent.Load(), sent.Load()
	})
	const attemptLock = `select 1 from message_deliveries where message_id = $1 and attempt = $2 for update`
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the attempt: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, attemptLock, message.ID, 1); err != nil {
		t.Fatalf("hold the attempt's row: %v", err)
	}
	answerSend()
	storetest.WaitForStatementBehindBeforeAnswer(t, database, holder, attemptLock, "the relay", relayed)
	fake.Set(bound.Add(time.Minute))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the attempt's row: %v", err)
	}
	if err := testwait.Receive(t, "the relay to end once its renewal took the attempt", relayed); err != nil {
		t.Fatalf("the relay: %v", err)
	}

	if published := publishedBy(t, deps); len(published) != 0 {
		t.Errorf("published %d envelopes after a renewal that waited past the intent's bound %s, want none", len(published), bound)
	}
	if attempts := testserver.MessageAttempts(t, database, message.ID); len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed ||
		core.DerefForTest(attempts[0].Error) != "no live session s1" || attempts[0].EnvelopeID != nil {
		t.Errorf("the stored attempts = %#v, want attempt 1 failed with the listener's answer and no envelope", attempts)
	}
	if settled, err := testserver.ReadDeliveryIntents(ctx, database.Pool, `post_id = $1::uuid`, message.ID); err != nil || len(settled) != 1 ||
		settled[0].State != model.IntentFailed || core.DerefForTest(settled[0].LastError) != "no live session s1" {
		t.Errorf("the message's delivery intents = %+v (%v), want its one intent failed with the listener's answer", settled, err)
	}
}

func TestAQueueStandInPastTheIntentBoundIsNotPublished(t *testing.T) {
	t.Parallel()
	fake := apitest.NewFixedStartFake()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ghost","state":"gone"}`))
	}))
	testcleanup.Add(t, listener.Close)
	var calls atomic.Int64
	var bound time.Time
	publisher := agentPublisherFunc(func(context.Context, contracts.Envelope) (bool, error) {
		calls.Add(1)
		fake.Set(bound.Add(time.Second))
		return false, envoybustest.ErrTooLarge
	})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: fake, TakeoverWindow: time.Nanosecond, AgentPublisher: publisher,
	})
	message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "ghost", map[string]any{"body": "Queue me", "delivery": "steer"}, "alice"))
	intents, err := testserver.ReadDeliveryIntents(t.Context(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("pending intents = %+v (%v)", intents, err)
	}
	bound = intents[0].CreatedAt.Add(model.IntentMaxRetryAge)
	fake.Set(bound.Add(-time.Second))
	if _, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intents[0], nil, model.Fence{}); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the queue made %d publishes, want only the original before the bound", got)
	}
	attempts := testserver.MessageAttempts(t, database, message.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || !strings.Contains(core.DerefForTest(attempts[0].Error), envoybustest.ErrTooLarge.Error()) {
		t.Errorf("attempts = %+v, want one failed attempt naming its size refusal", attempts)
	}
	settled, err := testserver.ReadDeliveryIntents(t.Context(), database.Pool, `post_id = $1::uuid`, message.ID)
	if err != nil || len(settled) != 1 || settled[0].State != model.IntentFailed {
		t.Errorf("settled intents = %+v (%v), want one failed intent", settled, err)
	}
}
