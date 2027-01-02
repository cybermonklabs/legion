package duty

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

// WokenLoop is one change-driven background loop: the work a timer loop would redo every period
// whether or not anything changed, run instead when something says it changed. RunWoken runs it.
type WokenLoop struct {
	Lease  string
	Leases Leases
	Logger *slog.Logger
	Wake   <-chan struct{}
	// MinGap is the least time from the start of one pass to the start of the next, whatever woke
	// it: wakes that arrive sooner collapse into the one pass at the end of the gap, so a loop under
	// load runs no more often than once per MinGap - the period of the timer it replaces - and an
	// idle one not at all. Zero holds no pass back: at most one pass runs and at most one is owed,
	// and the owed pass starts as soon as the running one ends.
	MinGap time.Duration
	Retry  time.Duration
	Clock  interface {
		Now() time.Time
		NewTimer(time.Duration) clock.Timer
	}
	Hooks   WokenHooks
	Waiting func(at time.Time, ok bool)
	Pass    func(context.Context) (next time.Time)
	Idle    func()
}

// RunWoken runs loop until ctx is cancelled: one pass at once, then a pass on each wake and at each
// due time a pass returned, never sooner than loop.MinGap after the start of the pass before it.
// Between those it holds no timer and makes no statement, so a loop with nothing to do costs
// nothing - the point of the shape, against RunJittered's pass every period whatever changed.
//
// The boot pass runs before the loop takes any wake, so a wake already waiting when RunWoken
// starts always earns one pass after the boot pass, at most one pass more, once, at boot. Taking
// that wake beside the boot pass's timer, which has already fired, would leave it to chance whether
// the boot pass served it or it earned a pass of its own.
//
// A leased loop runs each pass under Exclusive with no period and no due time (the zero time),
// which is mutual exclusion and nothing else: no period is read or recorded, so no tick can be
// judged into a period another pass served. The lease name passes through Exclusive like every
// other loop's. An attempt Exclusive reports did not run - the lease held elsewhere, or a failure
// to take it - is retried every loop.Retry until one runs: the other process's pass may have read
// before the change, and a failure must neither spin nor drop the wake. A pass shutdown cut short
// also reports it did not run, and the loop returns then rather than retrying.
func RunWoken(ctx context.Context, loop WokenLoop) {
	loop.run(ctx, Exclusive)
}

// RunWokenFenced is RunWoken with each pass of a leased loop under ExclusiveFenced.
func RunWokenFenced(ctx context.Context, loop WokenLoop) {
	loop.run(ctx, ExclusiveFenced)
}

// MergeWakes is the one wake a WokenLoop reads, signalled by any of wakes: a loop woken by more
// than one channel (legionfacts.Run). It keeps the shape a pglisten.Hub
// wake has: a buffer of one and a send that never blocks, so any number of changes collapse into
// one signal and a change that arrives while a pass runs earns a pass after it. A nil wake is left out,
// and only nil wakes answer nil, which is a loop that runs at start and at each due time alone.
// The goroutines that forward the wakes end when ctx is done.
func MergeWakes(ctx context.Context, wakes ...<-chan struct{}) <-chan struct{} {
	live := make([]<-chan struct{}, 0, len(wakes))
	for _, wake := range wakes {
		if wake != nil {
			live = append(live, wake)
		}
	}
	switch len(live) {
	case 0:
		return nil
	case 1:
		return live[0]
	}
	merged := make(chan struct{}, 1)
	for _, wake := range live {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-wake:
					select {
					case merged <- struct{}{}:
					default:
					}
				}
			}
		}()
	}
	return merged
}

// FlagOnWake is a wake signalled on each signal of wake, which sets every one of flags first, so
// the pass the signal earns knows it came, whatever other wake it shares that pass with
// (MergeWakes): the flags are stored before the signal is sent, so a pass that takes the signal
// reads them set. It keeps a wake's shape: a buffer of one and a send that never blocks. A nil wake
// answers nil. Its goroutine ends with ctx.
func FlagOnWake(ctx context.Context, wake <-chan struct{}, flags ...*atomic.Bool) <-chan struct{} {
	if wake == nil {
		return nil
	}
	flagged := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				for _, flag := range flags {
					flag.Store(true)
				}
				select {
				case flagged <- struct{}{}:
				default:
				}
			}
		}
	}()
	return flagged
}

func (l WokenLoop) run(ctx context.Context, exclusive ExclusiveFunc) {
	if l.Lease != "" && l.Retry <= 0 {
		panic("duty: a leased WokenLoop needs a positive Retry")
	}
	c := l.Clock
	if c == nil {
		c = clock.Real()
	}
	var (
		owed      = true
		due       time.Time
		notBefore time.Time
		timer     clock.Timer
		armed     time.Time
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	var wake <-chan struct{}
	for {
		var fire <-chan time.Time
		at, ok := nextAttempt(owed, due, notBefore)
		if ok {
			switch {
			case timer == nil:
				timer = c.NewTimer(at.Sub(c.Now()))
			case !at.Equal(armed):
				timer.Reset(at.Sub(c.Now()))
			}
			armed, fire = at, timer.C()
		} else {
			if !armed.IsZero() {
				timer.Stop()
				armed = time.Time{}
			}
			if l.Idle != nil {
				l.Idle()
			}
			l.Hooks.reportIdle()
		}
		if l.Waiting != nil {
			if !ok {
				select {
				case <-l.Wake:
					owed = true
					continue
				default:
				}
			}
			l.Waiting(at, ok)
		}
		woken := l.Hooks.reportWait(wake, at, ok)
		select {
		case <-ctx.Done():
			return
		case <-woken:
			owed = true
			continue
		case <-fire:
			armed = time.Time{}
		}
		wake = l.Wake
		if ctx.Err() != nil {
			return
		}
		started := c.Now()
		next, ran := l.attempt(ctx, exclusive)
		if ran {
			owed, due = false, next
			notBefore = started.Add(l.MinGap)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		owed = true
		notBefore = later(notBefore, c.Now().Add(Jittered(l.Retry)))
	}
}

func (l WokenLoop) attempt(ctx context.Context, exclusive ExclusiveFunc) (next time.Time, ran bool) {
	if l.Lease == "" {
		return l.Pass(ctx), true
	}
	ran = exclusive(ctx, l.Logger, l.Leases, l.Lease, time.Time{}, 0, func(ctx context.Context) {
		next = l.Pass(ctx)
	})
	return next, ran
}

func nextAttempt(owed bool, due, notBefore time.Time) (time.Time, bool) {
	switch {
	case owed:
		return notBefore, true
	case !due.IsZero():
		return later(due, notBefore), true
	}
	return time.Time{}, false
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Backoff is a retry's wait that begins at First and doubles each time it is taken, up to Max,
// until it is Reset: the retry of a pass that met something whose end no wake announces
// (legionfacts.Run's pass whose safe horizon held an event back),
// so a brief one is retried soon after it ends and a long one costs one retry per Max once the
// waits have grown to it. A new Backoff's first Next is First. It keeps the wait it last gave; the
// doubling is Dispatch's one (retry.Backoff), which reads a Max below First as First.
type Backoff struct {
	First, Max time.Duration
	wait       time.Duration
}

// Next is the wait before the next retry: First after a Reset, then twice the wait before it,
// never more than Max, or First when Max is below it.
func (b *Backoff) Next() time.Duration {
	b.wait = retry.Backoff{Base: b.First, Cap: b.Max}.Next(b.wait)
	return b.wait
}

// Reset begins the waits again at First.
func (b *Backoff) Reset() {
	b.wait = 0
}
