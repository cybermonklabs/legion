package oidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testClock is a clock a test moves by hand, for the spacing between failed discovery attempts.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A code flow and a lazy verifier read nothing when they are made: a process builds both at boot,
// and the issuer being down must not stop it.
func TestNothingIsDiscoveredAtConstruction(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "")
	verifier := NewLazyVerifier(issuer.URL(), testAudience)
	if got := issuer.DiscoveryRequests(); got != 0 {
		t.Fatalf("constructing a code flow and a lazy verifier read the discovery document %d times, want none", got)
	}
	if flow.Discovered() || verifier.Discovered() {
		t.Fatalf("Discovered before any read: code flow %t, verifier %t, want both false", flow.Discovered(), verifier.Discovered())
	}
}

func TestLazyVerifierForSharesDiscoveryAndKeysAcrossAudiences(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	const canonical = "https://dispatch.example"
	const served = "https://served.example"
	audiences := []string{canonical, served}
	verifier, err := NewLazyVerifierFor(issuer.URL(), audiences)
	if err != nil {
		t.Fatal(err)
	}
	audiences[1] = "https://changed.example"
	if verifier.Discovered() || issuer.DiscoveryRequests() != 0 || issuer.JWKSFetches() != 0 {
		t.Fatal("constructing the verifier read the issuer")
	}
	for _, audience := range []string{canonical, served} {
		token := issuer.Mint(t, signing, issuer.Claims(testSubject, audience))
		claims, err := verifier.Verify(context.Background(), token)
		if err != nil || claims.Subject != testSubject {
			t.Fatalf("Verify for %s: claims=%+v err=%v", audience, claims, err)
		}
	}
	for _, row := range []struct {
		name   string
		key    *oidctest.Key
		change func(map[string]any)
		want   error
	}{
		{"another audience", signing, func(c map[string]any) { c["aud"] = audiences[1] }, ErrAudience},
		{"expired served audience", signing, func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, ErrExpired},
		{"another issuer", signing, func(c map[string]any) { c["iss"] = "https://other.example" }, ErrIssuer},
		{"forged served audience", oidctest.NewKey(t, signing.KeyID()), func(map[string]any) {}, ErrSignature},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims := issuer.Claims(testSubject, served)
			row.change(claims)
			_, err := verifier.Verify(context.Background(), issuer.Mint(t, row.key, claims))
			if !errors.Is(err, row.want) {
				t.Fatalf("Verify: %v, want %v", err, row.want)
			}
		})
	}
	if issuer.DiscoveryRequests() != 1 || issuer.JWKSFetches() != 1 {
		t.Fatalf("discovery reads=%d, key reads=%d, want one shared read of each", issuer.DiscoveryRequests(), issuer.JWKSFetches())
	}
}

func TestLazyVerifierForRequiresAnAudience(t *testing.T) {
	if verifier, err := NewLazyVerifierFor("https://issuer.example", nil); err == nil || verifier != nil {
		t.Fatalf("NewLazyVerifierFor with no audience: %v, %v, want no verifier and an error", verifier, err)
	}
}

