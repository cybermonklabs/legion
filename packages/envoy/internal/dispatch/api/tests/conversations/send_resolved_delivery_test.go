//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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
	kept := keptForPlanner()
	published := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
				t.Errorf("unexpected request %s %s, want the role publish", r.Method, r.URL.Path)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for _, tc := range []struct {
		name         string
		target       conversations.ResolvedMention
		answer       http.HandlerFunc
		wantEnvelope bool
		wantDup      bool
		wantFailure  bool
		wantQueued   bool
		late         bool
		destination  string
	}{
		{name: "the target did not resolve", target: conversations.ResolvedMention{Target: "role:planner", Delivery: "steer", ResolveError: "no live holder for role planner"}, wantFailure: true},
		{name: "no live session", target: conversations.ResolvedMention{Target: "session:s9", Delivery: "steer"}, wantFailure: true},
		{name: "the listener refused the send", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
		}, wantFailure: true},
		{name: "the listener failed without a reason", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}, wantFailure: true},
		{name: "the listener answered something unreadable", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"event_id":`))
		}, wantFailure: true},
		{name: "the listener answered too late", target: live, answer: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			_, _ = w.Write([]byte(`{"event_id":"envelope-late","recipient":"s1"}`))
		}, late: true, wantFailure: true},
		{name: "the listener published the send", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		}, wantEnvelope: true, destination: "session"},
		{name: "the stream already held the send", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"event_id":"envelope-2","recipient":"s1","duplicate":true}`))
		}, wantDup: true, destination: "session"},
		{name: "the listener stored the send for a stopped session", target: live, answer: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"event_id":"envelope-3","recipient":"s1","state":"stopped","last_seen":1700000000000}`))
		}, wantEnvelope: true, wantQueued: true, destination: "session"},
		{name: "the listener kept the publish for the role's next holder", target: kept,
			answer:       published(http.StatusAccepted, `{"event_id":"envelope-4","kept":true,"kept_reason":"unclaimed","kept_until":1793003600000}`),
			wantEnvelope: true, wantQueued: true, destination: "role_kept"},
		{name: "a live holder of the role took the publish", target: kept,
			answer:       published(http.StatusOK, `{"event_id":"envelope-5","holder":"s2","holder_state":"live"}`),
			wantEnvelope: true, destination: "role_forward"},
		{name: "the listener kept nothing of the publish", target: kept,
			answer:      published(http.StatusNotFound, `{"error":"no holder for role planner","reason":"unclaimed"}`),
			wantFailure: true},
		{name: "the listener answered the publish too late", target: kept, answer: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"event_id":"envelope-late","kept":true}`))
		}, late: true, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := "http://" + testport.Refused(t)
			if tc.answer != nil {
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(answerTakes)
					tc.answer(w, r)
				}))
				testcleanup.Add(t, listener.Close)
				url = listener.URL
			}
			window := apitest.PastTheRun
			if tc.late {
				window = 150 * time.Millisecond
			}
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(url, envoy.WithTimeout(window), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, url)))}})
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

func keptForPlanner() conversations.ResolvedMention {
	return *conversations.NewResolvedMentionForTest(conversations.ResolvedMentionFieldsForTest{
		Target: "role:planner", Delivery: "steer",
		Redirect: conversations.NewHandoffRedirectForTest(conversations.HandoffRedirectFieldsForTest{
			KeepForRole:    "planner",
			ListenerAnswer: conversations.ResolvedMention{Target: "role:planner", Delivery: "steer", ResolveError: "no holder for role planner"},
		}),
	})
}

