package envoyload

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type eventLoad struct {
	mu       sync.Mutex
	followed map[string][]string
	placed   map[string]string
	lane     *loadLane
	gates    sessionGates
	outages  outages
	event    ScheduledEvent
	record   int
	reloads  map[int][]HarnessReload
}

// HarnessReload is one reload of the NATS servers' authorization that an event of the harness made.
type HarnessReload struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

type placedSessions interface {
	spec(id string) (SessionSpec, bool)
}

func placedSpec(sessions Sessions, spec SessionSpec) SessionSpec {
	if driver, ok := sessions.(placedSessions); ok {
		if placed, ok := driver.spec(spec.ID); ok {
			return placed
		}
	}
	return spec
}

func (e *EventContext) hold(ctx context.Context, sessions ...string) (*heldTurns, error) {
	held := &heldTurns{}
	if e.load.lane != nil {
		var err error
		if held, err = e.load.lane.hold(ctx, slices.Compact(slices.Sorted(slices.Values(sessions)))); err != nil {
			return nil, err
		}
		if e.load.event.Name != "" {
			held.onRelease = e.load.outages.holding(e.load.event.Name, e.load.record)
		}
	}
	e.takeSpecs()
	return held, nil
}

func (e *EventContext) holdSpecs(ctx context.Context, specs []SessionSpec) (*heldTurns, error) {
	ids := make([]string, len(specs))
	for i, spec := range specs {
		ids[i] = spec.ID
	}
	return e.hold(ctx, ids...)
}

func (e *EventContext) takeSpecs() {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	if len(e.load.followed) == 0 && len(e.load.placed) == 0 {
		return
	}
	for i := range e.SessionSpecs {
		e.SessionSpecs[i] = e.load.changed(e.SessionSpecs[i])
	}
	clear(e.load.followed)
	clear(e.load.placed)
}

func (l *eventLoad) changed(spec SessionSpec) SessionSpec {
	if topics, ok := l.followed[spec.ID]; ok {
		spec.Topics = topics
	}
	if listener, ok := l.placed[spec.ID]; ok {
		spec.Listener = listener
	}
	return spec
}

func (e *EventContext) setSpec(i int, spec SessionSpec) {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	e.SessionSpecs[i] = spec
}

func (e *EventContext) setSpecs(specs []SessionSpec) {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	e.SessionSpecs = specs
}

func (e *EventContext) loadFollowed(id string, topics []string) {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	if e.load.followed == nil {
		e.load.followed = map[string][]string{}
	}
	e.load.followed[id] = topics
}

func (e *EventContext) away(explains func(LoadError) bool) (back func()) {
	return e.awayTo(explains, nil)
}

func (e *EventContext) listenerAway(old ReplicaProcess, successors []ReplicaProcess) (back func()) {
	return e.awayTo(atListeners(old.InstanceID), atListeners(instancesOf(successors)...))
}

func (e *EventContext) awayTo(explains, takeOver func(LoadError) bool) (back func()) {
	machines := map[string]bool{}
	for _, replica := range e.Replicas {
		machines[replica.MachineID] = true
	}
	now := e.now()
	bound := eventWaitTime(e.load.event, EventRun{Settle: e.bound(), Listeners: len(machines)})
	end := e.load.outages.open(e.load.event.Name, e.load.record, now, now.Add(bound), explains, takeOver)
	return func() { end(e.now()) }
}

func (e *EventContext) reloading() (done func()) {
	began, back := e.now().UTC(), e.away(authReloading)
	return func() {
		back()
		if e.load.reloads == nil {
			e.load.reloads = map[int][]HarnessReload{}
		}
		e.load.reloads[e.load.record] = append(e.load.reloads[e.load.record], HarnessReload{StartedAt: began, EndedAt: e.now().UTC()})
	}
}

func (e *EventContext) refused(ctx context.Context, kind, session string, began time.Time, err error, lost ...axisLoad) bool {
	switch {
	case errors.Is(context.Cause(ctx), errLoadUnanswered):
		err = fmt.Errorf("%w: %w", errLoadUnanswered, err)
	case ctx.Err() != nil:
		return false
	}
	due, _ := ctx.Value(scheduledAtKey{}).(time.Time)
	failed := LoadError{Action: kind, ScheduledAt: due.UTC(), StartedAt: began.UTC(), EndedAt: e.now().UTC()}
	failed.Program, failed.Listener = lastCalled(ctx)
	if session != "" {
		failed.SessionID = &session
	}
	failed, goesOn := e.load.outages.keep(failed, err, e.lapsed(failed, err))
	if outcome, _ := ctx.Value(loadOutcomeKey{}).(*loadOutcome); goesOn && outcome != nil {
		outcome.unsent = failed.Cause != nil
		outcome.refuse(loadRefusal{status: failed.Status, explained: failed.Event != nil}, lost)
	}
	return goesOn
}

