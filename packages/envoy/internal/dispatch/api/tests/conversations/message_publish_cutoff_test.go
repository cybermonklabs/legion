//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

type agentPublisherFunc func(context.Context, contracts.Envelope) (bool, error)

func (p agentPublisherFunc) PublishSessionCopy(ctx context.Context, _ string, envelope contracts.Envelope, _ string) (bool, error) {
	return p(ctx, envelope)
}

type listenerSendBody struct {
	TargetSession      string          `json:"target_session"`
	Source             string          `json:"source"`
	Message            string          `json:"message"`
	Payload            *string         `json:"payload"`
	IdempotencyKey     string          `json:"idempotency_key"`
	Urgency            string          `json:"urgency"`
	ExpectsReply       json.RawMessage `json:"expects_reply"`
	ControllerDelivery string          `json:"controller_delivery"`
}

func (body listenerSendBody) envelope() (contracts.Envelope, error) {
	expectsReply, err := listenerwire.ParseExpectsReply(body.ExpectsReply)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("the send's expects_reply %s: %w", body.ExpectsReply, err)
	}
	item := contracts.AgentSendEnvelope(body.TargetSession, body.IdempotencyKey, contracts.Message{
		Source: body.Source, Text: body.Message, Payload: body.Payload, Urgency: body.Urgency, ExpectsReply: expectsReply,
	})
	item.ControllerDelivery = body.ControllerDelivery
	return item, nil
}

