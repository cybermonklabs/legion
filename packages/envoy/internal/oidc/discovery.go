package oidc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

// ErrIssuerUnavailable means the issuer could not be asked: its discovery document has not been
// read yet, or a call to it failed in a way that says nothing about the token or the grant it
// carried (no answer, a timeout, a 5xx, a 408, a 429, a refusal of the client itself, an answer
// without a verifiable ID token). A caller answers it as a service that is down, and ends nothing
// on it.
var ErrIssuerUnavailable = errors.New("oidc: the issuer cannot be reached")

// ErrGrantRefused means the issuer's token endpoint refused a refresh token (RFC 6749 section
// 5.2, invalid_grant): it has expired, been revoked, or is not the client's. The sign-in it renews
// is over.
var ErrGrantRefused = errors.New("oidc: the issuer refused the refresh token")

const (
	// discoveryAttemptTimeout bounds one read of an issuer's discovery document.
	discoveryAttemptTimeout = 10 * time.Second
	// discoveryRetrySpacing is the least time between two failed discovery attempts: a request
	// that finds the issuer undiscovered within it fails at once with the last attempt's error,
	// so a burst of requests during an outage sends the issuer one read, not one each. A
	// discovery keeps it unless WithDiscoveryRetrySpacing gave it another.
	discoveryRetrySpacing = 5 * time.Second
	// discoveryRetryFirst and discoveryRetryMax are the background loop's wait after its first
	// failed attempt, which doubles after each one up to the most. A discovery keeps the first
	// unless WithDiscoveryRetryFirst gave it another.
	discoveryRetryFirst = time.Second
	discoveryRetryMax   = 30 * time.Second
	// discoveryLogInterval is the least time between two lines logging a failed discovery.
	discoveryLogInterval = time.Minute
)

// discovery reads one issuer's discovery document when it is first needed rather than at
// construction, so a process starts and serves whatever does not need the issuer while the issuer
// is down. Once read, the result is kept for the process's life. Concurrent attempts share one
// read (single flight), each read is bounded by discoveryAttemptTimeout, or by a test's arm in its
// place (attemptContext), and after a failed read no other is made for spacing.
type discovery[T any] struct {
	issuer string
	read   func(ctx context.Context) (T, error)
	lazyOptions
	// now is the clock the spacing between failed attempts and the log's rate are measured by.
	now    func() time.Time
	flight singleflight.Group

	mu         sync.Mutex
	value      T
	discovered bool
	failedAt   time.Time
	failure    error
	loggedAt   time.Time
}

// lazyOptions is what the LazyOptions a constructor is given set. spacing and retryFirst are when
// a discovery reads its issuer's document again after a failed read: spacing is the least time
// between two failed attempts (discoveryRetrySpacing), and retryFirst the background loop's first
// wait after a failed one (discoveryRetryFirst), whichever kind of discovery they are given to.
// arm is the arm a test gave in place of this package's bound on each call to the issuer
// (WithWaitArm), nil for those bounds.
type lazyOptions struct {
	spacing    time.Duration
	retryFirst time.Duration
	arm        WaitArm
}

// lazyOptionsOf is this package's own timings and bounds, changed by options in their order.
func lazyOptionsOf(options []LazyOption) lazyOptions {
	settings := lazyOptions{spacing: discoveryRetrySpacing, retryFirst: discoveryRetryFirst}
	for _, option := range options {
		option(&settings)
	}
	return settings
}

// newDiscovery is a discovery of issuer through read with settings (lazyOptionsOf), which are set
// before any caller can use it.
func newDiscovery[T any](issuer string, read func(ctx context.Context) (T, error), settings lazyOptions) *discovery[T] {
	return &discovery[T]{issuer: issuer, read: read, lazyOptions: settings, now: time.Now}
}

// attemptContext is ctx bounded for one read of the discovery document: discoveryAttemptTimeout
// from now, or what the arm a test gave gives for it (WithWaitArm).
func (d *discovery[T]) attemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return d.arm.or(context.WithTimeout)(ctx, discoveryAttemptTimeout)
}

