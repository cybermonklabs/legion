package testwait

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type waitsClock interface {
	Now() time.Time
	Timer(at time.Time) (<-chan time.Time, func() bool)
}

type clockBox struct{ waitsClock }

var clock atomic.Pointer[clockBox]

func init() { clock.Store(&clockBox{wallClock{}}) }

func currentClock() waitsClock { return clock.Load().waitsClock }

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func (wallClock) Timer(at time.Time) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(time.Until(at))
	return timer.C, timer.Stop
}

// Now is the time on the clock the waits of this binary read: the wall clock's, or, in a child that
// took SetUpDone, its step clock's, which stands at the waits' give-up and moves only at the
// child's own steps. A fixture that keeps a span or a deadline of its own reads its start here
// (Within).
func Now() time.Time { return currentClock().Now() }

// Stepped reports whether the waits of this binary read a step clock (SetUpDone), on which nothing
// the machine does moves the time. A fixture whose span another library keeps for it on the wall
// clock, such as nats.go's bound on a request, keeps that span on the waits' clock instead
// (Within) while they read one.
func Stepped() bool {
	_, stepped := currentClock().(*stepClock)
	return stepped
}

// Within waits for one receive from ch for d on the clock the waits read, and returns what it
// received and whether a value came. It is no wait of a test's own, which takes no span (Receive):
// it is for a span a fixture keeps of its own, a hang guard on a call or a stand-in's latency, so
// that on a child's step clock (SetUpDone) the span passes on that clock, in its moment's order
// among the timers armed there, as on the wall clock it passes on the wall clock's. A span that
// would end past the test binary's deadline on a step clock ends the binary there, as go test's
// alarm would.
func Within[T any](ch <-chan T, d time.Duration) (T, bool) {
	waits := currentClock()
	expired, stop := waits.Timer(waits.Now().Add(d))
	defer stop()
	return received(ch, expired)
}

// Pause holds its caller for d on the clock the waits read (Within): the latency of a stand-in that
// answers late on purpose.
func Pause(d time.Duration) { Within[struct{}](nil, d) }

type stepClock struct {
	mu       sync.Mutex
	now      time.Time
	deadline time.Time
	timers   []*stepTimer
}

type stepTimer struct {
	at      time.Time
	fired   chan time.Time
	sent    bool
	stopped bool
	quit    chan struct{}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Timer(at time.Time) (<-chan time.Time, func() bool) {
	timer := &stepTimer{at: at, fired: make(chan time.Time, 1), quit: make(chan struct{})}
	c.mu.Lock()
	c.timers = append(c.timers, timer)
	c.mu.Unlock()
	go c.fireOnceWaited(timer)
	return timer.fired, func() bool {
		c.mu.Lock()
		timer.stopped = true
		c.mu.Unlock()
		close(timer.quit)
		return false
	}
}

func (c *stepClock) fireOnceWaited(timer *stepTimer) {
	for {
		select {
		case <-timer.quit:
			return
		default:
		}
		if blockedInAWait() {
			c.mu.Lock()
			switch {
			case timer.stopped:
				c.mu.Unlock()
				return
			case c.earlierThan(timer):
				c.mu.Unlock()
			case timer.at.After(c.deadline):
				c.mu.Unlock()
				alarm(c.deadline, timer.at)
			default:
				if timer.at.After(c.now) {
					c.now = timer.at
				}
				timer.sent = true
				c.mu.Unlock()
				timer.fired <- timer.at
				return
			}
		}
		time.Sleep(pace)
	}
}

func (c *stepClock) earlierThan(timer *stepTimer) bool {
	for _, other := range c.timers {
		if other != timer && !other.sent && !other.stopped && other.at.Before(timer.at) {
			return true
		}
	}
	return false
}

func alarm(deadline, at time.Time) {
	panic(fmt.Sprintf("test timed out: the step clock came to the test binary's deadline, %s, before a timer due at %s (%s past it)",
		deadline.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), at.Sub(deadline)))
}

func useStepClock(t testing.TB, now, deadline time.Time) {
	clock.Store(&clockBox{&stepClock{now: now, deadline: deadline}})
	t.Cleanup(func() { clock.Store(&clockBox{wallClock{}}) })
}

var waitFrame = packagePrefix + "received["

func blockedInAWait() bool {
	buffer := make([]byte, 1<<20)
	for {
		if n := runtime.Stack(buffer, true); n < len(buffer) {
			buffer = buffer[:n]
			break
		}
		buffer = make([]byte, 2*len(buffer))
	}
	for _, stack := range strings.Split(string(buffer), "\n\n") {
		header, frames, _ := strings.Cut(stack, "\n")
		if strings.Contains(header, " [select") && strings.Contains(frames, waitFrame) {
			return true
		}
	}
	return false
}
