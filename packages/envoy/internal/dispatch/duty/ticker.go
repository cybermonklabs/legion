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
	RunLeasedPassesAfterEachOn(ctx, c, logger, leases, interval, LeasedPass{Lease: name, Pass: pass, Between: between})
}

// LeasedPass is one pass of a RunLeasedPassesAfterEach loop: the lease it runs under, the pass,
// which answers the wait before its own next tick, as RunLeasedAfterEachPass's pass does, and what
// the loop does under the same lease when it is woken between two ticks. At most one pass of a loop
// has a Between.Wake.
type LeasedPass struct {
	Lease   string
	Pass    func(ctx context.Context, period time.Duration) time.Duration
	Between BetweenTicks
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
	var woken LeasedPass
	for index, leased := range passes {
		periods[index], dues[index] = interval, woke
		if leased.Between.Wake != nil {
			woken = leased
		}
	}
	var timer, retry clock.Timer
	var again <-chan time.Time
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	wokenPass := func() {
		left := true
		Exclusive(ctx, logger, leases, woken.Lease, time.Time{}, 0, func(ctx context.Context) { left = woken.Between.Pass(ctx) })
		again = nil
		if !left {
			return
		}
		if retry == nil {
			retry = c.NewTimer(Jittered(woken.Between.Retry))
		} else {
			retry.Reset(Jittered(woken.Between.Retry))
		}
		again = retry.C()
	}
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
		for ticked := false; !ticked; {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case woke = <-timer.C():
				ticked = true
			case <-woken.Between.Wake:
				wokenPass()
			case <-again:
				wokenPass()
			}
		}
	}
}
