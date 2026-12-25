package embed

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"golang.org/x/time/rate"
)

const (
	rateLimitFloor        = 750 * time.Millisecond
	rateLimitRecoveryStep = 1.0 / 24
)

var rateLimitBackoff = retry.Backoff{Base: rateLimitFloor, Cap: retry.MaxDelay}

// RateLimitedEmbedder paces calls to an inner Embedder so Dispatch's background embedding work -
// internal/dispatch/embedqueue, its only caller - never saturates the model service's quota to
// the point a live search request's own query embedding gets caught in the same throttling.
// embedqueue.Deps.Paced wraps one around the queue's embedder, which cmd/dispatch asks for;
// api.Deps keeps the unwrapped client directly, so a live query is never paced by this limiter
// and never queues behind background work, however deep into backoff that work currently is -
// bounded instead only by its own ordinary searchEmbedTimeout.
//
// The pacing is AIMD (additive increase, multiplicative decrease) on the rate of calls, as TCP's
// is on its window: it starts at rateLimitFloor, halves the rate (doubles the interval, through
// rateLimitBackoff) the moment a call comes back throttled, or when embedqueue calls
// BackOff because its canary met an outage (fast, immediate backoff on the first sign of
// shared-resource pressure or of a failing service), and adds rateLimitRecoveryStep to the rate
// on every call that was neither a throttle nor an outage (slow, incremental recovery, so a
// provider that is only barely keeping up is not immediately hit with a burst back at full rate,
// and bounded: 32 calls from the slowest pace back to the fastest). A call that ran out of time is
// an outage (IsOutage, timedOut), so it does not count as untroubled. An outage on a call other
// than embedqueue's canary moves the pace not at all: a text the service fails on every time
// gives one on every failing half of its bisection, about eight calls a cycle for a batch of 96
// texts, which would take the pace to its ceiling within two cycles though the service is well.
// rateLimitFloor is deliberately below the model service's sustainable rate, which is what
// "leaves headroom" means in practice: background work's own steady-state ceiling stops short of
// the full quota, leaving room for a live query's call - never gated by this limiter at all - to
// get through even while background work is actively pacing itself near that ceiling.
//
// Every reading of time it makes is its clock's: each reservation, its delay, its cancellation and
// each change of rate read the clock's Now, and Embed waits out a reservation's delay on the
// clock's Sleep, so the token bucket, a change of rate and the wait move on one clock.
type RateLimitedEmbedder struct {
	inner Embedder
	clock clock.Clock

	mu       sync.Mutex
	interval time.Duration
	limiter  *rate.Limiter
}

// NewRateLimitedEmbedder wraps inner for background callers, on c: the clock its limiter reads and
// its pace waits on (RateLimitedEmbedder.clock). See RateLimitedEmbedder's own doc comment for who
// should (embedqueue) and should not (search.go's live query path) hold one.
func NewRateLimitedEmbedder(inner Embedder, c clock.Clock) *RateLimitedEmbedder {
	return &RateLimitedEmbedder{
		inner:    inner,
		clock:    c,
		interval: rateLimitFloor,
		limiter:  rate.NewLimiter(rate.Every(rateLimitFloor), 1),
	}
}

// Embed paces itself to the limiter's current interval via golang.org/x/time/rate's own
// reservation bookkeeping (burst 1, so every call waits out the full interval since the last
// one) rather than a hand-rolled elapsed-time computation, then calls the inner Embedder and
// adjusts that interval from the result: longer (the rate halved) on a throttled error
// (IsThrottled), unchanged on an outage (IsOutage, a call that ran out of time among them, which
// only BackOff acts on), and shorter (the rate raised by rateLimitRecoveryStep, the interval
// floored at rateLimitFloor) on anything else - an ordinary success or any other failure both
// count as "the model service was not signalling capacity pressure or failing this time." It
// reserves with ReserveN rather than calling the package's own ctx-aware Wait, because Wait fails
// fast with its own error the moment it can tell the reservation's delay would outlast ctx's
// deadline, without ever waiting for ctx to actually end - and embedqueue's callers depend on
// ctx.Err() being set by the time this call returns (handleGroupFailure's own ctx.Err() check,
// which every embedRows loop iteration relies on), to tell a cancelled wait apart from every
// other failure. ReserveN, by contrast, hands back a delay to wait out ourselves, on the
// embedder's clock (its Sleep), which gives up only once ctx has genuinely ended.
func (r *RateLimitedEmbedder) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	return r.EmbedAfter(ctx, texts, inputType, func(ctx context.Context, d time.Duration) error { return r.clock.Sleep(ctx, d) })
}