func TestAPublishForARoleReportsTheSessionTheListenersAnswerNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		wantReached string
		wantQueued  bool
		limitPassed bool
	}{
		{name: "handed to the role's stopped agent", status: http.StatusOK,
			body: `{"event_id":"handed-off-1","recipient":"stopped-2"}`, wantReached: "stopped-2"},
		{name: "taken by a live holder", status: http.StatusOK,
			body: `{"event_id":"delivered-1","holder":"s2","holder_state":"live"}`, wantReached: "s2"},
		{name: "control: a 200 naming neither", status: http.StatusOK, body: `{"event_id":"delivered-2"}`},
		{name: "control: kept for a lapsed holder it names", status: http.StatusAccepted,
			body:       `{"event_id":"kept-1","holder":"s9","holder_state":"unresponsive","kept":true,"kept_reason":"holder_lapsed"}`,
			wantQueued: true},
		{name: "limit passed before publish", status: http.StatusOK,
			body: `{"event_id":"too-late","holder":"s2","holder_state":"live"}`, limitPassed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
					t.Errorf("unexpected request %s %s, want the role publish", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			testcleanup.Add(t, listener.Close)
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithTimeout(apitest.PastTheRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
			delivery := testserver.TestDelivery(keptForPlanner(), "role:planner")
			if tc.limitPassed {
				limit := time.Now().Add(-time.Second)
				(*conversations.PreparedDeliveryDeadlineForTest(&delivery)) = func() time.Time { return limit }
			}
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), delivery)
			if tc.limitPassed {
				if requests.Load() != 0 || !conversations.SendOutcomeNotSentForTest(&outcome) || conversations.SendOutcomeFailureForTest(&outcome) != "" || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil || conversations.SendOutcomeQueuedForTest(&outcome) || conversations.SendOutcomeReachedForTest(&outcome) != "" {
					t.Fatalf("expired publish made %d requests and answered %+v, want no request and an unsent outcome", requests.Load(), outcome)
				}
				return
			}
			if conversations.SendOutcomeFailureForTest(&outcome) != "" || conversations.SendOutcomeEnvelopeIDForTest(&outcome) == nil || conversations.SendOutcomeQueuedForTest(&outcome) != tc.wantQueued || conversations.SendOutcomeReachedForTest(&outcome) != tc.wantReached {
				t.Fatalf("sendResolvedDelivery = %+v, want an envelope, queued %v and the session %q reached", outcome, tc.wantQueued, tc.wantReached)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSendResolvedDeliveryWordsAKeptRolesFailuresAsASendsAre(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  http.HandlerFunc
		failure string
		late    bool
	}{
		{name: "nothing kept", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role planner","reason":"unclaimed"}`))
		}, failure: "no holder for role planner"},
		{name: "answered too late", answer: func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			w.WriteHeader(http.StatusAccepted)
		}, failure: conversations.ReceiptTimeoutTextForTest, late: true},
		{name: "a listener that is starting", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"service starting"}`))
		}, failure: conversations.ListenerUnreachablePrefixForTest + "listener returned 503: service starting"},
		{name: "a publish the listener could not confirm stored", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"maybe_stored","error":"envoy: the message bus did not answer: publish unacknowledged"}`))
		}, failure: conversations.StoreUnconfirmedTextForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(tc.answer)
			testcleanup.Add(t, listener.Close)
			window := apitest.PastTheRun
			if tc.late {
				window = 150 * time.Millisecond
			}
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithTimeout(window), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(keptForPlanner(), "role:planner"))
			if conversations.SendOutcomeFailureForTest(&outcome) != tc.failure || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil || conversations.SendOutcomeQueuedForTest(&outcome) {
				t.Fatalf("sendResolvedDelivery = %+v, want failure %q with no envelope", outcome, tc.failure)
			}
		})
	}
}