// Until its issuer is discovered, every call of a code flow fails with ErrIssuerUnavailable, and
// the calls made within five seconds of a failed attempt read the issuer no more; once the issuer
// answers, the next call discovers it and works.
func TestCodeFlowFailsUnavailableUntilDiscoveredAndWorksAfter(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret, flowRedirect)
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "", WithWaitArm(testwait.BoundArm(t)))
	clock := newTestClock()
	flow.discovery.now = clock.Now

	ctx := context.Background()
	calls := map[string]func() error{
		"AuthURL": func() error {
			_, err := flow.AuthURL(ctx, flowRedirect, "state-1", "nonce-1")
			return err
		},
		"Exchange": func() error {
			_, err := flow.Exchange(ctx, flowRedirect, "a-code", "nonce-1")
			return err
		},
		"Refresh": func() error {
			_, err := flow.Refresh(ctx, "a-refresh-token")
			return err
		},
		"Revoke": func() error { return flow.Revoke(ctx, "a-refresh-token") },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, ErrGrantRefused) {
			t.Errorf("%s before discovery: err = %v, want ErrIssuerUnavailable alone", name, err)
		}
	}
	if got := issuer.DiscoveryRequests(); got != 1 {
		t.Fatalf("four calls within five seconds of the first failed read the discovery document %d times, want once", got)
	}
	if flow.Discovered() {
		t.Fatal("a flow whose discovery failed reads as discovered")
	}

	issuer.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)
	session := exchange(t, issuer, flow, personClaims("dispatch-members"))
	if !flow.Discovered() {
		t.Fatal("a flow that has signed someone in does not read as discovered")
	}
	if _, err := flow.Refresh(ctx, session.RefreshToken); err != nil {
		t.Fatalf("Refresh after discovery: %v", err)
	}
	if err := flow.Revoke(ctx, session.RefreshToken); err != nil {
		t.Fatalf("Revoke after discovery: %v", err)
	}
	if got := issuer.DiscoveryRequests(); got != 2 {
		t.Fatalf("the discovery document was read %d times, want twice: the failed read and the one that succeeded", got)
	}
}

// After a failed attempt, Discover reads the issuer again only once five seconds have passed;
// within them it fails at once with the last attempt's error.
func TestDiscoverSpacesFailedAttemptsFiveSecondsApart(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret)
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "", WithWaitArm(testwait.BoundArm(t)))
	clock := newTestClock()
	flow.discovery.now = clock.Now
	ctx := context.Background()

	for _, step := range []struct {
		advance time.Duration
		reads   int
	}{
		{0, 1},
		{time.Second, 1},
		{discoveryRetrySpacing - time.Second - time.Millisecond, 1},
		{time.Millisecond, 2},
		{discoveryRetrySpacing / 2, 2},
		{discoveryRetrySpacing / 2, 3},
	} {
		clock.advance(step.advance)
		if err := flow.Discover(ctx); !errors.Is(err, ErrIssuerUnavailable) {
			t.Fatalf("Discover against a failing issuer: err = %v, want ErrIssuerUnavailable", err)
		}
		if got := issuer.DiscoveryRequests(); got != step.reads {
			t.Fatalf("after advancing %v: %d discovery reads, want %d", step.advance, got, step.reads)
		}
	}
	issuer.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)
	if err := flow.Discover(ctx); err != nil {
		t.Fatalf("Discover once the issuer answers: %v", err)
	}
	clock.advance(time.Hour)
	if err := flow.Discover(ctx); err != nil || issuer.DiscoveryRequests() != 4 {
		t.Fatalf("Discover after it succeeded: err = %v, %d reads, want nil and no read past the fourth", err, issuer.DiscoveryRequests())
	}
}

// WithDiscoveryRetrySpacing ignores zero and negative values, keeping the 5 s spacing between
// failed discovery attempts.
func TestDiscoverKeepsDefaultSpacingWhenOptionIsNotPositive(t *testing.T) {
	for _, spacing := range []time.Duration{0, -time.Second} {
		t.Run(spacing.String(), func(t *testing.T) {
			issuer := oidctest.New(t)
			issuer.FailDiscovery(http.StatusServiceUnavailable)
			verifier := NewLazyVerifier(issuer.URL(), "test-audience", WithDiscoveryRetrySpacing(spacing), WithWaitArm(testwait.BoundArm(t)))
			clock := newTestClock()
			verifier.discovery.now = clock.Now
			ctx := context.Background()

			for _, step := range []struct {
				advance time.Duration
				reads   int
			}{
				{0, 1},
				{time.Second, 1},
				{discoveryRetrySpacing - time.Second - time.Millisecond, 1},
				{time.Millisecond, 2},
			} {
				clock.advance(step.advance)
				if err := verifier.Discover(ctx); !errors.Is(err, ErrIssuerUnavailable) {
					t.Fatalf("Discover against a failing issuer: err = %v, want ErrIssuerUnavailable", err)
				}
				if got := issuer.DiscoveryRequests(); got != step.reads {
					t.Fatalf("after advancing %v: %d discovery reads, want %d", step.advance, got, step.reads)
				}
			}
		})
	}
}

