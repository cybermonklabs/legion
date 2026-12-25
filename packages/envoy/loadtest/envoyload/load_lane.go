package envoyload

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// maxOutstandingActions is how many of a step's load actions run at once. At the bound the next
// action waits, and its lag is recorded; none is dropped. It is about 1.3 s of the provisional
// profile's whole rate at ten times, 1,530 actions a second.
const maxOutstandingActions = 2048

// loadDrainBound is how long a step waits, once its schedule ends, for the load actions still
// running: the workload's HTTP client gives each request as long.
const loadDrainBound = 10 * time.Second

// A loadAction is one operation of a step's load, due at an offset from the step's clock, with
// what it adds to the profile's axes. Actions that name the same turn run one after another in
// schedule order: a session's, since each changes that session, and a service durable's fetches.
// An action that names none waits for no other.
type loadAction struct {
	at   time.Duration
	kind string
	turn string
	axes []axisLoad
	run  func(context.Context) error
}

// loadTiming is how one load action kept its time, and what it waited for, if anything
// (waitedForBound, waitedForTurn). startedAt is zero for an action that never ran, because the
// step ended first.
type loadTiming struct {
	startedAt time.Time
	lag       time.Duration
	waited    string
	outcome   loadOutcome
}

// loadOutcome is what the system refused of one load action: the whole of it, or an amount of some
// of its axes, as one recipient of a message.
type loadOutcome struct {
	whole *loadRefusal
	parts []partRefusal
}

type loadRefusal struct {
	status    string
	explained bool
}

type partRefusal struct {
	axisLoad
	loadRefusal
}

type loadOutcomeKey struct{}

// refuse keeps a refusal of lost, or of the whole action where lost is empty. An action refused
// more than once, as a session that is started again until it runs, counts as one refusal, and as
// one that nothing explains where any of them is.
func (o *loadOutcome) refuse(refusal loadRefusal, lost []axisLoad) {
	for _, axis := range lost {
		o.parts = append(o.parts, partRefusal{axis, refusal})
	}
	if len(lost) == 0 && (o.whole == nil || o.whole.explained && !refusal.explained) {
		o.whole = &refusal
	}
}

// of is how much of axis, an axis of the action, the system refused, and each refusal's own part.
func (o *loadOutcome) of(axis axisLoad) (float64, []partRefusal) {
	if o.whole != nil {
		return axis.n, []partRefusal{{axis, *o.whole}}
	}
	refused, parts := 0.0, []partRefusal(nil)
	for _, part := range o.parts {
		if part.axis == axis.axis {
			refused += part.n
			parts = append(parts, part)
		}
	}
	return refused, parts
}

// loadLane starts each action of a step's load at its time, whether or not earlier ones have
// answered. Open-loop load is what makes a slow answer show as a slow answer: a loop that waits
// for each answer offers less than its schedule as soon as the system slows.
type loadLane struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
	slots chan struct{}

	mu      sync.Mutex
	turns   map[string][]chan struct{}
	timings []loadTiming
	failure error
}

func newLoadLane(now func() time.Time, sleep func(context.Context, time.Duration) error, bound int) *loadLane {
	return &loadLane{now: now, sleep: sleep, slots: make(chan struct{}, bound), turns: map[string][]chan struct{}{}}
}

type scheduledAtKey struct{}

// errLoadUnanswered ends the load actions that have no answer loadDrainBound after the schedule's
// end.
var errLoadUnanswered = fmt.Errorf("no answer %s after the schedule's end", loadDrainBound)

