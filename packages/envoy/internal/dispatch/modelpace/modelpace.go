package modelpace

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	envoyclock "github.com/sjawhar/envoy/internal/clock"
)

var ErrPastDeadline = fmt.Errorf("modelpace: the quota cannot pace this call inside the time left: %w", context.DeadlineExceeded)

const CharsPerToken = 4

func Charge(promptRunes, replyBound int) int {
	return promptRunes/CharsPerToken + replyBound
}

type Deployment struct {
	Kind string
	Host string
	Name string
}

type Config struct {
	Quotas map[string]int
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
}

type Pacer struct {
	quotas map[string]int
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error

	mu          sync.Mutex
	deployments map[Deployment]*deployment
}

type deployment struct {
	bucket  *bucket
	quota   int
	ceiling int
}

func (d *deployment) tokensPerMinute() int {
	return cmp.Or(d.quota, d.ceiling)
}

func New(cfg Config) *Pacer {
	p := &Pacer{quotas: cfg.Quotas, now: cfg.Now, sleep: cfg.Sleep, deployments: map[Deployment]*deployment{}}
	if p.now == nil {
		p.now = time.Now
	}
	if p.sleep == nil {
		p.sleep = envoyclock.Real().Sleep
	}
	return p
}

type Share struct {
	Deployment      Deployment
	TokensPerMinute int
}

type Caller struct {
	pacer   *Pacer
	buckets []*bucket
}

func (p *Pacer) Join(share Share) *Caller {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	d := p.deployments[share.Deployment]
	if d == nil {
		d = &deployment{quota: p.quotas[share.Deployment.Name]}
		p.deployments[share.Deployment] = d
	}
	d.ceiling = max(d.ceiling, share.TokensPerMinute)
	if d.bucket == nil {
		d.bucket = newBucket(now, 0)
	}
	d.bucket.setRate(now, d.tokensPerMinute())
	caller := &Caller{pacer: p, buckets: []*bucket{d.bucket}}
	if share.TokensPerMinute > 0 {
		caller.buckets = append(caller.buckets, newBucket(now, share.TokensPerMinute))
	}
	return caller
}

func (c *Caller) Reserve(ctx context.Context, promptRunes, replyBound int) (*Reservation, error) {
	return c.ReserveBy(ctx, time.Time{}, promptRunes, replyBound)
}

func (c *Caller) ReserveBy(ctx context.Context, deadline time.Time, promptRunes, replyBound int) (*Reservation, error) {
	p := c.pacer
	tokens := Charge(promptRunes, replyBound)
	bounded := !deadline.IsZero()
	if reported, ok := ctx.Deadline(); ok && (!bounded || reported.Before(deadline)) {
		deadline, bounded = reported, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	start := p.now()
	refuse := func(err error) (*Reservation, error) {
		return nil, &ReserveError{Waited: p.now().Sub(start), Err: err}
	}
	for _, b := range c.buckets {
		if b.paced() && tokens > b.perMinute {
			return refuse(ErrPastDeadline)
		}
	}
	w := &waiter{tokens: tokens, owed: slices.Clone(c.buckets)}
	for _, b := range w.owed {
		b.line = append(b.line, w)
	}
	for {
		now := p.now()
		var longest, soonest time.Duration
		var owed []*bucket
		for _, b := range w.owed {
			delay := b.wait(now, w)
			if delay == 0 {
				b.take(w)
				continue
			}
			owed = append(owed, b)
			longest = max(longest, delay)
			if soonest == 0 || delay < soonest {
				soonest = delay
			}
		}
		w.owed = owed
		if len(w.owed) == 0 {
			return &Reservation{caller: c, tokens: tokens, waited: now.Sub(start)}, nil
		}
		if bounded && now.Add(longest).After(deadline) {
			c.leave(w)
			return refuse(ErrPastDeadline)
		}
		if err := p.sleepLocked(ctx, w, soonest); err != nil {
			c.leave(w)
			return refuse(err)
		}
	}
}

func (c *Caller) PerMinute() int {
	c.pacer.mu.Lock()
	defer c.pacer.mu.Unlock()
	tokens := 0
	for _, b := range c.buckets {
		if b.paced() && (tokens == 0 || b.perMinute < tokens) {
			tokens = b.perMinute
		}
	}
	return tokens
}

type ReserveError struct {
	Waited time.Duration
	Err    error
}

func (e *ReserveError) Error() string { return e.Err.Error() }

func (e *ReserveError) Unwrap() error { return e.Err }

func (c *Caller) leave(w *waiter) {
	now := c.pacer.now()
	for _, b := range c.buckets {
		if slices.Contains(w.owed, b) {
			b.remove(w)
		} else {
			b.refill(now)
			b.give(w.tokens)
		}
		b.wake()
	}
}

func (p *Pacer) sleepLocked(ctx context.Context, w *waiter, d time.Duration) error {
	sleepCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.wake = cancel
	p.mu.Unlock()
	err := p.sleep(sleepCtx, d)
	p.mu.Lock()
	w.wake = nil
	if sleepCtx.Err() != nil && ctx.Err() == nil {
		return nil
	}
	return err
}

type Reservation struct {
	caller *Caller
	tokens int
	waited time.Duration
}

func (r *Reservation) Waited() time.Duration { return r.waited }

func (r *Reservation) Settle(tokens int) {
	p := r.caller.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	tokens = max(tokens, 0)
	for _, b := range r.caller.buckets {
		b.refill(now)
		b.give(r.tokens - tokens)
		b.wake()
	}
	r.tokens = tokens
}

type waiter struct {
	tokens int
	owed   []*bucket
	wake   context.CancelFunc
}

type bucket struct {
	perMinute int
	tokens    float64
	at        time.Time
	line      []*waiter
}

func newBucket(now time.Time, perMinute int) *bucket {
	return &bucket{perMinute: perMinute, tokens: float64(perMinute), at: now}
}

func (b *bucket) paced() bool { return b.perMinute > 0 }

func (b *bucket) setRate(now time.Time, perMinute int) {
	if perMinute == b.perMinute {
		return
	}
	b.refill(now)
	if b.paced() {
		b.tokens = min(b.tokens, float64(perMinute))
	} else {
		b.tokens = float64(perMinute)
	}
	b.perMinute = perMinute
	b.wake()
}

func (b *bucket) refill(now time.Time) {
	elapsed := now.Sub(b.at)
	if elapsed <= 0 {
		return
	}
	if b.paced() {
		b.tokens = min(float64(b.perMinute), b.tokens+float64(elapsed)*float64(b.perMinute)/float64(time.Minute))
	}
	b.at = now
}

func (b *bucket) wait(now time.Time, w *waiter) time.Duration {
	if !b.paced() {
		return 0
	}
	b.refill(now)
	need := -b.tokens
	for _, waiting := range b.line {
		need += float64(waiting.tokens)
		if waiting == w {
			break
		}
	}
	if need <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(need * float64(time.Minute) / float64(b.perMinute)))
}

func (b *bucket) take(w *waiter) {
	if b.paced() {
		b.tokens -= float64(w.tokens)
	}
	b.remove(w)
}

func (b *bucket) remove(w *waiter) {
	b.line = slices.DeleteFunc(b.line, func(waiting *waiter) bool { return waiting == w })
}

func (b *bucket) give(tokens int) {
	if b.paced() {
		b.tokens = min(float64(b.perMinute), b.tokens+float64(tokens))
	}
}

func (b *bucket) wake() {
	for _, w := range b.line {
		if w.wake != nil {
			w.wake()
		}
	}
}