// WithDiscoveryRetryFirst ignores zero and negative values, keeping the background loop's 1 s
// first wait after a failed attempt. The listener hands every verifier it builds
// WithDiscoveryRetryFirst(0) where its build set no discovery timing (listenerDiscoveryOptions),
// which every production build is: a verifier that took the zero would run Run's loop with no wait
// at all, a wait that doubles to zero, round after round against an issuer that is down. A positive
// value is taken, the control that the option reaches the loop.
func TestRunKeepsDefaultFirstWaitWhenOptionIsNotPositive(t *testing.T) {
	for _, c := range []struct {
		first, want time.Duration
	}{
		{0, discoveryRetryFirst},
		{-time.Second, discoveryRetryFirst},
		{20 * time.Millisecond, 20 * time.Millisecond},
	} {
		t.Run(c.first.String(), func(t *testing.T) {
			verifier := NewLazyVerifier("https://issuer.example", "test-audience", WithDiscoveryRetryFirst(c.first))
			if got := verifier.discovery.retryFirst; got != c.want {
				t.Fatalf("WithDiscoveryRetryFirst(%s): Run's first wait after a failed attempt is %s, want %s", c.first, got, c.want)
			}
		})
	}
}

// The background loop reads the issuer again while its context lives, and starts no read once
// that context has ended, even when it ends as the loop's timer wakes it. The loop's timer and the
// discovery's clock are the test's, so no sleep decides the order. The first wait fires with the
// context live, and the loop reads the issuer again: the control that the loop still retries. The
// second fires, and the context ends at the loop's first look at the clock after it wakes (the
// spacing check of its next attempt), before any read. Named revert: run's attempts through
// discover, as a caller's (join's bound false), and a third read begins on the ended context.
func TestTheDiscoveryLoopStartsNoReadOnceItsContextHasEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	var reads []bool // for each read, whether the loop's context had ended when it began
	d := newDiscovery("https://issuer.example", func(context.Context) (struct{}, error) {
		mu.Lock()
		defer mu.Unlock()
		reads = append(reads, ctx.Err() != nil)
		return struct{}{}, errors.New("the issuer is down")
	}, lazyOptionsOf(nil))
	clock := newTestClock()
	var endAtWake atomic.Bool
	d.now = func() time.Time {
		if endAtWake.Load() {
			cancel()
		}
		return clock.Now()
	}
	// Each wait the loop arms, in order. A select evaluates its timer before it looks at ctx, so the
	// loop may arm one more as it returns: the buffer keeps the timer from holding the loop.
	waits := make(chan chan time.Time, 8)
	d.after = func(time.Duration) <-chan time.Time {
		fire := make(chan time.Time, 1)
		waits <- fire
		return fire
	}
	readsSoFar := func() []bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reads)
	}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		d.run(ctx)
	}()

	fire := testwait.Receive(t, "the loop's first wait, after its first read", waits)
	clock.advance(discoveryRetrySpacing)
	fire <- clock.Now()
	fire = testwait.Receive(t, "the loop's second wait, after its second read", waits)
	if got := readsSoFar(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("before the context ended, the loop's reads began on an ended context %v, want two on a live one", got)
	}
	clock.advance(discoveryRetrySpacing)
	endAtWake.Store(true)
	fire <- clock.Now()
	testwait.Receive(t, "the loop to return once its context ended", returned)
	// An attempt the loop started in its last round may still run: a flight of the same key joins
	// it and returns once it has.
	testwait.Receive(t, "an attempt the loop started in its last round to end", d.flight.DoChan("discover", func() (any, error) { return nil, nil }))
	if got := readsSoFar(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("the loop's reads, each marked true where it began after the loop's context ended: %v, want [false false]", got)
	}
}