// EmbedAfter is Embed with the pace's wait before the call made by wait, which waits d and answers
// nil once it has, or ctx's error once ctx ends first, as clock.Clock's Sleep does: on an error
// EmbedAfter gives its reservation back and returns that error, so a wait answers one only once
// ctx has ended. The reservation, its delay and its cancellation read the embedder's clock.
// embedqueue's wait renews the claim on the rows the call carries, since at the pace's slowest
// (retry.MaxDelay, 5 minutes) the wait outlasts that claim (2 minutes).
func (r *RateLimitedEmbedder) EmbedAfter(ctx context.Context, texts []string, inputType InputType, wait func(ctx context.Context, d time.Duration) error) ([][]float32, error) {
	now := r.clock.Now()
	reservation := r.limiter.ReserveN(now, 1)
	if delay := reservation.DelayFrom(now); delay > 0 {
		if err := wait(ctx, delay); err != nil {
			reservation.CancelAt(r.clock.Now())
			return nil, err
		}
	}
	vectors, err := r.inner.Embed(ctx, texts, inputType)
	r.adjust(err)
	return vectors, err
}

// Identity is the inner Embedder's: pacing calls changes nothing about which model embeds them.
func (r *RateLimitedEmbedder) Identity() string { return r.inner.Identity() }

// Limits is the inner Embedder's own.
func (r *RateLimitedEmbedder) Limits() Limits { return r.inner.Limits() }

// BackOff halves the rate as a throttled call does. embedqueue calls it when the canary it sent
// after a row's own failure meets an outage (IsOutage): the service itself is failing, not one
// text, and should not be asked again at full pace.
func (r *RateLimitedEmbedder) BackOff() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backOff()
}

func (r *RateLimitedEmbedder) adjust(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case IsThrottled(err):
		r.backOff()
	case IsOutage(err):
	default:
		perSecond := float64(time.Second)/float64(r.interval) + rateLimitRecoveryStep
		r.setLimit(max(time.Duration(float64(time.Second)/perSecond), rateLimitFloor))
	}
}

func (r *RateLimitedEmbedder) backOff() {
	r.setLimit(rateLimitBackoff.Next(r.interval))
}

func (r *RateLimitedEmbedder) setLimit(d time.Duration) {
	if d != r.interval {
		r.interval = d
		r.limiter.SetLimitAt(r.clock.Now(), rate.Every(d))
	}
}

// Interval reports the limiter's current pacing interval, for logging and tests.
func (r *RateLimitedEmbedder) Interval() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.interval
}

func (r *RateLimitedEmbedder) setInterval(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interval = d
	r.limiter.SetLimitAt(r.clock.Now(), rate.Every(d))
}

// Clock is the clock Bounded ends a call's context on: a narrowing of clock.Clock
// (github.com/sjawhar/envoy/clock), so clock.Real() and a test's clocktest.Fake each fit it.
type Clock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// Bounded returns inner with each of its calls ended at bound through the call's context, whatever
// the place: embedqueue bounds every call it makes so, at its callBound, inside its
// RateLimitedEmbedder. The bound runs on c (its WithTimeout), which is clock.Real() in a
// deployment, so the call's context ends once bound has passed on c. A call the bound ended while
// its caller's context was live ran out of time, which is an outage (IsOutage), as a call that ran
// out of time inside a client is: it does not speed RateLimitedEmbedder up as an answered call
// does, and embedqueue's canary that meets it backs the pace off. Identity and Limits are inner's.
func Bounded(inner Embedder, bound time.Duration, c Clock) Embedder {
	return bounded{Embedder: inner, bound: bound, clock: c}
}

type bounded struct {
	Embedder
	bound time.Duration
	clock Clock
}

func (b bounded) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	call, cancel := b.clock.WithTimeout(ctx, b.bound)
	defer cancel()
	vectors, err := b.Embedder.Embed(call, texts, inputType)
	if err != nil && ctx.Err() == nil && call.Err() != nil && !IsOutage(err) && !IsThrottled(err) {
		return nil, &outageError{fmt.Errorf("the call ran past its %v bound: %w", b.bound, err)}
	}
	return vectors, err
}
