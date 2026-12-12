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

	"github.com/sjawhar/envoy/internal/store"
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
	BarrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
	BarrierRegistrationBeforeConfirm             = "registration-before-confirm"
	// BarrierRelayAfterExitBeforeDone holds a run that returned on its own, after it marked itself
	// returning and before its done channel closes: a registration applied meanwhile replaces it
	// with a run of cause returning.
	BarrierRelayAfterExitBeforeDone = "relay-after-exit-before-done"
)

// GateRelayBeforeFirstStart is the observation build's gate on the making of a new relay of a
// session, which a test arms by session id (ArmStartHolds): an attempt to make a new relay of a
// held session is refused before the relay's id, record, move or run exist, and is reported
// (EventStartHeld, StartHolds). A run that replaces a run of a relay that exists is not held. The
// gate releases no session: a discard (DiscardStartHolds), or the listener's stop, marks a held
// session discarded, and it is still refused.
const GateRelayBeforeFirstStart = "relay-before-first-start"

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
	BarrierRegistrationAfterMarkBeforeEntryWrite,
	BarrierRegistrationBeforeConfirm,
	BarrierRelayAfterExitBeforeDone,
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
	// EventStartHeld: relay-before-first-start refused an attempt to make a new relay of the
	// event's session (Point.SessionID); its Barrier names the gate.
	EventStartHeld = "start-held"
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
// floor-after-publish.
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

// StartHoldAck is the listener's answer to an arm of relay-before-first-start: its instance id
// (ENVOY_INSTANCE_ID, or its host name), which names the process generation that answers, the
// process id its relay log records carry (process_id), and every session the gate holds now,
// sorted, with their count.
type StartHoldAck struct {
	Gate       string   `json:"gate"`
	Instance   string   `json:"instance"`
	ProcessID  string   `json:"process_id"`
	SessionIDs []string `json:"session_ids"`
	Count      int      `json:"count"`
}

// StartHold is one session relay-before-first-start holds: Engaged once an attempt to make a new
// relay of it met the gate, FirstAttempt that attempt's time on the listener's wall clock,
// Attempts how many met it, and Discarded once a discard or the listener's stop marked it denied
// for good, which is still refused.
type StartHold struct {
	SessionID    string     `json:"session_id"`
	Engaged      bool       `json:"engaged"`
	FirstAttempt *time.Time `json:"first_attempt,omitempty"`
	Attempts     int        `json:"attempts"`
	Discarded    bool       `json:"discarded"`
}

// StartHoldReport is relay-before-first-start's report, and its answer to a discard: the
// listener's instance id and process id, as StartHoldAck names them, and every session the gate
// holds, sorted by id.
type StartHoldReport struct {
	Gate      string      `json:"gate"`
	Instance  string      `json:"instance"`
	ProcessID string      `json:"process_id"`
	Holds     []StartHold `json:"holds"`
}

// Hold is the session's hold in the report, and whether the gate holds the session.
func (r StartHoldReport) Hold(sessionID string) (StartHold, bool) {
	for _, hold := range r.Holds {
		if hold.SessionID == sessionID {
			return hold, true
		}
	}
	return StartHold{}, false
}

// startGatePath is relay-before-first-start's route on the control server.
const startGatePath = "/test/gates/" + GateRelayBeforeFirstStart

// ArmStartHolds holds every new relay of each of sessionIDs at relay-before-first-start, and
// returns the listener's answer, given once the gate holds them.
func (c *Control) ArmStartHolds(t testing.TB, sessionIDs ...string) StartHoldAck {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"session_ids": sessionIDs})
	if err != nil {
		t.Fatalf("listenertest: encode the sessions to hold %v: %v", sessionIDs, err)
	}
	var ack StartHoldAck
	c.call(t, http.MethodPost, startGatePath, body, http.StatusCreated, &ack)
	return ack
}

// StartHolds reads relay-before-first-start's report.
func (c *Control) StartHolds(t testing.TB) StartHoldReport {
	t.Helper()
	var report StartHoldReport
	c.call(t, http.MethodGet, startGatePath, nil, http.StatusOK, &report)
	return report
}

// DiscardStartHolds marks every session relay-before-first-start holds discarded, still refused,
// and returns the report after it.
func (c *Control) DiscardStartHolds(t testing.TB) StartHoldReport {
	t.Helper()
	var report StartHoldReport
	c.call(t, http.MethodPost, startGatePath+"/discard", nil, http.StatusOK, &report)
	return report
}

// RecipientRow is recipient-row-observed, the listener's read-only report of a session's interest
// row as delivery judges it: Row the interest copy's cached row, nil where it holds none, and
// RowSHA256 the hex SHA-256 of that row as encoding/json writes a store.Interest; Known and
// KnownTopics the known-session record's; Filter the consumer filter delivery builds from the
// cached row and LeftOut the topics that filter leaves out by its fourth or fifth kind. For a
// subject, RowKeeps and KnownKeeps are the recipient judgment over the row's and the record's
// topics, and Counted whether the recipient walk of the census and the publish count visits the
// session; all three are nil for a report asked with no subject.
type RecipientRow struct {
	SessionID   string          `json:"session_id"`
	Subject     string          `json:"subject,omitempty"`
	Row         *store.Interest `json:"row,omitempty"`
	RowSHA256   string          `json:"row_sha256,omitempty"`
	Known       bool            `json:"known"`
	KnownTopics []string        `json:"known_topics,omitempty"`
	Filter      []string        `json:"filter"`
	LeftOut     []string        `json:"left_out"`
	RowKeeps    *bool           `json:"row_keeps,omitempty"`
	KnownKeeps  *bool           `json:"known_keeps,omitempty"`
	Counted     *bool           `json:"counted,omitempty"`
}

// RecipientRowObserved reads recipient-row-observed for sessionID, judged for subject where it is
// not empty.
func (c *Control) RecipientRowObserved(t testing.TB, sessionID, subject string) RecipientRow {
	t.Helper()
	query := url.Values{"session_id": {sessionID}}
	if subject != "" {
		query.Set("subject", subject)
	}
	var row RecipientRow
	c.call(t, http.MethodGet, "/test/recipient-row-observed?"+query.Encode(), nil, http.StatusOK, &row)
	return row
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

// BindingReport keeps a raw read's result separate from the probe's health return. Generation is
// the binding generation the read began on: the bind id of the listener's latest successful bind
// then, the id that bind's relay log record carries.
type BindingReport struct {
	Result     string    `json:"result,omitempty"`
	Error      string    `json:"error,omitempty"`
	Started    time.Time `json:"started,omitempty"`
	Subject    string    `json:"subject,omitempty"`
	Generation string    `json:"generation,omitempty"`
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
