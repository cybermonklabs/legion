package envoyload

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

const (
	loadTimeout     = "timeout"
	loadRefused     = "connection_refused"
	loadReset       = "connection_reset"
	loadNoResponder = "no_responders"
	loadLeaderMoved = "leader_moved"
	loadOtherError  = "error"
)

const programNATS = "nats"

func loadErrorStatus(err error) string {
	var refusal *listenerclient.Refusal
	var api *jetstream.APIError
	var legacy *nats.APIError
	var network net.Error
	switch {
	case errors.Is(err, errLoadUnanswered):
		return loadTimeout
	case errors.As(err, &refusal):
		return strconv.Itoa(refusal.Status)
	case errors.As(err, &api):
		return strconv.Itoa(api.Code)
	case errors.As(err, &legacy):
		return strconv.Itoa(legacy.Code)
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, jetstream.ErrNoStreamResponse), errors.Is(err, nats.ErrNoStreamResponse):
		return loadNoResponder
	case errors.Is(err, nats.ErrConsumerLeadershipChanged):
		return loadLeaderMoved
	case errors.Is(err, syscall.ECONNREFUSED):
		return loadRefused
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, nats.ErrDisconnected), errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrStaleConnection), errors.Is(err, nats.ErrConnectionReconnecting):
		return loadReset
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout), errors.As(err, &network) && network.Timeout():
		return loadTimeout
	}
	return loadOtherError
}

type calledKey struct{}

type calledProgram struct {
	mu       sync.Mutex
	program  string
	listener string
}

func recordingCalls(ctx context.Context) context.Context {
	return context.WithValue(ctx, calledKey{}, &calledProgram{program: programNATS})
}

func calls(ctx context.Context, program, instance string) {
	called, _ := ctx.Value(calledKey{}).(*calledProgram)
	if called == nil {
		return
	}
	called.mu.Lock()
	defer called.mu.Unlock()
	called.program, called.listener = program, ""
	if program == programListener {
		called.listener = instance
	}
}

func lastCalled(ctx context.Context) (program string, listener *string) {
	called, _ := ctx.Value(calledKey{}).(*calledProgram)
	if called == nil {
		return "", nil
	}
	called.mu.Lock()
	defer called.mu.Unlock()
	if called.listener != "" {
		listener = new(called.listener)
	}
	return called.program, listener
}

func atListeners(instances ...string) func(LoadError) bool {
	return func(failed LoadError) bool {
		return serviceAway(failed) && failed.Listener != nil && slices.Contains(instances, *failed.Listener)
	}
}

func serviceAway(failed LoadError) bool {
	return slices.Contains([]string{loadTimeout, loadRefused, loadReset, loadNoResponder, loadLeaderMoved,
		strconv.Itoa(http.StatusServiceUnavailable), strconv.Itoa(http.StatusGatewayTimeout)}, failed.Status)
}

func systemRefused(failed LoadError) bool {
	status, err := strconv.Atoi(failed.Status)
	return serviceAway(failed) || err == nil && status/100 == 5
}

func credentialRevoked(sessions map[string]bool) func(LoadError) bool {
	return func(failed LoadError) bool {
		return failed.refused() && (failed.registers() || failed.Action == actionChurn) && failed.SessionID != nil && sessions[*failed.SessionID]
	}
}

func authReloading(failed LoadError) bool {
	unavailable := failed.Status == strconv.Itoa(http.StatusServiceUnavailable)
	return failed.Status == loadNoResponder || strings.Contains(failed.Error, nats.ErrNoResponders.Error()) ||
		failed.registers() && unavailable && strings.Contains(failed.Error, `"reason":"consumer_error"`) ||
		failed.Action == actionWebhook && unavailable && strings.Contains(failed.Error, webhookBusUnavailable)
}

const webhookBusUnavailable = "service unavailable"

func roleLaneRevoked(failed LoadError) bool {
	return failed.refused() && (failed.Action == actionRoleSend || failed.Action == actionMessage)
}

// A LoadError is one call of a load action that failed while the step went on. Event is the event
// that explains it, which had taken a service away or had held a keep claim's session until the
// claim's deadline had passed; nil where none does and the system refused the call. HandOver says
// that the call failed at the program that takes over the work of the one the event took away. A
// publish among them may still have been stored: what the stream holds decides a loss, never this.
// SessionID is the session a registration, a churn, a keep claim or a keep-alive acts on. Program is
// the program that the action called last, a listener, Dispatch or NATS itself, and Listener the
// generation of the listener, nil for another program. Cause is the refused action this one
// depended on, so that it was never made and Program, Listener and Connection are the cause's; nil
// for one that was made. Connection is the connection of the HTTP call that failed, nil where none
// was made or the client's own limit ended the call, whose Error alone then holds it.
type LoadError struct {
	Event       *string         `json:"event"`
	HandOver    bool            `json:"hand_over"`
	Action      string          `json:"action"`
	SessionID   *string         `json:"session_id"`
	Program     string          `json:"program"`
	Listener    *string         `json:"listener"`
	Status      string          `json:"status"`
	Error       string          `json:"error"`
	Connection  *CallConnection `json:"connection,omitempty"`
	Cause       *LoadCause      `json:"cause"`
	ScheduledAt time.Time       `json:"scheduled_at"`
	StartedAt   time.Time       `json:"started_at"`
	EndedAt     time.Time       `json:"ended_at"`
}

