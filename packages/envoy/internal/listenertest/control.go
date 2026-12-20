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

	"github.com/sjawhar/envoy/internal/testwait"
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
	BarrierCensusBeforeFetch                     = "census-before-fetch"
	BarrierCensusBeforeCommit                    = "census-before-commit"
	BarrierCensusAfterCommit                     = "census-after-commit"
	BarrierCensusAfterStart                      = "census-after-start"
	BarrierFloorBeforeCommit                     = "floor-before-commit"
	BarrierFloorAfterCommitBeforePublish         = "floor-after-commit-before-publish"
	BarrierFloorAfterPublish                     = "floor-after-publish"
	BarrierFloorBeforeHeard                      = "floor-before-heard"
	BarrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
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
	BarrierCensusBeforeFetch,
	BarrierCensusBeforeCommit,
	BarrierCensusAfterCommit,
	BarrierCensusAfterStart,
	BarrierFloorBeforeCommit,
	BarrierFloorAfterCommitBeforePublish,
	BarrierFloorAfterPublish,
	BarrierFloorBeforeHeard,
	BarrierRegistrationAfterMarkBeforeEntryWrite,
	BarrierAPIAttemptRecorded,
	BarrierAPIAnswerBeforeAccounting,
	BarrierAPIAnswerAccounted,
	BarrierAPIRawRefusalBeforeAccounting,
	BarrierAPICutCopied,
	BarrierAPIStartupComplete,
	BarrierAPIPeriodicBeforeWork,
	BarrierAPIOperationSettled,
	BarrierAPIResetRequestParked,
	BarrierAPIResetBeforeAccounting,
	BarrierConsumerNamesBeforePage,
	BarrierConsumerNamesAfterFailure,
}

// The census records' hooks of the listener's observation build, as the control server's
// census-record-hooks routes name them (cmd/listener's census_record_hooks_control.go says where
// each is): holds, which wait from a reach until their release, the two panics of a registration,
// one registration served without the record wrapper, and the line each relay socket writes once
// it has left the pending count, which no test arms.
const (
	CensusHookBeforeWrapper         = "registration-before-wrapper"
	CensusHookPanicBeforeStatus     = "registration-panic-before-status"
	CensusHookPanicAfterCommit      = "registration-panic-after-commit"
	CensusHookWithoutWrapper        = "registration-without-wrapper"
	CensusHookBeforeIssue           = "registration-before-issue"
	CensusHookRecordHeld            = "registration-record-held"
	CensusHookProcessTicker         = "process-record-ticker"
	CensusHookSocketInUpgrade       = "socket-in-upgrade"
	CensusHookSocketBeforeAttach    = "socket-before-attach"
	CensusHookSocketLeft            = "socket-left"
	CensusHookStoppingBeforePending = "stopping-before-pending"
	CensusHookExit                  = "exit"
)

// CensusHookLine is the message of the log line a census records' hook writes when a hold catches
// a reach and when it releases it (step held, released) and when a relay socket has left the
// pending count (step signalled, with the socket's pairing), its hook and step in their fields.
const CensusHookLine = "census record hook"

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
	// EventPassed: a reach of census-before-fetch, census-after-start or one of the floor's three
	// barriers went on at once, since no hold caught it (Census, or Floor).
	EventPassed = "passed"
	// EventCensusBatchSettled: the census is done with a batch it fetched (Census, whose End
	// names the batch's end). It is a report, never a hold.
	EventCensusBatchSettled = "census-batch-settled"
	// EventRunExit: a run finished its relay accounting and exit bookkeeping (Reason).
	EventRunExit = "run-exit"
	// EventBindHolderRead: an acquisition read found another process holding the binding.
	EventBindHolderRead       = "bind-holder-read"
	EventBindingReadSettled   = "binding-read-settled"
	EventBindingProbeReturned = "binding-probe-returned"
	BindingReadFailed         = "failed"
	BindingReadPositive       = "positive"
)

