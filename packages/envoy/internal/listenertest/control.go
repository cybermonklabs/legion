package listenertest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The barriers of the listener's observation build, as a hold names them (cmd/listener's
// observation_barriers.go says where each is and which context each waits on).
const (
	BarrierRelayBeforeRestart                    = "relay-before-restart"
	BarrierRelayAfterRestartBeforePull           = "relay-after-restart-before-pull"
	BarrierRelayBeforePull                       = "relay-before-pull"
	BarrierRelayBeforeMoveHeard                  = "relay-before-move-heard"
	BarrierListenerBeforeBind                    = "listener-before-bind"
	BarrierListenerBeforeHealthCheck             = "listener-before-health-check"
	BarrierListenerBeforeOwnershipDrain          = "listener-before-ownership-drain"
	BarrierRelayStartAfterJudgmentBeforeRecord   = "relay-start-after-judgment-before-record"
	BarrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
	BarrierPresenceObserverBeforeExit            = "presence-observer-before-exit"
	BarrierListenerBeforeDrain                   = "listener-before-drain"
)

// Barriers is every barrier, in the order cmd/listener lists them.
var Barriers = []string{
	BarrierRelayBeforeRestart,
	BarrierRelayAfterRestartBeforePull,
	BarrierRelayBeforePull,
	BarrierRelayBeforeMoveHeard,
	BarrierListenerBeforeBind,
	BarrierListenerBeforeHealthCheck,
	BarrierListenerBeforeOwnershipDrain,
	BarrierRelayStartAfterJudgmentBeforeRecord,
	BarrierRegistrationAfterMarkBeforeEntryWrite,
	BarrierPresenceObserverBeforeExit,
	BarrierListenerBeforeDrain,
}

// The census records' hooks of the listener's observation build, as the control server's
// census-record-hooks routes name them (cmd/listener's census_record_hooks_control.go says where
// each is): holds, which wait from a reach until their release, the two panics of a registration,
// one registration served without the record wrapper, and the line each relay socket writes once
// its handler has returned, which no test arms.
const (
	CensusHookBeforeWrapper        = "registration-before-wrapper"
	CensusHookPanicBeforeStatus    = "registration-panic-before-status"
	CensusHookPanicAfterCommit     = "registration-panic-after-commit"
	CensusHookWithoutWrapper       = "registration-without-wrapper"
	CensusHookSocketInUpgrade      = "socket-in-upgrade"
	CensusHookSocketBeforeAttach   = "socket-before-attach"
	CensusHookSocketLeft           = "socket-left"
	CensusHookStoppingBeforeRecord = "stopping-before-record"
	CensusHookExit                 = "exit"
)

// CensusHookLine is the message of the log line a census records' hook writes when a hold catches
// a reach and when it releases it (step held, released) and when a relay socket's handler has
// returned (step signalled, with the socket's pairing), its hook and step in their fields.
const CensusHookLine = "census record hook"

// EventLogWriterHold is the hold Options.Holds names to hold the listener's event Log's writer from
// the Log's start, before any line or census record is queued, until ReleaseEventLog (cmd/listener's
// event_log_hooks_control.go).
const EventLogWriterHold = "event-log-writer"

// The kinds of the control stream's events (Event.Kind).
const (
	// EventReached: a reach of a barrier a hold caught; it waits.
	EventReached = "reached"
	// EventReleased: a caught reach went on at its hold's release, or the listener's stop. The
	// released event of listener-before-ownership-drain is the relay loop's release.
	EventReleased = "released"
	// EventCanceled: a caught reach went on because the context it waited on ended.
	EventCanceled = "canceled"
	// EventLoopPass: the relay loop finished the work of one wake (Owned is its ownership then).
	EventLoopPass = "loop-pass"
	// EventStopAll: the relay loop cancelled every relay (Reason).
	EventStopAll = "stop-all"
	// EventGainStart: the relay loop, holding the binding newly, starts the relays of Sessions
	// sessions.
	EventGainStart = "gain-start"
	// EventPullRequest: a relay's pull published a request, or tried to (Request).
	EventPullRequest = "pull-request"
	// EventRunExit: a run finished its relay accounting and exit bookkeeping (Reason).
	EventRunExit = "run-exit"
	// EventBindHolderRead: an acquisition read found another process holding the binding.
	EventBindHolderRead       = "bind-holder-read"
	EventSocketCheckArmed     = "relay-socket-check-armed"
	EventSocketCheckCompleted = "relay-socket-check-completed"
	EventSocketWatchExited    = "relay-socket-watch-exited"
	// EventKVLoopsWait: the ordered stop came to its wait for the key-value loops.
	EventKVLoopsWait = "kv-loops-wait"
)

