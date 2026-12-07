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

// A read of the discovery document runs under discoveryAttemptTimeout from its start, or within
// what a test's arm gives in its place (WithWaitArm). The read's own deadline is read against the
// clock on both sides of the call, so the row holds on any machine.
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

// recordingArm is a WaitArm that arms a deadline an hour out and records each bound it was given
// with the deadline it armed.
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

// bounds is each bound the arm was given, in order.
func (r *recordingArm) bounds() []time.Duration {
	var bounds []time.Duration
	for _, call := range r.recorded() {
		bounds = append(bounds, call.bound)
	}
	return bounds
}

// A code flow waits for its issuer under this package's bounds until it is given an arm
// (WithWaitArm): its exchange client's Timeout is TokenTimeout, its refresh client arms TokenTimeout
// on the flow's clock, and its discovery and keys keep theirs. Given one, each call of a whole
// sign-in runs within what the arm gives for that call's bound, in the order the calls are made:
// the discovery read (discoveryAttemptTimeout), the code exchange (TokenTimeout), the read of the
// key set its ID token is checked against (DefaultKeysFetchTimeout), a refresh (TokenTimeout) and a
// revocation (TokenTimeout); the exchange client keeps no Timeout of its own, and a refresh the
// issuer holds has armed nothing on the flow's clock.
func TestACodeFlowWaitsForItsIssuerUnderItsBoundsOrItsArm(t *testing.T) {
	fake := clocktest.New(time.Now())
	product := NewCodeFlowOn("https://issuer.example", flowClientID, flowClientSecret, "", fake)
	if product.discovery.arm != nil {
		t.Fatal("a flow with no arm has an arm, want this package's bounds")
	}
	if got := product.http.Timeout; got != TokenTimeout {
		t.Fatalf("a flow with no arm bounds a code exchange by %s, want TokenTimeout (%s)", got, TokenTimeout)
	}
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer silent.Close()
	defer close(release)
	refreshed := make(chan error, 1)
	go func() {
		response, err := product.refreshClient.Get(silent.URL + "/token")
		if err == nil {
			response.Body.Close()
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
	defer close(letGo)
	go func() {
		response, err := flow.refreshClient.Get(holding.URL + "/token")
		if err == nil {
			response.Body.Close()
		}
	}()
	testwait.Receive(t, "an armed flow's refresh request to reach the issuer that holds it", held)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("an armed flow's refresh request the issuer holds armed %v on the flow's clock, want nothing: the arm bounds it", armed)
	}
}

// A call through a token client an arm bounds ends at what the arm gives when its issuer never
// answers, and a call its issuer answers reads the whole answer.
func TestACallThroughAnArmedTokenClientEndsAtTheArmsEnd(t *testing.T) {
	soon := func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 100*time.Millisecond)
	}
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer silent.Close()
	defer close(release)
	response, err := armedTokenClient(soon).Get(silent.URL)
	if err == nil {
		response.Body.Close()
		t.Fatalf("a call to an issuer that never answers answered %s, want the arm's end", response.Status)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call to an issuer that never answers: err = %v, want context.DeadlineExceeded", err)
	}

	later := func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, time.Hour)
	}
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "the whole answer")
	}))
	defer answering.Close()
	response, err = armedTokenClient(later).Get(answering.URL)
	if err != nil {
		t.Fatalf("a call to an issuer that answers: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(body) != "the whole answer" {
		t.Fatalf("the answer read %q (read error %v, close error %v), want the whole answer", body, err, closeErr)
	}
}

// A lazy verifier reads its issuer's discovery document under discoveryAttemptTimeout until it is
// given an arm (WithWaitArm); given one, its own read (Discover) runs within what the arm gives for
// that bound.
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

// A lazy verifier given an arm (WithWaitArm) reads its key set within what the arm gives for
// Keys.FetchTimeout, and its own Verify proves it: the arm is given discoveryAttemptTimeout for the
// discovery read, then DefaultKeysFetchTimeout for the key-set read, and the verification passes.
// Keys no test armed bound a read by FetchTimeout from its start.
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

	// Keys a caller builds itself (NewKeys) take the same option.
	var keyArms recordingArm
	keys, err := NewKeys(context.Background(), issuer.URL(), WithWaitArm(keyArms.arm))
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

// A caller's wait on a lazy verifier's issuer that the caller bounds on its clock (WaitWithin, the
// listener's identityBudget on its auth's clock) is that bound armed on that clock, or what the
// verifier's arm gives for it, which arms nothing on the clock.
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

// A client check waits for its issuer under TokenTimeout until it is given an arm (WithWaitArm).
// Given one, its discovery read and its token request each run within what the arm gives for
// TokenTimeout, through a client that keeps no Timeout of its own.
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
