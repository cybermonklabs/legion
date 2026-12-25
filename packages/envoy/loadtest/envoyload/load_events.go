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

// eventLoad is what a step's events and its load share while they run beside each other: the turns
// an event holds, the sessions a stop keeps sends away from, the outages that explain a load error,
// and the session specs either of them changed.
type eventLoad struct {
	// mu guards EventContext's SessionSpecs, Replicas and retired against the load: the event lane
	// writes them under it and reads them freely, and the load reads them under it and writes none.
	mu sync.Mutex
	// followed and placed hold the topics the load had a session follow, and the listener its churn
	// started one on, since the event lane last took them (takeSpecs).
	followed map[string][]string
	placed   map[string]string
	lane     *loadLane
	gates    sessionGates
	outages  outages
	// event is the event that runs, and record the place its record will have in the step's.
	event  ScheduledEvent
	record int
	// reloads holds the harness's own reloads of the NATS servers in each event, by its record.
	reloads map[int][]HarnessReload
}

// HarnessReload is one reload of the NATS servers' authorization that an event of the harness made.
type HarnessReload struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

// placedSessions is a sessions driver that settles a session's spec itself: the listener it placed
// the session on, whatever its spec named, and the topics the session follows.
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

// hold keeps the load's registrations and churn away from sessions, once the one of each that is
// running has ended, until the event releases what hold returns, and takes the specs they left.
// Sends still reach the sessions. An event holds the sessions it changes, or reads as its own, for
// as long as it does.
func (e *EventContext) hold(ctx context.Context, sessions ...string) (*heldTurns, error) {
	held := &heldTurns{}
	if e.load.lane != nil {
		var err error
		if held, err = e.load.lane.hold(ctx, slices.Compact(slices.Sorted(slices.Values(sessions)))); err != nil {
			return nil, err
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

func (e *EventContext) loadSender() string {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	if len(e.SessionSpecs) == 0 {
		return ""
	}
	return e.SessionSpecs[0].ID
}

// away opens the window in which the running event has taken a service away: a load error in it
// that explains answers true for is recorded with the event's name, and never ends the step. The
// window ends when the event calls the function away returns, once it has seen the service back,
// or at the most the event's own waits allow it.
func (e *EventContext) away(explains func(LoadError) bool) (back func()) {
	machines := map[string]bool{}
	for _, replica := range e.Replicas {
		machines[replica.MachineID] = true
	}
	now := e.now()
	bound := eventWaitTime(e.load.event, EventRun{Settle: e.bound(), Listeners: len(machines)})
	end := e.load.outages.open(e.load.event.Name, e.load.record, now, now.Add(bound), explains)
	return func() { end(e.now()) }
}

// reloading opens the window of the harness's reload of the NATS servers' authorization in the
// running event, and records it there when the function it returns is called.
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

// refused records that a call of a load action failed with err, and answers whether the step goes
// on (outages.keep). lost is what the call would have added to the profile's axes; with none, the
// whole action counts as refused.
func (e *EventContext) refused(ctx context.Context, kind, session string, began time.Time, err error, lost ...axisLoad) bool {
	switch {
	case errors.Is(context.Cause(ctx), errLoadUnanswered):
		err = fmt.Errorf("%w: %w", errLoadUnanswered, err)
	case ctx.Err() != nil:
		return false
	}
	due, _ := ctx.Value(scheduledAtKey{}).(time.Time)
	failed := LoadError{Action: kind, ScheduledAt: due.UTC(), StartedAt: began.UTC(), EndedAt: e.now().UTC()}
	if session != "" {
		failed.SessionID = &session
	}
	failed, goesOn := e.load.outages.keep(failed, err, e.lapsed(failed, err))
	if outcome, _ := ctx.Value(loadOutcomeKey{}).(*loadOutcome); goesOn && outcome != nil {
		outcome.refuse(loadRefusal{status: failed.Status, explained: failed.Event != nil}, lost)
	}
	return goesOn
}

// registeredSessions is a sessions driver that knows when the system refused each registration of a
// session.
type registeredSessions interface {
	unregistered(id string, started, ended time.Time) bool
}

// A sendError is the error of a send, with the sessions it was from, for, or for the role of.
type sendError struct {
	error
	sessions []string
}

func (e *sendError) Unwrap() error { return e.error }

// lapsed is whether err is a listener's 404 for a session that has no live registration because the
// system refused each one the session made.
func (e *EventContext) lapsed(failed LoadError, err error) bool {
	var refusal *listenerclient.Refusal
	var send *sendError
	driver, ok := e.Sessions.(registeredSessions)
	return ok && errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && errors.As(err, &send) &&
		slices.ContainsFunc(send.sessions, func(id string) bool { return driver.unregistered(id, failed.StartedAt, failed.EndedAt) })
}

// sending runs send while none of the sessions ids names can be stopped, waiting first for one
// that is stopped to start again.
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

// churn stops a session and starts it again, with its sends waiting meanwhile. Where the step goes
// on after a refused call, the stop counts as made, since the client is gone whatever the listener
// answered, and the start is tried again until it succeeds: a session left down would fail each
// later action on it, long after the refusal.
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
	began := e.now()
	if err := e.Sessions.StopSession(ctx, id); err != nil && !e.refused(ctx, actionChurn, id, began, err) {
		return err
	}
	for {
		began = e.now()
		err := e.Sessions.StartSession(ctx, spec)
		if err == nil {
			break
		}
		if !e.refused(ctx, actionChurn, id, began, err) {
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

// sessionGates keep a session's sends out while the session is stopped, between a stop and the
// start after it: a listener refuses or keeps a message for a session that is stopped, which is
// no answer to the load's question.
type sessionGates struct {
	mu    sync.Mutex
	gates map[string]*sessionGate
}

type sessionGate struct {
	inside int
	// empty is closed when the last send inside ends, for a stop that waits on it.
	empty chan struct{}
	// opened is closed when a shut gate opens; it is nil while the gate is open.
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

// pass waits until id's gate is open and holds it open until the function it returns is called.
// An empty id is no session and has no gate.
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

// shut keeps new sends to id out, waits for those inside to end and returns the function that
// opens the gate again. One caller at a time shuts a session's gate: whoever has its turn.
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