// Point is what a barrier is reached for, and Selector what a hold catches reaches by: each field a
// selector sets must equal the reach's, and a selector that sets none holds the barrier
// process-wide.
type Point struct {
	SessionID   string `json:"session_id,omitempty"`
	RelayID     string `json:"relay_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	BindID      string `json:"bind_id,omitempty"`
	Acquisition uint64 `json:"acquisition,omitempty"`
	SocketID    uint64 `json:"socket_id,omitempty"`
}

// Selector picks the reaches a hold catches (Point).
type Selector = Point

// Hold is a hold armed on the listener: it catches every reach of Barrier its Selector selects until
// it is released, and Reached is every reach it held when it was read.
type Hold struct {
	ID       string   `json:"id"`
	Barrier  string   `json:"barrier"`
	Selector Selector `json:"selector"`
	Reached  []Point  `json:"reached"`
}

// Boundary is what a relay's consumer start read, as relay-after-restart-before-pull's events
// report it. LastSeq is the stream's last sequence the start read, the reading the relay's
// boundary takes, unless the start had messages put back and read a later delivered position.
type Boundary struct {
	LastSeq  uint64 `json:"last_seq"`
	StartSeq uint64 `json:"start_seq"`
	AckFloor uint64 `json:"ack_floor"`
	Created  bool   `json:"created"`
	Kept     bool   `json:"kept"`
	StreamID string `json:"stream_id,omitempty"`
}

// PullRequest is one pull request a relay's pull sent or was about to send: its consumer, the inbox
// the server answers it on, its ordinal among the pull's requests from 1, its kind ("first" or
// "renewal"), and the error of its publish, "" for none.
type PullRequest struct {
	Consumer string `json:"consumer"`
	Inbox    string `json:"inbox"`
	Ordinal  uint64 `json:"ordinal"`
	Kind     string `json:"kind"`
	Error    string `json:"error,omitempty"`
}

// SocketCheck describes a socket watch boundary on its lifecycle and watch clocks.
type SocketCheck struct {
	Ordinal    uint64    `json:"ordinal"`
	At         time.Time `json:"at"`
	NextWatch  time.Time `json:"next_watch,omitempty"`
	NextExpiry time.Time `json:"next_expiry,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	Code       int       `json:"code,omitempty"`
	Reason     string    `json:"reason,omitempty"`
}

// Event is one event of the listener's control stream, numbered by Seq in the one order of the
// whole process.
type Event struct {
	Seq     uint64 `json:"seq"`
	Kind    string `json:"kind"`
	Barrier string `json:"barrier,omitempty"`
	Hold    string `json:"hold,omitempty"`
	Point
	Boundary *Boundary    `json:"boundary,omitempty"`
	Request  *PullRequest `json:"request,omitempty"`
	Owned    *bool        `json:"owned,omitempty"`
	Reason   string       `json:"reason,omitempty"`
	Sessions *int         `json:"sessions,omitempty"`
	Socket   *SocketCheck `json:"socket,omitempty"`
}

// Clock is the listener's controlled clock as the control server reads it: its present, and the
// deadline of every timer pending on it.
type Clock struct {
	Now   time.Time   `json:"now"`
	Armed []time.Time `json:"armed"`
}

// Control is a client of a listener's observation control server.
type Control struct {
	base   string
	client *http.Client
}

// NewControl is a client of the control server at addr, a host and port, on a transport of its own
// whose idle connections close when the test ends.
func NewControl(t testing.TB, addr string) *Control {
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &Control{base: "http://" + addr, client: &http.Client{Transport: transport}}
}