// A read the background loop starts runs on the loop's context: the loop's end cancels it, where a
// read detached from it would run on, to its own 10 s bound, against an issuer nobody waits on any
// more. A read that ended because the loop's context did says nothing about the issuer, so it
// leaves no failure behind to hold back the next caller's read. Named revert: run's attempts on a
// context detached from the loop's (join's bound false), and the read's context is still live after
// the loop's has ended.
func TestTheDiscoveryLoopsReadEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	began := make(chan context.Context, 1)
	d := newDiscovery("https://issuer.example", func(readCtx context.Context) (struct{}, error) {
		began <- readCtx
		select {
		case <-readCtx.Done():
			return struct{}{}, readCtx.Err()
		case <-release:
			return struct{}{}, errors.New("released at the test's end")
		}
	}, lazyOptionsOf(nil))
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		d.run(ctx)
	}()

	readCtx := testwait.Receive(t, "the loop's first read to begin", began)
	cancel()
	if readCtx.Err() == nil {
		t.Fatal("the loop's context has ended and its read's context is still live: the read runs on, detached from the loop")
	}
	testwait.Receive(t, "the loop to return once its context ended", returned)
	testwait.Receive(t, "the loop's cancelled read to end", d.flight.DoChan("discover", func() (any, error) { return nil, nil }))
	if _, err, settled := d.settled(); settled {
		t.Fatalf("the read the loop's end cancelled left the failure %v behind, which holds back the next caller's read", err)
	}
}

// A request that joined a read the loop started, its own context live, is answered by a read of
// its own once the loop's end cancels the loop's read, and never by that end: the loop's context
// is the loop's alone, not the requests' that share its read, and the request's own read runs on a
// context the loop's end does not cancel. The request is seen waiting on the loop's read (blocked
// in join's select, in the goroutine dump) before the loop's context ends. Named revert: answer a
// request the error of a read the loop's end cut short (join without its errLoopEnded retry), and
// the request is answered context canceled.
func TestARequestThatJoinedTheLoopsReadIsNotAnsweredTheLoopsEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var reads atomic.Int32
	secondRead := make(chan error, 1) // the second read's context's error as it began
	loopRead := make(chan struct{})
	d := newDiscovery("https://issuer.example", func(readCtx context.Context) (string, error) {
		if reads.Add(1) > 1 {
			select {
			case secondRead <- readCtx.Err():
			default:
			}
			return "the document", nil
		}
		close(loopRead)
		select {
		case <-readCtx.Done():
			return "", readCtx.Err()
		case <-release:
			return "", errors.New("released at the test's end")
		}
	}, lazyOptionsOf(nil))
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		d.run(ctx)
	}()
	testwait.Receive(t, "the loop's read to begin", loopRead)

	type answer struct {
		value string
		err   error
	}
	ids, answered := make(chan uint64, 1), make(chan answer, 1)
	go func() {
		ids <- goroutinetest.ID()
		value, err := d.discover(context.Background())
		answered <- answer{value, err}
	}()
	request := testwait.Receive(t, "the request's goroutine", ids)
	testwait.Eventually(t, "the request to wait on the loop's read", func() bool { return waitingOnAFlight(request) })
	cancel()
	if got := testwait.Receive(t, "the request's answer", answered); got.err != nil || got.value != "the document" {
		t.Fatalf("a request that joined the loop's read, its own context live, = %q, %v once the loop ended; want the document its own read gets", got.value, got.err)
	}
	if err := testwait.Receive(t, "the request's own read", secondRead); err != nil {
		t.Fatalf("the request's own read began on a context that had ended (%v), bound to the loop's", err)
	}
	testwait.Receive(t, "the loop to return once its context ended", returned)
}

