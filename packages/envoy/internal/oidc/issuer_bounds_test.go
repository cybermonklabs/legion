package oidc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADiscoveryReadRunsUnderItsAttemptBound(t *testing.T) {
	read := func(deadline *time.Time, bounded *bool) func(ctx context.Context) (int, error) {
		return func(ctx context.Context) (int, error) {
			*deadline, *bounded = ctx.Deadline()
			return 0, errors.New("the read is not answered here")
		}
	}
	var deadline time.Time
	var bounded bool
	product := newDiscovery("https://issuer.example", read(&deadline, &bounded), lazyOptionsOf(nil))
	before := time.Now()
	if _, err := product.discover(context.Background()); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("discover: err = %v, want ErrIssuerUnavailable", err)
	}
	after := time.Now()
	if !bounded || deadline.Before(before.Add(discoveryAttemptTimeout)) || deadline.After(after.Add(discoveryAttemptTimeout)) {
		t.Fatalf("the product's read: deadline %v (bounded %t), want discoveryAttemptTimeout (%s) from the call, between %v and %v", deadline, bounded, discoveryAttemptTimeout, before.Add(discoveryAttemptTimeout), after.Add(discoveryAttemptTimeout))
	}
	end := time.Now().Add(time.Hour)
	for _, run := range []struct {
		name    string
		options []LazyOption
		bounded bool
		end     time.Time
	}{
		{name: "a zero deadline", options: []LazyOption{WithWaitDeadline(clock.Deadline{})}, bounded: true},
		{name: "an explicit deadline", options: []LazyOption{WithWaitDeadline(clock.DeadlineAt(end, true))}, bounded: true, end: end},
		{name: "no deadline", options: []LazyOption{WithWaitDeadline(clock.DeadlineAt(time.Time{}, false))}},
		{name: "a later arm replaces the deadline", options: []LazyOption{WithWaitDeadline(clock.DeadlineAt(time.Time{}, false)), WithWaitArm(context.WithTimeout)}, bounded: true},
		{name: "a later deadline replaces the arm", options: []LazyOption{WithWaitArm(context.WithTimeout), WithWaitDeadline(clock.DeadlineAt(end, true))}, bounded: true, end: end},
		{name: "a later no-deadline option replaces the arm", options: []LazyOption{WithWaitArm(context.WithTimeout), WithWaitDeadline(clock.DeadlineAt(time.Time{}, false))}},
		{name: "a later nil arm restores the bound", options: []LazyOption{WithWaitDeadline(clock.DeadlineAt(end, true)), WithWaitArm(nil)}, bounded: true},
		{name: "a zero deadline restores the bound", options: []LazyOption{WithWaitDeadline(clock.DeadlineAt(time.Time{}, false)), WithWaitDeadline(clock.Deadline{})}, bounded: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			var deadline time.Time
			var bounded bool
			issuer := newDiscovery("https://issuer.example", read(&deadline, &bounded), lazyOptionsOf(run.options))
			before := time.Now()
			if _, err := issuer.discover(context.Background()); !errors.Is(err, ErrIssuerUnavailable) {
				t.Fatalf("discover: err = %v, want ErrIssuerUnavailable", err)
			}
			after := time.Now()
			if bounded != run.bounded {
				t.Fatalf("the issuer read has a deadline %t, want %t", bounded, run.bounded)
			}
			if !run.bounded {
				return
			}
			if !run.end.IsZero() {
				if deadline.Before(run.end) || deadline.After(run.end.Add(after.Sub(before))) {
					t.Errorf("the issuer read ends at %v, want %v plus no more than the call's elapsed time %v", deadline, run.end, after.Sub(before))
				}
			} else if deadline.Before(before.Add(discoveryAttemptTimeout)) || deadline.After(after.Add(discoveryAttemptTimeout)) {
				t.Errorf("the issuer read ends at %v, want its attempt bound between %v and %v", deadline, before.Add(discoveryAttemptTimeout), after.Add(discoveryAttemptTimeout))
			}
		})
	}
}

func newSilentServer(t *testing.T) (server *httptest.Server, arrived <-chan struct{}) {
	t.Helper()
	release := make(chan struct{})
	reached := make(chan struct{}, 1)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})
	return server, reached
}

