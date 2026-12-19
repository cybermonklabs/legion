package events

import "context"

// horizonFlight is one observation that concurrent callers share. h.inFlight holds it while it
// runs. Once it has ended, h.ended holds it as the newest ended observation, until a newer one
// takes its place or a Reset clears it, unless a Reset came between its start and its end. Its
// fields are written by run, under h.mu, before done closes, and read by the callers that wait on
// it after done closes or, through h.ended, under h.mu.
//
// done closes once the observation has ended, recorded or failed: each caller that joined it, or
// takes it from h.ended, has its answer then. finished closes once run has ended altogether, as
// its last act: after done, once the stall warning it found due has started and the persist write
// it decided on has ended (writePersisted). The caller that started it waits for finished.
type horizonFlight struct {
	number     uint64
	generation uint64
	done       chan struct{}
	finished   chan struct{}
	err        error
}

// observationBoundary answers the count of observations started so far, read at a Safe or Await
// call: the call waits for an observation numbered above it.
func (h *Horizon) observationBoundary() uint64 {
	h.mu.Lock()
	after := h.started
	h.mu.Unlock()
	if h.afterObservationBoundary != nil {
		h.afterObservationBoundary()
	}
	return after
}

// observe returns once an observation numbered above after has ended, recorded or failed, and
// answers that observation's number and the generation it started in; if a Reset came since, it
// discarded the observation, which Safe checks. It takes the newest that has ended (h.ended) when
// that one is numbered above after; otherwise it joins the one in flight, or starts one itself
// when none is. Observations run one at a time, so one numbered above after started after the
// count after was read. One in flight numbered at or below after started before the caller
// needed it, so the caller waits it out and looks again.
//
// An observation runs (run) on a goroutine of its own, on ctx's values without its cancellation
// or deadline (context.WithoutCancel). Each caller that joins it waits for its end (done). The
// caller that starts it waits for that too, and then for the rest of its run (finished): the
// stall warning it starts and the persist write it makes, so the write a call causes has ended
// when that call returns, rather than landing after it, outside the call. A caller whose ctx ends
// returns ctx's error at once, whichever it waits for, and the run goes on to its own end: the
// observation, which the callers still waiting and the later ones share, and the rest. A caller
// whose ctx has already ended starts none. So no caller's cancellation reaches an observation's
// statements. pgx answers a context that ends mid-statement by sending Postgres a CancelRequest,
// and CI's PostgreSQL 18.6 server once crashed (PANIC: ERRORDATA_STACK_SIZE exceeded) while a
// backend aborted a cancelled observation's markSQL.
//
// Callers that read the count while one observation ran, or that wait out the same one, therefore
// run at most one more between them, unless a Reset discards it, however the scheduler wakes
// them: the first back at h.mu starts it, and each of the others joins it in flight or, once it
// has ended, takes it. Each that found it already ended would otherwise run one of its own.
func (h *Horizon) observe(ctx context.Context, after uint64) (uint64, uint64, error) {
	for {
		h.mu.Lock()
		if ended := h.ended; ended != nil && ended.number > after {
			number, generation, err := ended.number, ended.generation, ended.err
			h.mu.Unlock()
			return number, generation, err
		}
		flight := h.inFlight
		joined := flight != nil
		if !joined {
			if err := ctx.Err(); err != nil {
				h.mu.Unlock()
				return 0, 0, err
			}
			h.started++
			flight = &horizonFlight{number: h.started, generation: h.generation, done: make(chan struct{}), finished: make(chan struct{})}
			h.inFlight = flight
		}
		h.mu.Unlock()
		if !joined {
			go h.run(context.WithoutCancel(ctx), flight)
		} else if h.afterObservationParked != nil {
			h.afterObservationParked()
		}
		select {
		case <-flight.done:
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
		if !joined {
			if h.afterObservationEnded != nil {
				h.afterObservationEnded()
			}
			select {
			case <-flight.finished:
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			}
		}
		if flight.number <= after {
			continue
		}
		return flight.number, flight.generation, flight.err
	}
}