// The ends of a batch the census fetched, as an EventCensusBatchSettled event's Census.End names
// them.
const (
	// CensusEndAcknowledged: the batch is recorded, where it held a message to count, and
	// acknowledged.
	CensusEndAcknowledged = "acknowledged"
	// CensusEndDroppedAtPinCheck: the durable's pinned client was not the batch's pin id, so nothing
	// of the batch is counted or acknowledged.
	CensusEndDroppedAtPinCheck = "dropped-at-pin-check"
	// CensusEndDroppedAtRefusedCommit: the batch was counted, its commit was refused and the
	// listener no longer held the pin, so nothing of it is recorded or acknowledged.
	CensusEndDroppedAtRefusedCommit = "dropped-at-refused-commit"
	// CensusEndRecordedInNewCount: the batch was counted, its commit found no record, and the new
	// count the listener started records it; it is acknowledged.
	CensusEndRecordedInNewCount = "recorded-in-new-count"
	// CensusEndLeft: the batch is left unacknowledged for the server to deliver again, and nothing
	// of it is recorded.
	CensusEndLeft = "left-unacknowledged"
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
	Family      string `json:"family,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Caller      string `json:"caller,omitempty"`
	Offset      string `json:"offset,omitempty"`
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
// boundary takes.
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

// CensusReport is what the census reports at one of its boundaries: Nonce the nonce of the census
// record its engine holds there (at census-before-commit the record the commit writes over, at
// census-after-commit and census-after-start the commit just made), FirstSeq and LastSeq the lowest
// and highest stream sequence of the batch in hand (both 0 at census-before-fetch), and End the end
// of a batch an EventCensusBatchSettled event reports.
type CensusReport struct {
	Nonce    string `json:"nonce,omitempty"`
	FirstSeq uint64 `json:"first_seq,omitempty"`
	LastSeq  uint64 `json:"last_seq,omitempty"`
	End      string `json:"end,omitempty"`
}

// FloorReport is what the floor counting reports at one of its commit's boundaries: the nonce and
// revision of the floor checkpoint the commit writes over at floor-before-commit (both empty where
// the bucket holds none), and of the commit that landed at floor-after-commit-before-publish and
// floor-after-publish. At floor-before-heard it is the revision alone of the record the census
// store's watcher delivered.
type FloorReport struct {
	Nonce    string `json:"nonce,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}

// CensusRecord is the census record a listener serves, as the control server reads it from the
// listener's census store with no request: Served says the store serves a snapshot, Epoch and
// Bucket name the bucket incarnation it was read from, as the store's watcher counts them and by
// the creation time of its stream, and Record is the census record that incarnation holds, nil
// where it holds none.
type CensusRecord struct {
	Served bool            `json:"served"`
	Epoch  uint64          `json:"epoch,omitempty"`
	Bucket *time.Time      `json:"bucket,omitempty"`
	Record *CensusFrontier `json:"record,omitempty"`
}

// CensusFrontier is a census record as CensusRecord carries it, with the revision it is stored at.
type CensusFrontier struct {
	Revision          uint64    `json:"revision"`
	Nonce             string    `json:"nonce"`
	Stream            string    `json:"stream"`
	BaselineSequence  uint64    `json:"baseline_sequence"`
	BaselineWrittenAt time.Time `json:"baseline_written_at"`
	Frontier          uint64    `json:"frontier"`
	Awaited           []uint64  `json:"awaited"`
	Uncounted         uint64    `json:"uncounted"`
}

// Event is one event of the listener's control stream, numbered by Seq in the one order of the
// whole process.
type Event struct {
	Seq     uint64         `json:"seq"`
	Kind    string         `json:"kind"`
	Barrier string         `json:"barrier,omitempty"`
	Hold    string         `json:"hold,omitempty"`
	Binding *BindingReport `json:"binding,omitempty"`
	Point
	Boundary *Boundary     `json:"boundary,omitempty"`
	Request  *PullRequest  `json:"request,omitempty"`
	Census   *CensusReport `json:"census,omitempty"`
	Floor    *FloorReport  `json:"floor,omitempty"`
	Owned    *bool         `json:"owned,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Sessions *int          `json:"sessions,omitempty"`
	API      *APIReport    `json:"api,omitempty"`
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
// no reach took it yet.
func (c *Control) ReleaseCensusHook(t testing.TB, hook string) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/census-record-hooks/"+url.PathEscape(hook)+"/release", nil, http.StatusNoContent, nil)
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

// events reads the events after after, waiting up to wait for one when there is none yet. A read
// that ctx ends answers none.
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

// CensusRecord reads the census record the listener serves now.
func (c *Control) CensusRecord(t testing.TB) CensusRecord {
	t.Helper()
	var record CensusRecord
	c.call(t, http.MethodGet, "/test/census", nil, http.StatusOK, &record)
	return record
}

// call sends one request to the control server within the shared wait and decodes its answer into
// answer, nil for none, failing the test on any status but want.
func (c *Control) call(t testing.TB, method, path string, body []byte, want int, answer any) {
	t.Helper()
	if !c.callWithin(t, testwait.Context(t), method, path, body, want, answer) {
		t.Fatalf("listenertest: %s %s had no answer by the shared wait's give-up", method, path)
	}
}

// callWithin is call within ctx: it reports false, failing nothing, when ctx ended first.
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

// BindingReport keeps a raw read's result separate from the probe's health return.
type BindingReport struct {
	Result  string    `json:"result,omitempty"`
	Error   string    `json:"error,omitempty"`
	Started time.Time `json:"started,omitempty"`
	Subject string    `json:"subject,omitempty"`
}

// MetricClock reads only the metric-freshness clock, not the presence or list scheduler's clock.
func (c *Control) MetricClock(t testing.TB) Clock {
	t.Helper()
	var clk Clock
	c.call(t, http.MethodGet, "/test/metric-clock", nil, http.StatusOK, &clk)
	return clk
}

// AdvanceMetricClock moves metric freshness alone, leaving all native deadlines unchanged.
func (c *Control) AdvanceMetricClock(t testing.TB, d time.Duration) Clock {
	t.Helper()
	body, err := json.Marshal(map[string]string{"advance": d.String()})
	if err != nil {
		t.Fatal(err)
	}
	var clk Clock
	c.call(t, http.MethodPost, "/test/metric-clock", body, http.StatusOK, &clk)
	return clk
}

// ProbeBinding starts the production durable probe with its raw evidence observer, without
// changing delivery ownership. EventBindingProbeReturned reports its eventual health return.
func (c *Control) ProbeBinding(t testing.TB) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/binding-probe", nil, http.StatusAccepted, nil)
}
