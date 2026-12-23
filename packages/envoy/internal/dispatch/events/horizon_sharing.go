package events

import (
	"context"
	"time"
)

// horizonFlight is one observation that concurrent callers share. h.inFlight holds it while it
// runs, until a caller passes over it once it is overdue (observe). Once it has ended, h.ended
// holds it as the newest ended observation, until a newer one takes its place or a Reset clears
// it, unless a Reset came between its start and its end, its starter abandoned it or a caller
// passed it over. Its fields are written by run, under h.mu, before done closes, and read by the
// callers that wait on it after done closes or, through h.ended, under h.mu.
//
// done closes once the observation has ended, recorded or failed: each caller that joined it, or
// takes it from h.ended, has its answer then. finished closes once run has ended altogether, as
// its last act: after done, once the stall warning it found due has started and the persist write
// it decided on has ended (writePersisted). The caller that started it waits for finished.
// overdue closes once its statements have run horizonObservationBound without ending (expire),
// and each caller waiting on it then looks again.
type horizonFlight struct {
	number     uint64
	generation uint64
	done       chan struct{}
	finished   chan struct{}
	overdue    chan struct{}
	err        error
	// abandoned is an observation whose starter left before its connection was acquired, so it
	// sent nothing, and passedOver one a caller passed over before it ended, whose observation run
	// drops: each caller that waited on either looks again, rather than take a cancellation not
	// its own or an answer no record holds. stoodEnded is one that stood as the newest ended
	// observation (h.ended), failed or not: only its run can go on to a persist write, which the
	// caller that started it waits for before it answers, whichever observation it answers
	// (ownRunsEnded).
	abandoned, passedOver, stoodEnded bool
	// sentAt is when its statements were sent, on the Horizon's clock, which the warning of a
	// caller that passes over it measures their run from.
	sentAt time.Time
}

// isOverdue reports whether flight's statements have run horizonObservationBound without ending.
func (f *horizonFlight) isOverdue() bool {
	select {
	case <-f.overdue:
		return true
	default:
		return false
	}
}

