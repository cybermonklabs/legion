// Package modelpace paces this process's calls to each model deployment it calls: one
// token limiter per deployment, which every caller of that deployment shares, so the process
// never spends more of a deployment's quota a minute than the deployment has, however many of its
// parts call it. Each caller's own tokens-per-minute setting is a ceiling on its share inside
// that limiter: a caller whose ceiling is under the deployment's rate leaves the rest of the rate
// to the others, and a caller whose ceiling is the rate can take all of it.
//
// A deployment's rate is, in order: its quota from DISPATCH_MODEL_DEPLOYMENT_QUOTAS (Config.Quotas),
// else the quota a caller's own setting states for it (Share.StatesQuota, the answerer's
// chat tokens-per-minute setting), else the largest ceiling any caller sets for it. So
// where no quota is set, the caller with the largest ceiling can hold back every other caller of
// its deployment; a quota above each caller's ceiling leaves each of them a part. An external
// reservation is then subtracted only from its full deployment key. Each limiter holds a
// minute's effective tokens as its burst. Calls reserve estimates before they are made (Charge);
// callers that settle actual usage charge any excess as debt (Caller.Owe).
package modelpace

import (
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ErrPastDeadline is a call the pacer cannot serve inside the time its context has left, or
// ever: a call that costs more than a minute's whole quota. It wraps context.DeadlineExceeded,
// because that is what it is to the caller - its deadline reached with no call made.
var ErrPastDeadline = fmt.Errorf("modelpace: the quota cannot pace this call inside the time left: %w", context.DeadlineExceeded)

// CharsPerToken is how many characters a token is taken to hold when a call is charged before it
// is made (Charge): a rough estimate for English prose, which pacing a shared quota needs.
const CharsPerToken = 4

// Charge is what a call is charged before it is made: its prompt's estimated tokens, promptRunes
// characters at CharsPerToken, and replyBound, the most tokens its reply may hold, whole, since
// the reply's length is not known before it comes. Every caller charges its calls so (WaitFor),
// the answerer (package going) reserving its prompt alone and settling actual usage later, and the
// boot (cmd/dispatch) refuses with it a quota that no call of a model group, or of the answerer,
// could fit.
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
	// ExternalReservations leaves these tokens a minute to another process, keyed by the full
	// deployment, after choosing its quota. A positive quota always leaves at least one token
	// for this process; a deployment with no quota remains unlimited.
	ExternalReservations map[Deployment]int
	// Now replaces time.Now.
	Now func() time.Time
	// Sleep waits d, or until ctx is done, which it answers with ctx's error; nil waits on a
	// timer. A test replaces it, with Now, to drive the pacer on a clock of its own.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Pacer holds the process's limiter of each deployment its callers joined. Build one at boot
// and hand it to every caller of a model, so callers of one deployment share its limiter.
type Pacer struct {
	quotas               map[string]int
	now                  func() time.Time
	externalReservations map[Deployment]int
	sleep                func(context.Context, time.Duration) error

	mu          sync.Mutex
	deployments map[Deployment]*deployment
}

// deployment is one deployment's limiter and the settings its rate is chosen from.
type deployment struct {
	limiter *rate.Limiter
	// quota is Config.Quotas' value for the deployment, 0 where it names none.
	quota int
	// stated is the largest quota a caller's setting states for it (Share.StatesQuota).
	stated int
	// ceiling is the largest ceiling any caller of it sets.
	ceiling int
	// reserved is the tokens a minute excluded from this exact key by Config.ExternalReservations.
	reserved int
}

// tokensPerMinute is the deployment's rate, 0 where nothing sets one.
func (d *deployment) tokensPerMinute() int {
	tokens := cmp.Or(d.quota, d.stated, d.ceiling)
	if tokens <= 0 {
		return 0
	}
	return max(tokens-d.reserved, 1)
}

// New builds a Pacer that holds no deployment yet.
func New(cfg Config) *Pacer {
	p := &Pacer{
		quotas: cfg.Quotas, externalReservations: cfg.ExternalReservations,
		now: cfg.Now, sleep: cfg.Sleep, deployments: map[Deployment]*deployment{},
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.sleep == nil {
		p.sleep = sleep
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
	// StatesQuota says TokensPerMinute is the deployment's quota too, as either answerer
	// form's chat tokens-per-minute setting is: the deployment's rate where Config.Quotas
	// names none for it, before its external reservation is subtracted.
	StatesQuota bool
}

// Caller is one caller's share of a deployment: the deployment's limiter, which it shares, and
// its own ceiling's.
type Caller struct {
	pacer      *Pacer
	deployment *rate.Limiter
	// ceiling is nil where the caller sets no ceiling of its own.
	ceiling *rate.Limiter
}

// Join adds a caller to its deployment's limiter, creating the limiter for the deployment's first
// caller, and returns the caller's share. A caller that raises the deployment's rate (a larger
// ceiling where nothing else sets the rate) raises it for every caller of the deployment.
func (p *Pacer) Join(share Share) *Caller {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.deployments[share.Deployment]
	if d == nil {
		d = &deployment{quota: p.quotas[share.Deployment.Name], reserved: max(p.externalReservations[share.Deployment], 0)}
		p.deployments[share.Deployment] = d
	}
	before := d.tokensPerMinute()
	d.ceiling = max(d.ceiling, share.TokensPerMinute)
	if share.StatesQuota {
		d.stated = max(d.stated, share.TokensPerMinute)
	}
	switch tokens := d.tokensPerMinute(); {
	case d.limiter == nil:
		d.limiter = newLimiter(tokens)
	case tokens != before:
		now := p.now()
		d.limiter.SetBurstAt(now, tokens)
		d.limiter.SetLimitAt(now, limit(tokens))
	}
	caller := &Caller{pacer: p, deployment: d.limiter}
	if share.TokensPerMinute > 0 {
		caller.ceiling = newLimiter(share.TokensPerMinute)
	}
	return caller
}

// Wait charges tokens to the caller's share, the deployment's limiter and its own ceiling at once,
// and waits until both serve the call. A call neither could ever serve, or one they cannot serve
// inside the time ctx has left, is refused with ErrPastDeadline rather than waited on, since
// waiting would spend the caller's whole window to make no call; a ctx that ends during the wait
// ends it with ctx's error. A refused or abandoned call gives its tokens back.
func (c *Caller) Wait(ctx context.Context, tokens int) error {
	_, err := c.WaitHeld(ctx, tokens)
	return err
}

// WaitHeld is Wait and the time it held the call, using the pacer's clock. A nil Caller holds
// nothing, as a caller configured without pacing does.
func (c *Caller) WaitHeld(ctx context.Context, tokens int) (time.Duration, error) {
	if c == nil {
		return 0, nil
	}
	now := c.pacer.now()
	reservations := [2]*rate.Reservation{c.deployment.ReserveN(now, tokens)}
	n := 1
	if c.ceiling != nil {
		reservations[n] = c.ceiling.ReserveN(now, tokens)
		n++
	}
	giveBack := func() {
		at := c.pacer.now()
		for _, reservation := range reservations[:n] {
			reservation.CancelAt(at)
		}
	}
	var delay time.Duration
	for _, reservation := range reservations[:n] {
		if !reservation.OK() {
			giveBack()
			return 0, ErrPastDeadline
		}
		delay = max(delay, reservation.DelayFrom(now))
	}
	if delay <= 0 {
		return 0, nil
	}
	if deadline, ok := ctx.Deadline(); ok && now.Add(delay).After(deadline) {
		giveBack()
		return 0, ErrPastDeadline
	}
	if err := c.pacer.sleep(ctx, delay); err != nil {
		giveBack()
		return c.pacer.now().Sub(now), err
	}
	return c.pacer.now().Sub(now), nil
}

// Owe charges actual usage past a call's reservations to both the shared deployment and this
// caller's ceiling. The next calls wait out that debt. Nonpositive debt and a nil Caller do
// nothing; usage below an estimate does not refund it.
func (c *Caller) Owe(tokens int) {
	if c == nil || tokens <= 0 {
		return
	}
	now := c.pacer.now()
	owe := func(limiter *rate.Limiter) {
		if limiter == nil || limiter.Limit() == rate.Inf {
			return
		}
		for left, burst := tokens, limiter.Burst(); left > 0; left -= burst {
			limiter.ReserveN(now, min(left, burst))
		}
	}
	owe(c.deployment)
	owe(c.ceiling)
}

// PerMinute is this caller's effective tokens a minute, the smaller of its deployment's rate
// and its own ceiling; zero means unlimited, including a nil Caller.
func (c *Caller) PerMinute() int {
	if c == nil {
		return 0
	}
	tokens := 0
	if c.deployment.Limit() != rate.Inf {
		tokens = c.deployment.Burst()
	}
	if c.ceiling != nil && (tokens == 0 || c.ceiling.Burst() < tokens) {
		tokens = c.ceiling.Burst()
	}
	return tokens
}

// WaitFor is Wait charged with Charge(promptRunes, replyBound): a call of promptRunes characters
// of prompt whose reply may hold replyBound tokens.
func (c *Caller) WaitFor(ctx context.Context, promptRunes, replyBound int) error {
	return c.Wait(ctx, Charge(promptRunes, replyBound))
}

// newLimiter is a limiter of tokensPerMinute holding a minute's tokens, or one that serves every
// call at once where nothing sets a rate.
func newLimiter(tokensPerMinute int) *rate.Limiter {
	return rate.NewLimiter(limit(tokensPerMinute), tokensPerMinute)
}

// limit is tokensPerMinute as a rate.Limit, rate.Inf where it is no rate.
func limit(tokensPerMinute int) rate.Limit {
	if tokensPerMinute <= 0 {
		return rate.Inf
	}
	return rate.Limit(float64(tokensPerMinute) / 60)
}

// sleep waits d on a timer, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
