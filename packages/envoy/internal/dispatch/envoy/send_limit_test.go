package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type sendLimitIdentity struct {
	before func()
}

func (i sendLimitIdentity) token(context.Context, time.Time) (string, error) {
	if i.before != nil {
		i.before()
	}
	return testAccountToken, nil
}

func (sendLimitIdentity) forget() {}

type sendLimitTransport func(*http.Request) (*http.Response, error)

func (f sendLimitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type limitedClientCall struct {
	name, route string
	call        func(context.Context, *Client, func() bool) (string, error)
}

func limitedClientCalls() []limitedClientCall {
	return []limitedClientCall{
		{"Send", "/v1/messages/send", func(ctx context.Context, client *Client, limitPassed func() bool) (string, error) {
			result, err := client.Send(ctx, SendInput{
				TargetSession: "s1", Message: "m", IdempotencyKey: "k", LimitPassed: limitPassed, ControllerDelivery: testDeliberateDelivery,
			})
			return result.EnvelopeID, err
		}},
		{"PublishToRole", "/v1/messages/publish", func(ctx context.Context, client *Client, limitPassed func() bool) (string, error) {
			result, err := client.PublishToRole(ctx, RolePublishInput{
				Role: "reviewer", Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "post"},
				Message: "m", IdempotencyKey: "k", LimitPassed: limitPassed, ControllerDelivery: testDeliberateDelivery,
			})
			return result.EnvelopeID, err
		}},
	}
}

func requireUnsentLimitError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrSendLimit) {
		t.Fatalf("a request stopped at its send limit returned %v, want ErrSendLimit", err)
	}
	for _, other := range []error{
		ErrUnavailable, ErrUnreachable, ErrAccountToken, ErrNoListenerIdentity,
		ErrNoRoleHolder, ErrRoleNotKept, ErrNotFound, ErrReceiptTimeout, ErrCallWindow,
	} {
		if errors.Is(err, other) {
			t.Errorf("the unsent limit error %v matches %v, want its own error identity", err, other)
		}
	}
}

func TestAListenerSendLimitIsCheckedAfterIdentity(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			limit := start.Add(time.Second)
			calls, tokens := 0, 0
			transport := sendLimitTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				answer := httptest.NewRecorder()
				_, _ = answer.WriteString(`{"event_id":"too-late","recipient":"s1"}`)
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			client.identity = sendLimitIdentity{before: func() {
				tokens++
				fake.Set(limit)
			}}
			_, err := call.call(t.Context(), client, func() bool { return !fake.Now().Before(limit) })
			if tokens != 1 || calls != 0 {
				t.Errorf("identity reads = %d, HTTP requests = %d; want one identity read and zero requests at the limit", tokens, calls)
			}
			requireUnsentLimitError(t, err)
		})
	}
}

func TestAListenerSendLimitIsCheckedAfterAnIdentityRefusal(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			limit := start.Add(time.Second)
			calls, tokens := 0, 0
			transport := sendLimitTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				answer := httptest.NewRecorder()
				if calls == 1 {
					answer.WriteHeader(http.StatusUnauthorized)
					_, _ = answer.WriteString(`{"error":"unauthorized"}`)
				} else {
					_, _ = answer.WriteString(`{"event_id":"too-late","recipient":"s1"}`)
				}
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			client.identity = sendLimitIdentity{before: func() {
				tokens++
				if tokens == 2 {
					fake.Set(limit)
				}
			}}
			_, err := call.call(t.Context(), client, func() bool { return !fake.Now().Before(limit) })
			if tokens != 2 || calls != 1 {
				t.Errorf("identity reads = %d, HTTP requests = %d; want two identity reads and only the refused request", tokens, calls)
			}
			requireUnsentLimitError(t, err)
		})
	}
}

