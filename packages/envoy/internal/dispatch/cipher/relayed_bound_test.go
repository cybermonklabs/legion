package cipher

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// boundMargin is how far past the broker's bound of a route Dispatch relays (the routes' one
// caller) Dispatch must still wait: the time the broker's failure needs to reach Dispatch, on a
// loaded pod and across the network between them.
const boundMargin = time.Second

// relayedCalls are Dispatch's calls of the two routes the broker bounds at
// cipherwire.RelayedDeadline, GET /v1/pending and POST /v1/grants/{id}/revoke-by-approver.
var relayedCalls = []struct {
	what string
	call func(ctx context.Context, client *Client) error
}{
	{"GET /v1/pending", func(ctx context.Context, client *Client) error {
		_, err := client.Pending(ctx, "person@example.com")
		return err
	}},
	{"POST /v1/grants/{id}/revoke-by-approver", func(ctx context.Context, client *Client) error {
		_, err := client.RevokeByApprover(ctx, "grant-1", "person@example.com")
		return err
	}},
}

// TestCallTimeoutOutlastsTheRelayedBound: Dispatch's window for a broker call (CallTimeout) ends
// at least boundMargin after the bound the broker gives the two routes Dispatch relays
// (cipherwire.RelayedDeadline), so a store that stalls on either ends the call as the broker's own
// failure, with its line, before Dispatch gives up rather than as Dispatch's leaving, which writes
// none. The broker's half, internal/cipher/api's TestEachBoundedRouteEndsBeforeItsCallersGiveUp,
// holds each of those routes to a bound of RelayedDeadline at most.
func TestCallTimeoutOutlastsTheRelayedBound(t *testing.T) {
	if left := CallTimeout - cipherwire.RelayedDeadline; left < boundMargin {
		t.Fatalf("CallTimeout %s ends %s after the broker's relayed bound %s, want at least %s: a store that stalls would end as Dispatch's leaving, with no failure line",
			CallTimeout, left, cipherwire.RelayedDeadline, boundMargin)
	}
}