func (e *EventContext) keepAlivesRefused(kept *ScheduleKept, refused []refusedKeepAlive) {
	for _, one := range refused {
		e.load.outages.keep(LoadError{Action: actionKeepAlive, SessionID: &one.SessionID, Program: programListener, Listener: &one.ListenerInstance,
			ScheduledAt: one.due.UTC(), StartedAt: one.SentAt.UTC(), EndedAt: one.At.UTC()}, one.err, true)
	}
	kept.Errors, _ = e.load.outages.kept()
}

type registeredSessions interface {
	unregistered(id string, started, ended time.Time) bool
}

type sendError struct {
	error
	sessions []string
}

func (e *sendError) Unwrap() error { return e.error }

func (e *EventContext) lapsed(failed LoadError, err error) bool {
	var refusal *listenerclient.Refusal
	var send *sendError
	driver, ok := e.Sessions.(registeredSessions)
	return ok && errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && errors.As(err, &send) &&
		slices.ContainsFunc(send.sessions, func(id string) bool { return driver.unregistered(id, failed.StartedAt, failed.EndedAt) })
}

func (e *EventContext) sending(ctx context.Context, send func(context.Context) error, ids ...string) error {
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			continue
		}
		leave, err := e.load.gates.pass(ctx, id)
		if err != nil {
			return err
		}
		defer leave()
	}
	if err := send(ctx); err != nil {
		return &sendError{error: err, sessions: ids}
	}
	return nil
}

func (e *EventContext) churn(ctx context.Context, id string) error {
	e.load.mu.Lock()
	i := e.specIndex(id)
	var spec SessionSpec
	if i >= 0 {
		spec = e.load.changed(e.SessionSpecs[i])
	}
	e.load.mu.Unlock()
	if i < 0 {
		return fmt.Errorf("schedule: churn session %s is absent", id)
	}
	open, err := e.load.gates.shut(ctx, id)
	if err != nil {
		return err
	}
	defer open()
	began, stopping := e.now(), recordingCalls(ctx)
	if err := e.Sessions.StopSession(stopping, id); err != nil && !e.refused(stopping, actionChurn, id, began, err) {
		return err
	}
	for {
		began, starting := e.now(), recordingCalls(ctx)
		err := e.Sessions.StartSession(starting, spec)
		if err == nil {
			break
		}
		if !e.refused(starting, actionChurn, id, began, err) {
			return err
		}
		if err := e.sleep(ctx, churnPause); err != nil {
			return err
		}
	}
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	if e.load.placed == nil {
		e.load.placed = map[string]string{}
	}
	e.load.placed[id] = placedSpec(e.Sessions, spec).Listener
	return nil
}

const churnPause = time.Second

type sessionGates struct {
	mu    sync.Mutex
	gates map[string]*sessionGate
}

type sessionGate struct {
	inside int
	empty  chan struct{}
	opened chan struct{}
}

func (g *sessionGates) gate(id string) *sessionGate {
	if g.gates == nil {
		g.gates = map[string]*sessionGate{}
	}
	if g.gates[id] == nil {
		g.gates[id] = &sessionGate{}
	}
	return g.gates[id]
}

func (g *sessionGates) pass(ctx context.Context, id string) (func(), error) {
	if id == "" {
		return func() {}, nil
	}
	for {
		g.mu.Lock()
		gate := g.gate(id)
		if gate.opened == nil {
			gate.inside++
			g.mu.Unlock()
			return func() { g.leave(id) }, nil
		}
		opened := gate.opened
		g.mu.Unlock()
		select {
		case <-opened:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (g *sessionGates) leave(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	gate := g.gates[id]
	gate.inside--
	if gate.inside > 0 {
		return
	}
	if gate.empty != nil {
		close(gate.empty)
		gate.empty = nil
	}
	if gate.opened == nil {
		delete(g.gates, id)
	}
}

func (g *sessionGates) shut(ctx context.Context, id string) (func(), error) {
	g.mu.Lock()
	gate := g.gate(id)
	gate.opened = make(chan struct{})
	var empty chan struct{}
	if gate.inside > 0 {
		empty = make(chan struct{})
		gate.empty = empty
	}
	g.mu.Unlock()
	open := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		close(gate.opened)
		gate.opened, gate.empty = nil, nil
		if gate.inside == 0 {
			delete(g.gates, id)
		}
	}
	if empty != nil {
		select {
		case <-empty:
		case <-ctx.Done():
			open()
			return nil, ctx.Err()
		}
	}
	return open, nil
}
