//go:build testhooks

package events

import (
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type horizonHooks struct {
	afterObservationBoundary func()
	afterObservationParked   func()
	afterObservationStarted  func()
	beforeOwnRunAwaited      func()
}

func (h *horizonHooks) afterObservationBoundaryForTest() {
	if h.afterObservationBoundary != nil {
		h.afterObservationBoundary()
	}
}

func (h *horizonHooks) afterObservationParkedForTest() {
	if h.afterObservationParked != nil {
		h.afterObservationParked()
	}
}

func (h *horizonHooks) afterObservationStartedForTest() {
	if h.afterObservationStarted != nil {
		h.afterObservationStarted()
	}
}

func (h *horizonHooks) beforeOwnRunAwaitedForTest() {
	if h.beforeOwnRunAwaited != nil {
		h.beforeOwnRunAwaited()
	}
}

func (b *Broker) SubscriberCount() int { return b.stream.SubscriberCount() }

// ClockForTest has the relay wait on c. Call it before the first Subscribe, as each hook below that
// replaces what the relay runs on.
func (r *EventStreamRelay) ClockForTest(c clock.Clock) { r.clock = c }

// WakesForTest runs wakes beside each generation, for as long as the generation runs. It is what
// calls Wake for a relay that no listener hub of a process wakes.
func (r *EventStreamRelay) WakesForTest(wakes func(ctx context.Context)) { r.hooks.wakes = wakes }

// AroundReadForTest runs around before each read of the log and what it returns, where not nil, once
// the read has ended, its retries included.
func (r *EventStreamRelay) AroundReadForTest(around func() (ended func())) {
	r.hooks.aroundRead = around
}

// AroundPageForTest runs before each page read, after any reset check, and its returned function
// runs after the page read.
func (r *EventStreamRelay) AroundPageForTest(around func() (ended func())) {
	r.hooks.aroundPage = around
}

// AfterReadForTest runs after once each read has ended, with the horizon and the gap it left.
func (r *EventStreamRelay) AfterReadForTest(after func(safe int64, gap Gap)) {
	r.hooks.afterRead = after
}

// WindowForTest is how long the relay coalesces wakes before it reads.
func (r *EventStreamRelay) WindowForTest() time.Duration { return r.window() }

// AwaitIdleForTest returns once every goroutine the relay has started has returned.
func (r *EventStreamRelay) AwaitIdleForTest() { r.running.Wait() }

// HoldForTest takes the relay's lock, so each Subscribe and Cancel waits until letGo.
func (r *EventStreamRelay) HoldForTest() (letGo func()) {
	r.mu.Lock()
	return sync.OnceFunc(r.mu.Unlock)
}

// EndHeldForTest ends the running generation of a relay HoldForTest holds, as a reset of the log
// does, and says whether one ran.
func (r *EventStreamRelay) EndHeldForTest() bool {
	if r.generation == nil {
		return false
	}
	r.endLocked(r.generation)
	return true
}

// RelayStateForTest is what the relay is doing: whether a start is under way and how many starts
// have read the log, whether a read ahead runs, whether a generation runs and, where one does, its
// subscribers and the last event it published.
type RelayStateForTest struct {
	Starting     bool
	StartsRead   int
	Running      bool
	Subscribers  int
	Published    int64
	ReadingAhead bool
}

// StateForTest reads the relay's state in one step.
func (r *EventStreamRelay) StateForTest() RelayStateForTest {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := RelayStateForTest{Starting: r.starting != nil, StartsRead: r.startsRead, ReadingAhead: r.readingAhead}
	if g := r.generation; g != nil {
		state.Running, state.Subscribers, state.Published = true, g.stream.SubscriberCount(), g.cursor
	}
	return state
}
