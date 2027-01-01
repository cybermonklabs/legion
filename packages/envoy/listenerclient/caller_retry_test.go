package listenerclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

type retryCall struct {
	name, method, route string
	keyed               bool
	call                func(context.Context, *listenerclient.Caller) error
	done                string
}

func retryCalls() []retryCall {
	return []retryCall{
		{"a keyed send", http.MethodPost, "/v1/messages/send", true, func(ctx context.Context, c *listenerclient.Caller) error {
			_, err := c.Send(ctx, listenerwire.SendRequest{TargetSession: "target", MessageBody: listenerwire.MessageBody{Message: "one"}})
			return err
		}, `{"event_id":"e-1","recipient":"target","state":"connected"}`},
		{"an unkeyed subscribe", http.MethodPost, "/v1/interests/subscribe", false, func(ctx context.Context, c *listenerclient.Caller) error {
			_, err := c.Subscribe(ctx, listenerwire.SubscribeRequest{SessionID: "owner", Topics: []string{"notifications.team.test"}})
			return err
		}, `{"session_id":"owner"}`},
		{"an unkeyed role claim", http.MethodPost, "/v1/roles/set", false, func(ctx context.Context, c *listenerclient.Caller) error {
			_, err := c.SetRole(ctx, listenerwire.RoleSetRequest{SessionID: "owner", Role: "lead"})
			return err
		}, `{"session_id":"owner"}`},
		{"a read", http.MethodGet, "/v1/sessions", false, func(ctx context.Context, c *listenerclient.Caller) error {
			_, err := c.AllSessions(ctx, listenerwire.SessionsQuery{})
			return err
		}, `[]`},
	}
}

func dialsFailing(t *testing.T, failing ...int32) (*http.Transport, *atomic.Int32) {
	t.Helper()
	var dials atomic.Int32
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if slices.Contains(failing, dials.Add(1)) {
			return nil, errors.New("connection refused")
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return transport, &dials
}

func TestACallWhoseConnectionFailedBeforeAnyByteIsTriedOnceMore(t *testing.T) {
	t.Parallel()
	for _, tc := range retryCalls() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(tc.method, tc.route, listenerclienttest.Answer{Body: tc.done})
			transport, dials := dialsFailing(t, 1)
			if err := tc.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL(), Transport: transport})); err != nil {
				t.Fatalf("call after one failed dial = %v; want it done on the second attempt", err)
			}
			if dials.Load() != 2 || len(f.Requests()) != 1 {
				t.Fatalf("%d dials and %d requests at the listener; want 2 dials and the second attempt's one request", dials.Load(), len(f.Requests()))
			}
		})
		t.Run(tc.name+" that reaches no listener twice", func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			transport, dials := dialsFailing(t, 1, 2, 3)
			err := tc.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL(), Transport: transport}))
			if e := wantError(t, err, "TRANSPORT", "no"); e.Status != 0 {
				t.Fatalf("status = %d; want none", e.Status)
			}
			if dials.Load() != 2 || len(f.Requests()) != 0 {
				t.Fatalf("%d dials and %d requests; want 2 dials and none", dials.Load(), len(f.Requests()))
			}
		})
	}
}

func TestABrokerTradeDuringACallIsNoByteSentToTheListener(t *testing.T) {
	t.Parallel()
	subscribe := retryCalls()[1]
	notLive := listenerclienttest.Answer{Status: http.StatusUnauthorized, Body: `{"code":"` + listenerwire.CodeBrokerTokenNotActive + `","error":"the token is not live"}`}
	for _, tc := range []struct {
		name                    string
		refused                 bool
		dials, requests, trades int
	}{
		{"a trade the broker makes", false, 3, 2, 2},
		{"a trade the broker refuses", true, 1, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broker := listenerclienttest.NewBroker(t)
			f := listenerclienttest.New(t)
			f.Script(subscribe.method, subscribe.route, notLive, listenerclienttest.Answer{Body: subscribe.done})
			transport, dials := dialsFailing(t, 2)
			// Each request dials its own connection, so the second call's request meets the failing dial.
			transport.DisableKeepAlives = true
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Lookup: broker.Lookup, OwnerSession: "owner", Transport: transport})
			wantError(t, subscribe.call(t.Context(), c), listenerwire.CodeBrokerTokenNotActive, listenerclient.AppliedNo)
			broker.Refuse(tc.refused)
			err := subscribe.call(t.Context(), c)
			if tc.refused {
				e := wantError(t, err, "NOT_SIGNED_IN", listenerclient.AppliedNo)
				if want := "the broker did not trade a new listener credential for session " + broker.Sessions()[0] + " during the call"; e.Detail != want || !e.Retryable {
					t.Fatalf("failed trade: detail %q, retryable %v; want %q, retryable", e.Detail, e.Retryable, want)
				}
			} else if err != nil {
				t.Fatalf("call whose trade connected and whose listener dial failed = %v; want it done on the second attempt", err)
			}
			if int(dials.Load()) != tc.dials || len(f.Requests()) != tc.requests || len(broker.Sessions()) != tc.trades {
				t.Fatalf("%d dials, %d requests at the listener and %d trades; want %d, %d and %d", dials.Load(), len(f.Requests()), len(broker.Sessions()), tc.dials, tc.requests, tc.trades)
			}
		})
	}
	t.Run("a held credential and a listener that is not reached", func(t *testing.T) {
		t.Parallel()
		broker := listenerclienttest.NewBroker(t)
		f := listenerclienttest.New(t)
		transport, dials := dialsFailing(t, 1, 2)
		err := subscribe.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL(), Lookup: broker.Lookup, OwnerSession: "owner", Transport: transport}))
		if e := wantError(t, err, "TRANSPORT", listenerclient.AppliedNo); e.Detail != "the listener did not answer" {
			t.Fatalf("detail %q; want the listener's failure", e.Detail)
		}
		if dials.Load() != 2 || len(f.Requests()) != 0 || len(broker.Sessions()) != 1 {
			t.Fatalf("%d dials, %d requests at the listener and %d trades; want 2, none and the first trade", dials.Load(), len(f.Requests()), len(broker.Sessions()))
		}
	})
}

