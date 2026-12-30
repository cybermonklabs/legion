package duty

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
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

func RunLeasedAfterEachPass(ctx context.Context, leases Leases, name string, interval time.Duration, pass func(context.Context, time.Duration) time.Duration) {
	RunLeasedAfterEachPassOn(ctx, clock.Real(), nil, leases, name, interval, pass)
}

func RunLeasedAfterEachPassTo(ctx context.Context, logger *slog.Logger, leases Leases, name string, interval time.Duration, pass func(context.Context, time.Duration) time.Duration) {
	RunLeasedAfterEachPassOn(ctx, clock.Real(), logger, leases, name, interval, pass)
}

func RunLeasedAfterEachPassOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, interval time.Duration, pass func(context.Context, time.Duration) time.Duration) {
	RunLeasedPassesAfterEachOn(ctx, c, logger, leases, interval, LeasedPass{Lease: name, Pass: pass})
}

// LeasedPass is one pass of a RunLeasedPassesAfterEachOn loop: the lease it runs under, and the pass,
// which answers the wait before its own next tick, as RunLeasedAfterEachPass's pass does.
type LeasedPass struct {
	Lease string
	Pass  func(ctx context.Context, period time.Duration) time.Duration
}

func RunLeasedPassesAfterEachTo(ctx context.Context, logger *slog.Logger, leases Leases, interval time.Duration, passes ...LeasedPass) {
	RunLeasedPassesAfterEachOn(ctx, clock.Real(), logger, leases, interval, passes...)
}

// RunLeasedPassesAfterEachOn ticks each of passes as RunLeasedAfterEachPassOn ticks its one, under
// the pass's own lease and at the wait the pass's own last tick asked for, so a lease another
// process holds, or a period it served, holds back that pass alone. The passes take turns on the
// caller's goroutine, so the loop holds one lease connection at a time: the one its caller
// reserved.
func RunLeasedPassesAfterEachOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, interval time.Duration, passes ...LeasedPass) {
	c = orReal(c)
	woke := c.Now()
	periods := make([]time.Duration, len(passes))
	dues := make([]time.Time, len(passes))
	for index := range passes {
		periods[index], dues[index] = interval, woke
	}
	var timer clock.Timer
	for ctx.Err() == nil {
		for index, leased := range passes {
			if dues[index].After(woke) {
				continue
			}
			wait := interval
			Exclusive(ctx, logger, leases, leased.Lease, woke, periods[index], func(ctx context.Context) {
				wait = leased.Pass(ctx, periods[index])
			})
			if ctx.Err() != nil {
				return
			}
			periods[index], dues[index] = wait, c.Now().Add(wait)
		}
		next := slices.MinFunc(dues, time.Time.Compare)
		if timer == nil {
			timer = c.NewTimerAt(next)
		} else {
			timer.ResetAt(next)
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case woke = <-timer.C():
		}
	}
}
