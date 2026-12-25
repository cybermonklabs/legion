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

// How a load action failed, beside an HTTP or JetStream status.
const (
	loadTimeout     = "timeout"
	loadRefused     = "connection_refused"
	loadReset       = "connection_reset"
	loadNoResponder = "no_responders"
	loadLeaderMoved = "leader_moved"
	loadOtherError  = "error"
)

// loadErrorStatus names how a load action failed: the status of an answer that refused it, or the
// way its connection failed.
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

// serviceAway is an outage's rule where a server or a listener generation is gone: it explains an
// action that reached no server, or that a server refused because the one it needs is gone or did
// not answer it in time.
func serviceAway(failed LoadError) bool {
	return slices.Contains([]string{loadTimeout, loadRefused, loadReset, loadNoResponder, loadLeaderMoved,
		strconv.Itoa(http.StatusServiceUnavailable), strconv.Itoa(http.StatusGatewayTimeout)}, failed.Status)
}

// systemRefused is whether the system under test refused the action: it gave no answer in time,
// lost or refused the connection, had no responder, or answered a 5xx. That is a result of the
// load. Any other failure is the harness's: it asked for what the run did not plan, could not read
// an answer, or could not act.
func systemRefused(failed LoadError) bool {
	status, err := strconv.Atoi(failed.Status)
	return serviceAway(failed) || err == nil && status/100 == 5
}

// credentialRevoked is an outage's rule where the event revoked sessions' credentials: it explains
// a refusal of an action on one of them, and nothing of any other session.
func credentialRevoked(sessions map[string]bool) func(LoadError) bool {
	return func(failed LoadError) bool {
		return failed.refused() && failed.SessionID != nil && sessions[*failed.SessionID]
	}
}

// authReloading is an outage's rule while NATS reloads its authorization, which takes the account's
// JetStream import away for an instant: it explains an action that found no responder, a server's
// refusal that says the server found none, and a registration refused because the listener's
// consumer call failed, whose answer leaves the cause to the listener's log.
func authReloading(failed LoadError) bool {
	return failed.Status == loadNoResponder || strings.Contains(failed.Error, nats.ErrNoResponders.Error()) ||
		failed.Action == actionRegistration && failed.Status == strconv.Itoa(http.StatusServiceUnavailable) && strings.Contains(failed.Error, `"reason":"consumer_error"`)
}

// roleLaneRevoked is an outage's rule where the event took the listeners' role lane away: it
// explains a refusal of an action that sends to a role.
func roleLaneRevoked(failed LoadError) bool {
	return failed.refused() && (failed.Action == actionRoleSend || failed.Action == actionMessage)
}

// A LoadError is one call of a load action that failed while the step went on. Event is the event
// that explains it, which had taken a service away; nil where none does and the system refused the
// call. A publish among them may still have been stored: what the stream holds decides a loss,
// never this. SessionID is the session a registration or a churn acts on.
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

// outage is one window of the event whose record is the step's record'th: opened when the event
// takes a service away, closed when it sees the service back, and never open past its bound.
type outage struct {
	event    string
	record   int
	explains func(LoadError) bool
	opened   time.Time
	closed   time.Time
}

// outages holds the windows of a step's events, which the event lane opens and closes while the
// load asks whether they explain an error, and each error the step went on after.
type outages struct {
	mu      sync.Mutex
	windows []*outage
	errors  []LoadError
	counts  map[int]map[string]map[string]int
}

func (o *outages) open(event string, record int, now, until time.Time, explains func(LoadError) bool) func(time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	window := &outage{event: event, record: record, explains: explains, opened: now, closed: until}
	o.windows = append(o.windows, window)
	if o.counts == nil {
		o.counts = map[int]map[string]map[string]int{}
	}
	if o.counts[record] == nil {
		o.counts[record] = map[string]map[string]int{}
	}
	return func(at time.Time) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if at.Before(window.closed) {
			window.closed = at
		}
	}
}

// keep keeps err, the error of the call failed names, and answers whether the step goes on: where
// an event explains it, or the system refused the call, or the call was for a session that lapsed
// because the system refused its registrations. An event explains a call that overlaps its window:
// one that began before the window closed and ended after it opened.
func (o *outages) keep(failed LoadError, err error, lapsed bool) (LoadError, bool) {
	failed.Status, failed.Error = loadErrorStatus(err), err.Error()
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, window := range o.windows {
		if failed.StartedAt.After(window.closed) || failed.EndedAt.Before(window.opened) || !window.explains(failed) {
			continue
		}
		failed.Event = &window.event
		o.errors = append(o.errors, failed)
		counts := o.counts[window.record]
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

// kept is each load error the step went on after, and for each event that opened a window, by its
// place in the step, how many it explained of each action's kind and status.
func (o *outages) kept() ([]LoadError, map[int]map[string]map[string]int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.errors), o.counts
}