// done reports whether an attempt has succeeded.
func (d *discovery[T]) done() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.discovered
}

// discover reads the discovery document unless it has been read, joining an attempt already in
// flight, or fails at once with the last attempt's error when that attempt failed less than
// spacing ago. The attempt runs on a context of its own, detached from ctx's cancellation, since
// its result belongs to every caller. This caller waits for it only until ctx ends or until the
// keys deadline ctx carries (WithKeysDeadline) ends, as a wait for a key set does (Keys.wait): the
// attempt carries on for the next caller. A wait the keys deadline ends leaves ctx live, so a
// verifier answers the token ErrIssuerUnavailable, the issuer it could not read within the
// caller's window, and never ErrCancelled, the caller's own end. A wait that has ended before it
// begins fails without looking at the attempt, as Keys.wait's does. Every error matches
// ErrIssuerUnavailable.
func (d *discovery[T]) discover(ctx context.Context) (T, error) {
	var zero T
	if value, err, settled := d.settled(); settled {
		return value, err
	}
	attempt := d.flight.DoChan("discover", func() (any, error) {
		// An attempt that ended just before this flight began has settled it already.
		if value, err, settled := d.settled(); settled {
			return value, err
		}
		attemptCtx, cancel := d.attemptContext(context.WithoutCancel(ctx))
		defer cancel()
		value, err := d.read(attemptCtx)
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			d.failedAt = d.now()
			d.failure = fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
			return zero, d.failure
		}
		d.value, d.discovered = value, true
		return value, nil
	})
	deadline := keysDeadline(ctx)
	if waitEnded(ctx, deadline) == nil {
		var expired <-chan struct{}
		if deadline != nil {
			expired = deadline.Done()
		}
		select {
		case result := <-attempt:
			if result.Err != nil {
				return zero, result.Err
			}
			return result.Val.(T), nil
		case <-ctx.Done():
		case <-expired:
		}
	}
	return zero, fmt.Errorf("%w: waiting for issuer %s's discovery: %w", ErrIssuerUnavailable, redact.URL(d.issuer), waitEnded(ctx, deadline))
}

// settled is the discovered value, or the last attempt's error while it is younger than spacing;
// settled is false when a new attempt is due.
func (d *discovery[T]) settled() (value T, err error, settled bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.discovered {
		return d.value, nil, true
	}
	if d.failure != nil && d.now().Sub(d.failedAt) < d.spacing {
		return value, d.failure, true
	}
	return value, nil, false
}

