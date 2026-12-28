package envoyload

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const maxOutstandingActions = 2048

const loadDrainBound = 10 * time.Second

type loadAction struct {
	at   time.Duration
	kind string
	turn string
	axes []axisLoad
	run  func(context.Context) error
}

type loadTiming struct {
	startedAt time.Time
	lag       time.Duration
	waited    string
	outcome   loadOutcome
}

type loadOutcome struct {
	whole     *loadRefusal
	parts     []partRefusal
	unsent    bool
	notServed bool
}

type loadRefusal struct {
	status    string
	explained bool
	expected  bool
}

type partRefusal struct {
	axisLoad
	loadRefusal
}

type loadOutcomeKey struct{}

func (o *loadOutcome) refuse(refusal loadRefusal, lost []axisLoad) {
	for _, axis := range lost {
		o.parts = append(o.parts, partRefusal{axis, refusal})
	}
	if len(lost) == 0 && (o.whole == nil || o.whole.explained && !refusal.explained) {
		o.whole = &refusal
	}
}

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

var errLoadUnanswered = fmt.Errorf("no answer %s after the schedule's end", loadDrainBound)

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

type heldTurn struct {
	turn string
	at   time.Time
}

type heldTurns struct {
	lane      *loadLane
	turns     []heldTurn
	onRelease func(turn string, heldAt, releasedAt time.Time)
}

func (l *loadLane) hold(ctx context.Context, turns []string) (*heldTurns, error) {
	held := &heldTurns{lane: l, turns: make([]heldTurn, 0, len(turns))}
	for _, turn := range turns {
		if err := l.await(ctx, turn, l.queue(turn)); err != nil {
			held.release()
			return nil, err
		}
		held.turns = append(held.turns, heldTurn{turn: turn, at: l.now()})
	}
	return held, nil
}

func (h *heldTurns) release() { h.keep(nil) }

func (h *heldTurns) keep(kept map[string]bool) {
	var still []heldTurn
	for _, held := range h.turns {
		if kept[held.turn] {
			still = append(still, held)
			continue
		}
		if h.onRelease != nil {
			h.onRelease(held.turn, held.at, h.lane.now())
		}
		h.lane.leave(held.turn)
	}
	h.turns = still
}