// expire marks flight overdue once its statements have run horizonObservationBound (run), unless
// they have ended meanwhile: run's end takes flight out of h.inFlight under h.mu, and no caller
// passes over one that is not overdue, so one that still stands there has not ended.
func (h *Horizon) expire(flight *horizonFlight) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inFlight == flight {
		close(flight.overdue)
	}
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
// when none is or the one in flight is overdue. Observations are numbered as they start, so one
// numbered above after started after the count after was read. One in flight numbered at or
// below after started before the caller needed it, so the caller waits it out and looks again.
//
// An observation runs (run) on a goroutine of its own. It waits for its connection on the ctx of
// the caller that started it, and sends its statements on ctx's values without its cancellation or
// deadline (context.WithoutCancel). Each caller that joins it waits for its end (done). The caller
// that starts it waits for the whole of its run (finished): its end, the stall warning it starts
// and the persist write it makes, so the write a call causes has ended when that call returns,
// rather than landing after it, outside the call. That holds for a starter that the observation's
// bound woke too: when it looks again, run may have taken h.mu first and recorded its observation,
// which it then finds ended, or a newer one may have ended since; whichever it returns, it first
// waits for the run of each observation it started that stood as h.ended. A caller whose ctx ends
// returns ctx's error at once, whichever it waits for. A starter that leaves before the connection
// is acquired ends that wait, and the observation is abandoned with nothing sent: each caller still
// waiting on it looks again. Once its statements are sent, the run goes on to its own end: the
// observation, which the callers still waiting and the later ones share, and the rest. A caller
// whose ctx has already ended starts none. So no caller's cancellation reaches an observation's
// statements: pgx answers a context that ends mid-statement by sending Postgres a CancelRequest,
// which would end a statement that the other callers share or wait on.
//
// Since nothing cancels them, statements that stop answering hold no caller past a bound of the
// Horizon's own instead: once they have run horizonObservationBound, measured on its clock from
// their send, the observation is overdue, and each caller waiting on it looks again. The first to
// look starts another in its place, which the others and the later callers join, and logs that it
// passed the hung one over, at most once every warnEvery, and the hung one's lag line
// (LagMeasurement, with passed_over), at every pass-over. The hung one runs on, on its own
// goroutine, and when it ends it records nothing and answers no caller (run).
//
// Callers that read the count while one observation ran, or that wait out the same one, therefore
// run at most one more between them, unless a Reset discards it, its starter abandons it or it
// runs past its bound, however the scheduler wakes them: the first back at h.mu starts it, and
// each of the others joins it in flight or, once it has ended, takes it. Each that found it
// already ended would otherwise run one of its own.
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
		// passLag is the lag line (LagMeasurement) of the observation this caller passes over, if
		// it does: the observation records nothing, so without it the gauge goes silent for as
		// long as observations stop answering. Its lag_ms keeps the meaning of an ended
		// observation's line (run): how long the horizon has been held, from the oldest unproven
		// observation's record, or from the passed-over one's send where that is earlier.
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
				// Before the first proven horizon, newest less an H of 0 is an event id, not a lag.
				if !h.safeAt.IsZero() {
					passLag = append(passLag, "lag_ids", h.newest-h.safe, "safe_horizon", h.safe)
				}
			}
			h.started++
			flight = &horizonFlight{
				number: h.started, generation: h.generation,
				done: make(chan struct{}), finished: make(chan struct{}), overdue: make(chan struct{}),
			}
			h.inFlight = flight
			own.started = append(own.started, flight)
		}
		h.mu.Unlock()
		end := flight.done
		if joined {
			if h.afterObservationParked != nil {
				h.afterObservationParked()
			}
		} else {
			// The new flight runs before the warning: a log that blocks then holds up this caller
			// alone, and the callers that join the flight wait on one that runs and arms its bound.
			go h.run(ctx, flight)
			if passedOver > 0 {
				h.log().Warn("dispatch: an event horizon observation ran past its bound; live event readers stop waiting on it and observe again",
					"observation", passedOver, "running_for", ranFor, "bound", horizonObservationBound)
			}
			if passLag != nil {
				h.log().Info(LagMeasurement, passLag...)
			}
			if h.afterObservationStarted != nil {
				h.afterObservationStarted()
			}
			end = flight.finished
		}
		select {
		case <-end:
		case <-flight.overdue:
			continue
		case <-ctx.Done():
			return 0, 0, ctx.Err()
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

// ownRuns is the observations that one call of the Horizon started (observe) and has not yet seen
// settled, whose runs it waits for before it answers (ownRunsEnded). Safe and Await each hold one
// of their own; AwaitWithin hands one to both of its waits, so the observation that its bounded
// wait started stays its own after that wait has ended. Each observe that answers has seen every
// one settled and drops them all, so an Await that observes for as long as an event writer holds
// the horizon back keeps none of the observations it has answered past. started is written under
// h.mu, by the call's own goroutine alone.
type ownRuns struct {
	started []*horizonFlight
}

// ownRunsEnded waits for the run of each observation of own that stood as the newest ended
// (horizonFlight.stoodEnded) to end (finished), its persist write included, or for ctx to end,
// whose error it then answers. Where a caller answers, each observation it started has ended or
// been passed over: the one it answers is the newest it started, or newer than each it started,
// and a newer observation starts only once the one in flight has ended or a caller has passed it
// over, as a starter passes its own over once it is overdue. So stoodEnded, which run sets under
// h.mu before done closes, is read here as it stays. One passed over never stands as h.ended,
// makes no persist write and can hang past its bound, so no caller waits for it.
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
		if h.beforeOwnRunAwaited != nil {
			h.beforeOwnRunAwaited()
		}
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
	return nil
}