func TestAListenerSendLimitIsCheckedBeforeTheSmallCopy(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			limit := start.Add(time.Second)
			calls := 0
			transport := sendLimitTransport(func(*http.Request) (*http.Response, error) {
				calls++
				fake.Set(limit)
				answer := httptest.NewRecorder()
				answer.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = answer.WriteString(`{"error":"the message is too large"}`)
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			client.identity = sendLimitIdentity{}
			_, err := call.call(t.Context(), client, func() bool { return !fake.Now().Before(limit) })
			if calls != 1 {
				t.Errorf("HTTP requests = %d, want only the whole copy, which the listener refused", calls)
			}
			requireUnsentLimitError(t, err)
		})
	}
}

func TestAListenerSendLimitIsCheckedAfterRetryAfter(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			limit := start.Add(time.Second / 2)
			calls := 0
			transport := sendLimitTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				answer := httptest.NewRecorder()
				if calls == 1 {
					answer.Header().Set("Retry-After", "1")
					answer.WriteHeader(http.StatusServiceUnavailable)
					_, _ = answer.WriteString(uncheckedIdentityAnswer)
				} else {
					_, _ = answer.WriteString(`{"event_id":"too-late","recipient":"s1"}`)
				}
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", sendIdentity(t), WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			answered := make(chan error, 1)
			go func() {
				_, err := call.call(t.Context(), client, func() bool { return !fake.Now().Before(limit) })
				answered <- err
			}()
			fake.AwaitArmedAt(t, "the identity-unchecked Retry-After", start.Add(time.Second))
			fake.Advance(time.Second)
			err := testwait.Receive(t, "the retry stopped at its send limit", answered)
			if calls != 1 {
				t.Errorf("the identity-unchecked request was followed by %d requests, want none", calls-1)
			}
			requireUnsentLimitError(t, err)
		})
	}
}

func TestAListenerSendLimitKeepsAnAlreadyStartedAnswer(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			limit := start.Add(time.Second)
			started, release := make(chan struct{}), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			t.Cleanup(open)
			transport := sendLimitTransport(func(request *http.Request) (*http.Response, error) {
				close(started)
				select {
				case <-release:
				case <-request.Context().Done():
					return nil, request.Context().Err()
				}
				if err := request.Context().Err(); err != nil {
					return nil, err
				}
				answer := httptest.NewRecorder()
				_, _ = answer.WriteString(`{"event_id":"retained-answer","recipient":"s1"}`)
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", sendIdentity(t), WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			type result struct {
				envelope string
				err      error
			}
			answered := make(chan result, 1)
			go func() {
				envelope, err := call.call(t.Context(), client, func() bool { return !fake.Now().Before(limit) })
				answered <- result{envelope, err}
			}()
			testwait.Receive(t, "the request to start before its send limit", started)
			fake.Advance(2 * time.Second)
			open()
			got := testwait.Receive(t, "the answer after its send limit", answered)
			if got.err != nil || got.envelope != "retained-answer" {
				t.Errorf("an already-started request answered %q, %v; want its retained answer", got.envelope, got.err)
			}
		})
	}
}

func TestAListenerSendWithoutALimitStillSendsAfterIdentity(t *testing.T) {
	t.Parallel()
	for _, call := range limitedClientCalls() {
		t.Run(call.name, func(t *testing.T) {
			start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			calls := 0
			transport := sendLimitTransport(func(request *http.Request) (*http.Response, error) {
				calls++
				if request.URL.Path != call.route || request.Header.Get("Authorization") != "Bearer "+testAccountToken {
					t.Errorf("request = %s with %q, want %s on Dispatch's identity", request.URL.Path, request.Header.Get("Authorization"), call.route)
				}
				answer := httptest.NewRecorder()
				_, _ = answer.WriteString(`{"event_id":"unlimited-answer","recipient":"s1"}`)
				return answer.Result(), nil
			})
			client := New("http://listener.invalid", WithClock(fake), WithHTTPClient(&http.Client{Transport: transport}))
			client.identity = sendLimitIdentity{before: func() { fake.Advance(time.Hour) }}
			envelope, err := call.call(t.Context(), client, nil)
			if err != nil || envelope != "unlimited-answer" || calls != 1 {
				t.Errorf("a caller with no limit answered %q, %v after %d requests; want one successful request", envelope, err, calls)
			}
		})
	}
}
