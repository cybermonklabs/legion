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

// A loadAction is one operation of a step's load, due at an offset from the step's clock. Actions
// that name the same session run one after another in schedule order, since each changes that
// session; an action that names none waits for no other.
type loadAction struct {
	at      time.Duration
	kind    string
	session string
	run     func(context.Context) error
}

// loadTiming is how one load action kept its time. startedAt is zero for an action that never ran,
// because the step ended first.
type loadTiming struct {
	kind      string
	at        time.Duration
	startedAt time.Time
	lag       time.Duration
}

// loadLane starts each action of a step's load at its time, whether or not earlier ones have
// answered. Open-loop load is what makes a slow answer show as a slow answer: a loop that waits
// for each answer offers less than its schedule as soon as the system slows.
type loadLane struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
	slots chan struct{}

	mu      sync.Mutex
	claims  map[string][]func()
	timings []loadTiming
	failure error
}

func newLoadLane(now func() time.Time, sleep func(context.Context, time.Duration) error, bound int) *loadLane {
	return &loadLane{now: now, sleep: sleep, slots: make(chan struct{}, bound), claims: map[string][]func(){}}
}

type scheduledAtKey struct{}

// run starts actions, which are in order of their offsets, and returns once each has ended: by its
// own answer, or loadDrainBound after the end offset. The first error an action returns ends the
// lane, cancels the others and is the lane's error.
func (l *loadLane) run(ctx context.Context, start time.Time, end time.Duration, actions []loadAction) error {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	l.mu.Lock()
	l.timings = make([]loadTiming, len(actions))
	for i, action := range actions {
		l.timings[i] = loadTiming{kind: action.kind, at: action.at}
	}
	l.mu.Unlock()
	var running sync.WaitGroup
	launch := func(i int) {
		select {
		case l.slots <- struct{}{}:
		case <-runCtx.Done():
			l.leave(actions[i].session)
			running.Done()
			return
		}
		go func() {
			defer running.Done()
			err := l.perform(runCtx, start, i, actions[i])
			<-l.slots
			l.leave(actions[i].session)
			if err != nil && l.fail(err) {
				cancel(err)
			}
		}()
	}
	for i, action := range actions {
		if l.sleep(runCtx, start.Add(action.at).Sub(l.now())) != nil {
			break
		}
		running.Add(1)
		if action.session == "" {
			launch(i)
			continue
		}
		if l.enter(action.session, func() { go launch(i) }) {
			launch(i)
		}
	}
	if l.sleep(runCtx, start.Add(end).Sub(l.now())) == nil {
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			if l.sleep(runCtx, loadDrainBound) == nil {
				cancel(fmt.Errorf("load: an action had no answer %s after the schedule's end", loadDrainBound))
			}
		}()
		running.Wait()
		cancel(nil)
		<-drained
	}
	running.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure == nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return l.failure
}

func (l *loadLane) perform(ctx context.Context, start time.Time, i int, action loadAction) error {
	if err := ctx.Err(); err != nil {
		return nil
	}
	began, due := l.now(), start.Add(action.at)
	l.mu.Lock()
	l.timings[i].startedAt, l.timings[i].lag = began, began.Sub(due)
	l.mu.Unlock()
	err := action.run(context.WithValue(ctx, scheduledAtKey{}, due))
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

// enter gives the caller the session's turn and answers true when nothing holds it. Otherwise it
// queues granted, which leave calls once the turn comes.
func (l *loadLane) enter(session string, granted func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	waiting, held := l.claims[session]
	if held {
		l.claims[session] = append(waiting, granted)
		return false
	}
	l.claims[session] = nil
	return true
}

func (l *loadLane) leave(session string) {
	if session == "" {
		return
	}
	l.mu.Lock()
	waiting := l.claims[session]
	if len(waiting) == 0 {
		delete(l.claims, session)
		l.mu.Unlock()
		return
	}
	l.claims[session] = waiting[1:]
	l.mu.Unlock()
	waiting[0]()
}

// hold takes each session's turn for an event that changes it, waiting for the action of that
// session that is running, and returns the function that gives the turns back. The sessions'
// later actions wait until then.
func (l *loadLane) hold(ctx context.Context, sessions []string) (func(), error) {
	held := make([]string, 0, len(sessions))
	release := func() {
		for _, session := range held {
			l.leave(session)
		}
	}
	for _, session := range sessions {
		granted := make(chan struct{})
		if !l.enter(session, func() { close(granted) }) {
			select {
			case <-granted:
			case <-ctx.Done():
				go func() {
					<-granted
					l.leave(session)
				}()
				release()
				return nil, ctx.Err()
			}
		}
		held = append(held, session)
	}
	return release, nil
}