func TestACodeFlowWaitsForItsIssuerUnderItsBounds(t *testing.T) {
	fake := clocktest.New(time.Now())
	product := NewCodeFlowOn("https://issuer.example", flowClientID, flowClientSecret, "", fake)
	if got := product.http.Timeout; got != TokenTimeout {
		t.Fatalf("a flow with no arm bounds a code exchange by %s, want TokenTimeout (%s)", got, TokenTimeout)
	}
	silent, _ := newSilentServer(t)
	refreshed := make(chan error, 1)
	go func() {
		response, err := product.refreshClient.Get(silent.URL + "/token")
		if err == nil {
			err = response.Body.Close()
		}
		refreshed <- err
	}()
	fake.AwaitArmedAt(t, "a refresh request's bound, TokenTimeout on the flow's clock", fake.Now().Add(TokenTimeout))
	fake.Advance(TokenTimeout)
	if err := testwait.Receive(t, "a refresh request the issuer never answers to end past TokenTimeout on the flow's clock", refreshed); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a refresh request the issuer never answers, past TokenTimeout on the flow's clock: err = %v, want context.DeadlineExceeded", err)
	}
}

func TestACallThroughAnArmedTokenClientEndsAtTheArmsEnd(t *testing.T) {
	fake := clocktest.New(time.Now())
	silent, arrived := newSilentServer(t)
	type answer struct {
		response *http.Response
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := armedTokenClient(fake.WithTimeout).Get(silent.URL)
		answered <- answer{response, err}
	}()
	testwait.Receive(t, "a call to the issuer that never answers to reach it", arrived)
	fake.Advance(TokenTimeout)
	got := testwait.Receive(t, "a call to the issuer that never answers to end at the arm's end", answered)
	if got.err == nil {
		t.Fatalf("a call to an issuer that never answers answered %s (closing its body: %v), want the arm's end", got.response.Status, got.response.Body.Close())
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("a call to an issuer that never answers: err = %v, want context.DeadlineExceeded", got.err)
	}

	var armed context.Context
	later := func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		var cancel context.CancelFunc
		armed, cancel = context.WithTimeout(ctx, time.Hour)
		return armed, cancel
	}
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "the whole answer")
	}))
	defer answering.Close()
	response, err := armedTokenClient(later).Get(answering.URL)
	if err != nil {
		t.Fatalf("a call to an issuer that answers: %v", err)
	}
	if err := armed.Err(); err != nil {
		t.Fatalf("the arm ended at headers: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	if err := armed.Err(); err != nil {
		t.Fatalf("the arm ended before body close: %v", err)
	}
	if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(body) != "the whole answer" {
		t.Fatalf("the answer read %q (read error %v, close error %v), want the whole answer", body, err, closeErr)
	}
	if !errors.Is(armed.Err(), context.Canceled) {
		t.Fatalf("body close left arm at %v, want context.Canceled", armed.Err())
	}

	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			var parent context.Context
			var cancel context.CancelFunc
			if cause == context.DeadlineExceeded {
				parent, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			} else {
				parent, cancel = context.WithCancel(context.Background())
				cancel()
			}
			defer cancel()
			request, err := http.NewRequestWithContext(parent, http.MethodGet, silent.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = armedTokenClient(later).Do(request)
			if !errors.Is(err, cause) || !errors.Is(armed.Err(), cause) {
				t.Fatalf("ended parent: request = %v, arm = %v; want %v", err, armed.Err(), cause)
			}
		})
	}
	transport := NewArmedTransport(bodyHoldRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	}), later, TokenTimeout)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, answering.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(armed.Err(), context.Canceled) {
		t.Fatalf("failed transport = %v, arm = %v; want original error and released arm", err, armed.Err())
	}
}

func TestALazyVerifiersKeyReadRunsUnderItsBound(t *testing.T) {
	unarmed := &Keys{FetchTimeout: DefaultKeysFetchTimeout}
	before := time.Now()
	ctx, cancel := unarmed.fetchContext(context.Background())
	after := time.Now()
	deadline, bounded := ctx.Deadline()
	cancel()
	if !bounded || deadline.Before(before.Add(DefaultKeysFetchTimeout)) || deadline.After(after.Add(DefaultKeysFetchTimeout)) {
		t.Fatalf("keys no test armed: a read's deadline %v (bounded %t), want FetchTimeout (%s) from its start", deadline, bounded, DefaultKeysFetchTimeout)
	}
}

func TestADirectKeyReadRunsUnderItsBound(t *testing.T) {
	keys := NewKeysAt("https://issuer.example/keys")
	before := time.Now()
	ctx, cancel := keys.fetchContext(context.Background())
	after := time.Now()
	deadline, bounded := ctx.Deadline()
	cancel()
	if !bounded || deadline.Before(before.Add(DefaultKeysFetchTimeout)) || deadline.After(after.Add(DefaultKeysFetchTimeout)) {
		t.Fatalf("direct keys: read deadline %v (bounded %t), want DefaultKeysFetchTimeout (%s) from the read's start", deadline, bounded, DefaultKeysFetchTimeout)
	}
}
