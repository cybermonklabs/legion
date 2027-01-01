// Package relaytest holds what the tests of events.EventStreamRelay and of the servers that run one
// share. It imports nothing of events, whose own tests import it.
package relaytest

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Clock is a clocktest.Fake for a relay that knows which of its deadlines bound a read of the relay's
// and which are the relay's own waits.
type Clock struct {
	*clocktest.Fake

	mu         sync.Mutex
	reads, own map[time.Time]int
	generation uint64
}

// NewClock answers a Clock that stands at the present.
func NewClock() *Clock {
	return &Clock{Fake: clocktest.New(time.Now()), reads: map[time.Time]int{}, own: map[time.Time]int{}}
}

// WithTimeout is the fake's, at the moment d after the present the call reads, counted from before
// the deadline is armed until the context's cancel returns. It bounds a read of the relay's, which
// StepOwn never reaches: a test that wants it to run out moves the fake itself.
func (c *Clock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	at := c.Now().Add(d)
	release := c.hold(c.reads, at)
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	var once sync.Once
	return waitCtx, func() {
		cancel()
		once.Do(release)
	}
}

// Sleep is the fake's, recorded as a wait of the relay's own from before its deadline is armed
// until it returns: on this clock only the relay sleeps, for its coalescing window or before it tries
// a read again.
func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.Now().Add(d)
	defer c.hold(c.own, at)()
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	defer cancel()
	<-waitCtx.Done()
	return ctx.Err()
}

func (c *Clock) hold(waits map[time.Time]int, at time.Time) func() {
	c.mu.Lock()
	waits[at]++
	c.generation++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if waits[at]--; waits[at] == 0 {
			delete(waits, at)
		}
		c.generation++
	}
}

// StepOwn moves the clock to the relay's next sleep, where one is armed and no bound of a read of the
// relay's in flight stands at or before it.
func (c *Clock) StepOwn() {
	now := c.Now()
	c.mu.Lock()
	var next time.Time
	for at := range c.own {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	for at := range c.reads {
		if !at.After(next) {
			next = time.Time{}
		}
	}
	c.mu.Unlock()
	if next.IsZero() || !slices.ContainsFunc(c.Armed(), next.Equal) {
		return
	}
	c.Set(next)
}

// MoveTo moves the clock to at once it is armed there.
func (c *Clock) MoveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.AwaitArmedAt(t, what, at)
	c.Set(at)
}

// AwaitOneTimer answers the one timer armed beside the bounds of the relay's reads and its sleeps.
func (c *Clock) AwaitOneTimer(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what+" (the one timer armed beside the bounds of the relay's reads and its sleeps; the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		armed := c.Armed()
		c.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{c.reads, c.own} {
			for at, n := range waits {
				held[at] += n
			}
		}
		moved := c.generation != generation
		c.mu.Unlock()
		if moved {
			return armed, false
		}
		timers := slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool {
			if held[at] > 0 {
				held[at]--
				return true
			}
			return false
		})
		if len(timers) != 1 {
			return armed, false
		}
		return timers, true
	})[0]
}

// OwnArmed answers each deadline armed beside the bounds of the relay's reads.
func (c *Clock) OwnArmed(t *testing.T, what string) []time.Time {
	t.Helper()
	return testwait.Until(t, what+": the deadlines armed beside the bounds of its reads (the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		armed := c.Armed()
		c.mu.Lock()
		held := maps.Clone(c.reads)
		moved := c.generation != generation
		c.mu.Unlock()
		if moved {
			return armed, false
		}
		return slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool {
			if held[at] > 0 {
				held[at]--
				return true
			}
			return false
		}), true
	})
}