func idempotencyKey(t *testing.T, body []byte) string {
	t.Helper()
	var message listenerwire.MessageBody
	if err := json.Unmarshal(body, &message); err != nil {
		t.Fatal(err)
	}
	return message.IdempotencyKey
}

func TestAfterARequestWasSentOnlyAKeyedWriteOrAReadIsTriedAgain(t *testing.T) {
	t.Parallel()
	notSent := `{"error":"` + contracts.MessageNotSentPrefix + `: the bus refused it"}`
	for _, answer := range []struct {
		name    string
		answer  listenerclienttest.Answer
		notSent bool
	}{
		{"no answer", listenerclienttest.Answer{Drop: true}, false},
		{"408", listenerclienttest.Answer{Status: http.StatusRequestTimeout, Body: `{"error":"the request timed out"}`}, false},
		{"500", listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"error":"the listener failed"}`}, false},
		{"503", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"maybe_stored","error":"the bus did not answer"}`}, false},
		{"503 naming a message not sent", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: notSent}, true},
	} {
		for _, tc := range retryCalls() {
			t.Run(tc.name+" after "+answer.name, func(t *testing.T) {
				t.Parallel()
				f := listenerclienttest.New(t)
				f.Script(tc.method, tc.route, answer.answer)
				err := tc.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: f.URL()}))
				applied := listenerclient.AppliedUnknown
				if tc.method == http.MethodGet || answer.notSent {
					applied = listenerclient.AppliedNo
				}
				var e *listenerclient.Error
				if !errors.As(err, &e) || e.Applied != applied {
					t.Fatalf("error = %+v; want applied %s", err, applied)
				}
				calls := 1
				if tc.keyed || tc.method == http.MethodGet {
					calls = 2
				}
				requests := f.Requests()
				if len(requests) != calls {
					t.Fatalf("%d requests at the listener; want %d", len(requests), calls)
				}
				if !tc.keyed {
					return
				}
				first, second := idempotencyKey(t, requests[0].Body), idempotencyKey(t, requests[1].Body)
				if first == "" || second != first {
					t.Fatalf("keys %q then %q; want one key on both attempts", first, second)
				}
				if applied == listenerclient.AppliedUnknown && e.IdempotencyKey != first {
					t.Fatalf("the unknown outcome names key %q; want %q", e.IdempotencyKey, first)
				}
			})
		}
	}
}

func TestAnAnswerCutShortIsJudgedByItsStatus(t *testing.T) {
	t.Parallel()
	send := retryCalls()[0]
	subscribe := retryCalls()[1]
	role := func(ctx context.Context, c *listenerclient.Caller) error {
		_, err := c.Role(ctx, "lead")
		return err
	}
	for _, tc := range []struct {
		name     string
		call     func(context.Context, *listenerclient.Caller) error
		status   int
		code     string
		applied  string
		requests int32
	}{
		{"a keyed send refused 400", send.call, http.StatusBadRequest, "SERVER_REFUSED", listenerclient.AppliedNo, 1},
		{"a keyed send refused 403", send.call, http.StatusForbidden, "FORBIDDEN", listenerclient.AppliedNo, 1},
		{"a role read refused 404", role, http.StatusNotFound, "SERVER_REFUSED", listenerclient.AppliedNo, 1},
		{"a keyed send refused 429", send.call, http.StatusTooManyRequests, "RATE_LIMITED", listenerclient.AppliedNo, 1},
		{"an unkeyed subscribe refused 429", subscribe.call, http.StatusTooManyRequests, "RATE_LIMITED", listenerclient.AppliedNo, 1},
		{"a keyed send answered 503", send.call, http.StatusServiceUnavailable, "SERVER_REFUSED", listenerclient.AppliedUnknown, 2},
		{"an unkeyed subscribe answered 503", subscribe.call, http.StatusServiceUnavailable, "SERVER_REFUSED", listenerclient.AppliedUnknown, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				cutShort(w, tc.status, `{"code":"refu`)
			}))
			t.Cleanup(server.Close)
			err := tc.call(t.Context(), newCaller(t, listenerclient.Options{BaseURL: server.URL}))
			if e := wantError(t, err, tc.code, tc.applied); e.Status != tc.status {
				t.Fatalf("status = %d; want %d", e.Status, tc.status)
			}
			if requests.Load() != tc.requests {
				t.Fatalf("%d requests; want %d", requests.Load(), tc.requests)
			}
		})
	}
}