// LoadCause is the refused action that a LoadError's action depended on: its kind, and when its
// call began and was answered. An event that explains the cause explains what depended on it.
type LoadCause struct {
	Action    string    `json:"action"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

type dependentError struct {
	error
	cause LoadError
}

func (e *dependentError) Unwrap() error { return e.error }

func refusedCause(ctx context.Context, action string, began time.Time, err error) LoadError {
	program, listener := lastCalled(ctx)
	return LoadError{Action: action, Program: program, Listener: listener, Status: loadErrorStatus(err), Error: err.Error(), StartedAt: began.UTC(), EndedAt: time.Now().UTC()}
}

func (failed LoadError) refused() bool {
	status, err := strconv.Atoi(failed.Status)
	return err == nil && status/100 != 2
}

func (failed LoadError) registers() bool {
	return failed.Action == actionRegistration || failed.Action == actionKeepAlive
}

type outage struct {
	event    string
	record   int
	explains func(LoadError) bool
	takeOver func(LoadError) bool
	opened   time.Time
	closed   time.Time
}

type sessionHold struct {
	event      string
	record     int
	session    string
	heldAt     time.Time
	releasedAt time.Time
}

type outages struct {
	mu      sync.Mutex
	windows []*outage
	holds   []sessionHold
	errors  []LoadError
	counts  map[int]*explainedErrors
}

type explainedErrors struct {
	away     map[string]map[string]int
	handOver map[string]map[string]int
}

func (o *outages) open(event string, record int, now, until time.Time, explains, takeOver func(LoadError) bool) func(time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	window := &outage{event: event, record: record, explains: explains, takeOver: takeOver, opened: now, closed: until}
	o.windows = append(o.windows, window)
	counts := o.countsOf(record)
	if takeOver != nil && counts.handOver == nil {
		counts.handOver = map[string]map[string]int{}
	}
	return func(at time.Time) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if at.Before(window.closed) {
			window.closed = at
		}
	}
}

func (o *outages) holding(event string, record int) func(session string, heldAt, releasedAt time.Time) {
	return func(session string, heldAt, releasedAt time.Time) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.holds = append(o.holds, sessionHold{event: event, record: record, session: session, heldAt: heldAt, releasedAt: releasedAt})
	}
}

func (o *outages) countsOf(record int) *explainedErrors {
	if o.counts == nil {
		o.counts = map[int]*explainedErrors{}
	}
	if o.counts[record] == nil {
		o.counts[record] = &explainedErrors{away: map[string]map[string]int{}}
	}
	return o.counts[record]
}

func (o *outages) explanation(failed LoadError, err error) (event string, record int, handOver, explained bool) {
	for _, window := range o.windows {
		if failed.StartedAt.After(window.closed) || failed.EndedAt.Before(window.opened) {
			continue
		}
		if window.explains(failed) {
			return window.event, window.record, false, true
		}
		if window.takeOver != nil && window.takeOver(failed) {
			return window.event, window.record, true, true
		}
	}
	var missed *deadlineError
	if failed.Action != actionKeepClaim || failed.Status != loadTimeout || failed.SessionID == nil || !errors.As(err, &missed) {
		return "", 0, false, false
	}
	for _, hold := range o.holds {
		if hold.session == *failed.SessionID && !hold.heldAt.After(missed.deadline) && !hold.releasedAt.Before(missed.deadline) {
			return hold.event, hold.record, false, true
		}
	}
	return "", 0, false, false
}

func (o *outages) keep(failed LoadError, err error, goesOn bool) (LoadError, bool) {
	failed.Status, failed.Error, failed.Connection = loadErrorStatus(err), err.Error(), failedCallConnection(err)
	judged := failed
	dependent, depends := errors.AsType[*dependentError](err)
	if depends {
		judged = dependent.cause
		failed.Program, failed.Listener = judged.Program, judged.Listener
		failed.Cause = &LoadCause{Action: judged.Action, StartedAt: judged.StartedAt, EndedAt: judged.EndedAt}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if event, record, handOver, explained := o.explanation(judged, err); explained {
		failed.Event, failed.HandOver = &event, handOver
		o.errors = append(o.errors, failed)
		counts := o.countsOf(record).away
		if handOver {
			counts = o.countsOf(record).handOver
		}
		if counts[failed.Action] == nil {
			counts[failed.Action] = map[string]int{}
		}
		counts[failed.Action][failed.Status]++
		return failed, true
	}
	if !systemRefused(failed) && !goesOn && !depends {
		return failed, false
	}
	o.errors = append(o.errors, failed)
	return failed, true
}

func (o *outages) kept() ([]LoadError, map[int]*explainedErrors) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.errors), o.counts
}