// Arm arms a hold of barrier for selector and returns it.
func (c *Control) Arm(t testing.TB, barrier string, selector Selector) Hold {
	t.Helper()
	body, err := json.Marshal(struct {
		Barrier string `json:"barrier"`
		Selector
	}{barrier, selector})
	if err != nil {
		t.Fatalf("listenertest: encode a hold of %s: %v", barrier, err)
	}
	var hold Hold
	c.call(t, http.MethodPost, "/test/holds", body, http.StatusCreated, &hold)
	return hold
}

// Holds is every hold armed, in the order they were armed, with the reaches each holds now.
func (c *Control) Holds(t testing.TB) []Hold {
	t.Helper()
	var answer struct {
		Holds []Hold `json:"holds"`
	}
	c.call(t, http.MethodGet, "/test/holds", nil, http.StatusOK, &answer)
	return answer.Holds
}

// Release releases the hold id: every reach it holds goes on.
func (c *Control) Release(t testing.TB, id string) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/holds/"+url.PathEscape(id)+"/release", nil, http.StatusNoContent, nil)
}

// ArmCensusHook arms the census records' hook for its next reach (CensusHookBeforeWrapper and the
// rest).
func (c *Control) ArmCensusHook(t testing.TB, hook string) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/census-record-hooks/"+url.PathEscape(hook)+"/arm", nil, http.StatusNoContent, nil)
}

// ReleaseCensusHook lets the reach the census records' hook holds go on, or disarms the hook where
// no reach took it yet. The process can end as soon as a reach goes on, so the listener answers first, and
// the reach can go on a moment after the return.
func (c *Control) ReleaseCensusHook(t testing.TB, hook string) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/census-record-hooks/"+url.PathEscape(hook)+"/release", nil, http.StatusNoContent, nil)
}

// HoldEventLog holds the listener's event Log's writer, and returns once the writer has written
// what was queued before the hold and reached it.
func (c *Control) HoldEventLog(t testing.TB) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/event-log/hold", nil, http.StatusNoContent, nil)
}

// ReleaseEventLog releases the hold of the listener's event Log's writer, from HoldEventLog or
// EventLogWriterHold.
func (c *Control) ReleaseEventLog(t testing.TB) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/event-log/release", nil, http.StatusNoContent, nil)
}

// HeldEventLog counts the lines and records that wait behind the hold of the listener's event Log's
// writer, by their message. It answers false where ctx ended before the listener answered.
func (c *Control) HeldEventLog(t testing.TB, ctx context.Context) (held map[string]int, ok bool) {
	t.Helper()
	ok = c.callWithin(t, ctx, http.MethodGet, "/test/event-log/held", nil, http.StatusOK, &held)
	return held, ok
}

// CloseV1Socket closes the socket the listener serves /v1 on, so its HTTP server's Serve returns
// that close's error and the listener comes to its ordered stop.
func (c *Control) CloseV1Socket(t testing.TB) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/v1-socket/close", nil, http.StatusNoContent, nil)
}

// Events is every event numbered after after, as the listener holds them now.
func (c *Control) Events(t testing.TB, after uint64) []Event {
	t.Helper()
	return c.events(t, testwait.Context(t), after, 0)
}

// Seq is the number of the last event the listener recorded, 0 for none: a test reads it before an
// action and awaits the action's events after it.
func (c *Control) Seq(t testing.TB) uint64 {
	t.Helper()
	var seq uint64
	for {
		events := c.Events(t, seq)
		if len(events) == 0 {
			return seq
		}
		seq = events[len(events)-1].Seq
	}
}

// Await is the first event numbered after after that match accepts, waiting for the listener to
// record it through the shared wait, and failing the test by what at its give-up with every event
// the wait read.
func (c *Control) Await(t testing.TB, after uint64, what string, match func(Event) bool) Event {
	t.Helper()
	event, found := c.AwaitWithin(t, testwait.Context(t), after, what, match)
	if !found {
		t.Fatalf("listenertest: the listener never recorded %s", what)
	}
	return event
}

