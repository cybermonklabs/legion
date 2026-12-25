// Package modelpace paces this process's calls to each model deployment it calls: one
// token limiter per deployment, which every caller of that deployment shares, so the process's
// parts together are held to the deployment's one rate, however many of them call it. That rate
// holds over time, not within each minute: a full limiter and its refill can release about two
// minutes' tokens within one minute, and a call that used more than its charge has spent tokens
// the limiter did not give, a debt the calls after it wait out (Reservation.Settle). Each caller's
// own tokens-per-minute setting is a ceiling on its share inside
// that limiter: a caller whose ceiling is under the deployment's rate leaves the rest of the rate
// to the others, and a caller whose ceiling is the rate can take all of it.
//
// A deployment's rate is its quota from DISPATCH_MODEL_DEPLOYMENT_QUOTAS (Config.Quotas), else the
// largest ceiling any caller sets for it. So where no quota is set, the caller with the largest
// ceiling can hold back every other caller of its deployment; a quota above each caller's ceiling
// leaves each of them a part. Each limiter, the deployment's and each caller's, holds a minute's
// tokens as its burst, as embedqueue's background token budget does (reserveTokens), and is
// charged with a call's estimated tokens before the call is made (Charge).
//
// A call's charge holds the whole reply bound its caller reserves, since the reply's length is
// not known until the reply ends; the provider itself counts only the tokens a call used. So once
// a call ends and its provider reported the tokens it used, its caller settles the charge to that
// count (Reservation.Settle): the unused rest goes back to the limiters at once, and the calls
// waiting on them go as soon as it serves them, rather than when the limiters refill. A call whose
// provider reported no use keeps its whole charge.
//
// A call waits in the line of each of its limiters. Each limiter gives the call its tokens as soon
// as it serves the call and every call before it in its line, and keeps them for the call while it
// waits for its other limiter. So a call held back by its own caller's ceiling no longer holds the
// other callers of its deployment back by its place in the deployment's line; the charge it took
// there still counts against them until it settles.
package modelpace

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	envoyclock "github.com/sjawhar/envoy/clock"
)

// ErrPastDeadline is a call the pacer cannot serve inside the time its context has left, or
// ever: a call that costs more than a minute's whole quota. It wraps context.DeadlineExceeded,
// because that is what it is to the caller - its deadline reached with no call made.
var ErrPastDeadline = fmt.Errorf("modelpace: the quota cannot pace this call inside the time left: %w", context.DeadlineExceeded)

// CharsPerToken is how many characters a token is taken to hold when a call is charged before it
// is made (Charge): a rough estimate for English prose, which pacing a shared quota needs.
const CharsPerToken = 4

// Charge is what a call is charged before it is made: its prompt's estimated tokens, promptRunes
// characters at CharsPerToken, and replyBound, the reply bound its caller reserves, whole, since
// the reply's length is not known before it comes. Every caller reserves its calls so
// (Caller.Reserve). The answerer (package going) reserves a reply bound of 0, though its request
// bounds each reply, so a call of its is charged its request alone. The boot (cmd/dispatch)
// refuses with Charge a quota that no call of a model group, or of the answerer, could fit.
func Charge(promptRunes, replyBound int) int {
	return promptRunes/CharsPerToken + replyBound
}

// Deployment names one model deployment, which is one limiter: the protocol its endpoint speaks
// (the caller's own kind, such as azure or anthropic), the host of that endpoint, and the
// deployment's name or the model's id.
type Deployment struct {
	Kind string
	Host string
	Name string
}

