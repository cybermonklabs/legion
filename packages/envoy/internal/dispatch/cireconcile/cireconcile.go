// Package cireconcile answers the GitHub reads that Envoy's listener asks for, and fills the CI
// records in from what GitHub answers (Reconciler.Verify).
//
// The listener records a check run and a check suite from the webhook GitHub sends it, and the
// Legion daemon reads the settlement those records produce. A webhook that reaches no record
// leaves that head's record behind GitHub: a run whose end it missed holds the head for ever. The
// redelivery sweep sends again each delivery the listener failed, for the 72 hours GitHub keeps one
// (redeliver). Past that, the listener asks for a read of the head, and this package reads it:
//
//   - A head the listener holds on a run whose end may be lost (read requests): the listener's
//     summary loop asks for a read of a record a webhook marked that waits on a check run or a
//     suite that has not finished, or of any record that lacks a suite's end, a run the suite
//     counts, its run count or the end of its newest attempt, once it has had no event for ten
//     minutes and again on a doubling wait while it stays so (cistore's read requests), and the
//     verify loop reads such a head whole. It asks as well, and at once, where a re-run ended with
//     fewer runs known than GitHub counts, as one that keeps jobs of the attempt before does.
//   - A head whose settlement the listener holds until a GitHub read (verify requests,
//     ENVOY_CI_VERIFY on): the verify loop reads it whole and stamps the record's VerifiedRev.
//   - The head of a pull request that opened or reopened (openings.go). The listener keeps nothing of
//     the CI that ran before there was a pull request, so the record would lack those runs and show no
//     gap. The loop writes them from Dispatch's own record (cievents.ReadOpened), and reads GitHub only
//     where that record is not whole, in passes of the CI repair (cievents.TakeOpeningPass).
//
// No other head is read. So a run GitHub never delivered, on a head other webhooks recorded, can be
// absent from the record, unless the record shows the gap and the listener asks.
//
// A check run or check suite read from GitHub maps through githubCheckRunObservation or
// githubCheckSuiteObservation (heads.go) into contracts.NormalizeCIObservation, the normalization
// the webhook's own mapping, contracts.GithubCIObservation, ends in. Both mappings take each field
// they read of a check from the same field, and the typed ones write an id in decimal
// (restGitHubID) and a time in RFC 3339 (restGitHubTime), which for GitHub's ids and its
// whole-second UTC times is the text the webhook's mapping writes. Reads write with a cistore
// writer, which binds the listener's bucket and creates none (cistore.OpenWriter), so one record
// per head is shared by both processes.
//
// Where the token a read holds for a repository holds Commit statuses, it reads the commit
// statuses of the head as well. Each status in success, failure or error is mapped through
// githubRepoStatusObservation into contracts.NormalizeStatusObservation and recorded, and a
// pending one is not. GitHub refusing a head's statuses costs that head its statuses alone.
//
// GitHub budgets the App, not a process, so the loop starts at most one request each
// VerifyRequestPace, and it obeys the rate limits every Dispatch process shares
// (githubapp/ratelimit).
package cireconcile

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Reconciler reads GitHub for the CI observations the listener asks for and writes them.
// Its collaborators are fields its caller sets, as redeliver.Sweeper's are, so a test passes its
// own. One Reconciler runs one verify pass at a time.
type Reconciler struct {
	// Pool reads the head a request names (headStanding), takes the lock of a pull request's head
	// across the final check and the write of a read (delivery.LockPullRequestHead), and marks the
	// issues that hold a pull request whose state a read cannot bring (markPullRequest).
	Pool *store.Pool
	// GitHub reads each head's check objects and its own pull request, as the App the listener's
	// webhook is of (R5: no credential of its own).
	GitHub *githubapp.Client
	// Limits is the GitHub rate limits every Dispatch process shares (github_rate_limits). Nil
	// shares none: a read then stops only at GitHub's own answers, which is what a test that is
	// not about limits wants.
	Limits *ratelimit.Store
	// Open binds the CI record writer (cistore.OpenWriter), as redeliver.Sweeper.Open binds its
	// bucket. Every verify pass calls it and writes through the writer it answers with, binding
	// afresh rather than keeping one. It fails while NATS is not connected, and while the listener
	// has not made the bucket; a pass it fails for reads GitHub nothing and leaves the binding to a
	// later one. Every writer it binds lists the verify requests from one watch of them that its
	// caller keeps for the process's life (cistore.VerifyWatch), so a pass makes no watch of its
	// own.
	Open         func() (Writer, error)
	VerdictAppID string
	// Logger takes the lines of each answer and the WARN lines of what was skipped. It is required.
	Logger *slog.Logger
	// VerifyPace is the shortest time between the starts of two requests to GitHub
	// (VerifyRequestPace). Zero waits for nothing.
	VerifyPace time.Duration
	// VerifyLeases is the lease-pool reservation the verify loop answers its requests under
	// (Verify, VerifyLease). Nil answers with no lease, which is a test's Reconciler.
	VerifyLeases    duty.Leases
	VerifyEvery     time.Duration
	now             func() time.Time
	passClock       clock.Clock
	verifyPaceMu    sync.Mutex
	verifySlotAt    time.Time
	verifyStartedAt time.Time
	hooks           passHooks
	// headWriteLimit replaces headWriteTimeout in a test's Reconciler. Zero keeps headWriteTimeout.
	headWriteLimit time.Duration

	// openingMu guards what the loop knows of the openings that wait for GitHub: when it last looked at
	// each, and the pass of the CI repair they read in, with the requests left in it.
	openingMu     sync.Mutex
	openingLooked map[contracts.CIHead]time.Time
	openingPassAt time.Time
	openingRoom   int

	verifyMu     sync.Mutex
	verifyFailed map[string]verifyFailure
	readFailed   map[readFailureKey]verifyFailure
	// verifyCurrentness remembers the last named-pull read of an exact verify request, and whether
	// its episode was retired, so a failed delete can be retried without another read or stop.
	// Only Verify touches it. Each listing drops entries whose requests it no longer holds.
	verifyCurrentness map[verifyCurrentnessKey]verifyCurrentness
}

