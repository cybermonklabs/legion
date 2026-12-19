package oidc

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	release := issuer.HoldDiscovery(t)
	flow := NewCodeFlow(issuer.URL(), flowClientID, flowClientSecret, "", WithWaitArm(testwait.BoundArm(t)))
	fake := clocktest.New(time.Now())
	impatient, cancel := fake.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	waiting := make(chan struct{})
	ctx := &heldWait{Context: impatient, hold: func() { close(waiting) }}
	type answer struct {
		err         error
		deadlineErr error
	}
	left := make(chan answer, 1)
	go func() { left <- answer{flow.Discover(ctx), impatient.Err()} }()
	testwait.Receive(t, "the impatient caller to join its held discovery read", waiting)
	testwait.Until(t, "the impatient caller's discovery read to reach the issuer", func() (int, bool) {
		got := issuer.DiscoveryRequests()
		return got, got >= 1
	})
	fake.Advance(50 * time.Millisecond)
	got := testwait.Receive(t, "the impatient caller to leave at its deadline", left)
	if !errors.Is(got.err, ErrIssuerUnavailable) || !errors.Is(got.err, context.DeadlineExceeded) || !errors.Is(got.deadlineErr, context.DeadlineExceeded) {
		t.Fatalf("Discover returned err = %v and caller deadline = %v, want ErrIssuerUnavailable from a deadline passed at return", got.err, got.deadlineErr)
	}
	release()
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
// tokens, and for the set's Key, as the token exchange reads a key. The caller's route bound is
// later than its keys deadline on the fake clock: the test passes only the keys deadline, while
// the issuer still holds the shared read. Once the issuer answers it, a token verifies, and the
// discovery document was read once.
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
			fake := clocktest.New(time.Now())
			bound, cancel := fake.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			deadline, disarm := fake.WithTimeout(bound, 100*time.Millisecond)
			defer disarm()
			waiting := make(chan struct{})
			ctx := &heldWait{Context: WithKeysDeadline(bound, deadline), hold: func() { close(waiting) }}
			type answer struct {
				err         error
				deadlineErr error
			}
			answered := make(chan answer, 1)
			go func() { answered <- answer{caller.check(ctx), deadline.Err()} }()
			testwait.Receive(t, "the caller to wait on the shared discovery read", waiting)
			testwait.Until(t, "the shared discovery read to reach the held issuer", func() (int, bool) {
				got := hung.DiscoveryRequests()
				return got, got >= 1
			})
			fake.Advance(100 * time.Millisecond)
			got := testwait.Receive(t, "the caller to leave at its keys deadline while discovery is held", answered)
			if !errors.Is(got.err, ErrIssuerUnavailable) || errors.Is(got.err, ErrCancelled) || errors.Is(got.err, ErrSignature) {
				t.Fatalf("past its keys deadline while the discovery read hangs = %v, want ErrIssuerUnavailable and neither ErrCancelled nor ErrSignature", got.err)
			}
			if bound.Err() != nil || !errors.Is(got.deadlineErr, context.DeadlineExceeded) {
				t.Fatalf("caller context = %v, keys deadline at return = %v, want a live caller past its keys deadline at return", bound.Err(), got.deadlineErr)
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