// Config configures a Pacer.
type Config struct {
	// Quotas is each deployment's tokens-per-minute quota, by the deployment's name
	// (DISPATCH_MODEL_DEPLOYMENT_QUOTAS).
	Quotas map[string]int
	// ServerShares reserves part of an exact deployment's quota for its local worker.
	// Its value is the allowance for all server callers together.
	ServerShares map[Deployment]int
	// Now replaces time.Now.
	Now func() time.Time
	// Sleep waits d, or until ctx is done, which it answers with ctx's error; nil uses the
	// real clock's Sleep. A test replaces it, with Now, to drive the pacer on a clock of its own.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Pacer holds the process's limiter of each deployment its callers joined. Build one at boot
// and hand it to every caller of a model, so callers of one deployment share its limiter.
type Pacer struct {
	quotas       map[string]int
	serverShares map[Deployment]int
	now          func() time.Time
	sleep        func(context.Context, time.Duration) error

	// mu guards every limiter of the pacer, the deployments' and the callers' ceilings, and the
	// line of calls waiting on each.
	mu          sync.Mutex
	deployments map[Deployment]*deployment
}

// deployment is one deployment's limiter and the settings its rate is chosen from.
type deployment struct {
	bucket *bucket
	// quota is Config.Quotas' value for the deployment, 0 where it names none.
	quota int
	// ceiling is the largest ceiling any caller of it sets.
	ceiling int
}

// tokensPerMinute is the deployment's rate, 0 where nothing sets one.
func (d *deployment) tokensPerMinute() int {
	return cmp.Or(d.quota, d.ceiling)
}

// New builds a Pacer that holds no deployment yet.
func New(cfg Config) *Pacer {
	p := &Pacer{quotas: cfg.Quotas, serverShares: cfg.ServerShares, now: cfg.Now, sleep: cfg.Sleep, deployments: map[Deployment]*deployment{}}
	if p.now == nil {
		p.now = time.Now
	}
	if p.sleep == nil {
		p.sleep = envoyclock.Real().Sleep
	}
	return p
}

// Share is what one caller asks of a deployment.
type Share struct {
	Deployment Deployment
	// TokensPerMinute is the caller's own setting, the ceiling on its share of the deployment's
	// limiter; zero or less sets no ceiling of its own, and the deployment's limiter alone paces
	// it.
	TokensPerMinute int
}

// Caller is one caller's share of a deployment: the deployment's limiter, which it shares, and
// its own ceiling's.
type Caller struct {
	pacer *Pacer
	// buckets are the deployment's limiter, then the caller's own ceiling's where it sets one.
	buckets []*bucket
}

// Join adds a caller to its deployment's limiter, creating the limiter for the deployment's first
// caller, and returns the caller's share. A caller that raises the deployment's rate (a larger
// ceiling where nothing else sets the rate) raises it for every caller of the deployment.
func (p *Pacer) Join(share Share) *Caller {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	d := p.deployments[share.Deployment]
	if d == nil {
		d = &deployment{quota: cmp.Or(p.serverShares[share.Deployment], p.quotas[share.Deployment.Name])}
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

// Reserve waits until the caller's share serves a call charged Charge(promptRunes, replyBound),
// the deployment's limiter and the caller's own ceiling, and takes that charge from both. A call
// waits in each limiter's line: it takes none of the tokens a call that waits before it there
// needs, takes the limiter's tokens as soon as the limiter serves it, and goes once both have,
// which a refund (Reservation.Settle) can bring before the limiters refill. A call neither could
// ever serve, or one they cannot serve inside the time ctx has left as they stand, is refused
// with ErrPastDeadline when it asks, or later if a settlement's debt makes its wait longer, rather
// than waited on, since waiting would spend the caller's whole window to make no call; a ctx that
// ends during the wait ends it with ctx's error. Every refusal is a *ReserveError, which says how
// long the call waited first. A refused or abandoned call gives back the tokens it took and
// leaves the lines.
func (c *Caller) Reserve(ctx context.Context, promptRunes, replyBound int) (*Reservation, error) {
	return c.ReserveBy(ctx, time.Time{}, promptRunes, replyBound)
}

// ReserveBy is Reserve of a call whose deadline is deadline as well as ctx's own: it weighs the
// call against the earlier of deadline, where it is not zero, and the deadline ctx reports, where
// it reports one. A caller whose deadline runs on a clock of its own passes it here, since a
// deadline context on a fake clock reports none (clocktest's Fake), so a call the pacer cannot
// serve in time is refused rather than waited on there too.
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
		// The call wakes when the next limiter serves it, to take that one's tokens, and its
		// deadline is weighed against when the last one does.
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

// PerMinute is the most tokens a minute the caller's share serves: the smaller of its
// deployment's rate and its own ceiling, 0 where neither paces it. The answerer's log line of a
// run's steps names it beside what the run's calls drew.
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

// ReserveError is a call Reserve refused: why (Err, which it unwraps to) and how long the call
// waited first, on the pacer's clock.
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

// sleepLocked lets p's lock go while w sleeps d, and holds it again. A change to a limiter w
// waits on wakes it early (bucket.wake), and it answers nil then, as after the whole wait; it
// answers the sleep's error where ctx ended the sleep or the sleep failed.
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

// Reservation is one call's charge on its caller's share, which the caller settles once the call
// has ended (Settle).
type Reservation struct {
	caller *Caller
	// tokens is what the call is charged: Charge's estimate until a settlement replaces it.
	tokens int
	waited time.Duration
}

// Waited is how long the call waited for its tokens, on the pacer's clock.
func (r *Reservation) Waited() time.Duration { return r.waited }

// Settle replaces the call's charge with tokens, what the provider reported the call used. Fewer
// tokens give the rest back to the deployment's limiter and the caller's ceiling at once, up to a
// minute's worth, and the calls waiting on them go as soon as they are served; more take the rest
// from both as debt, which the calls after it wait out. A caller settles only with a count the
// provider reported, so a call whose use is unknown keeps its charge.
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
	// owed are the limiters that have not served the call yet, in whose lines it waits.
	owed []*bucket
	// wake ends the waiter's sleep, nil while it is not asleep.
	wake context.CancelFunc
}

type bucket struct {
	// perMinute is the limiter's rate and its burst; zero or less paces nothing.
	perMinute int
	// tokens is what the limiter held at at: below zero after a settlement that took more than
	// it held.
	tokens float64
	at     time.Time
	// line is the calls that wait on the limiter, in the order they came.
	line []*waiter
}

func newBucket(now time.Time, perMinute int) *bucket {
	return &bucket{perMinute: perMinute, tokens: float64(perMinute), at: now}
}

func (b *bucket) paced() bool { return b.perMinute > 0 }

// setRate makes perMinute the limiter's rate and burst from now on, keeping the tokens it holds up
// to the new burst; a limiter that paced nothing starts full.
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

// wait is how long w must wait at now for the limiter to hold its tokens and those of every call
// before it in the line, whose tokens w must not take.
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

// give adds tokens to the limiter, up to a minute's worth; a negative count takes them, below
// zero where it must, as a settlement's debt does.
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
