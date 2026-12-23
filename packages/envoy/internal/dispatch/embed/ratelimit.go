package embed

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"golang.org/x/time/rate"
)

const (
	rateLimitFloor        = 750 * time.Millisecond
	rateLimitRecoveryStep = 1.0 / 24
)

var rateLimitBackoff = retry.Backoff{Base: rateLimitFloor, Cap: retry.MaxDelay}

type RateLimitedEmbedder struct {
	inner Embedder
	clock clock.Clock

	mu       sync.Mutex
	interval time.Duration
	limiter  *rate.Limiter
}

func NewRateLimitedEmbedder(inner Embedder, c clock.Clock) *RateLimitedEmbedder {
	return &RateLimitedEmbedder{
		inner:    inner,
		clock:    c,
		interval: rateLimitFloor,
		limiter:  rate.NewLimiter(rate.Every(rateLimitFloor), 1),
	}
}

func (r *RateLimitedEmbedder) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	return r.EmbedAfter(ctx, texts, inputType, r.clock.Sleep)
}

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

func (r *RateLimitedEmbedder) Identity() string { return r.inner.Identity() }

func (r *RateLimitedEmbedder) Limits() Limits { return r.inner.Limits() }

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

type Clock interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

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