// TestARelayedCallReadsTheBrokersFailureBeforeItGivesUp: each of Dispatch's calls of a route the
// broker bounds at cipherwire.RelayedDeadline, against a stand-in broker whose store never answers.
// A caller that leaves once its request reached the stalled store ends the call with an error that
// is no answer of the broker's. A call that waits carries Dispatch's whole window as its request's
// deadline; once the stand-in has held the request for the broker's bound, which the row passes at
// once rather than on the wall clock, it answers what the broker answers then, 500 INTERNAL, and
// the call must read it as the broker's *Error, with its status, within what is left of the window
// past that bound, held on the wall clock. The broker's half, internal/cipher/api's
// TestARouteStalledPastItsBoundFailsBeforeItsCallerGivesUp, holds the broker to that answer, its
// line and its count within RelayedDeadline + boundMargin of a stalled request's start.
func TestARelayedCallReadsTheBrokersFailureBeforeItGivesUp(t *testing.T) {
	for _, relayed := range relayedCalls {
		t.Run(relayed.what, func(t *testing.T) {
			reached := make(chan time.Time, 2)
			answer := make(chan struct{})
			release := sync.OnceFunc(func() { close(answer) })
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached <- time.Now()
				select {
				case <-r.Context().Done():
				case <-answer:
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"code":"INTERNAL","error":"stalled store failed"}`)
				}
			}))
			t.Cleanup(broker.Close)
			t.Cleanup(release)

			client := New(broker.URL, tokenFile(t, "account-token"))
			if client.HTTP.Transport != nil {
				t.Fatalf("client.HTTP.Transport = %T, want nil before wrapping it with recordedTransport", client.HTTP.Transport)
			}
			transport := &recordedTransport{}
			client.HTTP.Transport = transport

			ctx, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			left := make(chan error, 1)
			go func() { left <- relayed.call(ctx, client) }()
			testwait.Receive(t, relayed.what+" to reach the stalled store", reached)
			leave()
			var refused *Error
			if err := testwait.Receive(t, relayed.what+" whose caller left to end", left); err == nil || errors.As(err, &refused) {
				t.Fatalf("%s whose caller left ended with %v, want an error that is no answer of the broker's", relayed.what, err)
			}

			transport.reset()
			waitCtx, giveUp := context.WithCancel(testwait.Context(t))
			defer giveUp()
			answered := make(chan error, 1)
			go func() { answered <- relayed.call(waitCtx, client) }()
			armAt := testwait.Receive(t, relayed.what+" to reach the stalled store again", reached)
			deadline, asked := transport.requested()
			if !asked || deadline.IsZero() {
				t.Fatalf("%s: the transport recorded asked=%t with deadline %s, want a request carrying Dispatch's window as its deadline", relayed.what, asked, deadline)
			}
			windowLeft := deadline.Sub(armAt) - cipherwire.RelayedDeadline
			if windowLeft <= 0 {
				t.Fatalf("%s: no window left past the broker's bound %s (deadline %s, reached %s)",
					relayed.what, cipherwire.RelayedDeadline, deadline.Format(time.RFC3339Nano), armAt.Format(time.RFC3339Nano))
			}
			waited := time.Since(armAt)
			timer := time.AfterFunc(windowLeft, giveUp)
			defer timer.Stop()
			release()

			err := testwait.Receive(t, relayed.what+" to read the broker's failure", answered)
			if !errors.As(err, &refused) {
				t.Fatalf("%s: the call ended with %v before reading the broker's failure, want its *Error", relayed.what, err)
			}
			if refused.Status != http.StatusInternalServerError {
				t.Fatalf("%s read the broker's failure as %d, want %d", relayed.what, refused.Status, http.StatusInternalServerError)
			}
			done, read := transport.done()
			if !read {
				t.Fatalf("%s: the transport recorded no end of the broker's answer", relayed.what)
			}
			if effective := done.Add(-waited + cipherwire.RelayedDeadline); effective.After(deadline) {
				t.Fatalf("%s read the broker's answer past its deadline (effective %s > deadline %s; done %s, waited %s)",
					relayed.what, effective.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano), done.Format(time.RFC3339Nano), waited)
			}
		})
	}
}

// recordedTransport is http.DefaultTransport recording, for the first request since it was made or
// reset, the request's deadline and the instant the answer's body was read to its end or closed.
type recordedTransport struct {
	mu       sync.Mutex
	asked    bool
	deadline time.Time
	answered bool
	end      time.Time
}

func (r *recordedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.mu.Lock()
	first := !r.asked
	if first {
		r.asked = true
		r.deadline, _ = request.Context().Deadline()
	}
	r.mu.Unlock()
	response, err := http.DefaultTransport.RoundTrip(request)
	if !first || err != nil {
		return response, err
	}
	response.Body = &endedBody{ReadCloser: response.Body, ended: r.bodyEnded}
	return response, nil
}

func (r *recordedTransport) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked, r.deadline, r.answered, r.end = false, time.Time{}, false, time.Time{}
}

func (r *recordedTransport) bodyEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.answered {
		r.answered = true
		r.end = time.Now()
	}
}

// requested reports the first request's deadline, and whether there was a request.
func (r *recordedTransport) requested() (deadline time.Time, asked bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deadline, r.asked
}

// done reports when the first answer's body ended, and whether it has.
func (r *recordedTransport) done() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.end, r.answered
}

// endedBody calls ended once, when its body is read to its end or closed.
type endedBody struct {
	io.ReadCloser
	once  sync.Once
	ended func()
}

func (b *endedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.once.Do(b.ended)
	}
	return n, err
}

func (b *endedBody) Close() error {
	b.once.Do(b.ended)
	return b.ReadCloser.Close()
}
