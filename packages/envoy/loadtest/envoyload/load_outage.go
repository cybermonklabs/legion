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
		return failed.refused() && (failed.Action == actionRegistration || failed.Action == actionChurn) &&
			failed.SessionID != nil && sessions[*failed.SessionID]
	}
}

func authReloading(failed LoadError) bool {
	return failed.Status == loadNoResponder || strings.Contains(failed.Error, nats.ErrNoResponders.Error()) ||
		failed.Action == actionRegistration && failed.Status == strconv.Itoa(http.StatusServiceUnavailable) && strings.Contains(failed.Error, `"reason":"consumer_error"`)
}

func roleLaneRevoked(failed LoadError) bool {
	return failed.refused() && (failed.Action == actionRoleSend || failed.Action == actionMessage)
}

// A LoadError is one call of a load action that failed while the step went on. Event is the event
// that explains it, which had taken a service away or had held a keep claim's session until the
// claim's deadline had passed; nil where none does and the system refused the call. A publish among
// them may still have been stored: what the stream holds decides a loss, never this. SessionID is
// the session a registration, a churn or a keep claim acts on.
type LoadError struct {
	Event       *string   `json:"event"`
	Action      string    `json:"action"`
	SessionID   *string   `json:"session_id"`
	Status      string    `json:"status"`
	Error       string    `json:"error"`
	ScheduledAt time.Time `json:"scheduled_at"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at"`
}

func (failed LoadError) refused() bool {
	status, err := strconv.Atoi(failed.Status)
	return err == nil && status/100 != 2
}

type outage struct {
	event    string
	record   int
	explains func(LoadError) bool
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
	counts  map[int]map[string]map[string]int
}

func (o *outages) open(event string, record int, now, until time.Time, explains func(LoadError) bool) func(time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	window := &outage{event: event, record: record, explains: explains, opened: now, closed: until}
	o.windows = append(o.windows, window)
	o.countsOf(record)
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

func (o *outages) countsOf(record int) map[string]map[string]int {
	if o.counts == nil {
		o.counts = map[int]map[string]map[string]int{}
	}
	if o.counts[record] == nil {
		o.counts[record] = map[string]map[string]int{}
	}
	return o.counts[record]
}

func (o *outages) explanation(failed LoadError, err error) (event string, record int, explained bool) {
	for _, window := range o.windows {
		if !failed.StartedAt.After(window.closed) && !failed.EndedAt.Before(window.opened) && window.explains(failed) {
			return window.event, window.record, true
		}
	}
	var missed *deadlineError
	if failed.Action != actionKeepClaim || failed.Status != loadTimeout || failed.SessionID == nil || !errors.As(err, &missed) {
		return "", 0, false
	}
	for _, hold := range o.holds {
		if hold.session == *failed.SessionID && !hold.heldAt.After(missed.deadline) && !hold.releasedAt.Before(missed.deadline) {
			return hold.event, hold.record, true
		}
	}
	return "", 0, false
}

func (o *outages) keep(failed LoadError, err error, lapsed bool) (LoadError, bool) {
	failed.Status, failed.Error = loadErrorStatus(err), err.Error()
	o.mu.Lock()
	defer o.mu.Unlock()
	if event, record, explained := o.explanation(failed, err); explained {
		failed.Event = &event
		o.errors = append(o.errors, failed)
		counts := o.countsOf(record)
		if counts[failed.Action] == nil {
			counts[failed.Action] = map[string]int{}
		}
		counts[failed.Action][failed.Status]++
		return failed, true
	}
	if !systemRefused(failed) && !lapsed {
		return failed, false
	}
	o.errors = append(o.errors, failed)
	return failed, true
}

func (o *outages) kept() ([]LoadError, map[int]map[string]map[string]int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.errors), o.counts
}