// waitingOnAFlight reports whether the goroutine id is blocked in join's select, waiting on a
// discovery attempt it started or joined.
func waitingOnAFlight(id uint64) bool {
	header := fmt.Sprintf("goroutine %d [select", id)
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		return strings.HasPrefix(trace, header) && strings.Contains(trace, "/internal/oidc.(*discovery[...]).join(")
	})
}

// Concurrent calls share one discovery read.
func TestDiscoverIsOneReadForConcurrentCallers(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret)
	issuer.DelayDiscovery(300 * time.Millisecond)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "", WithWaitArm(testwait.BoundArm(t)))
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() { errs <- flow.Discover(context.Background()) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Discover: %v", err)
		}
	}
	if got := issuer.DiscoveryRequests(); got != 1 {
		t.Fatalf("16 concurrent Discover calls read the discovery document %d times, want once", got)
	}
}

// A caller whose own context ends while a discovery read is in flight stops waiting with
// ErrIssuerUnavailable, and the read goes on for the callers that remain.
func TestDiscoverOutlivesACallerThatGoesAway(t *testing.T) {
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), flowClientID, flowClientSecret)
	issuer.DelayDiscovery(300 * time.Millisecond)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "", WithWaitArm(testwait.BoundArm(t)))
	impatient, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := flow.Discover(impatient); !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Discover on a context that ends mid-read: err = %v, want ErrIssuerUnavailable from the context's deadline", err)
	}
	if err := flow.Discover(context.Background()); err != nil {
		t.Fatalf("Discover after the impatient caller left: %v", err)
	}
	if got := issuer.DiscoveryRequests(); got != 1 {
		t.Fatalf("the discovery document was read %d times, want once: the read the impatient caller started", got)
	}
}

// A caller whose keys deadline (WithKeysDeadline) ends while its issuer's discovery read hangs,
// the issuer taking the connection and answering nothing, stops waiting at that deadline with
// ErrIssuerUnavailable, its own context still live, as a wait for a key set past that deadline
// does (TestAKeysDeadlineEndsTheWaitAsUnavailable): never ErrCancelled, the answer to a context
// that ended while it waited, which a server answers as a refused token. So it is for a verifier
// over an issuer of a set (NewWithKeys over IssuerSet.Key), as the broker checks a cluster's
// tokens, and for the set's Key, as the token exchange reads a key. Each
// caller's context ends 2 seconds after it begins, standing in for its route's bound, and its keys
// deadline 100 ms after it begins. The read goes on and is shared: once the issuer answers it, a
// token verifies, and the discovery document was read once.
func TestAKeysDeadlineEndsTheDiscoveryWaitAsUnavailable(t *testing.T) {
	set, hung, _, hungKey, _ := twoIssuers(t)
	release := hung.HoldDiscovery(t)
	verifier := NewWithKeys(hung.URL(), testAudience, setKeys{set: set, url: hung.URL()})
	token := hung.Mint(t, hungKey, hung.Claims(testSubject, testAudience))
	for _, caller := range []struct {
		name  string
		check func(context.Context) error
	}{
		{"a verifier over the set's issuer", func(ctx context.Context) error {
			_, err := verifier.Verify(ctx, token)
			return err
		}},
		{"the set's Key", func(ctx context.Context) error {
			_, err := set.Key(ctx, hung.URL(), "signing-key", testAlgorithm)
			return err
		}},
	} {
		t.Run(caller.name, func(t *testing.T) {
			bound, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			deadline, disarm := context.WithTimeout(bound, 100*time.Millisecond)
			defer disarm()
			start := time.Now()
			err := caller.check(WithKeysDeadline(bound, deadline))
			if !errors.Is(err, ErrIssuerUnavailable) || errors.Is(err, ErrCancelled) || errors.Is(err, ErrSignature) {
				t.Fatalf("past its keys deadline while the discovery read hangs = %v, want ErrIssuerUnavailable and neither ErrCancelled nor ErrSignature", err)
			}
			if bound.Err() != nil {
				t.Fatalf("answered after %s, once its own context had ended (%v), want at its 100 ms keys deadline", time.Since(start).Round(time.Millisecond), bound.Err())
			}
		})
	}
	release()
	if _, err := verifier.Verify(context.Background(), token); err != nil {
		t.Fatalf("Verify once the issuer answers the held read: %v", err)
	}
	if got := hung.DiscoveryRequests(); got != 1 {
		t.Fatalf("the discovery document was read %d times, want once: each caller joined the read the first one started, which went on after each left", got)
	}
}

