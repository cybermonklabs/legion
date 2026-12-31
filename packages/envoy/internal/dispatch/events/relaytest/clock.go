// Package relaytest holds what the tests of events.EventStreamRelay and of the servers that run one
// share. It imports nothing of events, whose own tests import it.
package relaytest

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Clock is a clocktest.Fake for a relay and its listener that knows which of its deadlines are the
// listener's statements, which the listener's wait for a notification and which the relay's own.
type Clock struct {
	*clocktest.Fake

	mu                    sync.Mutex
	statements, idle, own map[time.Time]int
	generation            uint64
}

// NewClock answers a Clock that stands at the present.
func NewClock() *Clock {
	return &Clock{
		Fake:       clocktest.New(time.Now()),
		statements: map[time.Time]int{},
		idle:       map[time.Time]int{},
		own:        map[time.Time]int{},
	}
}

// WithTimeout is the fake's, at the moment d after the present the call reads, counted from before
// the deadline is armed until the context's cancel returns. A call from internal/pglisten is the
// listener's: a statement when d is its ping timeout (pglisten.DefaultPingTimeout, which the
// relay's listener runs), and its wait for a notification otherwise. A call from anywhere else is
// a wait of the relay's own, which the relay's code arms none of today: a context it came to arm
// is held as its sleeps are (OwnArmed), and is never taken for the listener's.
// The caller is read from the stack (runtime.Caller), since the span alone cannot tell a wait of
// the relay's from the listener's wait for a notification, whose span is whatever its idle period
// has left.
func (c *Clock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	at := c.Now().Add(d)
	waits := c.own
	if _, file, _, ok := runtime.Caller(1); ok && strings.Contains(file, "/internal/pglisten/") {
		waits = c.idle
		if d == pglisten.DefaultPingTimeout {
			waits = c.statements
		}
	}
	release := c.hold(waits, at)
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	var once sync.Once
	return waitCtx, func() {
		cancel()
		once.Do(release)
	}
}

// Sleep is the fake's, recorded as a wait of the relay's own from before its deadline is armed
// until it returns: on this clock only the relay's run sleeps, for its coalescing window or its
// read's retry.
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

// InFlight counts the statements of the listener in flight. No move of the clock may pass one: it
// would time the statement out.
func (c *Clock) InFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, count := range c.statements {
		n += count
	}
	return n
}

// StepOwn moves the clock to the relay's next sleep, where one is armed and no statement of the
// listener is in flight.
func (c *Clock) StepOwn() {
	if c.InFlight() > 0 {
		return
	}
	now := c.Now()
	c.mu.Lock()
	var next time.Time
	for at := range c.own {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	c.mu.Unlock()
	if next.IsZero() || !slices.ContainsFunc(c.Armed(), next.Equal) {
		return
	}
	c.Set(next)
}

// AwaitNoStatement waits until no statement of the listener is in flight.
func (c *Clock) AwaitNoStatement(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, "no statement of the relay's listener in flight before the relay's clock moves to "+what, func() (int, bool) {
		n := c.InFlight()
		return n, n == 0
	})
}

// MoveTo moves the clock to at once it is armed there and no statement of the listener is in flight.
func (c *Clock) MoveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.AwaitNoStatement(t, what)
	c.AwaitArmedAt(t, what, at)
	c.Set(at)
}

// AwaitOneTimer answers the one timer armed beside the listener's contexts and the relay's sleeps.
func (c *Clock) AwaitOneTimer(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what+" (the one timer armed beside the listener's contexts and the relay's sleeps, none of the listener's statements in flight; the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		if c.InFlight() > 0 {
			return c.Armed(), false
		}
		armed := c.Armed()
		c.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{c.statements, c.idle, c.own} {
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

// OwnArmed answers each deadline armed beside the listener's contexts.
func (c *Clock) OwnArmed(t *testing.T, what string) []time.Time {
	t.Helper()
	return testwait.Until(t, what+": the deadlines armed beside its listener's contexts, none of the listener's statements in flight (the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		if c.InFlight() > 0 {
			return c.Armed(), false
		}
		armed := c.Armed()
		c.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{c.statements, c.idle} {
			for at, n := range waits {
				held[at] += n
			}
		}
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
