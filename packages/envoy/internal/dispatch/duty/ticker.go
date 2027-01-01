package duty

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

var jitterN = func(n time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	// #nosec G404 — jitter, not a secret.
	return rand.N(n)
}

func Jittered(d time.Duration) time.Duration {
	return d + jitterN(d/10)
}

func JitteredWithin(d time.Duration) time.Duration {
	return d - jitterN(d/10)
}

func LeasePeriod(d time.Duration) time.Duration {
	return d - d/10
}

func RunJittered(ctx context.Context, interval time.Duration, idle func() bool, pass func(ctx context.Context, due time.Time)) {
	if idle() {
		return
	}
	wait := jitterN(interval)
	for {
		timer := time.NewTimer(wait)
		var due time.Time
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case due = <-timer.C:
		}
		pass(ctx, due)
		wait = JitteredWithin(interval)
	}
}

type FirstTick int

const (
	TickAtStart FirstTick = iota
	TickAfterInterval
)

func RunLeased(ctx context.Context, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	RunLeasedOn(ctx, clock.Real(), nil, leases, name, interval, first, pass)
}

// RunLeasedFenced is RunLeased with each pass under ExclusiveFenced.
func RunLeasedFenced(ctx context.Context, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	runLeased(ctx, clock.Real(), nil, leases, name, interval, first, ExclusiveFenced, pass)
}

func RunLeasedTo(ctx context.Context, logger *slog.Logger, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	RunLeasedOn(ctx, clock.Real(), logger, leases, name, interval, first, pass)
}

func orReal(c clock.Clock) clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return c
}

func RunLeasedOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	c = orReal(c)
	runLeased(ctx, c, logger, leases, name, interval, first, Exclusive, pass)
}

func runLeased(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, interval time.Duration, first FirstTick, exclusive ExclusiveFunc, pass func(context.Context)) {
	ticks := clock.NewTicker(c, interval, first == TickAtStart)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case due := <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			exclusive(ctx, logger, leases, name, due, interval, pass)
			ticks.Next()
		}
	}
}

// BetweenTicks is what a loop does between two of its ticks when it is woken, under the lease of the
// ticks. Its passes take no part in the period that the ticks of all processes share.
type BetweenTicks struct {
	// Wake keeps one signal while a pass runs. Nil is a loop of ticks alone.
	Wake <-chan struct{}
	// Retry, plus up to a tenth, is the wait before the next attempt after one that left work.
	Retry time.Duration
	// Pass does what the wake is for and answers whether it left some of it. An attempt that did not
	// get the lease left all of it: the pass that holds the lease may have read before the wake.
	Pass func(context.Context) (left bool)
}

func RunLeasedAfterEachPassTo(ctx context.Context, logger *slog.Logger, leases Leases, name string, interval time.Duration, between BetweenTicks, pass func(context.Context, time.Duration) time.Duration) {
	RunLeasedAfterEachPassOn(ctx, clock.Real(), logger, leases, name, interval, between, pass)
}

func RunLeasedAfterEachPassOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, interval time.Duration, between BetweenTicks, pass func(context.Context, time.Duration) time.Duration) {
	c = orReal(c)
	period := interval
	due := c.Now()
	var timer, retry clock.Timer
	var again <-chan time.Time
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	wokenPass := func() {
		left := true
		Exclusive(ctx, logger, leases, name, time.Time{}, 0, func(ctx context.Context) { left = between.Pass(ctx) })
		again = nil
		if !left {
			return
		}
		if retry == nil {
			retry = c.NewTimer(Jittered(between.Retry))
		} else {
			retry.Reset(Jittered(between.Retry))
		}
		again = retry.C()
	}
	for ctx.Err() == nil {
		wait := interval
		Exclusive(ctx, logger, leases, name, due, period, func(ctx context.Context) {
			wait = pass(ctx, period)
		})
		period = wait
		if ctx.Err() != nil {
			return
		}
		if timer == nil {
			timer = c.NewTimer(wait)
		} else {
			timer.Reset(wait)
		}
		for ticked := false; !ticked; {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case due = <-timer.C():
				ticked = true
			case <-between.Wake:
				wokenPass()
			case <-again:
				wokenPass()
			}
		}
	}
}