// stop is the rate limit that ended a read: the scope it was found or answered under, and when
// GitHub will take a request under it again.
type stop struct {
	scope string
	until time.Time
}

// limited reads the shared GitHub rate limits and reports the limit in force on the scopes it is
// given, nil when none is. A read that fails leaves the caller to GitHub's own answers, as
// githubapp.Client's own read before every request does: the limits are the database's, and
// GitHub still answers each process's requests with the limit.
func (r *Reconciler) limited(ctx context.Context, under ...string) *stop {
	if r.Limits == nil {
		return nil
	}
	limit, found, err := r.Limits.InForce(ctx, under...)
	if err != nil {
		r.Logger.Warn("ci verify did not read the shared GitHub rate limits", "scopes", under, "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return &stop{scope: limit.Scope, until: limit.Until}
}

// stopAt is the stop a GitHub error ends a read at, and nil for every other error.
// githubapp.Client.recordRESTLimit records GitHub's own limit in the shared ledger, so this
// records nothing; scope is what the request was budgeted under, which a limit GitHub
// answered with rather than one already held does not carry. The stop ends the limit's wait after
// the Reconciler's clock (clock), the clock a test sets, so the end a
// line names is a moment of the test's own.
func (r *Reconciler) stopAt(err error, scope string) *stop {
	limited, ok := githubapp.AsRateLimit(err)
	if !ok {
		return nil
	}
	at := &stop{scope: limited.Scope, until: r.clock().Add(limited.Wait)}
	if at.scope == "" {
		at.scope = scope
	}
	return at
}

// scopes is the shared limits a read with an installation token is held by: the App's, and the
// installation's when this process minted the token (githubapp.Client.TokenScope answers nothing
// for a token it did not mint).
func scopes(tokenScope string) []string {
	if tokenScope == "" {
		return []string{githubapp.AppScope}
	}
	return []string{githubapp.AppScope, tokenScope}
}

// remember writes one entry of a map the Reconciler keeps between verify passes, making the map on the
// first entry there is.
func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

// clock is the Reconciler's clock (Reconciler.now).
func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// deadlineClock supplies pass deadlines and pacing gaps. A test can set passClock to advance
// them together; nil preserves the real clock and its timer semantics.
func (r *Reconciler) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}
