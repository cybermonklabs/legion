//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const answerTakes = 5 * time.Millisecond

func requireRoundTrips(t *testing.T, got []time.Duration, want int) {
	t.Helper()
	if len(got) != want || slices.ContainsFunc(got, func(took time.Duration) bool { return took < answerTakes }) {
		t.Fatalf("the accepted sends were timed at %v, want %d times of at least the %s each answer took", got, want, answerTakes)
	}
}

func TestSendResolvedDeliveryReportsNoEnvelopeWithAnyFailure(t *testing.T) {
	t.Parallel()
	session := "s1"
	live := conversations.ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: &session}
	resolving := func(answer error) func(*envoytest.Envoy) {
		return func(listener *envoytest.Envoy) {
			listener.Before(func(_ context.Context, call envoytest.Call) error {
				if call.Ask == envoytest.AskResolve {
					return answer
				}
				return nil
			})
		}
	}
	for _, tc := range []struct {
		name         string
		target       conversations.ResolvedMention
		prepare      func(*envoytest.Envoy)
		wantEnvelope bool
		wantDup      bool
		wantFailure  bool
		wantQueued   bool
		destination  string
	}{
		{name: "the target did not resolve", target: conversations.ResolvedMention{Target: "role:planner", Delivery: "steer", ResolveError: "no live holder for role planner"}, wantFailure: true},
		{name: "no live session", target: conversations.ResolvedMention{Target: "session:s9", Delivery: "steer"}, wantFailure: true},
		{name: "Envoy knows no such session", target: live, prepare: resolving(envoytest.NoSession("s1")), wantFailure: true},
		{name: "Envoy refuses the send", target: live, prepare: resolving(envoytest.Refused("the message breaks a rule")), wantFailure: true},
		{name: "Envoy gives no answer", target: live, prepare: resolving(envoytest.Unavailable("no responders")), wantFailure: true},
		{name: "the question's answer cannot be read", target: live, prepare: resolving(envoytest.Unanswered("the answer is no JSON")), wantFailure: true},
		{name: "the stream's receipt never comes", target: live, prepare: func(listener *envoytest.Envoy) {
			listener.Landed(func(context.Context, envoytest.Send) error { return envoytest.Unacknowledged() })
		}, wantFailure: true},
		{name: "the stream took the send", target: live, wantEnvelope: true, destination: "session"},
		{name: "the stream already held the send", target: live, prepare: func(listener *envoytest.Envoy) {
			if _, err := listener.Direct().Send(t.Context(), envoy.SendInput{TargetSession: "s1", Message: "body", IdempotencyKey: "m1:steer"}); err != nil {
				t.Fatalf("store the send a first time: %v", err)
			}
		}, wantDup: true, destination: "session"},
		{name: "the stream took the send for a stopped session", target: live, prepare: func(listener *envoytest.Envoy) {
			listener.Set(envoytest.Stopped("s1", "planner", time.Now().Add(-time.Minute)))
		}, wantEnvelope: true, wantQueued: true, destination: "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
			if tc.prepare != nil {
				tc.prepare(listener)
			}
			listener.Before(func(context.Context, envoytest.Call) error {
				time.Sleep(answerTakes)
				return nil
			})
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
			ctx, cancel := context.WithCancel(context.Background())
			answered, returned := make(chan conversations.SendOutcomeForTest, 1), make(chan struct{})
			testcleanup.Add(t, func() {
				cancel()
				testwait.Receive(t, "sendResolvedDelivery's worker to return once its context ended", returned)
			})
			go func() {
				defer close(returned)
				answered <- api.ServerSendResolvedDeliveryForTest(s, ctx, testserver.TestDelivery(tc.target, "session:s1"))
			}()
			outcome := testwait.Receive(t, "sendResolvedDelivery to answer", answered)
			if (conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil) != tc.wantEnvelope || conversations.SendOutcomeDuplicateForTest(&outcome) != tc.wantDup ||
				conversations.SendOutcomeQueuedForTest(&outcome) != tc.wantQueued || (conversations.SendOutcomeFailureForTest(&outcome) != "") != tc.wantFailure {
				t.Fatalf("sendResolvedDelivery = %+v, want envelope %v, duplicate %v, queued %v, failure %v",
					outcome, tc.wantEnvelope, tc.wantDup, tc.wantQueued, tc.wantFailure)
			}
			observations := 0
			var acknowledged []time.Duration
			conversations.SendOutcomeObserveDeliveredForTest(outcome, model.Fence{
				OnDelivered: func(destination string) {
					observations++
					if destination != tc.destination {
						t.Errorf("delivery reported as %q, want %q", destination, tc.destination)
					}
				},
				OnAcknowledged: func(roundTrip time.Duration) { acknowledged = append(acknowledged, roundTrip) },
			})
			wantObservations := 0
			if tc.destination != "" {
				wantObservations = 1
			}
			if observations != wantObservations {
				t.Errorf("reported %d destination sends, want %d", observations, wantObservations)
			}
			requireRoundTrips(t, acknowledged, wantObservations)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASendTheListenerOnlyStoresForAHandedOffSessionSettlesWithTheListenersAnswer(t *testing.T) {
	t.Parallel()
	stopped := "stopped-2"
	handedOff := *conversations.NewResolvedMentionForTest(conversations.ResolvedMentionFieldsForTest{
		Target: "session:stopped-2", Delivery: "steer", SessionID: &stopped,
		Redirect: conversations.NewHandoffRedirectForTest(conversations.HandoffRedirectFieldsForTest{ListenerAnswer: *conversations.NewResolvedMentionForTest(conversations.ResolvedMentionFieldsForTest{
			Target: "session:stopped-2", Delivery: "steer", ResolveError: contracts.NoLiveSession + " stopped-2",
			AttemptSessionID: stopped,
		})}),
	})
	gone := envoytest.Stopped(stopped, "stopped-2", time.Now().Add(-time.Hour))
	daemon := gone
	daemon.HandsOff = true
	for _, tc := range []struct {
		name        string
		route       string
		session     *envoytest.Session
		repeat      bool
		refused     bool
		destination string
	}{
		{name: "a session whose message the stream only holds", route: handedOff.Target, session: &gone, refused: true, destination: "session"},
		{name: "a role route's pinned session", route: "role:planner", session: &gone, refused: true, destination: "role_forward"},
		{name: "a repeat of the stored send", route: handedOff.Target, session: &gone, repeat: true, refused: true, destination: "session"},
		{name: "a send handed to the daemon", route: "role:planner", session: &daemon, destination: "role_forward"},
		{name: "control: Envoy refused the handoff", route: handedOff.Target, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := envoytest.New(t)
			if tc.session != nil {
				listener.Set(*tc.session)
			}
			if tc.repeat {
				if _, err := listener.Direct().Send(t.Context(), envoy.SendInput{TargetSession: stopped, Message: "body", IdempotencyKey: "m1:steer"}); err != nil {
					t.Fatalf("store the send a first time: %v", err)
				}
			}
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(handedOff, tc.route))
			observations := 0
			conversations.SendOutcomeObserveDeliveredForTest(outcome, model.Fence{OnDelivered: func(destination string) {
				observations++
				if destination != tc.destination {
					t.Errorf("delivery reported as %q, want %q", destination, tc.destination)
				}
			}})
			wantObservations := 0
			if tc.destination != "" {
				wantObservations = 1
			}
			if observations != wantObservations {
				t.Errorf("reported %d destination sends, want %d", observations, wantObservations)
			}
			if !tc.refused {
				if conversations.SendOutcomeFailureForTest(&outcome) != "" || conversations.SendOutcomeRefusedForTest(&outcome) != nil || conversations.SendOutcomeQueuedForTest(&outcome) || conversations.SendOutcomeEnvelopeIDForTest(&outcome) == nil ||
					len(listener.Sends()) != 0 {
					t.Fatalf("sendResolvedDelivery = %+v with the stream holding %v, want it handed off with an envelope and nothing stored", outcome, listener.Sends())
				}
				return
			}
			answer := &(*conversations.HandoffRedirectListenerAnswerForTest(conversations.ResolvedMentionRedirectForTest(&handedOff)))
			if conversations.SendOutcomeFailureForTest(&outcome) != answer.ResolveError || conversations.SendOutcomeRefusedForTest(&outcome) != answer || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil ||
				conversations.SendOutcomeQueuedForTest(&outcome) || conversations.SendOutcomeDuplicateForTest(&outcome) || conversations.SendOutcomeKeptForTest(&outcome) || !conversations.IntentMayRetryForTest(outcome) {
				t.Fatalf("sendResolvedDelivery = %+v, want the listener's own answer %q refused, with no envelope and nothing queued",
					outcome, answer.ResolveError)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASendTheListenerCouldNotConfirmStoredIsRecordedAsPossiblyDelivered(t *testing.T) {
	t.Parallel()
	session := "s1"
	live := conversations.ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: &session}
	send := func(failing string, failure error) conversations.SendOutcomeForTest {
		t.Helper()
		listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
		listener.Before(func(_ context.Context, call envoytest.Call) error {
			if call.Ask == failing {
				return failure
			}
			return nil
		})
		s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
		return api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(live, "session:s1"))
	}
	maybe := send(envoytest.AskStore, envoytest.Unacknowledged())
	if conversations.SendOutcomeFailureForTest(&maybe) != conversations.StoreUnconfirmedTextForTest || conversations.SendOutcomeFailureForTest(&maybe) == conversations.ReceiptTimeoutTextForTest || conversations.SendOutcomeEnvelopeIDForTest(&maybe) != nil {
		t.Fatalf("a send that the stream did not acknowledge = %+v, want the failure %q and no envelope", maybe, conversations.StoreUnconfirmedTextForTest)
	}
	if !conversations.RetryableDeliveryFailureForTest(conversations.SendOutcomeFailureForTest(&maybe)) {
		t.Fatalf("%q is not retryable, want it retried under its key as a receipt timeout is", conversations.SendOutcomeFailureForTest(&maybe))
	}
	plain := send(envoytest.AskResolve, envoytest.Unavailable("no responders"))
	if conversations.SendOutcomeFailureForTest(&plain) == conversations.StoreUnconfirmedTextForTest || !strings.HasPrefix(conversations.SendOutcomeFailureForTest(&plain), conversations.ListenerUnreachablePrefixForTest) {
		t.Fatalf("control: a send whose question nobody answers = %+v, want an ordinary %q failure", plain, conversations.ListenerUnreachablePrefixForTest)
	}
}

func TestASendTheListenerAnsweredWithAnOutageIsTriedAgain(t *testing.T) {
	t.Parallel()
	session := "s1"
	live := conversations.ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: &session}
	for _, tc := range []struct {
		name    string
		failing string
		failure error
		retried bool
	}{
		{"nobody answers the question", envoytest.AskResolve, envoytest.Unavailable("no responders"), true},
		{"Envoy is refilling", envoytest.AskResolve, envoytest.Refilling(time.Second), true},
		{"the question's answer is lost", envoytest.AskResolve, envoytest.Unanswered("no answer came"), true},
		{"the stream is away", envoytest.AskStore, envoytest.Unavailable("no responders"), true},
		{"the stream's receipt is lost", envoytest.AskStore, envoytest.Unacknowledged(), true},
		{"Envoy refuses the message", envoytest.AskResolve, envoytest.Refused("the claim record of role legion-planner is unreadable"), false},
		{"Envoy refuses the request", envoytest.AskResolve, envoytest.BadRequest("message is required"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := envoytest.New(t, envoytest.Live("s1", "planner", "steer"))
			listener.Before(func(_ context.Context, call envoytest.Call) error {
				if call.Ask == tc.failing {
					return tc.failure
				}
				return nil
			})
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(live, "session:s1"))
			if conversations.SendOutcomeFailureForTest(&outcome) == "" || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil {
				t.Fatalf("a send where %s = %+v, want a failure and no envelope", tc.name, outcome)
			}
			if got := conversations.RetryableDeliveryFailureForTest(conversations.SendOutcomeFailureForTest(&outcome)); got != tc.retried {
				t.Fatalf("a send where %s recorded %q, retried %t; want retried %t", tc.name, conversations.SendOutcomeFailureForTest(&outcome), got, tc.retried)
			}
		})
	}
}

func TestADeliveryTheListenerRefusesForItsSizeReachesItsSessionWithoutItsPayload(t *testing.T) {
	t.Parallel()
	frame := []byte(`{"event":{"id":7,"issue_key":"PRIV-1","project":"PRIV","type":"message.created","payload":{"id":"m1","body":"` +
		strings.Repeat("a", 2*model.StandInFieldBytes) + `"}},"delivery":{"attempt":1,"mode":"steer"}}`)
	for _, tc := range []struct {
		name    string
		send    func(*api.ServerForTest) (failure string)
		wantKey string
	}{
		{name: "a question to the writer of an ask", wantKey: "definition:q1", send: func(s *api.ServerForTest) string {
			err := graphkit.ServerSendSystemFrameForTest(s.Server, context.Background(), graphkit.SideQuestionFrameForTest("q1", "s1", strings.Repeat("a", 2*model.StandInFieldBytes), "PRIV"))
			if err != nil {
				return err.Error()
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			type copied struct{ key, payload string }
			copies := make(chan copied, 3)
			listener := envoytest.New(t, envoytest.Live("s1", "planner", "btw"))
			listener.Before(func(_ context.Context, call envoytest.Call) error {
				if call.Ask != envoytest.AskResolve {
					return nil
				}
				copies <- copied{call.Send.Key, call.Send.Payload}
				if len(copies) == 1 {
					return envoytest.BadRequest("the message is too large")
				}
				return nil
			})
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: listener.Direct()}})
			if failure := tc.send(s); failure != "" {
				t.Fatalf("the send failed: %s", failure)
			}
			if len(copies) != 2 {
				t.Fatalf("Envoy took %d copies, want the whole one and the small one", len(copies))
			}
			whole, small := <-copies, <-copies
			if whole.key != tc.wantKey || small.key != tc.wantKey {
				t.Errorf("the copies went out under the keys %q and %q, want %q for both", whole.key, small.key, tc.wantKey)
			}
			if small.payload != model.StandInFrame(whole.payload) || small.payload == whole.payload {
				t.Errorf("the second copy carries %s, want the first with its payload left out", small.payload)
			}
		})
	}
}