func (body listenerSendBody) storedBy(t *testing.T, got contracts.Envelope) contracts.Envelope {
	t.Helper()
	want, err := body.envelope()
	if err != nil {
		t.Fatal(err)
	}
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
		select `+model.DeliveryClaimFreeSQL+` from comment_deliveries where comment_id = $1 and attempt = 1
	`, messageID).Scan(&claimFree); err != nil {
		t.Fatalf("read the claim of message %s's attempt 1: %v", messageID, err)
	}
	if claimFree {
		t.Fatalf("message %s's pending attempt 1 is claim-free, so an older build's sender may take it; want the relay's claim kept", messageID)
	}
}

const notQueuedForGhost = "no live session ghost; Dispatch could not queue it for the session: "

type queuedPublishRig struct {
	handler   http.Handler
	database  *store.Store
	deps      core.Deps
	served    *api.ServerForTest
	clock     *clocktest.Fake
	message   model.Message
	published []contracts.Envelope
}

func newQueuedPublishRig(t *testing.T, takeover time.Duration, stored bool, unanswered ...error) *queuedPublishRig {
	t.Helper()
	rig := &queuedPublishRig{clock: clocktest.Held()}
	rig.handler, rig.database, rig.deps, rig.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: apitest.StoppedAndLive(t).Url, Clock: rig.clock, TakeoverWindow: takeover,
		AgentPublisher: agentPublisherFunc(func(_ context.Context, envelope contracts.Envelope) (bool, error) {
			rig.published = append(rig.published, envelope)
			if try := len(rig.published) - 1; try < len(unanswered) {
				return false, fmt.Errorf("queue publish: %w", unanswered[try])
			}
			return stored, nil
		}),
	})
	rig.message = requireCreatedMessage(t, apitest.PostAgentMessage(t, rig.handler, "ghost", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice"))
	return rig
}

func (rig *queuedPublishRig) requirePending(t *testing.T, retries int, failure string) {
	t.Helper()
	if got := testserver.MessageAttempts(t, rig.database, rig.message.ID); len(got) != 1 || got[0].Attempt != 1 ||
		got[0].State != model.DeliveryStatePending || got[0].Error != nil || got[0].EnvelopeID != nil {
		t.Fatalf("stored attempts = %#v, want attempt 1 pending with no error or envelope", got)
	}
	requireIntentPendingAndClaimed(t, rig.database, rig.message.ID)
	if intent := testserver.IntentOfPost(t, rig.database, rig.message.ID); intent.FirstTriedAt == nil || intent.AttemptCount != retries ||
		(intent.NextAttemptAt != nil) != (retries > 0) || core.DerefForTest(intent.LastError) != failure {
		t.Fatalf("the intent = %+v, want its first try kept, %d retries recorded and the failure %q", intent, retries, failure)
	}
	if receipts := apitest.MessageDeliveryReceiptRows(t, rig.database, rig.message.ID); len(receipts) != 0 {
		t.Fatalf("delivery receipts = %#v, want none for the pending attempt", receipts)
	}
}

func (rig *queuedPublishRig) requireLastTryEnds(t *testing.T, state, failure string, stored bool, publishes int) {
	t.Helper()
	if err := testserver.RelayOnce(t, rig.served, rig.database, rig.message.ID); err != nil {
		t.Fatalf("the relay's last try: %v", err)
	}
	if got := testserver.MessageAttempts(t, rig.database, rig.message.ID); len(got) != 1 || got[0].State != state ||
		core.DerefForTest(got[0].Error) != failure || got[0].Duplicate != stored ||
		(got[0].EnvelopeID != nil) != (state == model.DeliveryStateQueued && !stored) {
		t.Fatalf("stored attempts after the last try = %#v, want attempt 1 %s with the failure %q, a duplicate: %t", got, state, failure, stored)
	}
	if intent := testserver.IntentOfPost(t, rig.database, rig.message.ID); intent.State != state {
		t.Fatalf("the intent after the last try = %+v, want it %s", intent, state)
	}
	if receipts := apitest.MessageDeliveryReceiptRows(t, rig.database, rig.message.ID); len(receipts) != 1 ||
		receipts[0] != (apitest.DeliveryReceipt{Attempt: 1, State: state}) {
		t.Fatalf("delivery receipts = %#v, want one for attempt 1 %s", receipts, state)
	}
	if len(rig.published) != publishes {
		t.Fatalf("the relay published %d times, want %d", len(rig.published), publishes)
	}
	for _, envelope := range rig.published {
		assertQueuedEnvelope(t, envelope, "ghost", rig.message, "steer", 1, "steer")
	}
}

func TestAnExitThatCutsAQueuedPublishLeavesItsAttemptPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cut    error
		noSend bool
	}{
		{name: "before it starts", cut: conversations.ErrQueuedPublishNotStartedAtExitForTest, noSend: true},
		{name: "while it waits for the stream", cut: conversations.ErrQueuedPublishWaitAtExitForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newQueuedPublishRig(t, shortTakeoverWindow, false, row.cut)
			err := testserver.RelayOnce(t, rig.served, rig.database, rig.message.ID)
			if !errors.Is(err, row.cut) || errors.Is(err, model.ErrRelayUnsent) != row.noSend {
				t.Fatalf("the relay answered %v; want the publish's %v as its own error, saying it made no send: %t", err, row.cut, row.noSend)
			}
			rig.requirePending(t, 0, contracts.NoLiveSession+" ghost")
			rig.requireLastTryEnds(t, model.DeliveryStateQueued, "", false, 2)
		})
	}
}

func TestAQueuedPublishWithNoAnswerIsTriedAgainUntilItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		unanswered      []error
		stored, expires bool
	}{
		{name: "the stream takes the next try", unanswered: []error{envoybustest.ErrUnacknowledged}},
		{name: "the connection is down, so it is never sent", unanswered: []error{envoybustest.ErrReconnecting}},
		{name: "the stream has no leader to take it", unanswered: []error{natsgo.ErrNoStreamResponse}},
		{name: "the stream has it in process, then holds it",
			unanswered: []error{envoybustest.ErrUnacknowledged, envoybustest.ErrDuplicateInProcess}, stored: true},
		{name: "the limit passes before the next try", unanswered: []error{envoybustest.ErrUnacknowledged}, expires: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newQueuedPublishRig(t, shortTakeoverWindow, row.stored, row.unanswered...)
			var failure string
			for index, unanswered := range row.unanswered {
				if err := testserver.RelayOnce(t, rig.served, rig.database, rig.message.ID); err != nil {
					t.Fatalf("the relay's try %d: %v", index+1, err)
				}
				failure = notQueuedForGhost + "queue publish: " + unanswered.Error()
				rig.requirePending(t, index+1, failure)
			}
			if row.expires {
				rig.clock.Set(testserver.IntentOfPost(t, rig.database, rig.message.ID).DayEnd().Add(time.Minute))
				rig.requireLastTryEnds(t, model.DeliveryStateFailed, failure, false, len(row.unanswered))
				return
			}
			rig.requireLastTryEnds(t, model.DeliveryStateQueued, "", row.stored, len(row.unanswered)+1)
		})
	}
}

type answeredPost struct {
	name   string
	tries  int
	sends  int
	taken  bool
	answer string
	relays int
	state  string
	lines  int
}

var answeredPosts = []answeredPost{
	{name: "a reply", tries: 1, sends: 1, answer: "body", relays: 1, state: model.DeliveryStateSent, lines: 1},
	{name: "a reply, and a late relay of the same intent", tries: 1, sends: 1, answer: "body", relays: 2, state: model.DeliveryStateSent, lines: 1},
	{name: "an error in place of the reply", tries: 1, sends: 1, answer: "error", relays: 1, state: model.DeliveryStateFailed, lines: 1},
	{name: "a reply after a try that found no live session", tries: 1, answer: "body", relays: 1, state: model.DeliveryStateSent, lines: 1},
	{name: "a reply before the first try", answer: "body", relays: 1, state: model.DeliveryStateSent, lines: 1},
	{name: "a reply after another sender claimed the attempt", tries: 1, sends: 1, taken: true, answer: "body", relays: 1, state: model.DeliveryStateSent, lines: 1},
}

func (row answeredPost) takeover() time.Duration {
	if row.sends < row.tries {
		return apitest.PastTheRun
	}
	return shortTakeoverWindow
}

func (row answeredPost) relayPastTheAnswer(
	t *testing.T, handler http.Handler, database *store.Store, served *api.ServerForTest, postID, replyPath string, answer map[string]any,
) {
	t.Helper()
	for try := range row.tries {
		if err := testserver.RelayOnce(t, served, database, postID); err != nil {
			t.Fatalf("the relay's try %d: %v", try+1, err)
		}
	}
	if row.taken {
		if _, err := database.Pool.Exec(t.Context(),
			`update delivery_intents set claimed_at = claimed_at - interval '1 second' where post_id = $1`, postID,
		); err != nil {
			t.Fatalf("leave the intent an older claim than its attempt's: %v", err)
		}
	}
	answer["attempt"], answer[row.answer] = 1, "Already on it."
	if response := apitest.BearerRequest(t, handler, http.MethodPost, replyPath, answer); response.Code >= http.StatusBadRequest {
		t.Fatalf("the addressee's answer: status=%d body=%s", response.Code, response.Body.String())
	}
	intent := testserver.IntentOfPost(t, database, postID)
	if intent.State != model.IntentPending || (intent.FirstTriedAt != nil) != (row.tries > 0) {
		t.Fatalf("the intent after the answer = %+v, want it pending after %d tries", intent, row.tries)
	}
	for relay := range row.relays {
		outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{})
		if err != nil || !outcome.Settled || !outcome.Unsent || outcome.State != row.state {
			t.Fatalf("relay %d after the answer = %+v, %v; want the intent settled %s with no send", relay+1, outcome, err, row.state)
		}
	}
	if ended := testserver.IntentOfPost(t, database, postID); ended.State != row.state {
		t.Fatalf("the intent after its last relay = %+v, want it %s", ended, row.state)
	}
}

func TestAReplyBetweenTwoTriesLeavesOneDeliveryLine(t *testing.T) {
	t.Parallel()
	for _, row := range answeredPosts {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newQueuedPublishRig(t, row.takeover(), false, envoybustest.ErrUnacknowledged)
			row.relayPastTheAnswer(t, rig.handler, rig.database, rig.served, rig.message.ID,
				"/api/v1/messages/"+rig.message.ID+"/reply",
				map[string]any{"actor": map[string]any{"kind": "session", "id": "ghost"}})

			want := slices.Repeat([]apitest.DeliveryReceipt{{Attempt: 1, State: row.state}}, row.lines)
			if receipts := apitest.MessageDeliveryReceiptRows(t, rig.database, rig.message.ID); !slices.Equal(receipts, want) {
				t.Fatalf("delivery receipts = %#v, want %#v; another sender claimed the attempt: %t", receipts, want, row.taken)
			}
			replied := row.answer == "body"
			if got := testserver.MessageAttempts(t, rig.database, rig.message.ID); len(got) != 1 || got[0].State != row.state ||
				got[0].SessionID != "ghost" || (got[0].ReplyID != nil) != replied {
				t.Fatalf("stored attempts = %#v, want attempt 1 of ghost %s, with a reply: %t", got, row.state, replied)
			}
			if replied && row.lines > 0 {
				if _, session := messageReceipt(t, rig.database, rig.message.ID); session != "ghost" {
					t.Fatalf("the receipt names the session %q, want ghost", session)
				}
			}
			if len(rig.published) != row.sends {
				t.Fatalf("the relay published %d times, want %d", len(rig.published), row.sends)
			}
		})
	}
}

func TestTwoRelaysOfOneAnsweredDirectMessageLeaveOneDeliveryLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		overlaps bool
	}{
		{name: "the second starts while the first commits"},
		{name: "the second has read the answer before the first settles", overlaps: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newQueuedPublishRig(t, shortTakeoverWindow, false, envoybustest.ErrUnacknowledged)
			if err := testserver.RelayOnce(t, rig.served, rig.database, rig.message.ID); err != nil {
				t.Fatalf("the relay's first try: %v", err)
			}
			requireCreatedMessage(t, apitest.ReplyAs(t, rig.handler, rig.message.ID, "ghost", "Already on it."))
			intent := testserver.IntentOfPost(t, rig.database, rig.message.ID)
			relay := func(served *api.ServerForTest, fence model.Fence) <-chan error {
				settled := make(chan error, 1)
				go func() {
					outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, fence)
					if err == nil && (!outcome.Settled || outcome.State != model.IntentSent) {
						err = fmt.Errorf("the relay answered %+v, want the intent settled sent", outcome)
					}
					settled <- err
				}()
				return settled
			}

			gate, config := storetest.NewStatementGate(), rig.database.Pool.Config()
			config.ConnConfig.Tracer = gate
			second, _, secondBackend := testserver.OneConnectionServerOn(t, rig.deps, config)
			var secondSettled <-chan error
			readOn, letSecondOn := apitest.HeldUntilReleased(t)
			if row.overlaps {
				read := make(chan struct{}, 1)
				attempt := false
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					settles := attempt && strings.HasPrefix(data.SQL, "begin")
					attempt = attempt || strings.Contains(data.SQL, "from comment_deliveries d") && strings.Contains(data.SQL, "for update")
					return settles
				},
					func(context.Context, *pgx.Conn) {
						read <- struct{}{}
						<-readOn
					})
				secondSettled = relay(second, model.Fence{})
				testwait.Receive(t, "the second relay to have read the answered attempt", read)
			}

			committing := make(chan uint32, 1)
			commitOn, letFirstCommit := apitest.HeldUntilReleased(t)
			firstSettled := relay(rig.served, model.Fence{Hold: func(_ context.Context, tx pgx.Tx) error {
				committing <- store.ConnForTest(tx).PgConn().PID()
				<-commitOn
				return nil
			}})
			firstBackend := testwait.Receive(t, "the first relay's settle to reach its commit", committing)
			letSecondOn()
			if !row.overlaps {
				secondSettled = relay(second, model.Fence{})
			}
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.database, firstBackend, secondBackend, secondSettled); early {
				t.Fatalf("the second relay ended before the first one's commit: %v", err)
			}
			letFirstCommit()
			if err := testwait.Receive(t, "the first relay to end", firstSettled); err != nil {
				t.Errorf("the first relay: %v", err)
			}
			if err := testwait.Receive(t, "the second relay to end", secondSettled); err != nil {
				t.Errorf("the second relay: %v", err)
			}
			want := []apitest.DeliveryReceipt{{Attempt: 1, State: model.DeliveryStateSent}}
			if receipts := apitest.MessageDeliveryReceiptRows(t, rig.database, rig.message.ID); !slices.Equal(receipts, want) {
				t.Fatalf("delivery receipts = %#v, want %#v", receipts, want)
			}
		})
	}
}

// An exit that stops a try before its listener send leaves no answer to record, so a first-try
// stamp that an earlier process left with no answer stays an unconfirmed send: the try at the exit
// records no failure, no retry and no next try, and the next try's "no live session" answer defers
// it again with nothing recorded and nothing queued.
func TestAnExitCutoffBeforeTheListenerAnswersLeavesTheFirstTryUnconfirmed(t *testing.T) {
	t.Parallel()
	listener, sends := sendFindsNoSessionListener(t)
	var publishes atomic.Int32
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Clock: clocktest.Held(), TakeoverWindow: shortTakeoverWindow,
		AgentPublisher: agentPublisherFunc(func(context.Context, contracts.Envelope) (bool, error) {
			publishes.Add(1)
			return false, nil
		}),
	})
	message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Can you pick up the deploy?", "delivery": "steer",
	}, "alice"))
	apitest.SeedExec(t, database, "leave the first-try stamp of a process that ended before any answer", `
		update delivery_intents set first_tried_at = now() - interval '1 second'
		where post_kind = 'message' and post_id = $1 and first_tried_at is null`, message.ID)
	intent := testserver.IntentOfPost(t, database, message.ID)
	if intent.FirstTriedAt == nil || intent.AttemptCount != 0 || intent.LastError != nil {
		t.Fatalf("UNKNOWN: the seeded intent is %+v, want a first-try stamp with no failure", intent)
	}
	_, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{
		Deadline: func() time.Time { return time.Now().Add(-time.Second) },
	})
	if !errors.Is(err, model.ErrFencePassed) {
		t.Fatalf("the try at the exit answered %v, want %v", err, model.ErrFencePassed)
	}
	if sent := len(sends()); sent != 0 || publishes.Load() != 0 {
		t.Fatalf("the try at the exit made %d sends and %d publishes, want none", sent, publishes.Load())
	}
	stored := testserver.IntentOfPost(t, database, message.ID)
	if stored.State != model.IntentPending || stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*intent.FirstTriedAt) ||
		stored.AttemptCount != 0 || stored.LastError != nil || stored.NextAttemptAt != nil {
		t.Fatalf("the try at the exit left %+v, want the earlier stamp kept with no failure, retry or next try", stored)
	}

	if err := testserver.RelayOnce(t, served, database, message.ID); err != nil {
		t.Fatalf("the next try: %v", err)
	}
	if sent := len(sends()); sent != 1 || publishes.Load() != 0 {
		t.Fatalf("the next try made %d sends and %d publishes, want one send and no publish", sent, publishes.Load())
	}
	stored = testserver.IntentOfPost(t, database, message.ID)
	if stored.State != model.IntentPending || stored.AttemptCount != 0 || stored.LastError != nil || stored.NextAttemptAt == nil {
		t.Fatalf("the next try left %+v, want it deferred with nothing recorded, as an unconfirmed send", stored)
	}
}

func TestAQueueFallbackThatEndsItsPostSaysWhetherItMayHaveBeenSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, target     string
		blank, late      bool
		left             time.Duration
		answer           error
		sends, publishes int
		failure          string
	}{
		{name: "the stream refuses the publish", target: "ghost", left: time.Minute, answer: envoybustest.ErrStreamFull, publishes: 1,
			failure: notQueuedForGhost + "stream ENVOY_NOTIFICATIONS is full"},
		{name: "the stream does not confirm the publish, and the next try would come past the limit", target: "ghost",
			left: time.Second / 2, answer: envoybustest.ErrUnacknowledged, publishes: 1,
			failure: notQueuedForGhost + "the stream did not acknowledge the publish, so it may hold the message"},
		{name: "the envelope cannot be built", target: "ghost", left: time.Minute, blank: true,
			failure: notQueuedForGhost + "payload_summary is required"},
		{name: "the limit passes before the publish", target: "ghost", left: time.Minute, late: true, failure: "no live session ghost"},
		{name: "the limit passes between the listener's send and the publish", target: "s1", left: time.Minute, late: true, sends: 1,
			failure: "no live session s1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, sends := sendFindsNoSessionListener(t)
			fake, publishes := apitest.NewFixedStartFake(), 0
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Clock: fake, TakeoverWindow: shortTakeoverWindow,
				AgentPublisher: agentPublisherFunc(func(context.Context, contracts.Envelope) (bool, error) {
					publishes++
					return false, row.answer
				}),
			})
			message := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, row.target, map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			if row.blank {
				if tag, err := database.Pool.Exec(t.Context(), `update comments set body = ' ' where id = $1`, message.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("leave a body that no envelope summarizes: %s, %v", tag, err)
				}
			}
			intent := testserver.IntentOfPost(t, database, message.ID)
			fake.Set(intent.DayEnd().Add(-row.left))
			outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{FenceHooks: model.FenceHooks{OnAnswered: func() {
				if row.late {
					fake.Set(intent.DayEnd().Add(time.Minute))
				}
			}}})
			if err != nil || !outcome.Settled || outcome.State != model.IntentFailed {
				t.Fatalf("the relay answered %+v, %v; want the intent settled failed", outcome, err)
			}
			if sent := len(sends()); sent != row.sends || publishes != row.publishes {
				t.Errorf("the relay made %d sends and %d publishes, want %d and %d", sent, publishes, row.sends, row.publishes)
			}
			if unsent := row.sends+row.publishes == 0; outcome.Unsent != unsent {
				t.Errorf("the relay answered %+v, saying it made no send: %t; want %t", outcome, outcome.Unsent, unsent)
			}
			if stored := testserver.IntentOfPost(t, database, message.ID); stored.State != model.IntentFailed ||
				core.DerefForTest(stored.LastError) != row.failure || stored.FirstTriedAt == nil {
				t.Errorf("the relay left %+v, want it failed with %q and its first try kept", stored, row.failure)
			}
		})
	}
}

// A session that answers its pending attempt while the relay's queued publish waits moves the
// attempt out of pending, so its reply records the receipt that move owes, the attempt's one sent
// receipt. The publish then ends with no answer, at the exit cutoff or unacknowledged, and the
// relay's settle follows that receipt and appends none.
func TestDispatchQueuedPublishCutoffRecordsTheReceiptOwedByAReply(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unanswered error
		renewed    bool
	}{
		{name: "the exit ends its wait", unanswered: conversations.ErrQueuedPublishWaitAtExitForTest},
		{name: "the stream does not acknowledge it", unanswered: envoybustest.ErrUnacknowledged},
		{name: "the outbox renews the claim before the reply", unanswered: envoybustest.ErrUnacknowledged, renewed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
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
					return false, fmt.Errorf("queue publish: %w", row.unanswered)
				}),
			})
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/agents/ghost/messages", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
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
			if row.renewed {
				if _, err := database.Pool.Exec(t.Context(), `
					with renewed as (
						update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1 returning claimed_at
					)
					update delivery_intents set claimed_at = (select claimed_at from renewed) where post_id = $1 and attempt = 1
				`, messageID); err != nil {
					t.Fatalf("renew the claim as the outbox does: %v", err)
				}
			}
			reply := requireCreatedMessage(t, apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+messageID+"/replies", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "ghost"}, "attempt": frame.Delivery.Attempt,
				"body": "Already on it.",
			}))
			want := apitest.DeliveryReceipt{Attempt: 1, State: model.DeliveryStateSent}
			if receipts := apitest.MessageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 || receipts[0] != want {
				t.Fatalf("delivery receipts once the reply committed = %#v, want the one %#v its move out of pending commits", receipts, want)
			}
			releasePublish()

			message := requireCreatedMessage(t, testwait.Receive(t, "the message create to answer after the publish ended", created))
			if message.ID != messageID {
				t.Fatalf("created message = %s, want %s from the queued frame", message.ID, messageID)
			}
			if got := testserver.MessageAttempts(t, database, messageID); len(got) != 1 || got[0].Attempt != 1 ||
				got[0].State != model.DeliveryStateSent || got[0].SessionID != "ghost" || core.DerefForTest(got[0].ReplyID) != reply.ID ||
				got[0].Error != nil || got[0].EnvelopeID != nil || got[0].Duplicate {
				t.Fatalf("stored attempts = %#v, want attempt 1 sent with reply %s and no publish result", got, reply.ID)
			}
			if receipts := apitest.MessageDeliveryReceiptRows(t, database, messageID); len(receipts) != 1 || receipts[0] != want {
				t.Fatalf("delivery receipts = %#v, want only the reply's %#v: the relay's settle follows it", receipts, want)
			}
		})
	}
}

// The relay of an attempt that an intent of each build names sends for the earlier intent first, so
// it says that it made a send (model.IntentOutcome's Unsent) though the intent it was asked for sent
// nothing of its own. Where the attempt was sent before the relay read it, the relay made none.
func TestARelayOfAnAttemptTwoIntentsNameSaysWhetherItMadeASend(t *testing.T) {
	t.Parallel()
	const target = "session:s1"
	for _, row := range []struct {
		name   string
		before string
		sends  int
	}{
		{"the attempt waits", "", 1},
		{"the attempt was sent before", `update comment_deliveries set state = 'sent', envelope_id = 'sent-before' where comment_id = $1::uuid`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener, sends := apitest.NewMentionListener(t)
			_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
			var post string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'A post each build retried.', $1)
				returning id::text`, target).Scan(&post); err != nil {
				t.Fatalf("write the post: %v", err)
			}
			apitest.SeedExec(t, database, "its waiting attempt", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1, 1, 'steer', 's1', 'pending', '{"kind":"user","id":"alice"}')`, post)
			for _, kind := range []string{model.IntentPostMessage, model.IntentPostComment} {
				apitest.SeedExec(t, database, "the "+kind+" intent", `
					insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
					values ($1, $2::uuid, $3, 1, null, 'agent:s1', 0, 's1', 'direct', 'steer', false, $2::uuid::text || ':steer', null)`, kind, post, target)
			}
			if row.before != "" {
				apitest.SeedExec(t, database, "the attempt's end", row.before, post)
			}
			asked, err := testserver.ReadDeliveryIntents(ctx, database.Pool, `post_id = $1::uuid and post_kind = 'comment'`, post)
			if err != nil || len(asked) != 1 {
				t.Fatalf("the comment intents of %s are %+v (%v), want one", post, asked, err)
			}
			outcome, err := api.ServerBackgroundForTest(served).RelayIntent(ctx, asked[0], nil, model.Fence{})
			if err != nil || !outcome.Settled || outcome.State != model.IntentSent {
				t.Fatalf("the relay answered %+v, %v; want the intent settled sent", outcome, err)
			}
			if sent := len(sends.Sent()); sent != row.sends {
				t.Errorf("the relay made %d sends, want %d", sent, row.sends)
			}
			if outcome.Unsent != (row.sends == 0) {
				t.Errorf("the relay answered %+v after %d sends, saying it made none: %t", outcome, row.sends, outcome.Unsent)
			}
		})
	}
}
