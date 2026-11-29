// Package duty holds the shapes Dispatch's background loops run in, and the lease that keeps two
// processes from doing one loop's work twice. RunJittered is the timer loop, for work that has no
// change to wake on - the GitHub-App importers (architecture.Run, delivery.Reconcile.Run), since
// GitHub has no feed of what they would miss: a jittered start and a jittered wait after every pass,
// so a restart does not stampede GitHub and two processes' ticks do not fall into step, and an idle
// check so a caller with no App credentials configured skips the loop entirely rather than tick
// forever doing nothing. RunLeased is the loop of every other leased maintenance loop of a fixed
// cadence, and RunLeasedAfterEachPass the loop of those paced by their own passes. RunWoken is the
// change-driven loop, for work a Postgres notification can announce: one pass at start, then a pass
// only when woken or when the last pass asked for one, so an idle database costs it nothing.
// Exclusive is the lease and period gate a pass of any of them may run through.
package duty

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// jitterN draws a duration in [0, n), and zero for an n of zero or less. Every jittered wait in this
// package draws from it, and it is a variable only so a test can fix the draw.
var jitterN = func(n time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	// #nosec G404 — jitter, not a secret.
	return rand.N(n)
}

// Jittered is d plus up to a tenth of d again, drawn afresh each call, so the waits of processes
// that booted together drift apart. The jitter only ever adds, so a jittered wait is never shorter
// than the d it was asked for. RunWoken relies on that: a leased loop whose attempt did not run
// waits Jittered(MinGap) before it tries again, so no retry comes sooner than its least gap. A loop
// that must pass again within its interval waits JitteredWithin instead.
func Jittered(d time.Duration) time.Duration {
	return d + jitterN(d/10)
}

// JitteredWithin is d less up to a tenth of d, drawn afresh each call: a wait in (d - d/10, d], so
// a loop that waits it after each pass passes again within d of the pass before, and the waits of
// processes that booted together drift apart. For a d under 10ns a tenth of it is zero, and the
// wait is d.
func JitteredWithin(d time.Duration) time.Duration {
	return d - jitterN(d/10)
}

// LeasePeriod is the period a leased loop paced by JitteredWithin(d) hands Exclusive: d less a
// tenth of it. Every wait JitteredWithin(d) leaves is longer than it (for a d under 10ns both are
// d), and two due times at least one period apart always fall in two of Exclusive's epoch-aligned
// buckets, so no tick of a lone loop is refused by the period its own previous pass served.
func LeasePeriod(d time.Duration) time.Duration {
	return d - d/10
}

// RunJittered calls pass about every interval until ctx is cancelled, starting after a jittered
// delay in [0, interval) so a restart does not stampede whatever pass calls. Each wait after a
// pass is the interval less up to a tenth of it (JitteredWithin), drawn afresh each time, so two
// processes that booted with nearby phases drift apart rather than ticking in step for the life of
// both, and no wait is longer than the interval: a gap between passes is more than 0.9 of an
// interval and at most one, plus the pass's own run time. idle is checked once, before the first
// tick: when it returns true the loop never starts (the caller is expected to have logged why
// inside idle itself).
//
// pass receives the moment its tick was due, the time its timer delivered, which is what a leased
// pass hands Exclusive. Each timer is armed once the pass before it has returned and waits longer
// than LeasePeriod(interval), so a caller that leases its pass hands Exclusive that period, and not
// the interval: two due times are then more than one period apart, and a lone loop's tick is never
// refused by the period its own previous pass recorded, however late either one's lease came. With
// the interval as the period, a tick that came less than an interval after the one before would be
// refused whenever both fell in one bucket, and the next pass would come almost two intervals after
// the last.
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

// FirstTick is when RunLeased makes a loop's first tick.
type FirstTick int

const (
	// TickAtStart makes the first tick the moment the loop starts.
	TickAtStart FirstTick = iota
	// TickAfterInterval makes the first tick one interval after the loop starts.
	TickAfterInterval
)

// RunLeased runs pass under the lease named name, once per tick, until ctx ends: each tick is one
// Exclusive call, so pass runs only when this process takes the lease and no process has already
// served the tick's period, which is always interval. first says whether the first tick is at
// start or one interval after.
//
// The ticks are a clock.Ticker's on the real clock (RunLeasedOn takes another), whose doc gives
// the grid, the moment each tick hands and what a pass that overruns the interval gets.
// TickAtStart makes one tick at the moment the loop starts, with that moment, and
// TickAfterInterval makes the first one interval after it; the ticks after either fall on the
// grid one interval apart from the start. A tick's due time, the moment it hands Exclusive, is the
// moment it fired, read on the wall clock as it fired, and not a moment worked out from a reading
// taken at start, so a step of the wall clock while the loop runs moves the due times after it
// with it; it does not move the grid, which the real clock's monotonic readings keep. The grid's
// ticks are one interval apart while each pass takes less than the interval, so a lone loop's due
// times fall in consecutive periods on this process's clock (periodBoundary) and no period is
// lost. A tick armed one interval after the pass before it returned would be due one interval
// plus that pass's time after it, and as those delays add up its due times would drift across the
// period boundaries and jump over a period no pass serves. A pass that overruns the interval gets
// what a time.Ticker gives a slow receiver (Go's runtime, time.go): the first tick it overran
// comes at once, with the moment it was due, and only the ticks after it are dropped, so due times
// stay whole intervals apart and overrun ticks are not run late one after another. Each next tick
// is armed once the tick's Exclusive call has returned, so a test that sees it armed on a
// clocktest.Fake knows that call has given the lease back.
//
// ctx ending returns at once from a wait, and from a tick once its pass returns. Exclusive's lines
// go to the default logger as it is when each is written; RunLeasedTo sends them elsewhere.
func RunLeased(ctx context.Context, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	RunLeasedTo(ctx, nil, leases, name, interval, first, pass)
}