// run starts actions, which are in order of their offsets, each at its time, and starts none after
// the end offset. It returns once those that started have ended, by their own answer or at
// loadDrainBound after the end. The first error an action returns ends the lane, cancels the
// others and is the lane's error.
func (l *loadLane) run(ctx context.Context, start time.Time, end time.Duration, actions []loadAction) error {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	starting, stop := context.WithCancel(runCtx)
	defer stop()
	l.mu.Lock()
	l.timings = make([]loadTiming, len(actions))
	l.mu.Unlock()
	var running, ending sync.WaitGroup
	ending.Go(func() {
		if l.sleep(runCtx, start.Add(end).Sub(l.now())) != nil {
			return
		}
		stop()
		if l.sleep(runCtx, loadDrainBound) == nil {
			cancel(errLoadUnanswered)
		}
	})
	launch := func(i int) {
		if !l.takeSlot(starting, i) {
			l.leave(actions[i].turn)
			return
		}
		running.Go(func() {
			err := l.perform(runCtx, starting, start, i, actions[i])
			<-l.slots
			l.leave(actions[i].turn)
			if err != nil && l.fail(err) {
				cancel(err)
			}
		})
	}
	for i, action := range actions {
		if l.sleep(starting, start.Add(action.at).Sub(l.now())) != nil {
			break
		}
		turn := l.queue(action.turn)
		select {
		case <-turn:
			launch(i)
		default:
			l.waits(i, waitedForTurn)
			running.Go(func() {
				if l.await(starting, action.turn, turn) == nil {
					launch(i)
				}
			})
		}
	}
	running.Wait()
	cancel(nil)
	ending.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return l.failure
}

func (l *loadLane) takeSlot(ctx context.Context, i int) bool {
	select {
	case l.slots <- struct{}{}:
		return true
	default:
	}
	l.waits(i, waitedForBound)
	select {
	case l.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *loadLane) waits(i int, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timings[i].waited = reason
}

func (l *loadLane) perform(ctx, starting context.Context, start time.Time, i int, action loadAction) error {
	if starting.Err() != nil {
		return nil
	}
	began, due := l.now(), start.Add(action.at)
	l.mu.Lock()
	l.timings[i].startedAt, l.timings[i].lag = began, began.Sub(due)
	l.mu.Unlock()
	var outcome loadOutcome
	err := action.run(context.WithValue(context.WithValue(ctx, scheduledAtKey{}, due), loadOutcomeKey{}, &outcome))
	l.mu.Lock()
	l.timings[i].outcome = outcome
	l.mu.Unlock()
	if cause := context.Cause(ctx); err != nil && cause != nil && !errors.Is(err, cause) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}

func (l *loadLane) fail(err error) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure != nil {
		return false
	}
	l.failure = err
	return true
}

// queue takes the caller's place in the turn's line, behind whoever holds the turn and those that
// queued before, and returns the channel that closes when the turn is the caller's.
func (l *loadLane) queue(turn string) <-chan struct{} {
	granted := make(chan struct{})
	if turn == "" {
		close(granted)
		return granted
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	line, held := l.turns[turn]
	if held {
		l.turns[turn] = append(line, granted)
		return granted
	}
	l.turns[turn] = nil
	close(granted)
	return granted
}

// await waits for a place queue gave. Where ctx ends first, the turn passes on once it comes.
func (l *loadLane) await(ctx context.Context, turn string, granted <-chan struct{}) error {
	select {
	case <-granted:
		return nil
	case <-ctx.Done():
		go func() {
			<-granted
			l.leave(turn)
		}()
		return ctx.Err()
	}
}

func (l *loadLane) leave(turn string) {
	if turn == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	line := l.turns[turn]
	if len(line) == 0 {
		delete(l.turns, turn)
		return
	}
	l.turns[turn] = line[1:]
	close(line[0])
}

// heldTurns are the turns an event holds. The sessions' later actions wait until it gives them
// back.
type heldTurns struct {
	lane  *loadLane
	turns []string
}

// hold takes each turn for an event that changes its session, waiting for the action that is
// running in it.
func (l *loadLane) hold(ctx context.Context, turns []string) (*heldTurns, error) {
	held := &heldTurns{lane: l, turns: make([]string, 0, len(turns))}
	for _, turn := range turns {
		if err := l.await(ctx, turn, l.queue(turn)); err != nil {
			held.release()
			return nil, err
		}
		held.turns = append(held.turns, turn)
	}
	return held, nil
}

func (h *heldTurns) release() { h.keep(nil) }

// keep gives back every turn but those of kept.
func (h *heldTurns) keep(kept map[string]bool) {
	var still []string
	for _, turn := range h.turns {
		if kept[turn] {
			still = append(still, turn)
		} else {
			h.lane.leave(turn)
		}
	}
	h.turns = still
}
