package oidc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Discovery uses its production bound unless an arm replaces it.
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
	var arms recordingArm
	tests := newDiscovery("https://issuer.example", read(&deadline, &bounded), lazyOptionsOf([]LazyOption{WithWaitArm(arms.arm)}))
	if _, err := tests.discover(context.Background()); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("discover: err = %v, want ErrIssuerUnavailable", err)
	}
	calls := arms.recorded()
	if len(calls) != 1 || calls[0].bound != discoveryAttemptTimeout || !bounded || !deadline.Equal(calls[0].deadline) {
		t.Fatalf("a read a test armed: the arm was given %+v and the read ends at %v (bounded %t), want one call with discoveryAttemptTimeout and the read at its deadline", calls, deadline, bounded)
	}
}

// recordingArm records each bound and gives each call a deadline an hour out.
type recordingArm struct {
	mu    sync.Mutex
	calls []armCall
}

type armCall struct {
	bound    time.Duration
	deadline time.Time
}

func (r *recordingArm) arm(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(time.Hour)
	r.mu.Lock()
	r.calls = append(r.calls, armCall{bound: bound, deadline: deadline})
	r.mu.Unlock()
	return context.WithDeadline(ctx, deadline)
}

func (r *recordingArm) recorded() []armCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *recordingArm) bounds() []time.Duration {
	var bounds []time.Duration
	for _, call := range r.recorded() {
		bounds = append(bounds, call.bound)
	}
	return bounds
}

// newSilentServer starts a test HTTP server that holds every request until the request context
// ends or the test finishes. arrived receives as a request reaches it; it holds one report and
// drops another while that one is unread, so a test that never reads it never holds the server.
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

// Every stage of a sign-in uses its own production bound, or the supplied arm.
// An armed refresh must not also arm a timeout on the flow's fake clock.
func TestACodeFlowWaitsForItsIssuerUnderItsBoundsOrItsArm(t *testing.T) {
	fake := clocktest.New(time.Now())
	product := NewCodeFlowOn("https://issuer.example", flowClientID, flowClientSecret, "", fake)
	if product.discovery.arm != nil {
		t.Fatal("a flow with no arm has an arm, want this package's bounds")
	}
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

	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret, flowRedirect)
	var arms recordingArm
	flow := NewCodeFlowOn(issuer.URL(), flowClientID, flowClientSecret, "", fake, WithWaitArm(arms.arm))
	if got := flow.http.Timeout; got != 0 {
		t.Fatalf("an armed flow's exchange client has a Timeout of %s, want none: the arm bounds each call", got)
	}
	session := exchange(t, issuer, flow, personClaims("dispatch-members"))
	if _, err := flow.Refresh(context.Background(), session.RefreshToken); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if err := flow.Revoke(context.Background(), session.RefreshToken); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	want := []time.Duration{discoveryAttemptTimeout, TokenTimeout, DefaultKeysFetchTimeout, TokenTimeout, TokenTimeout}
	if got := arms.bounds(); !slices.Equal(got, want) {
		t.Fatalf("the arm was given %v, want %v: the discovery read, the code exchange, the key-set read, the refresh and the revocation", got, want)
	}
	held, letGo := make(chan struct{}, 1), make(chan struct{})
	holding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		held <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-letGo:
		}
	}))
	defer holding.Close()
	var releaseOnce sync.Once
	releaseHeld := func() { releaseOnce.Do(func() { close(letGo) }) }
	defer releaseHeld()
	finished := make(chan error, 1)
	go func() {
		response, err := flow.refreshClient.Get(holding.URL + "/token")
		if err == nil {
			err = response.Body.Close()
		}
		finished <- err
	}()
	testwait.Receive(t, "an armed flow's refresh request to reach the issuer that holds it", held)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("an armed flow's refresh request the issuer holds armed %v on the flow's clock, want nothing: the arm bounds it", armed)
	}
	releaseHeld()
	if err := testwait.Receive(t, "the released refresh request to finish", finished); err != nil {
		t.Fatalf("the released refresh request: %v, want its answer", err)
	}

	for _, options := range [][]LazyOption{{WithWaitArm(nil)}, {WithWaitArm(arms.arm), WithWaitArm(nil)}} {
		flow := NewCodeFlowOn("https://issuer.example", flowClientID, flowClientSecret, "", fake, options...)
		if flow.discovery.arm != nil || flow.http.Timeout != TokenTimeout {
			t.Fatal("a nil final arm did not restore the production discovery and exchange bounds")
		}
		ctx, cancel := flow.tokenArm(context.Background(), TokenTimeout)
		if armed := fake.Armed(); !slices.Equal(armed, []time.Time{fake.Now().Add(TokenTimeout)}) {
			t.Fatalf("a nil final arm armed %v, want the refresh bound on the flow's clock", armed)
		}
		cancel()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("released token arm = %v, want context.Canceled", ctx.Err())
		}
	}
}