// RunLeasedTo is RunLeased with every line of its Exclusive calls - a skip, a pass that ran or was
// cut short, a failure to take, read, record or give back the lease - going to logger. A nil
// logger is the default logger as it is when the line is written (logTo).
func RunLeasedTo(ctx context.Context, logger *slog.Logger, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	RunLeasedOn(ctx, clock.Real(), logger, leases, name, interval, first, pass)
}

// RunLeasedOn is RunLeasedTo with its ticks on c: clock.Real from RunLeased and RunLeasedTo, and
// a test's clocktest.Fake, which brings each tick only when the test moves the fake to it.
func RunLeasedOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, interval time.Duration, first FirstTick, pass func(context.Context)) {
	runLeased(ctx, c, leases, name, interval, first, exclusiveTo(logger), pass)
}

// exclusiveTo is Exclusive with its lines going to logger, whatever logger its caller hands it:
// runLeased hands its gate none, so a test of the schedule needs no logger, and RunLeasedOn's
// logger reaches Exclusive through the gate instead.
func exclusiveTo(logger *slog.Logger) ExclusiveFunc {
	return func(ctx context.Context, _ *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
		return Exclusive(ctx, logger, leases, name, due, period, pass)
	}
}

// runLeased is RunLeasedOn with the gate handed in (ExclusiveFunc), so the schedule above - the
// tick at start, the ticker's ticks after it, and the period each one is due in - can be tested
// on a fake clock against a gate of the test's own, with no Postgres a synctest bubble would
// have to wait on (ExclusiveFunc; redeliver.Sweeper.run is the same seam).
func runLeased(ctx context.Context, c clock.Clock, leases Leases, name string, interval time.Duration, first FirstTick, exclusive ExclusiveFunc, pass func(context.Context)) {
	ticks := clock.NewTicker(c, interval, first == TickAtStart)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case fired := <-ticks.C():
			ticks.Took()
			exclusive(ctx, nil, leases, name, fired, interval, pass)
			ticks.Next()
		}
	}
}

// RunLeasedAfterEachPass runs pass under the lease named name as RunLeased does, one Exclusive
// call per tick until ctx ends, for a loop paced by its own passes: its first tick is at start,
// and each next tick comes the wait its pass returned after that pass returned, not after the tick
// before it was due. pass is given the period of its tick, the span Exclusive gave it, and returns
// that wait, which must be positive: the interval, or a wait of its own for a loop that speeds up
// while work remains, as the block-index reconciliation steps two seconds after a full batch. A
// tick whose pass did not run waits interval, and a pass that shutdown cut short still returns its
// wait, which goes unused.
//
// The period of a tick, the span Exclusive gives it, is the wait before it - interval for the
// first - and its due time is the moment its timer fired, a timer armed once the tick before it
// has returned. So two consecutive ticks are due at least the later one's period apart, plus the
// earlier tick's own time (its lease and its pass), and a lone loop's ticks always fall in
// different periods on this process's clock (periodBoundary): no tick of a lone loop is refused
// by its own previous pass. The cadence is therefore each wait plus each pass's time: a slow pass
// delays the next tick by its own length, and a step is never cut short by the pass before it.
//
// ctx ending returns at once from a wait, and from a tick once its pass returns. Exclusive's lines
// go to the default logger as it is when each is written; RunLeasedAfterEachPassTo sends them
// elsewhere.
func RunLeasedAfterEachPass(ctx context.Context, leases Leases, name string, interval time.Duration, pass func(context.Context, time.Duration) time.Duration) {
	RunLeasedAfterEachPassTo(ctx, nil, leases, name, interval, pass)
}

// RunLeasedAfterEachPassTo is RunLeasedAfterEachPass with every line of its Exclusive calls going
// to logger. A nil logger is the default logger as it is when the line is written (logTo).
func RunLeasedAfterEachPassTo(ctx context.Context, logger *slog.Logger, leases Leases, name string, interval time.Duration, pass func(context.Context, time.Duration) time.Duration) {
	period := interval
	due := time.Now()
	for {
		wait := interval
		Exclusive(ctx, logger, leases, name, due, period, func(ctx context.Context) {
			wait = pass(ctx, period)
		})
		period = wait
		select {
		case <-ctx.Done():
			return
		case due = <-time.After(wait):
		}
	}
}