// AwaitWithin is Await under ctx, returning false instead of failing the test when ctx ends.
// It logs the events it read on a timeout, so a test can collect several missing observations
// without losing the evidence of an earlier wait.
func (c *Control) AwaitWithin(t testing.TB, ctx context.Context, after uint64, what string, match func(Event) bool) (Event, bool) {
	t.Helper()
	var seen []string
	for {
		events := c.events(t, ctx, after, time.Second)
		for _, event := range events {
			if match(event) {
				return event, true
			}
			seen = append(seen, fmt.Sprintf("%+v", event))
			after = event.Seq
		}
		if ctx.Err() != nil {
			t.Logf("listenertest: the listener never recorded %s; the events it recorded meanwhile:\n%s", what, strings.Join(seen, "\n"))
			return Event{}, false
		}
	}
}

// AwaitReached is the reached event of the hold, the first after after, waited for as Await does.
func (c *Control) AwaitReached(t testing.TB, after uint64, hold Hold) Event {
	t.Helper()
	return c.Await(t, after, fmt.Sprintf("a reach of %s caught by hold %s (%+v)", hold.Barrier, hold.ID, hold.Selector), func(event Event) bool {
		return event.Kind == EventReached && event.Hold == hold.ID
	})
}

func (c *Control) events(t testing.TB, ctx context.Context, after uint64, wait time.Duration) []Event {
	t.Helper()
	path := "/test/events?after=" + strconv.FormatUint(after, 10)
	if wait > 0 {
		path += "&wait=" + wait.String()
	}
	var answer struct {
		Events []Event `json:"events"`
	}
	if !c.callWithin(t, ctx, http.MethodGet, path, nil, http.StatusOK, &answer) {
		return nil
	}
	return answer.Events
}

// Clock reads the listener's controlled clock.
func (c *Control) Clock(t testing.TB) Clock {
	t.Helper()
	var clock Clock
	c.call(t, http.MethodGet, "/test/clock", nil, http.StatusOK, &clock)
	return clock
}

// Advance moves the listener's controlled clock d forward, firing every timer due by then, and
// reads it.
func (c *Control) Advance(t testing.TB, d time.Duration) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"advance": d.String()})
}

// SetClock moves the listener's controlled clock to at, and reads it.
func (c *Control) SetClock(t testing.TB, at time.Time) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"set": at})
}

// NamedClock reads one controlled clock; an empty name selects presence.
func (c *Control) NamedClock(t testing.TB, name string) Clock {
	t.Helper()
	var clock Clock
	c.call(t, http.MethodGet, "/test/clock?name="+url.QueryEscape(name), nil, http.StatusOK, &clock)
	return clock
}

// AdvanceNamed moves one controlled clock forward and reads its pending timers.
func (c *Control) AdvanceNamed(t testing.TB, name string, d time.Duration) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"name": name, "advance": d.String()})
}

// SetNamedClock rejects backward moves for named clocks. An empty name retains legacy presence behavior.
func (c *Control) SetNamedClock(t testing.TB, name string, at time.Time) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"name": name, "set": at})
}

func (c *Control) moveClock(t testing.TB, move map[string]any) Clock {
	t.Helper()
	body, err := json.Marshal(move)
	if err != nil {
		t.Fatalf("listenertest: encode the clock's move %v: %v", move, err)
	}
	var clock Clock
	c.call(t, http.MethodPost, "/test/clock", body, http.StatusOK, &clock)
	return clock
}

func (c *Control) call(t testing.TB, method, path string, body []byte, want int, answer any) {
	t.Helper()
	if !c.callWithin(t, testwait.Context(t), method, path, body, want, answer) {
		t.Fatalf("listenertest: %s %s had no answer by the shared wait's give-up", method, path)
	}
}

func (c *Control) callWithin(t testing.TB, ctx context.Context, method, path string, body []byte, want int, answer any) bool {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("listenertest: %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		t.Fatalf("listenertest: %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		t.Fatalf("listenertest: %s %s: read the answer: %v", method, path, err)
	}
	if response.StatusCode != want {
		t.Fatalf("listenertest: %s %s answered %d, want %d: %s", method, path, response.StatusCode, want, raw)
	}
	if answer != nil {
		if err := json.Unmarshal(raw, answer); err != nil {
			t.Fatalf("listenertest: %s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return true
}
