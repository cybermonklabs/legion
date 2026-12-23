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

func Now() time.Time { return currentClock().Now() }

func Stepped() bool {
	_, stepped := currentClock().(*stepClock)
	return stepped
}

func Within[T any](ch <-chan T, d time.Duration) (T, bool) {
	waits := currentClock()
	expired, stop := waits.Timer(waits.Now().Add(d))
	defer stop()
	return received(ch, expired)
}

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
