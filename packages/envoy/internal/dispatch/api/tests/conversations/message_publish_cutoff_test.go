//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func requireCreatedMessage(t *testing.T, response *httptest.ResponseRecorder) model.Message {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, response)
}

type failingAgentPublisher struct{ err error }

func (p failingAgentPublisher) PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error) {
	return false, p.err
}

type agentPublisherFunc func(context.Context, contracts.Envelope) (bool, error)

func (p agentPublisherFunc) PublishReportingDuplicateWithin(ctx context.Context, envelope contracts.Envelope) (bool, error) {
	return p(ctx, envelope)
}

type listenerSendBody struct {
	TargetSession  string          `json:"target_session"`
	Source         string          `json:"source"`
	Message        string          `json:"message"`
	Payload        *string         `json:"payload"`
	IdempotencyKey string          `json:"idempotency_key"`
	Urgency        string          `json:"urgency"`
	ExpectsReply   json.RawMessage `json:"expects_reply"`
}

func (body listenerSendBody) storedBy(t *testing.T, got contracts.Envelope) contracts.Envelope {
	t.Helper()
	expectsReply, err := listenerwire.ParseExpectsReply(body.ExpectsReply)
	if err != nil {
		t.Fatalf("the send's expects_reply %s: %v", body.ExpectsReply, err)
	}
	want := contracts.AgentSendEnvelope(body.TargetSession, body.IdempotencyKey, contracts.Message{
		Source: body.Source, Text: body.Message, Payload: body.Payload, Urgency: body.Urgency, ExpectsReply: expectsReply,
	})
	want.EventID, want.SourceEventID, want.IssuedAt, want.TraceID = got.EventID, got.SourceEventID, got.IssuedAt, got.TraceID
	return want
}

func sendFindsNoSessionListener(t *testing.T) (*httptest.Server, func() []listenerSendBody) {
	t.Helper()
	var mu sync.Mutex
	var sends []listenerSendBody
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var body listenerSendBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the listener send: %v", err)
			}
			mu.Lock()
			sends = append(sends, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, func() []listenerSendBody {
		mu.Lock()
		defer mu.Unlock()
		return append([]listenerSendBody(nil), sends...)
	}
}

func requireIntentPendingAndClaimed(t *testing.T, database *store.Store, messageID string) {
	t.Helper()
	intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid`, messageID)
	if err != nil || len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Fatalf("message %s's delivery intents = %+v (%v), want one still pending", messageID, intents, err)
	}
	var claimFree bool
	if err := database.Pool.QueryRow(context.Background(), `
		select `+model.DeliveryClaimFreeSQL+` from message_deliveries where message_id = $1 and attempt = 1
	`, messageID).Scan(&claimFree); err != nil {
		t.Fatalf("read the claim of message %s's attempt 1: %v", messageID, err)
	}
	if claimFree {
		t.Fatalf("message %s's pending attempt 1 is claim-free, so an older build's sender may take it; want the relay's claim kept", messageID)
	}
}

func TestDispatchQueuedPublishWrappedCutoffLeavesAttemptPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cutoff error
	}{
		{"not started", api.ErrQueuedPublishNotStartedAtExitForTest},
		{"wait ended", api.ErrQueuedPublishWaitAtExitForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := apitest.StoppedAndLive(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow,
				AgentPublisher: failingAgentPublisher{err: fmt.Errorf("queue publish: %w", row.cutoff)},
			})
			message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "ghost", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			if err := testserver.RelayOnce(t, served, database, message.ID); !errors.Is(err, row.cutoff) {
				t.Fatalf("the relay's try answered %v, want the cutoff %v", err, row.cutoff)
			}
			if got := testserver.MessageAttempts(t, database, message.ID); len(got) != 1 || got[0].Attempt != 1 ||
				got[0].State != model.DeliveryStatePending || got[0].Error != nil || got[0].EnvelopeID != nil {
				t.Fatalf("stored attempts = %#v, want attempt 1 pending with no error or envelope", got)
			}
			requireIntentPendingAndClaimed(t, database, message.ID)
			if receipts := apitest.MessageDeliveryReceiptRows(t, database, message.ID); len(receipts) != 0 {
				t.Fatalf("delivery receipts = %#v, want none for the pending attempt", receipts)
			}
		})
	}
}

func TestDispatchQueuedPublishCutoffRecordsTheReceiptOwedByAReply(t *testing.T) {
	t.Parallel()
	listener := apitest.StoppedAndLive(t)
	publishing := make(chan contracts.Envelope, 1)
	released, releasePublish := apitest.HeldUntilReleased(t)
	defer releasePublish()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow, Relay: true,
		AgentPublisher: agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
			publishing <- envelope
			<-released
			return false, fmt.Errorf("queue publish: %w", api.ErrQueuedPublishWaitAtExitForTest)
		}),
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reply before the queued publish cutoff", "before")
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Can you pick up the deploy?", "target": "session:ghost", "delivery": "steer",
	}, "alice")
	created := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		created <- response
	}()

	envelope := testwait.Receive(t, "the queued publish to reach the publisher", publishing)
	frame := decodeDeliveryFrame(t, map[string]any{"payload": envelope.Payload})
	messageID := frame.Event.Payload.ID
	reply := requireCreatedMessage(t, apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "ghost"}, "attempt": frame.Delivery.Attempt,
		"body": "Already on it.",
	}))
	if receipts := apitest.MessageDeliveryReceiptRows(t, database, messageID); len(receipts) != 0 {
		t.Fatalf("delivery receipts before the publisher returns = %#v, want none", receipts)
	}
	releasePublish()

	message := requireCreatedMessage(t, testwait.Receive(t, "the message create to answer after the publish cutoff", created))
	if message.ID != messageID {
		t.Fatalf("created message = %s, want %s from the queued frame", message.ID, messageID)
	}
	if got := testserver.MessageAttempts(t, database, messageID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStateSent || got[0].SessionID != "ghost" || core.DerefForTest(got[0].ReplyID) != reply.ID ||
		got[0].Error != nil || got[0].EnvelopeID != nil || got[0].Duplicate {
		t.Fatalf("stored attempts = %#v, want attempt 1 sent with reply %s and no publish result", got, reply.ID)
	}
	want := apitest.DeliveryReceipt{Attempt: 1, State: model.DeliveryStateSent}
	if receipts := apitest.MessageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 || receipts[0] != want {
		t.Fatalf("delivery receipts = %#v, want exactly one %#v for the actual reply", receipts, want)
	}
}

// A deployment with no bus to publish on - NATS disabled, no test hooks - records a targeted
// message to a session no store of the listener's holds failed, as it did before Dispatch queued
// any, from the registry's 404 and from the send's alike.
func TestATargetedMessageWithNoPublisherFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listener func(t *testing.T) *httptest.Server
	}{
		{name: "the registry holds no record", listener: func(t *testing.T) *httptest.Server {
			live := false
			sent := []map[string]any{}
			listener := apitest.SessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			return listener
		}},
		{name: "the send finds no record", listener: func(t *testing.T) *httptest.Server {
			listener, _ := sendFindsNoSessionListener(t)
			return listener
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{
				EnvoyURL: tc.listener(t).URL, NoAgentPublisher: true,
			})
			created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Restart the deploy.", "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
			}
			attempt := testserver.QueuedAttempt(t, database, apitest.DecodeBody[model.Message](t, created).ID)
			if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "no live session s1" {
				t.Fatalf("delivery with no publisher = %#v, want it failed with no live session s1", attempt)
			}
		})
	}
}
