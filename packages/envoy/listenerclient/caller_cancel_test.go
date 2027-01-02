package listenerclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func wantCancelled(t *testing.T, err error, cause error, applied string) *listenerclient.Error {
	t.Helper()
	e := wantError(t, err, "CANCELLED", applied)
	if !errors.Is(err, cause) || e.Retryable {
		t.Fatalf("error %+v (errors.Is %v: %t); want %v found and no second try", e, cause, errors.Is(err, cause), cause)
	}
	return e
}

func TestACallCancelledBeforeItsDialIsCancelledNotATransportFault(t *testing.T) {
	t.Parallel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(stop)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range retryCalls() {
		for _, end := range []struct {
			name  string
			ctx   context.Context
			cause error
		}{{"cancelled", cancelled, context.Canceled}, {"past its deadline", expired, context.DeadlineExceeded}} {
			t.Run(tc.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()
				f := listenerclienttest.New(t)
				f.Script(tc.method, tc.route, listenerclienttest.Answer{Body: tc.done})
				transport, dials := dialsFailing(t)
				c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "token", Transport: transport})
				wantCancelled(t, tc.call(end.ctx, c), end.cause, listenerclient.AppliedNo)
				if got := dials.Load(); got != 0 || len(f.Requests()) != 0 {
					t.Errorf("%d dials and %d requests; want none", got, len(f.Requests()))
				}
			})
		}
	}
}

func TestACallCancelledWhileItWaitsToTryAgainStopsAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range retryCalls() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(tc.method, tc.route, listenerclienttest.Answer{Body: tc.done})
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			var dials atomic.Int32
			transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if dials.Add(1) == 1 {
					time.AfterFunc(20*time.Millisecond, cancel)
					return nil, errors.New("connection refused")
				}
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}}
			t.Cleanup(transport.CloseIdleConnections)
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "token", Transport: transport})
			start := time.Now()
			err := tc.call(ctx, c)
			took := time.Since(start)
			wantCancelled(t, err, context.Canceled, listenerclient.AppliedNo)
			if got := dials.Load(); got != 1 || len(f.Requests()) != 0 || took >= 125*time.Millisecond {
				t.Errorf("%d dials, %d requests, took %v; want the one failed dial, no request, and no wait for the pause to end", got, len(f.Requests()), took)
			}
		})
	}
}

func TestACallCancelledAfterItsBytesWentOutIsCancelledAndNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range retryCalls() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(tc.method, tc.route, listenerclienttest.Answer{Hold: true})
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "token"})
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			result := make(chan error, 1)
			go func() { result <- tc.call(ctx, c) }()
			for deadline := time.Now().Add(5 * time.Second); len(f.Requests()) == 0; time.Sleep(2 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the listener got no request within 5 s")
				}
			}
			cancel()
			err := <-result
			requests := f.Requests()
			if len(requests) != 1 {
				t.Fatalf("%d requests; want the one held request and no second", len(requests))
			}
			if tc.method == http.MethodGet {
				wantCancelled(t, err, context.Canceled, listenerclient.AppliedNo)
				return
			}
			e := wantCancelled(t, err, context.Canceled, listenerclient.AppliedUnknown)
			if !tc.keyed {
				return
			}
			var sent struct {
				Key string `json:"idempotency_key"`
			}
			if json.Unmarshal(requests[0].Body, &sent) != nil || sent.Key == "" || e.IdempotencyKey != sent.Key {
				t.Errorf("error key %q; want the sent key %q", e.IdempotencyKey, sent.Key)
			}
		})
	}
}

type cancelAfterHeaders struct {
	base   http.RoundTripper
	cancel context.CancelFunc
}

func (t cancelAfterHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	if err == nil {
		t.cancel()
	}
	return response, err
}

func TestACallCancelledWhileItReadsTheAnswerIsCancelledAndNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range retryCalls() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := listenerclienttest.New(t)
			f.Script(tc.method, tc.route, listenerclienttest.Answer{Body: tc.done, Stall: true})
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			base := &http.Transport{}
			t.Cleanup(base.CloseIdleConnections)
			c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "token", Transport: cancelAfterHeaders{base: base, cancel: cancel}})
			err := tc.call(ctx, c)
			requests := f.Requests()
			applied := listenerclient.AppliedAnswerLost
			if tc.method == http.MethodGet {
				applied = listenerclient.AppliedNo
			}
			e := wantCancelled(t, err, context.Canceled, applied)
			if len(requests) != 1 || e.Status != http.StatusOK {
				t.Fatalf("%d requests, error status %d; want the one request and the status of the answer whose body was cut", len(requests), e.Status)
			}
			if !tc.keyed {
				return
			}
			var sent struct {
				Key string `json:"idempotency_key"`
			}
			if json.Unmarshal(requests[0].Body, &sent) != nil || sent.Key == "" || e.IdempotencyKey != sent.Key {
				t.Errorf("error key %q; want the sent key %q", e.IdempotencyKey, sent.Key)
			}
		})
	}
}

// A cancel while the body of a refusal or a failure (a status outside 2xx) is read gives CANCELLED
// with the status of the answer whose body was cut, never the code or the retry of the cut problem
// body. The status decides Applied: a refusal applied nothing, and a write's 503 may have landed.
func TestACallCancelledWhileItReadsAProblemAnswerIsCancelledAndNotSentAgain(t *testing.T) {
	t.Parallel()
	problem := `{"error":"the listener refuses this call for the test","code":"REFUSED_FOR_TEST","expected":["session_id"]}`
	for _, status := range []int{http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable} {
		for _, tc := range retryCalls() {
			t.Run(strconv.Itoa(status)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				f := listenerclienttest.New(t)
				f.Script(tc.method, tc.route, listenerclienttest.Answer{Status: status, Body: problem, Stall: true})
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				base := &http.Transport{}
				t.Cleanup(base.CloseIdleConnections)
				c := newCaller(t, listenerclient.Options{BaseURL: f.URL(), Bearer: "token", Transport: cancelAfterHeaders{base: base, cancel: cancel}})
				err := tc.call(ctx, c)
				requests := f.Requests()
				applied := listenerclient.AppliedNo
				if status == http.StatusServiceUnavailable && tc.method != http.MethodGet {
					applied = listenerclient.AppliedUnknown
				}
				e := wantCancelled(t, err, context.Canceled, applied)
				if len(requests) != 1 || e.Status != status {
					t.Fatalf("%d requests, error status %d; want the one request and the status %d of the answer whose body was cut", len(requests), e.Status, status)
				}
				if len(e.Expected) != 0 {
					t.Errorf("expected fields %q; a cut problem body names none", e.Expected)
				}
				if !tc.keyed || applied == listenerclient.AppliedNo {
					return
				}
				var sent struct {
					Key string `json:"idempotency_key"`
				}
				if json.Unmarshal(requests[0].Body, &sent) != nil || sent.Key == "" || e.IdempotencyKey != sent.Key {
					t.Errorf("error key %q; want the sent key %q", e.IdempotencyKey, sent.Key)
				}
			})
		}
	}
}