func TestAConnectedOnlySendToAKeptRoleIsNotKept(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s: a connected-only send keeps nothing for a role", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	testcleanup.Add(t, listener.Close)
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL)}})
	kept := keptForPlanner()
	delivery := testserver.TestDelivery(kept, "role:planner")
	(*conversations.ResolvedDeliveryConnectedOnlyForTest(conversations.PreparedDeliveryResolvedForTest(&delivery))) = true
	outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), delivery)
	if conversations.SendOutcomeFailureForTest(&outcome) != "no holder for role planner" || conversations.SendOutcomeRefusedForTest(&outcome) != &(*conversations.HandoffRedirectListenerAnswerForTest(conversations.ResolvedMentionRedirectForTest(&kept))) ||
		conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil || conversations.SendOutcomeQueuedForTest(&outcome) {
		t.Fatalf("sendResolvedDelivery = %+v, want the listener's no-holder answer refused, with nothing kept", outcome)
	}
	conversations.SendOutcomeObserveDeliveredForTest(outcome, model.Fence{OnDelivered: func(destination string) {
		t.Errorf("a connected-only refusal reported a delivery to %q without sending", destination)
	}})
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
	const stored = `{"event_id":"stored-1","recipient":"stopped-2","recipient_state":"gone","state":"stopped"}`
	for _, tc := range []struct {
		name        string
		route       string
		answer      string
		status      int
		refused     bool
		destination string
	}{
		{name: "a session the listener holds no record of", route: handedOff.Target, answer: stored, refused: true, destination: "session"},
		{name: "a role route's pinned session", route: "role:planner", answer: stored, refused: true, destination: "role_forward"},
		{name: "a repeat of the stored send", route: handedOff.Target, refused: true, destination: "session",
			answer: `{"event_id":"stored-1","recipient":"stopped-2","state":"stopped","duplicate":true}`},
		{name: "a send handed to the daemon", route: "role:planner", answer: `{"event_id":"handed-off-1","recipient":"stopped-2"}`, destination: "role_forward"},
		{name: "control: the listener refused the handoff", route: handedOff.Target, refused: true, status: http.StatusNotFound,
			answer: `{"error":"no live session stopped-2","state":"gone"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					t.Errorf("unexpected request %s %s, want the send", r.Method, r.URL.Path)
				}
				var sent listenerwire.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.Role != "" {
					t.Errorf("the send carried role %q (decode: %v), want no role mark on a send to a session handed off", sent.Role, err)
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.answer))
			}))
			testcleanup.Add(t, listener.Close)
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithTimeout(apitest.PastTheRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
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
					*conversations.SendOutcomeEnvelopeIDForTest(&outcome) != "handed-off-1" {
					t.Fatalf("sendResolvedDelivery = %+v, want it sent with the hand-off's envelope", outcome)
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
	send := func(body string) conversations.SendOutcomeForTest {
		t.Helper()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(body))
		}))
		testcleanup.Add(t, listener.Close)
		s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithTimeout(apitest.PastTheRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
		return api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(live, "session:s1"))
	}
	maybe := send(`{"code":"maybe_stored","error":"envoy: the message bus did not answer: publish unacknowledged"}`)
	if conversations.SendOutcomeFailureForTest(&maybe) != conversations.StoreUnconfirmedTextForTest || conversations.SendOutcomeFailureForTest(&maybe) == conversations.ReceiptTimeoutTextForTest || conversations.SendOutcomeEnvelopeIDForTest(&maybe) != nil {
		t.Fatalf("a 503 coded maybe_stored = %+v, want the failure %q and no envelope", maybe, conversations.StoreUnconfirmedTextForTest)
	}
	if !conversations.RetryableDeliveryFailureForTest(conversations.SendOutcomeFailureForTest(&maybe)) {
		t.Fatalf("%q is not retryable, want it retried under its key as a receipt timeout is", conversations.SendOutcomeFailureForTest(&maybe))
	}
	plain := send(`{"error":"envoy: the message bus did not answer: no responders"}`)
	if conversations.SendOutcomeFailureForTest(&plain) == conversations.StoreUnconfirmedTextForTest || !strings.HasPrefix(conversations.SendOutcomeFailureForTest(&plain), conversations.ListenerUnreachablePrefixForTest) {
		t.Fatalf("control: a 503 with no code = %+v, want an ordinary %q failure", plain, conversations.ListenerUnreachablePrefixForTest)
	}
}

func TestASendTheListenerAnsweredWithAnOutageIsTriedAgain(t *testing.T) {
	t.Parallel()
	session := "s1"
	live := conversations.ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: &session}
	for _, tc := range []struct {
		status  int
		body    string
		retried bool
	}{
		{http.StatusRequestTimeout, `<html>408 Request Timeout</html>`, true},
		{http.StatusTooManyRequests, `<html>429 Too Many Requests</html>`, true},
		{http.StatusBadGateway, `{"error":"upstream connect error"}`, true},
		{http.StatusNotImplemented, ``, true},
		{http.StatusHTTPVersionNotSupported, `{"error":"HTTP version not supported"}`, true},
		{http.StatusInternalServerError, `{"error":"envoy: the claim record of role legion-planner is unreadable: …"}`, false},
		{http.StatusBadRequest, `{"error":"message is required"}`, false},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer listener.Close()
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), testserver.TestDelivery(live, "session:s1"))
			if conversations.SendOutcomeFailureForTest(&outcome) == "" || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil {
				t.Fatalf("a send the listener answered %d = %+v, want a failure and no envelope", tc.status, outcome)
			}
			if got := conversations.RetryableDeliveryFailureForTest(conversations.SendOutcomeFailureForTest(&outcome)); got != tc.retried {
				t.Fatalf("a send the listener answered %d recorded %q, retried %t; want retried %t", tc.status, conversations.SendOutcomeFailureForTest(&outcome), got, tc.retried)
			}
		})
	}
}

func TestADeliveryTheListenerRefusesForItsSizeReachesItsSessionWithoutItsPayload(t *testing.T) {
	t.Parallel()
	frame := []byte(`{"event":{"id":7,"issue_key":"PRIV-1","project":"PRIV","type":"message.created","payload":{"id":"m1","body":"` +
		strings.Repeat("a", 2*model.StandInFieldBytes) + `"}},"delivery":{"attempt":1,"mode":"steer"}}`)
	for _, tc := range []struct {
		name, path string
		send       func(*api.ServerForTest) (failure string)
		wantKey    string
	}{
		{name: "a post for a role that no session holds", path: "/v1/messages/publish", wantKey: "m1:steer", send: func(s *api.ServerForTest) string {
			d := testserver.TestDelivery(keptForPlanner(), "role:planner")
			(*conversations.ResolvedDeliveryFrameForTest(conversations.PreparedDeliveryResolvedForTest(&d))) = frame
			outcome := api.ServerSendResolvedDeliveryForTest(s, context.Background(), d)
			return conversations.SendOutcomeFailureForTest(&outcome)
		}},
		{name: "a question to the writer of an ask", path: "/v1/messages/send", wantKey: "definition:q1", send: func(s *api.ServerForTest) string {
			err := graphkit.ServerSendSystemFrameForTest(s.Server, context.Background(), graphkit.SideQuestionFrameForTest("q1", "s1", strings.Repeat("a", 2*model.StandInFieldBytes)))
			if err != nil {
				return err.Error()
			}
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			posts := make(chan listenerwire.MessageBody, 3)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body listenerwire.MessageBody
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != tc.path {
					t.Errorf("the listener was posted %s (%v), want a message on %s", r.URL.Path, err, tc.path)
				}
				posts <- body
				if len(posts) == 1 {
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					_, _ = w.Write([]byte(`{"error":"the message is too large"}`))
					return
				}
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
			}))
			testcleanup.Add(t, listener.Close)
			s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithTimeout(apitest.PastTheRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))}})
			if failure := tc.send(s); failure != "" {
				t.Fatalf("the send failed: %s", failure)
			}
			if len(posts) != 2 {
				t.Fatalf("the listener took %d posts, want the whole copy and the small one", len(posts))
			}
			whole, small := <-posts, <-posts
			if whole.Payload == nil || small.Payload == nil {
				t.Fatalf("the listener took the payloads %v and %v, want two frames", whole.Payload, small.Payload)
			}
			if whole.IdempotencyKey != tc.wantKey || small.IdempotencyKey != tc.wantKey {
				t.Errorf("the copies went out under the keys %q and %q, want %q for both", whole.IdempotencyKey, small.IdempotencyKey, tc.wantKey)
			}
			if *small.Payload != model.StandInFrame(*whole.Payload) || *small.Payload == *whole.Payload {
				t.Errorf("the second copy carries %s, want the first with its payload left out", *small.Payload)
			}
		})
	}
}
