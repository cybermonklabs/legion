package events

import "context"

type horizonFlight struct {
	number     uint64
	generation uint64
	done       chan struct{}
	err        error
	abandoned  bool
}

func (h *Horizon) observationBoundary() uint64 {
	h.mu.Lock()
	after := h.started
	h.mu.Unlock()
	if h.afterObservationBoundary != nil {
		h.afterObservationBoundary()
	}
	return after
}

func (h *Horizon) observe(ctx context.Context, after uint64) (uint64, uint64, error) {
	for {
		h.mu.Lock()
		if ended := h.ended; ended != nil && ended.number > after {
			number, generation, err := ended.number, ended.generation, ended.err
			h.mu.Unlock()
			return number, generation, err
		}
		flight := h.inFlight
		run := flight == nil
		if run {
			h.started++
			flight = &horizonFlight{number: h.started, generation: h.generation, done: make(chan struct{})}
			h.inFlight = flight
		}
		h.mu.Unlock()
		if run {
			h.run(ctx, flight)
		} else {
			if h.afterObservationParked != nil {
				h.afterObservationParked()
			}
			select {
			case <-flight.done:
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			}
		}
		if flight.number <= after || (flight.abandoned && ctx.Err() == nil) {
			continue
		}
		return flight.number, flight.generation, flight.err
	}
}