// run discovers the issuer from the process's start, so the first request that needs it does not
// wait for the read: it attempts at once and, while attempts fail, again after a wait of
// retryFirst that doubles after each failure up to discoveryRetryMax. It logs a failure at ERROR
// at most once per discoveryLogInterval, and the success once, and returns once the issuer is
// discovered or ctx ends.
func (d *discovery[T]) run(ctx context.Context) {
	wait := d.retryFirst
	for {
		if _, err := d.discover(ctx); err == nil {
			slog.Info("oidc: discovered the issuer", "issuer", redact.URL(d.issuer))
			return
		} else if ctx.Err() == nil {
			d.logFailure(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, discoveryRetryMax)
	}
}

func (d *discovery[T]) logFailure(err error) {
	d.mu.Lock()
	now := d.now()
	due := d.loggedAt.IsZero() || now.Sub(d.loggedAt) >= discoveryLogInterval
	if due {
		d.loggedAt = now
	}
	d.mu.Unlock()
	if due {
		slog.Error("oidc: discover the issuer; retrying in the background, and what needs it answers 503 meanwhile", "issuer", redact.URL(d.issuer), "error", err)
	}
}

// LazyVerifier is a Verifier whose issuer is discovered when first needed (see CodeFlow's
// discovery), for a server that must start and serve its other callers while that issuer is
// down. Until the discovery document has been read, Verify fails with ErrIssuerUnavailable.
type LazyVerifier struct {
	discovery *discovery[*Verifier]
}

// NewLazyVerifier returns a verifier for tokens issuer issues to audience, and reads nothing: the
// discovery document is read by Discover, by Run, or by the first Verify. options change when it
// reads the document again after a failed read; with none it keeps this package's own timings.
// WithWaitArm arms each read of the discovery document and of the key set, and each wait a caller
// bounds through WaitWithin.
func NewLazyVerifier(issuer, audience string, options ...LazyOption) *LazyVerifier {
	settings := lazyOptionsOf(options)
	return &LazyVerifier{discovery: newDiscovery(issuer, func(ctx context.Context) (*Verifier, error) {
		keys, err := newKeys(ctx, issuer, settings.arm)
		if err != nil {
			return nil, err
		}
		return NewWithKeys(issuer, audience, keys), nil
	}, settings)}
}

// LazyOption is one change to how this package calls an issuer. WithDiscoveryRetrySpacing and
// WithDiscoveryRetryFirst change when a discovery reads its issuer's discovery document again after
// a failed read: a LazyVerifier's (NewLazyVerifier) or a code flow's (NewCodeFlow, NewCodeFlowOn).
// WithWaitArm puts a test's arm in place of the bounds on its calls, which NewKeys,
// DiscoveredVerifier and CheckClient take too; the two timings change nothing there.
type LazyOption func(*lazyOptions)

// WithDiscoveryRetrySpacing makes spacing the least time between two failed discovery attempts, in
// place of discoveryRetrySpacing (5 s). With spacing of zero or less, the option changes nothing
// and the discovery keeps discoveryRetrySpacing. It exists for a process a test starts (the
// listener's main.discoveryRetrySpacingBuild, and Dispatch's DISPATCH_TEST_OIDC_DISCOVERY_RETRY),
// whose test waits for the next attempt once its stand-in issuer answers again rather than for
// 5 s; every other caller keeps the 5 s that spares an issuer in an outage one read per request.
func WithDiscoveryRetrySpacing(spacing time.Duration) LazyOption {
	return func(d *lazyOptions) {
		if spacing > 0 {
			d.spacing = spacing
		}
	}
}

// WithDiscoveryRetryFirst makes first the wait of the background loop (Run) after its first failed
// attempt, in place of discoveryRetryFirst (1 s); it doubles after each failure up to
// discoveryRetryMax as before. With first of zero or less, the option changes nothing and the
// discovery keeps discoveryRetryFirst. It exists for a process a test starts (the listener's
// main.discoveryRetryFirstBuild, and Dispatch's DISPATCH_TEST_OIDC_DISCOVERY_RETRY), whose test
// waits for the loop's next failed rounds rather than for a second and more; every other caller
// keeps the second.
func WithDiscoveryRetryFirst(first time.Duration) LazyOption {
	return func(d *lazyOptions) {
		if first > 0 {
			d.retryFirst = first
		}
	}
}

// WaitArm bounds one call to an issuer in place of the bound this package gives it: given the
// call's context and that bound, it returns the context the call runs within and the function that
// releases it (WithWaitArm).
type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

// or is arm, or fallback where no test gave an arm (nil): the arm of this package's own bound, on
// the wall clock (context.WithTimeout) or on a clock a caller keeps (clock.Clock's WithTimeout).
func (arm WaitArm) or(fallback WaitArm) WaitArm {
	if arm == nil {
		return fallback
	}
	return arm
}

// WithWaitArm puts arm in place of this package's own bound on each call to the issuer that what
// it is given to makes: a read of the discovery document (discoveryAttemptTimeout); a code flow's
// code exchange, refresh request and revocation, and CheckClient's discovery read and token request
// (TokenTimeout); a read of the key set (Keys.FetchTimeout), the keys a code flow or a lazy
// verifier reads and those NewKeys returns; and a wait on a lazy verifier's issuer that its caller
// bounds through WaitWithin (its bound). Each call runs within what arm returns for the call's
// context and that bound. No deployment passes it: the bounds are for an issuer that accepts a call
// and never answers. A test's own issuer answers in the machine's time, which on a loaded machine
// can be longer, and a test of what the answer does would read the bound's timeout as the issuer's
// answer, so it passes testwait.BoundArm; a test of the bound itself passes no arm. A nil arm
// leaves the bounds.
func WithWaitArm(arm WaitArm) LazyOption {
	return func(d *lazyOptions) {
		d.arm = arm
	}
}

// Verify is Verifier.Verify once the issuer is discovered, discovering it first when it is not
// and an attempt is due; before that every error matches ErrIssuerUnavailable.
func (v *LazyVerifier) Verify(ctx context.Context, raw string) (Claims, error) {
	verifier, err := v.discovery.discover(ctx)
	if err != nil {
		return Claims{}, err
	}
	return verifier.Verify(ctx, raw)
}

// VerifyGoogleIdentity is Verifier.VerifyGoogleIdentity once the issuer is discovered, discovering
// it first as Verify does; before that every error matches ErrIssuerUnavailable.
func (v *LazyVerifier) VerifyGoogleIdentity(ctx context.Context, raw string) (Claims, error) {
	verifier, err := v.discovery.discover(ctx)
	if err != nil {
		return Claims{}, err
	}
	return verifier.VerifyGoogleIdentity(ctx, raw)
}

// WaitWithin is ctx bounded for a caller's wait on the verifier's issuer that the caller bounds by
// bound on c (the listener's identityBudget on its auth's clock): bound on c from now, or what the
// verifier's arm gives for bound (WithWaitArm).
func (v *LazyVerifier) WaitWithin(ctx context.Context, c clock.Clock, bound time.Duration) (context.Context, context.CancelFunc) {
	return v.discovery.arm.or(c.WithTimeout)(ctx, bound)
}

// Issues reports whether raw's iss claim, read without verifying anything, names this verifier's
// issuer, Google's scheme-less spelling included when the verifier is Google's (issuerNamed). A
// caller that trusts several issuers picks with it the one verifier a token is for, so a token of
// one issuer never makes another's verifier read its issuer; Verify still checks the issuer with
// everything else. It reads unverified text, so it picks a verifier and decides nothing about a
// caller: no claim anyone is admitted on comes from it. It reads nothing the discovery document
// holds, so it answers the same before the issuer is discovered as after: a caller picks the
// verifier a token is for while that issuer is down, and the token is then answered as one that
// verifier could not check. raw is read with every space removed (UnverifiedIssuer), as Verify
// reads it, so a token with a trailing line feed or a space inside a segment picks the verifier
// its compact form picks.
func (v *LazyVerifier) Issues(raw string) bool {
	iss, err := UnverifiedIssuer(raw)
	return err == nil && issuerNamed(v.discovery.issuer, iss)
}

// DiscoveredVerifier is a LazyVerifier whose issuer is discovered already, verifying with v: for a
// caller that builds a Verifier itself, from keys it holds (NewWithKeys), and hands it where a
// LazyVerifier is taken. It is nil for a nil v, so an unconfigured verifier stays one. Of options,
// WithWaitArm arms each wait a caller bounds through WaitWithin; the keys v holds take their own
// (NewKeys).
func DiscoveredVerifier(v *Verifier, options ...LazyOption) *LazyVerifier {
	if v == nil {
		return nil
	}
	discovered := newDiscovery(v.issuer, func(context.Context) (*Verifier, error) { return v, nil }, lazyOptionsOf(options))
	discovered.value, discovered.discovered = v, true
	return &LazyVerifier{discovery: discovered}
}

// Discover reads the issuer's discovery document unless it has been read; its error matches
// ErrIssuerUnavailable.
func (v *LazyVerifier) Discover(ctx context.Context) error {
	_, err := v.discovery.discover(ctx)
	return err
}

// Discovered reports whether the issuer's discovery document has been read.
func (v *LazyVerifier) Discovered() bool { return v.discovery.done() }

// Run discovers the issuer in the background until it succeeds or ctx ends (discovery.run).
func (v *LazyVerifier) Run(ctx context.Context) { v.discovery.run(ctx) }