// The transport keeps its arm until body close, releases it on failure, and
// preserves an earlier parent cancellation or deadline.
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
	// A transport failure also releases a still-live arm.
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

func TestALazyVerifiersReadRunsUnderItsBoundOrItsArm(t *testing.T) {
	if NewLazyVerifier("https://issuer.example", "dispatch").discovery.arm != nil {
		t.Fatal("a lazy verifier with no arm has an arm, want discoveryAttemptTimeout")
	}
	var arms recordingArm
	verifier := NewLazyVerifier("https://issuer.example", "dispatch", WithWaitArm(arms.arm))
	var readEnd time.Time
	var readBounded bool
	verifier.discovery.read = func(ctx context.Context) (*Verifier, error) {
		readEnd, readBounded = ctx.Deadline()
		return nil, errors.New("the read is not answered here")
	}
	if err := verifier.Discover(context.Background()); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Discover: err = %v, want ErrIssuerUnavailable", err)
	}
	calls := arms.recorded()
	if len(calls) != 1 || calls[0].bound != discoveryAttemptTimeout || !readBounded || !readEnd.Equal(calls[0].deadline) {
		t.Fatalf("the arm was given %+v and the read ends at %v (bounded %t), want one call with discoveryAttemptTimeout and the read at its deadline", calls, readEnd, readBounded)
	}
}

func TestALazyVerifiersKeyReadRunsUnderItsBoundOrItsArm(t *testing.T) {
	unarmed := &Keys{FetchTimeout: DefaultKeysFetchTimeout}
	before := time.Now()
	ctx, cancel := unarmed.fetchContext(context.Background())
	after := time.Now()
	deadline, bounded := ctx.Deadline()
	cancel()
	if !bounded || deadline.Before(before.Add(DefaultKeysFetchTimeout)) || deadline.After(after.Add(DefaultKeysFetchTimeout)) {
		t.Fatalf("keys no test armed: a read's deadline %v (bounded %t), want FetchTimeout (%s) from its start", deadline, bounded, DefaultKeysFetchTimeout)
	}
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	var arms recordingArm
	verifier := NewLazyVerifier(issuer.URL(), testAudience, WithWaitArm(arms.arm))
	claims, err := verifier.Verify(context.Background(), issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience)))
	if err != nil || claims.Subject != testSubject {
		t.Fatalf("Verify: %+v, %v; want %s", claims, err, testSubject)
	}
	if got, want := arms.bounds(), []time.Duration{discoveryAttemptTimeout, DefaultKeysFetchTimeout}; !slices.Equal(got, want) {
		t.Fatalf("the arm was given %v, want %v: the discovery read, then the key-set read", got, want)
	}
	var keyArms recordingArm
	keys, err := NewKeys(testwait.Context(t), issuer.URL(), WithWaitArm(keyArms.arm))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	ctx, cancel = keys.fetchContext(context.Background())
	deadline, bounded = ctx.Deadline()
	cancel()
	if calls := keyArms.recorded(); len(calls) != 1 || calls[0].bound != DefaultKeysFetchTimeout || !bounded || !deadline.Equal(calls[0].deadline) {
		t.Fatalf("keys NewKeys armed: the arm was given %+v and the read ends at %v (bounded %t), want one call with DefaultKeysFetchTimeout and the read at its deadline", calls, deadline, bounded)
	}
}

func TestADirectKeyReadRunsUnderItsBoundOrItsArm(t *testing.T) {
	oneArm, clearedArm := new(recordingArm), new(recordingArm)
	for _, test := range []struct {
		name    string
		arms    *recordingArm
		options []LazyOption
		armed   bool
	}{
		{name: "no option", arms: new(recordingArm)},
		{name: "one arm", arms: oneArm, options: []LazyOption{WithWaitArm(oneArm.arm)}, armed: true},
		{name: "nil restores the production bound", arms: clearedArm, options: []LazyOption{WithWaitArm(clearedArm.arm), WithWaitArm(nil)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			keys := NewKeysAt("https://issuer.example/keys", test.options...)
			before := time.Now()
			ctx, cancel := keys.fetchContext(context.Background())
			after := time.Now()
			deadline, bounded := ctx.Deadline()
			cancel()
			calls := test.arms.recorded()
			if test.armed {
				if len(calls) != 1 || calls[0].bound != DefaultKeysFetchTimeout || !bounded || !deadline.Equal(calls[0].deadline) {
					t.Fatalf("direct keys: arm calls %+v, read deadline %v (bounded %t), want one call with DefaultKeysFetchTimeout and the arm's deadline", calls, deadline, bounded)
				}
			} else if len(calls) != 0 || !bounded || deadline.Before(before.Add(DefaultKeysFetchTimeout)) || deadline.After(after.Add(DefaultKeysFetchTimeout)) {
				t.Fatalf("direct keys: arm calls %+v, read deadline %v (bounded %t), want no arm call and DefaultKeysFetchTimeout (%s) from the read's start", calls, deadline, bounded, DefaultKeysFetchTimeout)
			}
		})
	}
}