// A lazy verifier fails with ErrIssuerUnavailable until its issuer is discovered, and verifies as
// Verifier does after.
func TestLazyVerifierVerifiesOnceItsIssuerIsDiscovered(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	verifier := NewLazyVerifier(issuer.URL(), testAudience, WithWaitArm(testwait.BoundArm(t)))
	clock := newTestClock()
	verifier.discovery.now = clock.Now
	token := issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience))

	if _, err := verifier.Verify(context.Background(), token); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify before discovery: err = %v, want ErrIssuerUnavailable", err)
	}
	if verifier.Discovered() {
		t.Fatal("a verifier whose discovery failed reads as discovered")
	}
	issuer.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)
	claims, err := verifier.Verify(context.Background(), token)
	if err != nil || claims.Subject != testSubject {
		t.Fatalf("Verify once the issuer answers: %+v, %v; want %s", claims, err, testSubject)
	}
	if !verifier.Discovered() {
		t.Fatal("a verifier that has verified a token does not read as discovered")
	}
	if _, err := verifier.Verify(context.Background(), issuer.Mint(t, signing, issuer.Claims(testSubject, "another-audience"))); !errors.Is(err, ErrAudience) {
		t.Fatalf("Verify of a token for another audience: err = %v, want ErrAudience", err)
	}
}

// A lazy verifier's VerifyClaims fails with ErrIssuerUnavailable until its issuer is discovered,
// and then reads a private claim from the verified payload, as Verifier.VerifyClaims does, and
// refuses a token Verify refuses, reading nothing into its target.
func TestALazyVerifiersVerifyClaimsReadsAPrivateClaimOnceDiscovered(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	verifier := NewLazyVerifier(issuer.URL(), testAudience)
	clock := newTestClock()
	verifier.discovery.now = clock.Now
	claims := issuer.Claims(testSubject, testAudience)
	claims["check_run_id"] = "146435644447"
	token := issuer.Mint(t, signing, claims)
	var private struct {
		CheckRunID string `json:"check_run_id"`
	}

	if _, err := verifier.VerifyClaims(context.Background(), token, &private); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("VerifyClaims before discovery: err = %v, want ErrIssuerUnavailable", err)
	}
	issuer.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)
	verified, err := verifier.VerifyClaims(context.Background(), token, &private)
	if err != nil || verified.Subject != testSubject || private.CheckRunID != "146435644447" {
		t.Fatalf("VerifyClaims once the issuer answers: %+v, check_run_id %q, %v; want %s and 146435644447", verified, private.CheckRunID, err, testSubject)
	}
	claims["aud"] = []string{"another-audience"}
	claims["check_run_id"] = "7"
	if _, err := verifier.VerifyClaims(context.Background(), issuer.Mint(t, signing, claims), &private); !errors.Is(err, ErrAudience) || private.CheckRunID != "146435644447" {
		t.Fatalf("VerifyClaims of a token for another audience: err = %v, check_run_id %q; want ErrAudience and the target untouched", err, private.CheckRunID)
	}
}

