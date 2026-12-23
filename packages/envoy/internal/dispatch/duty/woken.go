package duty

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

type WokenLoop struct {
	Lease  string
	Leases Leases
	Logger *slog.Logger
	Wake   <-chan struct{}
	MinGap time.Duration
	Retry  time.Duration
	Clock  interface {
		Now() time.Time
		NewTimer(time.Duration) clock.Timer
	}
	Waiting func(at time.Time, ok bool)
	Pass    func(context.Context) (next time.Time)
	Idle    func()
}

func RunWoken(ctx context.Context, loop WokenLoop) {
	loop.run(ctx, Exclusive)
}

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
		select {
		case <-ctx.Done():
			return
		case <-wake:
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

type Backoff struct {
	First, Max time.Duration
	wait       time.Duration
}

func (b *Backoff) Next() time.Duration {
	b.wait = retry.Backoff{Base: b.First, Cap: b.Max}.Next(b.wait)
	return b.wait
}

func (b *Backoff) Reset() {
	b.wait = 0
}
