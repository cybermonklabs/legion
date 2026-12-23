//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package cireconcile

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	Interval = 5 * time.Minute

	Lease = "ci-reconcile"

	UnreadGrace = 10 * time.Minute

	UnreadPerPass = 500
)

type Reconciler struct {
	Pool         *store.Pool
	GitHub       *githubapp.Client
	Limits       *ratelimit.Store
	Open         func() (Writer, error)
	VerdictAppID string
	Logger       *slog.Logger
	Pace         time.Duration
	PassTimeout  time.Duration
	PassDeadline clock.Deadline
	Instance     func() string
	GitHubReads  githubreads.Recorder
	VerifyLeases duty.Leases
	CIResults    *delivery.CIResults
	now          func() time.Time
	passClock    clock.Clock
	hooks        *passHooks
	recordAge    recordAge

	verifyFailed             map[string]verifyFailure
	readFailed               map[string]verifyFailure
	verifyCurrentness        map[verifyCurrentnessKey]verifyCurrentness
	headWaits                map[headKey]headWait
	markedAt                 time.Time
	markCursor               cistore.MarksCursor
	servedAt                 time.Time
	servingSince             time.Time
	givenUp                  map[headKey]time.Time
	githubNames              map[string]string
	appCheckedAt             time.Time
	startRead                bool
	ciRuns                   map[ciRunsKey]ciRunsListing
	queuedJobs               map[specresults.RunKey]jobsAnswer
	recentSince, recentUntil time.Time
	readsListedAt            time.Time

	readRequestsRead atomic.Int64
	readRequestCalls atomic.Int64
}

type stop struct {
	scope string
	until time.Time
}

func (s *stop) ended(where string) error {
	return s.endedThe("CI reconcile pass " + where)
}

func (s *stop) endedThe(what string) error {
	return fmt.Errorf("a GitHub rate limit on %s in force until %s ended the %s",
		s.scope, s.until.UTC().Format(time.RFC3339), what)
}

func (r *Reconciler) limited(ctx context.Context, under ...string) *stop {
	return r.limitedBy(ctx, (*ratelimit.Store).InForce, under)
}

func (r *Reconciler) queryLimited(ctx context.Context, under ...string) *stop {
	return r.limitedBy(ctx, (*ratelimit.Store).SharedInForce, under)
}

func (r *Reconciler) limitedBy(ctx context.Context, read func(*ratelimit.Store, context.Context, ...string) (ratelimit.Limit, bool, error), under []string) *stop {
	if r.Limits == nil {
		return nil
	}
	limit, found, err := read(r.Limits, ctx, under...)
	if err != nil {
		r.Logger.Warn("ci reconcile did not read the shared GitHub rate limits", "scopes", under, "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return &stop{scope: limit.Scope, until: limit.Until}
}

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

func scopes(tokenScope string) []string {
	if tokenScope == "" {
		return []string{githubapp.AppScope}
	}
	return []string{githubapp.AppScope, tokenScope}
}

func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Reconciler) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}

func (r *Reconciler) period() time.Duration {
	if r.PassTimeout > 0 {
		return r.PassTimeout
	}
	return Interval
}
