package events

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

type horizonFlight struct {
	shared                            connwait.Shared
	waiting                           int
	stopWaiting                       context.CancelFunc
	number                            uint64
	generation                        uint64
	done                              chan struct{}
	finished                          chan struct{}
	overdue                           chan struct{}
	err                               error
	abandoned, passedOver, stoodEnded bool
	sentAt                            time.Time
}

func (f *horizonFlight) isOverdue() bool {
	select {
	case <-f.overdue:
		return true
	default:
		return false
	}
}

func (h *Horizon) expire(flight *horizonFlight) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inFlight == flight {
		close(flight.overdue)
	}
}

func (h *Horizon) leave(flight *horizonFlight) {
	h.mu.Lock()
	defer h.mu.Unlock()
	flight.waiting--
	if flight.waiting == 0 {
		flight.stopWaiting()
	}
}

func (h *Horizon) observationBoundary() uint64 {
	h.mu.Lock()
	after := h.started
	h.mu.Unlock()
	h.afterObservationBoundaryForTest()
	return after
}

func (h *Horizon) observe(ctx context.Context, after uint64, own *ownRuns) (uint64, uint64, error) {
	var number, generation uint64
	var answered error
	for {
		h.mu.Lock()
		if ended := h.ended; ended != nil && ended.number > after {
			number, generation, answered = ended.number, ended.generation, ended.err
			h.mu.Unlock()
			break
		}
		flight := h.inFlight
		joined := flight != nil && !flight.isOverdue()
		var passedOver uint64
		var ranFor time.Duration
		var passLag []any
		if !joined {
			if err := ctx.Err(); err != nil {
				h.mu.Unlock()
				return 0, 0, err
			}
			if flight != nil {
				now := h.clock.Now()
				if h.passWarnedAt.IsZero() || now.Sub(h.passWarnedAt) >= h.warnEvery {
					h.passWarnedAt, passedOver, ranFor = now, flight.number, now.Sub(flight.sentAt)
				}
				start := flight.sentAt
				if len(h.pending) > 0 && h.pending[0].at.Before(start) {
					start = h.pending[0].at
				}
				passLag = []any{"lag_ms", now.Sub(start).Milliseconds(), "newest", h.newest, "horizon", h.name, "passed_over", true}
				if !h.safeAt.IsZero() {
					passLag = append(passLag, "lag_ids", h.newest-h.safe, "safe_horizon", h.safe)
				}
				longest := h.takeLongestLocked()
				passLag = append(passLag, "acquire_max_ms", longest.acquire.Milliseconds(), "observe_max_ms", longest.observe.Milliseconds(), "persist_max_ms", longest.persist.Milliseconds())
			}
			h.started++
			flight = &horizonFlight{
				number: h.started, generation: h.generation,
				done: make(chan struct{}), finished: make(chan struct{}), overdue: make(chan struct{}),
			}
			h.inFlight = flight
			own.started = append(own.started, flight)
		}
		flight.waiting++
		h.mu.Unlock()
		awaited, leave := flight.shared.Join(ctx)
		end := flight.done
		if joined {
			h.afterObservationParkedForTest()
		} else {
			running, stop := context.WithCancel(flight.shared.Carry(context.WithoutCancel(ctx)))
			flight.stopWaiting = stop
			go h.run(running, flight)
			if passedOver > 0 {
				h.log().Warn("dispatch: an event horizon observation ran past its bound; live event readers stop waiting on it and observe again",
					"observation", passedOver, "running_for", ranFor, "bound", horizonObservationBound)
			}
			if passLag != nil {
				h.log().Info(LagMeasurement, passLag...)
			}
			h.afterObservationStartedForTest()
			end = flight.finished
		}
		select {
		case <-end:
			leave()
		case <-flight.overdue:
			leave()
			continue
		case <-awaited.Done():
			leave()
			h.leave(flight)
			return 0, 0, awaited.Err()
		}
		if flight.abandoned || flight.passedOver || flight.number <= after {
			continue
		}
		number, generation, answered = flight.number, flight.generation, flight.err
		break
	}
	if err := h.ownRunsEnded(ctx, own); err != nil {
		return 0, 0, err
	}
	return number, generation, answered
}

type ownRuns struct {
	started []*horizonFlight
}

func (h *Horizon) ownRunsEnded(ctx context.Context, own *ownRuns) error {
	if len(own.started) == 0 {
		return nil
	}
	var owed []*horizonFlight
	h.mu.Lock()
	for _, flight := range own.started {
		if flight.stoodEnded {
			owed = append(owed, flight)
		}
	}
	h.mu.Unlock()
	for _, flight := range owed {
		select {
		case <-flight.finished:
			continue
		default:
		}
		h.beforeOwnRunAwaitedForTest()
		select {
		case <-flight.finished:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	clear(own.started)
	own.started = own.started[:0]
	h.mu.Unlock()
	return ctx.Err() // a starter that left may have found the answer of an observation it did not start
}