// An issuer set's reads and Boot's tries use their production bounds unless an arm replaces them.
func TestAnIssuerSetReadsUnderItsBoundsOrItsArm(t *testing.T) {
	if NewIssuerSet([]NamedIssuer{{URL: "https://issuer.example"}}, 0).entries[0].keys.arm != nil {
		t.Fatal("an issuer set with no arm has an arm, want discoveryAttemptTimeout and FetchTimeout")
	}
	issuer := oidctest.New(t)
	issuer.PublishKey(t, "signing-key")
	var arms recordingArm
	set := NewIssuerSet([]NamedIssuer{{URL: issuer.URL()}}, 0, WithWaitArm(arms.arm))
	if got, want := set.Boot(context.Background()), []IssuerRead{{Issuer: NamedIssuer{URL: issuer.URL()}, Read: true}}; !slices.Equal(got, want) {
		t.Fatalf("Boot = %+v, want %+v", got, want)
	}
	if _, err := set.Key(context.Background(), issuer.URL(), "signing-key", testAlgorithm); err != nil {
		t.Fatalf("Key: %v", err)
	}
	if got, want := arms.bounds(), []time.Duration{discoveryAttemptTimeout, discoveryAttemptTimeout, DefaultKeysFetchTimeout}; !slices.Equal(got, want) {
		t.Fatalf("the arm was given %v, want %v: Boot's try, the discovery read, then the key-set read", got, want)
	}
}

func TestALazyVerifiersCallerWaitsWithinItsBoundOrTheArm(t *testing.T) {
	const bound = 4 * time.Second
	fake := clocktest.New(time.Now())
	_, cancel := NewLazyVerifier("https://issuer.example", testAudience).WaitWithin(context.Background(), fake, bound)
	armed := fake.Armed()
	cancel()
	if !slices.Equal(armed, []time.Time{fake.Now().Add(bound)}) {
		t.Fatalf("an unarmed verifier's wait armed %v on the caller's clock, want %s from its now, %v", armed, bound, fake.Now().Add(bound))
	}
	for name, armedVerifier := range map[string]func(WaitArm) *LazyVerifier{
		"a lazy verifier": func(arm WaitArm) *LazyVerifier {
			return NewLazyVerifier("https://issuer.example", testAudience, WithWaitArm(arm))
		},
		"a verifier discovered already": func(arm WaitArm) *LazyVerifier {
			return DiscoveredVerifier(NewWithKeys("https://issuer.example", testAudience, NewKeysAt("https://issuer.example/keys")), WithWaitArm(arm))
		},
	} {
		var arms recordingArm
		ctx, cancel := armedVerifier(arms.arm).WaitWithin(context.Background(), fake, bound)
		deadline, bounded := ctx.Deadline()
		armed := fake.Armed()
		cancel()
		calls := arms.recorded()
		if len(calls) != 1 || calls[0].bound != bound || !bounded || !deadline.Equal(calls[0].deadline) || len(armed) != 0 {
			t.Fatalf("%s armed: the arm was given %+v, the wait ends at %v (bounded %t) and the caller's clock holds %v, want one call with %s, the wait at its deadline and nothing on the clock", name, calls, deadline, bounded, armed, bound)
		}
	}
}

func TestAClientCheckWaitsForItsIssuerUnderTokenTimeoutOrItsArm(t *testing.T) {
	if got := tokenClient(nil).Timeout; got != TokenTimeout {
		t.Fatalf("a check with no arm bounds its requests by %s, want TokenTimeout (%s)", got, TokenTimeout)
	}
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), checkClientID, checkClientSecret)
	var arms recordingArm
	if got := tokenClient(arms.arm).Timeout; got != 0 {
		t.Fatalf("an armed check's client has a Timeout of %s, want none: the arm bounds each request", got)
	}
	if check, err := CheckClient(context.Background(), issuer.URL(), checkClientID, checkClientSecret, WithWaitArm(arms.arm)); check != ClientCheckReady || err != nil {
		t.Fatalf("an armed CheckClient = (%q, %v), want ready", check, err)
	}
	if got, want := arms.bounds(), []time.Duration{TokenTimeout, TokenTimeout}; !slices.Equal(got, want) {
		t.Fatalf("the arm was given %v, want %v: the discovery read, then the token request", got, want)
	}
}