// Issues picks a lazy verifier's tokens by their iss claim alone, before its issuer is discovered
// and while the issuer cannot be read, and reads nothing from the issuer to do it: a server that
// trusts two issuers sends a token to the one it is for, which then answers it as unchecked
// rather than the other refusing it. Google's scheme-less spelling is Google's
// (TestGooglesSchemelessIssuerIsGooglesOwn holds the same rule after discovery).
func TestALazyVerifierPicksItsTokensBeforeItsIssuerIsRead(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	verifier := NewLazyVerifier(issuer.URL(), testAudience)
	other := issuer.Claims(testSubject, testAudience)
	other["iss"] = "https://other.example"

	if !verifier.Issues(issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience))) {
		t.Fatal("Issues of a token of the verifier's own issuer = false before discovery, want true")
	}
	if verifier.Issues(issuer.Mint(t, signing, other)) {
		t.Fatal("Issues of another issuer's token = true, want false")
	}
	google := NewLazyVerifier(GoogleIssuer, testAudience)
	for _, iss := range []string{GoogleIssuer, googleSchemelessIssuer} {
		claims := issuer.Claims(testSubject, testAudience)
		claims["iss"] = iss
		if !google.Issues(issuer.Mint(t, signing, claims)) {
			t.Fatalf("Issues of a token naming %q, for a verifier of Google = false, want true", iss)
		}
	}
	if got := issuer.DiscoveryRequests(); got != 0 || verifier.Discovered() || google.Discovered() {
		t.Fatalf("Issues read the discovery document %d times (discovered: %t, %t), want none", got, verifier.Discovered(), google.Discovered())
	}
}

// VerifyGoogleIdentity fails with ErrIssuerUnavailable until the issuer is discovered, and reads
// the token's address as Verifier.VerifyGoogleIdentity does after.
func TestALazyVerifierVerifiesAGoogleIdentityOnceItsIssuerIsDiscovered(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	verifier := NewLazyVerifier(issuer.URL(), testAudience, WithWaitArm(testwait.BoundArm(t)))
	clock := newTestClock()
	verifier.discovery.now = clock.Now
	claims := issuer.Claims(testSubject, testAudience)
	claims["email"], claims["email_verified"] = "example-sink@example-project.iam.gserviceaccount.com", true
	token := issuer.Mint(t, signing, claims)

	if _, err := verifier.VerifyGoogleIdentity(context.Background(), token); !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("VerifyGoogleIdentity before discovery: err = %v, want ErrIssuerUnavailable", err)
	}
	issuer.FailDiscovery(0)
	clock.advance(discoveryRetrySpacing)
	got, err := verifier.VerifyGoogleIdentity(context.Background(), token)
	if err != nil || got.Email != claims["email"] || !got.EmailVerified {
		t.Fatalf("VerifyGoogleIdentity once the issuer answers: %+v, %v; want the address, verified", got, err)
	}
}

// DiscoveredVerifier hands a Verifier a caller built itself where a LazyVerifier is taken: it is
// discovered already, verifies with that Verifier and reads no discovery document, and a nil
// Verifier stays nil, an unconfigured verifier.
func TestADiscoveredVerifierReadsNothing(t *testing.T) {
	if DiscoveredVerifier(nil) != nil {
		t.Fatal("DiscoveredVerifier(nil) is not nil")
	}
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	keys, err := NewKeys(testwait.Context(t), issuer.URL(), WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	before := issuer.DiscoveryRequests()
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	verifier := DiscoveredVerifier(NewWithKeys(issuer.URL(), testAudience, keys), WithWaitArm(testwait.BoundArm(t)))
	claims, err := verifier.Verify(context.Background(), issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience)))
	if err != nil || claims.Subject != testSubject || !verifier.Discovered() {
		t.Fatalf("Verify = %+v, %v (discovered: %t); want %s and a discovered verifier", claims, err, verifier.Discovered(), testSubject)
	}
	if got := issuer.DiscoveryRequests(); got != before {
		t.Fatalf("the discovery document was read %d more times, want none", got-before)
	}
}
