package envoyload

// receipts.go is H10's receipt comparison (COUNTERS.md, "A relay and its boundary", "The bracket
// check", "The split", "Replies after a forget", "Open receipts", "Moves", "The move excess",
// "Missing records and relay ids" and "Not available").
//
// It keys each relay by the relay id of the listeners' relay log records (listener_log.go) and
// gives each receipt the relay live at the receipt's time in the listener process whose reply
// inbox the frame's reply subject names. That inbox is a plain inbox the listener's
// session-consumer connection subscribes (cmd/listener's sessionReplyInbox), not one under the
// inbox prefix the driver gave the process, so the process is the one whose connection subscribes
// the inbox in the /connz reads, told by the connection's NATS user (ProgramLifetimes.BySubscriber).
// It splits each relay's first receipts by the relay's boundary at the receipt's time, classes each
// relay's receipts at each relay end and scrape by the acknowledgement tap and the transcripts,
// tells each move's kind (machine from the two relays' machine ids, binding from binding.go's
// verdicts), sums the move excess, and checks every record against the harness's own events and
// stream reads. It fills comparison.receipts, gives compare.go its harness values of delivered,
// the hand-over receipts, the open receipts, the machine moves and the relay replies, names each
// comparison a build before the delivery change cannot make, and registers the readers of the
// clauses that section decides, the copy that drops a relay start's move kind, and the finalizer
// that compares each relay end the listeners write at the run's end.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The classes of a first receipt (comparison-v1's receipts.receipts[].class), of an open set's
// comparison time (receipts.open_sets[].kind), of a move (receipts.moves[].kind) and of how the
// harness saw a move (receipts.moves[].seen_by).
const (
	receiptOrdinary  = "ordinary"
	receiptHandover  = "handover"
	openAtRelayEnd   = "relay_end"
	openAtScrape     = "scrape"
	moveMachine      = "machine"
	moveBinding      = "binding"
	moveSeenByEvent  = "harness_event"
	moveSeenByRecord = "relay_start_record"
)

// The series whose harness values the receipt comparison gives (compare.go's inventory), beside
// openReceiptsSeries, the open-receipts gauge, and relayRepliesSeries of events_lifecycle.go.
const (
	receivedSeries = "envoy_session_delivery_outcomes_total"
	handoverSeries = "envoy_session_delivery_handover_receipts_total"
	openEndSeries  = "envoy_session_delivery_open_receipts_total"
	movesSeries    = "envoy_session_relay_moves_total"
)

// relayReplyWords are the word label's values of envoy_relay_replies_total, other last.
var relayReplyWords = []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak, "other"}

// killEvent is the event whose moves the copy CopyDropMoveKind takes a relay start from.
const killEvent = "kill_delivering_replica"

// RelayProcess is one listener process generation the driver started: its instance id, its
// machine id and its process id (the process_id its relay log records carry), and when the driver
// killed it, nil where it did not. A relay's process ids are the driver's record of its process,
// so a relay in a process the driver killed takes them from it.
type RelayProcess struct {
	InstanceID string
	MachineID  string
	ProcessID  string
	KilledAt   *time.Time
}

// ReceiptFrame is one frame a session took: its reply subject, the stored sequence it carries and
// when the session took it.
type ReceiptFrame struct {
	SessionID    string
	ReplySubject string
	StreamSeq    uint64
	At           time.Time
}

// ReceiptReply is one reply a session sent on a frame's reply subject: the frame's stored
// sequence, the word (bus.RelayReply*) and when it went out. Withheld marks a reply the session's
// socket bridge wrote itself for a frame the edge withholds, which is no receipt and no reply of
// the session's.
type ReceiptReply struct {
	SessionID    string
	ReplySubject string
	StreamSeq    uint64
	Word         string
	At           time.Time
	Withheld     bool
}

// ReceiptAck is one acknowledgement on a session's consumer and when the tap took it.
type ReceiptAck struct {
	SessionAck
	At time.Time
}

// OpenGaugeScrape is one 10-second scrape of a listener generation's open-receipts gauge: when,
// and the value it served, nil for none.
type OpenGaugeScrape struct {
	Instance string
	At       time.Time
	Value    *float64
}

// HarnessMove is one move an event of the harness made (H7, "The moves"): the event's label, the
// moved session, the listener generation it moved to and when the event began.
type HarnessMove struct {
	Event     string
	SessionID string
	To        string
	At        time.Time
}

// ExpectedRecord is one relay log record an event the harness caused must cause (COUNTERS.md, "The
// records each caused event must cause"): the event's label, the listener generation that must
// write it, its session ("" for any), its kind and the causes it may name (none for any), the
// window it must lie in, and the event's evidence outside the records.
type ExpectedRecord struct {
	Event     string
	Instance  string
	SessionID string
	Kind      string
	Causes    []string
	From, To  time.Time
	Evidence  []string
}

// RecordCause is the event of the harness a relay_start or consumer_recreated record was caused
// by, as stream_reader.go's BracketRecord names it: the label the stream reader read around, and
// the side A event that caused it.
type RecordCause struct {
	CausedBy   string
	SideAEvent string
}

// ReceiptTaps is the completeness of the taps the receipts are read from: the slow-consumer
// advisories of the taps' connections, the consumer-sequence gaps the delivery tap found, and each
// other loss a tap reported (TapHealth.Check, ErrTapIncomplete).
type ReceiptTaps struct {
	SlowConsumerEvents int
	SequenceGaps       int
	Problems           []string
}

// ReceiptsInput is what the receipt comparison reads: the run's checks and whether its build
// predates the delivery change; every listener's relay log records, each record's line in its
// listener's output by the record's identity (recordIdentity; RecordLines makes both from
// ReadRelayLog's records), and the driver's record of its processes; the program map and the
// /connz reads that tell each reply inbox's process; the sessions' frames and replies; the
// acknowledgement tap's acknowledgements and the deliveries the listeners pulled; the taps'
// completeness; the stream reads and each record's cause; the records the harness's events must
// cause; the open-receipts gauge's scrapes and the final settled scrape's time; the harness's own
// moves; binding.go's true binding moves by relay id (BindingMoves(records).TrueMoveRelays); the
// program's delivered at the final settled scrape, summed over the listeners; the run's control
// patches; and forget_then_complete's session.
type ReceiptsInput struct {
	Checks            []string
	BeforeCounters    bool
	Records           []RelayRecord
	Lines             map[string]RecordLine
	Processes         []RelayProcess
	Lifetimes         *ProgramLifetimes
	Connz             []ConnzRead
	Frames            []ReceiptFrame
	Replies           []ReceiptReply
	Acks              []ReceiptAck
	Deliveries        []PulledDelivery
	Taps              ReceiptTaps
	Readings          StreamReadings
	Causes            func(RelayRecord) RecordCause
	Expected          []ExpectedRecord
	Scrapes           []OpenGaugeScrape
	FinalScrapeAt     time.Time
	HarnessMoves      []HarnessMove
	BindingMoveRelays map[string]bool
	Delivered         *float64
	Controls          []string
	ForgetCaseSession string
}

// RecordLines is the records of located and each one's line, by its identity, as ReceiptsInput
// takes them.
func RecordLines(located []LocatedRecord) ([]RelayRecord, map[string]RecordLine) {
	records, lines := make([]RelayRecord, 0, len(located)), make(map[string]RecordLine, len(located))
	for _, r := range located {
		records = append(records, r.RelayRecord)
		lines[recordIdentity(r.RelayRecord)] = r.Line
	}
	return records, lines
}

// ReceiptProcess is comparison-v1's process_ids: a listener process's machine id, process id and
// instance id.
type ReceiptProcess struct {
	MachineID  string  `json:"machine_id"`
	ProcessID  *string `json:"process_id"`
	InstanceID string  `json:"instance_id"`
}

// ReceiptRecordRow is one relay log record of a relay (comparison-v1's relay_record), each field
// its event does not carry null, the move kind a relay start names, and its line in its listener's
// output.
type ReceiptRecordRow struct {
	Event             string     `json:"event"`
	At                time.Time  `json:"at"`
	RunID             string     `json:"run_id"`
	Cause             *string    `json:"cause"`
	LastSeq           *uint64    `json:"last_seq"`
	Boundary          *uint64    `json:"boundary"`
	StreamSeqs        []uint64   `json:"stream_seqs"`
	OpenReceipts      *int       `json:"open_receipts"`
	BindID            *string    `json:"bind_id"`
	ConsumerCreated   *time.Time `json:"consumer_created"`
	ConsumerDelivered *uint64    `json:"consumer_delivered"`
	MoveCounted       *bool      `json:"move_counted"`
	MoveKind          *string    `json:"move_kind"`
	Line              RecordLine `json:"line"`
}

// ReceiptRelay is one relay (comparison.receipts.relays[]): its id, session and process, its
// records in time order, its boundary, the highest last_seq its start and recreations reported,
// and whether a kill the driver made ended it.
type ReceiptRelay struct {
	RelayID     string             `json:"relay_id"`
	SessionID   string             `json:"session_id"`
	Process     ReceiptProcess     `json:"process"`
	Records     []ReceiptRecordRow `json:"records"`
	Boundary    *uint64            `json:"boundary"`
	EndedByKill bool               `json:"ended_by_kill"`
}

// FirstReceipt is one first receipt of a stored message in a relay: a later receipt of it in the
// relay counts nothing and is not listed.
type FirstReceipt struct {
	RelayID      string    `json:"relay_id"`
	SessionID    string    `json:"session_id"`
	Stream       string    `json:"stream"`
	StreamSeq    uint64    `json:"stream_seq"`
	At           time.Time `json:"at"`
	Word         string    `json:"word"`
	Class        string    `json:"class"`
	ReplySubject string    `json:"reply_subject"`
}

// DoneAfterForget is one done reply a session sent for a frame a forget record of its relay
// named, written after the frame went out.
type DoneAfterForget struct {
	RelayID   string    `json:"relay_id"`
	SessionID string    `json:"session_id"`
	Stream    string    `json:"stream"`
	StreamSeq uint64    `json:"stream_seq"`
	At        time.Time `json:"at"`
}

// OpenSet is the receipts classed at one comparison time, a relay end or a scrape: the counts of
// each class, the bounds the program's value is held to (open for certain, and open for certain
// with the unsure added), and the verdict.
type OpenSet struct {
	At             time.Time  `json:"at"`
	Kind           string     `json:"kind"`
	RelayID        *string    `json:"relay_id"`
	InstanceID     string     `json:"instance_id"`
	ProgramValue   *float64   `json:"program_value"`
	OpenForCertain int        `json:"open_for_certain"`
	Unsure         int        `json:"unsure"`
	Completed      int        `json:"completed"`
	Lower          float64    `json:"lower"`
	Upper          float64    `json:"upper"`
	Verdict        RowVerdict `json:"verdict"`
	Reason         string     `json:"reason,omitempty"`
}

// RelayMove is one move: a relay start that takes a session over from another listener process.
type RelayMove struct {
	Kind      string         `json:"kind"`
	SessionID string         `json:"session_id"`
	RelayID   string         `json:"relay_id"`
	From      ReceiptProcess `json:"from"`
	To        ReceiptProcess `json:"to"`
	At        time.Time      `json:"at"`
	CausedBy  *string        `json:"caused_by"`
	SeenBy    string         `json:"seen_by"`
}

// MoveExcessShare is the excess the relay a move started adds.
type MoveExcessShare struct {
	RelayID string `json:"relay_id"`
	Kind    string `json:"kind"`
	Excess  int    `json:"excess"`
}

// MovesByKind counts the moves of each kind.
type MovesByKind struct {
	Machine int `json:"machine"`
	Binding int `json:"binding"`
}

// MoveExcess is comparison.receipts.excess: the sum of k − 1 over the pairs of a session and a
// stored message with an ordinary receipt, against the program's delivered less those pairs.
type MoveExcess struct {
	Total                  int               `json:"total"`
	Delivered              *float64          `json:"delivered"`
	DistinctPairs          int               `json:"distinct_pairs"`
	ByMove                 []MoveExcessShare `json:"by_move"`
	MovesByKind            MovesByKind       `json:"moves_by_kind"`
	PairsOnlyAfterHandover int               `json:"pairs_only_after_handover"`
	Verdict                RowVerdict        `json:"verdict"`
	Reason                 string            `json:"reason,omitempty"`
}

// MissingRecord is one record an event the harness caused must cause, and whether a listener
// wrote it.
type MissingRecord struct {
	Event    string     `json:"event"`
	At       time.Time  `json:"at"`
	Expected string     `json:"expected"`
	Found    bool       `json:"found"`
	Evidence []string   `json:"evidence"`
	Verdict  RowVerdict `json:"verdict"`
}

// ReceiptTapRecord is comparison.receipts.tap, with each loss it names.
type ReceiptTapRecord struct {
	Complete           bool     `json:"complete"`
	SlowConsumerEvents int      `json:"slow_consumer_events"`
	SequenceGaps       int      `json:"sequence_gaps"`
	Problems           []string `json:"problems"`
}

// MachineMoveCounts is the three machine counts reported beside the machine series and not judged
// (plan v3 of the issue): the true machine moves (relay starts whose session's previous relay ran
// on another machine), the false ones (starts naming machine with no such previous relay) and the
// missed ones (true moves whose start names another kind). A start naming no kind counts as none
// of them and fails the comparison.
type MachineMoveCounts struct {
	True              int        `json:"true"`
	False             int        `json:"false"`
	Missed            int        `json:"missed"`
	StartsWithoutKind []string   `json:"starts_without_kind"`
	Verdict           RowVerdict `json:"verdict"`
}

// ReceiptShare is the share of the receipts a planted control needs before its fault can show:
// the control's patch, which share, its value and its minimum, and pass or insufficient_evidence.
type ReceiptShare struct {
	Control string     `json:"control"`
	Share   string     `json:"share"`
	Value   *float64   `json:"value"`
	Minimum float64    `json:"minimum"`
	Verdict RowVerdict `json:"verdict"`
}

// ForgetCase is forget_then_complete's relay (H7, "The forget case"): its session and relay, what
// breaks the case (a second relay of the session, no forget record of cause pause, no relay end),
// and the open sets of its replica while the relay lived and at its end.
type ForgetCase struct {
	SessionID string    `json:"session_id"`
	RelayID   *string   `json:"relay_id"`
	Problems  []string  `json:"problems"`
	OpenSets  []OpenSet `json:"open_sets"`
}

// ReceiptsRecord is comparison.receipts (comparison-v1's $defs.receipts), with the machine counts,
// the problems of the relay ids and of the records' process ids, the unattributed receipts, the
// planted controls' shares, the forget case and the records with no line beside its fields.
type ReceiptsRecord struct {
	Relays           []ReceiptRelay    `json:"relays"`
	StreamReadings   StreamReadings    `json:"stream_readings"`
	Brackets         []StreamBracket   `json:"brackets"`
	Receipts         []FirstReceipt    `json:"receipts"`
	DoneAfterForget  []DoneAfterForget `json:"done_after_forget"`
	OpenSets         []OpenSet         `json:"open_sets"`
	Moves            []RelayMove       `json:"moves"`
	Excess           MoveExcess        `json:"excess"`
	MissingRecords   []MissingRecord   `json:"missing_records"`
	Tap              ReceiptTapRecord  `json:"tap"`
	MachineMoves     MachineMoveCounts `json:"machine_moves"`
	RelayProblems    []string          `json:"relay_problems"`
	Unattributed     []string          `json:"unattributed"`
	Shares           []ReceiptShare    `json:"shares"`
	ForgetCase       *ForgetCase       `json:"forget_case"`
	UnlocatedRecords []string          `json:"unlocated_records"`
}

// ReceiptsComparison is what the receipt comparison gives the record: comparison.receipts, nil
// for a build before the delivery change; the harness values it gives CompareSeries; and the
// comparisons such a build cannot make, each with its clause.
type ReceiptsComparison struct {
	Record       *ReceiptsRecord
	Harness      []HarnessValue
	NotAvailable []NotAvailableRow
}

// Section is comparison.receipts as its JSON, null where the comparison has no record.
func (c ReceiptsComparison) Section() (json.RawMessage, error) {
	if c.Record == nil {
		return jsonNull, nil
	}
	data, err := json.Marshal(c.Record)
	if err != nil {
		return nil, fmt.Errorf("comparison.receipts: %w", err)
	}
	return data, nil
}

// receiptComparisons names, by the part of a clause id after its check's prefix, the comparison
// of receipts, hand-overs and moves that clause reads, which a build before the delivery change
// cannot make.
var receiptComparisons = map[string]string{
	"receipts":      "the split: delivered against the ordinary receipts of every relay",
	"delivered":     "the split: delivered against the ordinary receipts of every relay",
	"handover":      "the split: the hand-over receipts against the receipts after a hand-over",
	"open":          "the open receipts at each relay end and scrape",
	"machine-moves": "the machine moves",
	"moves":         "the moves of each kind",
	"binding-rule":  "R1's rule over the bind records and the relay starts joined to them",
	"bind-records":  "each bind record against the harness's reads",
	"records":       "the relay log records and their relay ids",
	"excess":        "the move excess",
}

// notAvailableReason is why a build before the delivery change makes no receipt comparison.
const notAvailableReason = "a build before the delivery change writes no relay log record, so the comparison is not available, which is no pass"

// notAvailableRows is each comparison a build before the delivery change cannot make, one for
// each clause of checks that clauses.go marks BaselineNotAvailable.
func notAvailableRows(checks []string) []NotAvailableRow {
	var rows []NotAvailableRow
	for _, check := range checks {
		m, ok := CheckClauseManifest(check)
		if !ok {
			continue
		}
		for _, c := range m.Clauses {
			if c.Side != SideB || !c.BaselineNotAvailable || slices.ContainsFunc(rows, func(r NotAvailableRow) bool { return r.Clause == c.ID }) {
				continue
			}
			_, part, _ := strings.Cut(c.ID, ".")
			rows = append(rows, NotAvailableRow{Clause: c.ID, Comparison: cmp.Or(receiptComparisons[part], "the comparison of receipts, hand-overs and moves"), Reason: notAvailableReason})
		}
	}
	return rows
}

// boundaryStep is a relay's boundary from a time on.
type boundaryStep struct {
	at  time.Time
	seq uint64
}

// relayState is one relay as the records give it: its view in the record, when it started and
// ended, its boundary steps, its start, forget and end records, and the kind of the move that
// started it, "" for none.
type relayState struct {
	view     ReceiptRelay
	records  []RelayRecord
	start    time.Time
	end      time.Time
	ended    bool
	steps    []boundaryStep
	startRec RelayRecord
	forgets  []RelayRecord
	endRec   *RelayRecord
	moveKind string
}

func (r *relayState) id() string       { return r.view.RelayID }
func (r *relayState) instance() string { return r.view.Process.InstanceID }

// liveAt is whether the relay was live at t, from its start to its end.
func (r *relayState) liveAt(t time.Time) bool {
	return !t.Before(r.start) && (!r.ended || !t.After(r.end))
}

// boundaryAt is the relay's boundary at t: the highest last sequence its start and recreations
// reported by then.
func (r *relayState) boundaryAt(t time.Time) uint64 {
	var b uint64
	for _, s := range r.steps {
		if !s.at.After(t) {
			b = max(b, s.seq)
		}
	}
	return b
}

// forgotten is whether a forget record of the relay written after after and by until names seq.
func (r *relayState) forgotten(seq uint64, after, until time.Time) bool {
	return slices.ContainsFunc(r.forgets, func(f RelayRecord) bool {
		return f.At.After(after) && !f.At.After(until) && slices.Contains(f.StreamSeqs, seq)
	})
}

func (r *relayState) close(at time.Time, killed bool) {
	r.end, r.ended, r.view.EndedByKill = at, true, killed
	if killed {
		r.endRec = nil
	}
}

// relayIndex is a run's relays: by relay id, in the order they started, by listener generation
// and session, and each problem of the records' relay ids and process ids.
type relayIndex struct {
	byID     map[string]*relayState
	order    []*relayState
	byKey    map[string][]*relayState
	problems []string
}

func relayKey(instance, session string) string { return instance + "\x00" + session }

// relayAt is the relay of session live in instance at t, nil for none.
func (x relayIndex) relayAt(instance, session string, t time.Time) *relayState {
	for _, r := range x.byKey[relayKey(instance, session)] {
		if r.liveAt(t) {
			return r
		}
	}
	return nil
}

func (x *relayIndex) problemf(format string, args ...any) {
	x.problems = append(x.problems, fmt.Sprintf(format, args...))
}

// recordRow is r as a relay's record in the record.
func recordRow(r RelayRecord) ReceiptRecordRow {
	row := ReceiptRecordRow{Event: r.Event, At: r.At, RunID: r.RunID, ConsumerCreated: r.ConsumerCreated, ConsumerDelivered: r.ConsumerDelivered, MoveCounted: r.MoveCounted}
	if r.Cause != "" {
		row.Cause = new(r.Cause)
	}
	if r.BindID != "" {
		row.BindID = new(r.BindID)
	}
	switch r.Event {
	case relayEventStart:
		row.LastSeq = new(r.LastSeq)
		if r.MoveKind != "" {
			row.MoveKind = new(r.MoveKind)
		}
	case relayEventConsumerRecreated:
		row.LastSeq, row.Boundary = new(r.LastSeq), new(r.Boundary)
	case relayEventForget:
		row.StreamSeqs = nonNilSlice(slices.Clone(r.StreamSeqs))
	case relayEventEnd:
		row.OpenReceipts = new(r.OpenReceipts)
	}
	return row
}

// locateRows is the relays as the record writes them: each relay's record rows with their lines in
// their listener's output, by each record's identity in lines. A row whose record has no line is
// left out of its relay, never written without one, and named, which leaves the records and the
// move kinds incomplete. views are the relays of order, one for one.
func locateRows(views []ReceiptRelay, order []*relayState, lines map[string]RecordLine) ([]ReceiptRelay, []string) {
	unlocated := []string{}
	out := make([]ReceiptRelay, len(views))
	for i, view := range views {
		rows := make([]ReceiptRecordRow, 0, len(view.Records))
		for j, row := range view.Records {
			r := order[i].records[j]
			line, ok := lines[recordIdentity(r)]
			if !ok {
				unlocated = append(unlocated, fmt.Sprintf("the %s record at %s of relay %s at %s has no line in its listener's output", r.Event, r.At.Format(time.RFC3339Nano), r.RelayID, r.Instance))
				continue
			}
			row.Line = line
			rows = append(rows, row)
		}
		view.Records = rows
		out[i] = view
	}
	return out, unlocated
}

// buildRelays reads the relays from records, every listener's, in time order: a relay start makes
// a relay with a relay id not seen before; every other record belongs to the relay of its session
// live at its listener, and names that relay's id; a relay end ends it. A relay's process ids are
// the driver's record of its process, which the records must agree with. A relay live in a
// process the driver killed ends at the kill. Each record that breaks these rules is a problem.
func buildRelays(records []RelayRecord, processes []RelayProcess) relayIndex {
	procs := map[string]RelayProcess{}
	for _, p := range processes {
		procs[p.InstanceID] = p
	}
	sorted := slices.DeleteFunc(slices.Clone(records), func(r RelayRecord) bool { return r.Event == relayEventBind })
	slices.SortStableFunc(sorted, func(a, b RelayRecord) int { return a.At.Compare(b.At) })
	x := relayIndex{byID: map[string]*relayState{}, byKey: map[string][]*relayState{}}
	live := map[string]*relayState{}
	for _, r := range sorted {
		at := r.At.Format(time.RFC3339Nano)
		p, known := procs[r.Instance]
		if known && (p.MachineID != r.MachineID || p.ProcessID != r.ProcessID) {
			x.problemf("the %s record at %s of relay %s at %s names machine %s and process %s, and the driver's record of %s names machine %s and process %s",
				r.Event, at, r.RelayID, r.Instance, r.MachineID, r.ProcessID, r.Instance, p.MachineID, p.ProcessID)
		}
		key := relayKey(r.Instance, r.SessionID)
		if r.Event == relayEventStart {
			if _, seen := x.byID[r.RelayID]; seen {
				x.problemf("the relay_start at %s of %s at %s brings the relay id %s, which the run has seen before", at, r.SessionID, r.Instance, r.RelayID)
				continue
			}
			if prev := live[key]; prev != nil {
				x.problemf("relay %s of %s at %s started at %s while relay %s there had written no relay_end", r.RelayID, r.SessionID, r.Instance, at, prev.id())
				prev.close(r.At, false)
			}
			process := ReceiptProcess{MachineID: r.MachineID, ProcessID: new(r.ProcessID), InstanceID: r.Instance}
			if known {
				process.MachineID, process.ProcessID = p.MachineID, new(p.ProcessID)
			}
			rel := &relayState{view: ReceiptRelay{RelayID: r.RelayID, SessionID: r.SessionID, Process: process}, start: r.At, startRec: r}
			rel.steps = append(rel.steps, boundaryStep{r.At, r.LastSeq})
			rel.view.Records, rel.records = append(rel.view.Records, recordRow(r)), append(rel.records, r)
			x.byID[r.RelayID], live[key] = rel, rel
			x.order = append(x.order, rel)
			x.byKey[key] = append(x.byKey[key], rel)
			continue
		}
		rel := live[key]
		switch {
		case rel == nil:
			x.problemf("the %s record at %s of %s at %s names relay %s, and no relay of the session is live there", r.Event, at, r.SessionID, r.Instance, r.RelayID)
			continue
		case rel.id() != r.RelayID:
			x.problemf("the %s record at %s of %s at %s names relay %s, not its relay %s", r.Event, at, r.SessionID, r.Instance, r.RelayID, rel.id())
			continue
		}
		rel.view.Records, rel.records = append(rel.view.Records, recordRow(r)), append(rel.records, r)
		switch r.Event {
		case relayEventConsumerRecreated:
			rel.steps = append(rel.steps, boundaryStep{r.At, r.LastSeq})
		case relayEventForget:
			rel.forgets = append(rel.forgets, r)
		case relayEventEnd:
			rel.endRec = new(r)
			rel.close(r.At, false)
			delete(live, key)
		}
	}
	for _, rel := range x.order {
		p := procs[rel.instance()]
		if p.KilledAt != nil && !rel.start.After(*p.KilledAt) && (!rel.ended || rel.end.After(*p.KilledAt)) {
			rel.close(*p.KilledAt, true)
		}
		var b uint64
		for _, s := range rel.steps {
			b = max(b, s.seq)
		}
		rel.view.Boundary = new(b)
	}
	return x
}

// replyAttributor tells the listener generation of each reply inbox from the program map and the
// /connz reads, once for each inbox.
type replyAttributor struct {
	lifetimes *ProgramLifetimes
	reads     []ConnzRead
	cache     map[string]attribution
}

type attribution struct {
	instance string
	err      error
}

// instanceOf is the listener generation whose connection subscribes the reply inbox subject names,
// replyPrefix<session id>.<token>.
func (a *replyAttributor) instanceOf(session, subject string) (string, error) {
	key := subject
	if i := strings.LastIndexByte(subject, '.'); i >= 0 {
		if inbox, ok := strings.CutSuffix(subject[:i], "."+session); ok {
			key = inbox
		}
	}
	if got, ok := a.cache[key]; ok {
		return got.instance, got.err
	}
	var got attribution
	if a.lifetimes == nil {
		got.err = errors.New("the run has no program map to tell a reply inbox's process by")
	} else {
		g, _, err := a.lifetimes.BySubscriber(subject, a.reads)
		got = attribution{instance: g.InstanceID, err: err}
	}
	a.cache[key] = got
	return got.instance, got.err
}

// receiptKey is one stored message in one relay.
type receiptKey struct {
	relay string
	seq   uint64
}

// placedFrame is a frame and the relay live in its process at its time, nil for none.
type placedFrame struct {
	ReceiptFrame
	relay *relayState
}

// receiptState is the receipts of a run: the relays, each relay's first receipts, the done
// replies and the completing acknowledgements of each message in each relay, the done replies to
// forgotten frames, the replies by word, each unattributed receipt, and each loss of the taps.
type receiptState struct {
	relays       relayIndex
	firsts       []FirstReceipt
	byRelay      map[string][]FirstReceipt
	dones        map[receiptKey][]time.Time
	acks         map[receiptKey][]time.Time
	doneForgot   []DoneAfterForget
	words        map[string]float64
	unattributed []string
	tapProblems  []string
	// tapReason is the one reason every open set and value the taps' loss leaves incomplete
	// shares, "" where the taps are complete: a run has thousands of relay ends.
	tapReason string
}

// newReceiptState reads the receipts of in.
func newReceiptState(in ReceiptsInput) *receiptState {
	st := &receiptState{relays: buildRelays(in.Records, in.Processes), byRelay: map[string][]FirstReceipt{},
		dones: map[receiptKey][]time.Time{}, acks: map[receiptKey][]time.Time{}, words: map[string]float64{}}
	attributor := &replyAttributor{lifetimes: in.Lifetimes, reads: in.Connz, cache: map[string]attribution{}}
	frames := map[string]placedFrame{}
	for _, f := range in.Frames {
		pf := placedFrame{ReceiptFrame: f}
		if instance, err := attributor.instanceOf(f.SessionID, f.ReplySubject); err == nil {
			pf.relay = st.relays.relayAt(instance, f.SessionID, f.At)
		}
		frames[f.ReplySubject] = pf
	}
	replies := slices.Clone(in.Replies)
	slices.SortStableFunc(replies, func(a, b ReceiptReply) int { return a.At.Compare(b.At) })
	seen := map[receiptKey]bool{}
	for _, r := range replies {
		if r.Withheld {
			continue
		}
		word := r.Word
		if !slices.Contains(relayReplyWords[:4], word) {
			word = "other"
		}
		st.words[word]++
		if r.Word != bus.RelayReplyReceived && r.Word != bus.RelayReplyDone {
			continue
		}
		instance, err := attributor.instanceOf(r.SessionID, r.ReplySubject)
		if err != nil {
			st.unattributed = append(st.unattributed, fmt.Sprintf("the %s of %s at %s on %s: %v", r.Word, r.SessionID, r.At.Format(time.RFC3339Nano), r.ReplySubject, err))
			continue
		}
		rel := st.relays.relayAt(instance, r.SessionID, r.At)
		if rel == nil {
			continue
		}
		key := receiptKey{rel.id(), r.StreamSeq}
		if r.Word == bus.RelayReplyDone {
			st.dones[key] = append(st.dones[key], r.At)
			frame, ok := frames[r.ReplySubject]
			named := rel
			if ok && frame.relay != nil {
				named = frame.relay
			}
			if ok && named.forgotten(r.StreamSeq, frame.At, maxTime) {
				st.doneForgot = append(st.doneForgot, DoneAfterForget{RelayID: named.id(), SessionID: r.SessionID, Stream: bus.Stream, StreamSeq: r.StreamSeq, At: r.At})
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		class := receiptOrdinary
		if r.StreamSeq <= rel.boundaryAt(r.At) {
			class = receiptHandover
		}
		first := FirstReceipt{RelayID: rel.id(), SessionID: r.SessionID, Stream: bus.Stream, StreamSeq: r.StreamSeq, At: r.At, Word: r.Word, Class: class, ReplySubject: r.ReplySubject}
		st.firsts = append(st.firsts, first)
		st.byRelay[rel.id()] = append(st.byRelay[rel.id()], first)
	}
	joined, err := joinAcks(in.Acks, in.Deliveries, st.relays)
	if err != nil {
		st.tapProblems = append(st.tapProblems, err.Error())
	}
	for _, a := range joined {
		if a.Kind == AckPositive || a.Kind == AckNext {
			key := receiptKey{a.RelayID, a.StreamSeq}
			st.acks[key] = append(st.acks[key], a.At)
		}
	}
	st.tapProblems = append(st.tapProblems, in.Taps.Problems...)
	if n := in.Taps.SlowConsumerEvents; n > 0 {
		st.tapProblems = append(st.tapProblems, fmt.Sprintf("%d slow-consumer advisories of the taps' connections", n))
	}
	if n := in.Taps.SequenceGaps; n > 0 {
		st.tapProblems = append(st.tapProblems, fmt.Sprintf("%d gaps in the consumer sequences the delivery tap took", n))
	}
	st.tapReason = tapIncompleteReason(st.tapProblems)
	return st
}

// maxTime is later than every time of a run.
var maxTime = time.Unix(1<<62, 0)

// The classes of a receipt at a comparison time.
const (
	classCompleted = "completed"
	classOpen      = "open"
	classUnsure    = "unsure"
)

// classify is the class at at of rel's receipt of the message at seq: completed for certain where
// the tap took the relay's acknowledgement of it, for any frame, by at; otherwise open for certain
// where no done was sent for any of its frames by at; otherwise unsure, a done for a frame a
// forget record named included.
func (st *receiptState) classify(rel *relayState, seq uint64, at time.Time) string {
	key := receiptKey{rel.id(), seq}
	by := func(t time.Time) bool { return !t.After(at) }
	if slices.ContainsFunc(st.acks[key], by) {
		return classCompleted
	}
	if !slices.ContainsFunc(st.dones[key], by) {
		return classOpen
	}
	return classUnsure
}

// classes counts rel's receipts by their class at at.
func (st *receiptState) classes(rel *relayState, at time.Time) (open, unsure, completed int) {
	for _, f := range st.byRelay[rel.id()] {
		if f.At.After(at) {
			continue
		}
		switch st.classify(rel, f.StreamSeq, at) {
		case classCompleted:
			completed++
		case classOpen:
			open++
		default:
			unsure++
		}
	}
	return open, unsure, completed
}

// openSet is the open set at at of rels, held against program: incomplete where the taps lost a
// message or the program served no value, else the program's value from the open-for-certain
// count to that count with the unsure added, each end within 1%.
func (st *receiptState) openSet(kind, instance string, relay *string, at time.Time, rels []*relayState, program *float64) OpenSet {
	o := OpenSet{At: at, Kind: kind, RelayID: relay, InstanceID: instance, ProgramValue: program}
	for _, rel := range rels {
		open, unsure, completed := st.classes(rel, at)
		o.OpenForCertain += open
		o.Unsure += unsure
		o.Completed += completed
	}
	o.Lower, o.Upper = float64(o.OpenForCertain), float64(o.OpenForCertain+o.Unsure)
	o.Verdict, o.Reason = judgeOpenSet(o, st.tapReason)
	return o
}

// judgeOpenSet is o's verdict from its values: incomplete, for tapReason, where the taps lost a
// message, else its program value held to its bounds, each end within 1%.
func judgeOpenSet(o OpenSet, tapReason string) (RowVerdict, string) {
	if tapReason != "" {
		return RowIncomplete, tapReason
	}
	j := JudgeSeries(SeriesEvidence{Class: ClassOpenGaugeBound, Program: o.ProgramValue, Lower: new(o.Lower), Upper: new(o.Upper)})
	return j.Verdict, j.Reason
}

// tapIncompleteReason is the reason the taps' problems leave a value incomplete, "" where there
// is none.
func tapIncompleteReason(problems []string) string {
	if len(problems) == 0 {
		return ""
	}
	return "the taps are incomplete: " + strings.Join(problems, "; ")
}

// endOpenSets is the open set of each relay's end record that keep takes, each relay a kill ended
// compared at none.
func (st *receiptState) endOpenSets(keep func(*relayState) bool) []OpenSet {
	var sets []OpenSet
	for _, rel := range st.relays.order {
		if rel.endRec == nil || !keep(rel) {
			continue
		}
		sets = append(sets, st.openSet(openAtRelayEnd, rel.instance(), new(rel.id()), rel.endRec.At, []*relayState{rel}, new(float64(rel.endRec.OpenReceipts))))
	}
	return sets
}

// liveRelays is the relays live at at, in instance where it is not "".
func (st *receiptState) liveRelays(instance string, at time.Time) []*relayState {
	var out []*relayState
	for _, rel := range st.relays.order {
		if (instance == "" || rel.instance() == instance) && rel.liveAt(at) {
			out = append(out, rel)
		}
	}
	return out
}

// joinedAck is one acknowledgement on a session's consumer joined to the delivery its listener
// pulled and to the relay of the session live in that listener when it pulled.
type joinedAck struct {
	ReceiptAck
	Instance string
	RelayID  string
}

// joinSessionAcks joins each acknowledgement to the delivery whose acknowledgement subject it
// answers, and to the relay of its session live, among records, in the delivery's listener at the
// delivery's time. An acknowledgement with no pulled delivery seen, or no relay live then, is a
// loss of the taps' record (ErrTapIncomplete): the error beside the acknowledgements that joined
// names the first eight and counts the rest.
func joinSessionAcks(acks []ReceiptAck, deliveries []PulledDelivery, records []RelayRecord) ([]joinedAck, error) {
	return joinAcks(acks, deliveries, buildRelays(records, nil))
}

func joinAcks(acks []ReceiptAck, deliveries []PulledDelivery, relays relayIndex) ([]joinedAck, error) {
	bySubject := map[string]PulledDelivery{}
	for _, d := range deliveries {
		bySubject[d.Reply.Reply] = d
	}
	var joined []joinedAck
	var problems []error
	for _, a := range acks {
		d, ok := bySubject[a.Subject]
		if !ok {
			problems = append(problems, fmt.Errorf("the %s on %s joins no pulled delivery the tap saw: %w", a.Kind, a.Subject, ErrTapIncomplete))
			continue
		}
		rel := relays.relayAt(d.Listener.InstanceID, a.SessionID, d.Reply.Taken)
		if rel == nil {
			problems = append(problems, fmt.Errorf("the %s on %s joins the delivery %s pulled at %s, when no relay of %s was live there: %w",
				a.Kind, a.Subject, d.Listener.InstanceID, d.Reply.Taken.Format(time.RFC3339Nano), a.SessionID, ErrTapIncomplete))
			continue
		}
		joined = append(joined, joinedAck{ReceiptAck: a, Instance: d.Listener.InstanceID, RelayID: rel.id()})
	}
	return joined, firstProblems(problems)
}

// receiptShareControl is a planted control whose fault shows only once a share of the receipts
// reaches its minimum (COUNTERS.md, "The checks of side B"): its patch, the share, the minimum,
// the series whose harness values below it are insufficient evidence, and whether the excess is.
type receiptShareControl struct {
	control string
	share   string
	minimum float64
	series  []string
	excess  bool
}

// The shares the planted controls need: the ordinary receipts in the relays a move started, of
// all the ordinary receipts; and the receipts after a hand-over, of the ordinary receipts.
const (
	shareOrdinaryAfterMove = "ordinary_after_move"
	shareHandover          = "handover"
)

var receiptShareControls = []receiptShareControl{
	{control: "controls/h-v-events-double-after-move.patch", share: shareOrdinaryAfterMove, minimum: 0.1, series: []string{receivedSeries}, excess: true},
	{control: "controls/h-v-probe-handover-as-delivered.patch", share: shareHandover, minimum: 0.02, series: []string{receivedSeries, handoverSeries}},
}

// BuildReceipts makes the receipt comparison of in. A build before the delivery change makes no
// record and no harness value, only its not_available rows.
func BuildReceipts(in ReceiptsInput) ReceiptsComparison {
	if in.BeforeCounters {
		return ReceiptsComparison{NotAvailable: notAvailableRows(in.Checks)}
	}
	st := newReceiptState(in)
	rec := &ReceiptsRecord{
		StreamReadings: nonNilSlice(slices.Clone(in.Readings)), Brackets: []StreamBracket{}, Receipts: nonNilSlice(st.firsts),
		DoneAfterForget: nonNilSlice(st.doneForgot), OpenSets: []OpenSet{}, Moves: []RelayMove{}, MissingRecords: []MissingRecord{},
		RelayProblems: nonNilSlice(slices.Clone(st.relays.problems)), Unattributed: nonNilSlice(st.unattributed), Shares: []ReceiptShare{},
		Tap: ReceiptTapRecord{Complete: len(st.tapProblems) == 0, SlowConsumerEvents: in.Taps.SlowConsumerEvents, SequenceGaps: in.Taps.SequenceGaps, Problems: nonNilSlice(st.tapProblems)},
	}
	for _, rel := range st.relays.order {
		rec.Relays = append(rec.Relays, rel.view)
	}
	rec.Relays = nonNilSlice(rec.Relays)
	if !slices.ContainsFunc(in.Records, func(r RelayRecord) bool { return r.Event != relayEventBind }) && len(in.Processes) > 0 {
		rec.RelayProblems = append(rec.RelayProblems, "the run's listeners, of a build with the delivery change, wrote no relay record")
	}

	sorted := slices.Clone(in.Records)
	slices.SortStableFunc(sorted, func(a, b RelayRecord) int { return a.At.Compare(b.At) })
	for _, r := range sorted {
		if r.Event != relayEventStart && r.Event != relayEventConsumerRecreated {
			continue
		}
		var cause RecordCause
		if in.Causes != nil {
			cause = in.Causes(r)
		}
		rec.Brackets = append(rec.Brackets, in.Readings.Bracket(BracketRecord{RelayID: r.RelayID, Event: r.Event, At: r.At, LastSeq: r.LastSeq, CausedBy: cause.CausedBy, SideAEvent: cause.SideAEvent}))
	}
	for _, e := range in.Expected {
		rec.MissingRecords = append(rec.MissingRecords, expectedRecord(e, in.Records))
	}

	var endLower, endUpper float64
	for _, o := range st.endOpenSets(func(*relayState) bool { return true }) {
		rec.OpenSets = append(rec.OpenSets, o)
		if in.FinalScrapeAt.IsZero() || !o.At.After(in.FinalScrapeAt) {
			endLower, endUpper = endLower+o.Lower, endUpper+o.Upper
		}
	}
	for _, s := range in.Scrapes {
		rec.OpenSets = append(rec.OpenSets, st.openSet(openAtScrape, s.Instance, nil, s.At, st.liveRelays(s.Instance, s.At), s.Value))
	}

	rec.Moves = st.moves(in)
	rec.MachineMoves = machineMoveCounts(rec.Relays)
	rec.Excess = st.excess(in, rec)
	rec.ForgetCase = st.forgetCase(in.ForgetCaseSession, rec.OpenSets)
	rec.Relays, rec.UnlocatedRecords = locateRows(rec.Relays, st.relays.order, in.Lines)

	var ordinary, handover, afterMove float64
	for _, f := range st.firsts {
		switch {
		case f.Class == receiptHandover:
			handover++
		case st.relays.byID[f.RelayID].moveKind != "":
			ordinary++
			afterMove++
		default:
			ordinary++
		}
	}
	harness := map[string]*HarnessValue{
		receivedSeries: {Program: cmdListener, Series: receivedSeries, Labels: map[string]string{"outcome": bus.RelayReplyReceived}, Value: new(ordinary)},
		handoverSeries: {Program: cmdListener, Series: handoverSeries, Value: new(handover)},
		openEndSeries:  {Program: cmdListener, Series: openEndSeries, Lower: new(endLower), Upper: new(endUpper)},
	}
	if len(st.unattributed) > 0 {
		why := fmt.Sprintf("%d receipts are unattributed, so the split is incomplete: %s", len(st.unattributed), st.unattributed[0])
		incompleteValue(harness[receivedSeries], why)
		incompleteValue(harness[handoverSeries], why)
	}
	gauge := HarnessValue{Program: cmdListener, Series: openReceiptsSeries}
	if in.FinalScrapeAt.IsZero() {
		gauge.Reason = "no final settled scrape time to class the live relays' receipts at"
	} else {
		o := st.openSet(openAtScrape, "", nil, in.FinalScrapeAt, st.liveRelays("", in.FinalScrapeAt), nil)
		gauge.Lower, gauge.Upper = new(o.Lower), new(o.Upper)
	}
	if why := st.tapReason; why != "" {
		incompleteValue(harness[openEndSeries], why)
		incompleteValue(&gauge, why)
	}
	for _, c := range receiptShareControls {
		if !slices.Contains(in.Controls, c.control) {
			continue
		}
		share := ReceiptShare{Control: c.control, Share: c.share, Minimum: c.minimum, Verdict: RowPass}
		part := afterMove
		if c.share == shareHandover {
			part = handover
		}
		if ordinary > 0 {
			share.Value = new(part / ordinary)
		}
		if share.Value == nil || *share.Value < c.minimum {
			share.Verdict = RowInsufficientEvidence
			why := fmt.Sprintf("insufficient evidence: the control %s needs the share %s at %v or above, and the run's is %s", c.control, c.share, c.minimum, shareText(share.Value))
			for _, s := range c.series {
				incompleteValue(harness[s], why)
			}
			if c.excess {
				rec.Excess.Verdict, rec.Excess.Reason = RowIncomplete, why
			}
		}
		rec.Shares = append(rec.Shares, share)
	}

	values := []HarnessValue{*harness[receivedSeries], *harness[handoverSeries], *harness[openEndSeries], gauge,
		{Program: cmdListener, Series: movesSeries, Labels: map[string]string{"kind": moveMachine}, Value: new(float64(countMoves(rec.Moves, moveMachine)))},
		{Program: cmdListener, Series: movesSeries, Labels: map[string]string{"kind": "other"}, Value: new(0.0)},
	}
	for _, word := range relayReplyWords {
		values = append(values, HarnessValue{Program: cmdListener, Series: relayRepliesSeries, Labels: map[string]string{"word": word}, Value: new(st.words[word])})
	}
	return ReceiptsComparison{Record: rec, Harness: values}
}

// incompleteValue leaves h with no value, for why.
func incompleteValue(h *HarnessValue, why string) {
	h.Value, h.Lower, h.Upper, h.Reason = nil, nil, nil, why
}

func shareText(v *float64) string {
	if v == nil {
		return "none, with no ordinary receipt"
	}
	return fmt.Sprint(*v)
}

// expectedRecord is whether records hold the record e names.
func expectedRecord(e ExpectedRecord, records []RelayRecord) MissingRecord {
	session := "any session"
	if e.SessionID != "" {
		session = e.SessionID
	}
	causes := ""
	if len(e.Causes) > 0 {
		causes = " (cause " + strings.Join(e.Causes, " or ") + ")"
	}
	found := slices.ContainsFunc(records, func(r RelayRecord) bool {
		return r.Instance == e.Instance && r.Event == e.Kind && (e.SessionID == "" || r.SessionID == e.SessionID) &&
			(len(e.Causes) == 0 || slices.Contains(e.Causes, r.Cause)) && !r.At.Before(e.From) && !r.At.After(e.To)
	})
	m := MissingRecord{Event: e.Event, At: e.From, Expected: fmt.Sprintf("a %s%s of %s at %s from %s to %s", e.Kind, causes, session, e.Instance,
		e.From.Format(time.RFC3339Nano), e.To.Format(time.RFC3339Nano)), Found: found, Evidence: nonNilSlice(slices.Clone(e.Evidence)), Verdict: RowPass}
	if !found {
		m.Verdict = RowFail
	}
	return m
}

// moves is each relay start that takes a session over from another listener process: a machine
// move where the session's previous relay ran on another machine, a binding move where it ran in
// another process of the same machine and binding.go judges the start a true binding move. A move
// one of the harness's events made, its first relay start of the session at the listener it moved
// to from the event's start on, names that event and is seen by it; any other is seen by its relay
// start record alone.
func (st *receiptState) moves(in ReceiptsInput) []RelayMove {
	caused := map[string]string{}
	for _, hm := range in.HarnessMoves {
		for _, rel := range st.relays.order {
			if rel.view.SessionID == hm.SessionID && rel.instance() == hm.To && !rel.start.Before(hm.At) {
				if _, taken := caused[rel.id()]; !taken {
					caused[rel.id()] = hm.Event
				}
				break
			}
		}
	}
	views := make([]ReceiptRelay, len(st.relays.order))
	for i, rel := range st.relays.order {
		views[i] = rel.view
	}
	previous := previousRelays(views)
	var moves []RelayMove
	for _, rel := range st.relays.order {
		prev, ok := previous[rel.id()]
		if !ok || prev.Process.InstanceID == rel.instance() {
			continue
		}
		switch {
		case prev.Process.MachineID != rel.view.Process.MachineID:
			rel.moveKind = moveMachine
		case in.BindingMoveRelays[rel.id()]:
			rel.moveKind = moveBinding
		default:
			continue
		}
		m := RelayMove{Kind: rel.moveKind, SessionID: rel.view.SessionID, RelayID: rel.id(), From: prev.Process, To: rel.view.Process, At: rel.start, SeenBy: moveSeenByRecord}
		if event, ok := caused[rel.id()]; ok {
			m.CausedBy, m.SeenBy = new(event), moveSeenByEvent
		}
		moves = append(moves, m)
	}
	return nonNilSlice(moves)
}

// relayStart is a relay's relay_start record, and whether it has one.
func relayStart(rel ReceiptRelay) (ReceiptRecordRow, bool) {
	i := slices.IndexFunc(rel.Records, func(r ReceiptRecordRow) bool { return r.Event == relayEventStart })
	if i < 0 {
		return ReceiptRecordRow{}, false
	}
	return rel.Records[i], true
}

// previousRelays is, by relay id, the relay of the same session that started last before it, in
// any listener process.
func previousRelays(relays []ReceiptRelay) map[string]ReceiptRelay {
	type started struct {
		rel ReceiptRelay
		at  time.Time
	}
	var order []started
	for _, rel := range relays {
		if start, ok := relayStart(rel); ok {
			order = append(order, started{rel, start.At})
		}
	}
	slices.SortStableFunc(order, func(a, b started) int { return a.at.Compare(b.at) })
	out := map[string]ReceiptRelay{}
	last := map[string]ReceiptRelay{}
	for _, s := range order {
		if prev, ok := last[s.rel.SessionID]; ok {
			out[s.rel.RelayID] = prev
		}
		last[s.rel.SessionID] = s.rel
	}
	return out
}

// machineMoveCounts is the three machine counts of relays, from each relay start's move kind and
// the machine ids of its session's previous relay and its own.
func machineMoveCounts(relays []ReceiptRelay) MachineMoveCounts {
	previous := previousRelays(relays)
	m := MachineMoveCounts{StartsWithoutKind: []string{}, Verdict: RowPass}
	for _, rel := range relays {
		start, ok := relayStart(rel)
		if !ok {
			continue
		}
		if start.MoveKind == nil || *start.MoveKind == "" {
			m.StartsWithoutKind = append(m.StartsWithoutKind, rel.RelayID)
			continue
		}
		prev, moved := previous[rel.RelayID]
		isTrue := moved && prev.Process.MachineID != rel.Process.MachineID
		switch {
		case isTrue && *start.MoveKind != moveMachine:
			m.True++
			m.Missed++
		case isTrue:
			m.True++
		case *start.MoveKind == moveMachine:
			m.False++
		}
	}
	if len(m.StartsWithoutKind) > 0 {
		m.Verdict = RowFail
	}
	return m
}

func countMoves(moves []RelayMove, kind string) int {
	n := 0
	for _, m := range moves {
		if m.Kind == kind {
			n++
		}
	}
	return n
}

// excess is the move excess: for each pair of a session and a stored message with an ordinary
// receipt, the relays it got one in less one, each later relay's one given to the move that
// started it; the pairs whose only receipts were after a hand-over apart; held against the
// program's delivered less the pairs.
func (st *receiptState) excess(in ReceiptsInput, rec *ReceiptsRecord) MoveExcess {
	type pair struct {
		session string
		seq     uint64
	}
	relaysOf := map[pair][]string{}
	var order []pair
	handoverOnly := map[pair]bool{}
	for _, f := range st.firsts {
		p := pair{f.SessionID, f.StreamSeq}
		if f.Class == receiptHandover {
			handoverOnly[p] = true
			continue
		}
		if _, seen := relaysOf[p]; !seen {
			order = append(order, p)
		}
		if !slices.Contains(relaysOf[p], f.RelayID) {
			relaysOf[p] = append(relaysOf[p], f.RelayID)
		}
	}
	e := MoveExcess{Delivered: in.Delivered, DistinctPairs: len(relaysOf), ByMove: []MoveExcessShare{},
		MovesByKind: MovesByKind{Machine: countMoves(rec.Moves, moveMachine), Binding: countMoves(rec.Moves, moveBinding)}}
	byRelay := map[string]int{}
	for _, p := range order {
		for _, relay := range relaysOf[p][1:] {
			e.Total++
			byRelay[relay]++
		}
	}
	for p := range handoverOnly {
		if _, ordinary := relaysOf[p]; !ordinary {
			e.PairsOnlyAfterHandover++
		}
	}
	var unmoved []string
	for _, m := range rec.Moves {
		e.ByMove = append(e.ByMove, MoveExcessShare{RelayID: m.RelayID, Kind: m.Kind, Excess: byRelay[m.RelayID]})
		delete(byRelay, m.RelayID)
	}
	for _, relay := range slices.Sorted(maps.Keys(byRelay)) {
		unmoved = append(unmoved, fmt.Sprintf("%s adds %d", relay, byRelay[relay]))
	}
	e.Verdict, e.Reason = judgeExcess(e, rec.Unattributed, rec.Shares)
	if len(unmoved) > 0 {
		e.Reason = strings.TrimPrefix(e.Reason+"; ", "; ") + "relays no move started add to the excess: " + strings.Join(unmoved, ", ")
	}
	if in.BindingMoveRelays == nil {
		e.Verdict, e.Reason = RowIncomplete, "binding.go gave no binding verdicts, so the binding moves the excess is given to are not told"
	}
	return e
}

// judgeExcess is the excess's verdict from its values: incomplete where a receipt is
// unattributed, where a planted control's share of ordinary receipts after a move is insufficient
// evidence, or where the program's delivered was not read; else the program's delivered less the
// distinct pairs against the excess, within 1% of delivered.
func judgeExcess(e MoveExcess, unattributed []string, shares []ReceiptShare) (RowVerdict, string) {
	for _, s := range shares {
		if s.Share == shareOrdinaryAfterMove && s.Verdict != RowPass {
			return RowIncomplete, fmt.Sprintf("insufficient evidence: the control %s needs the share %s at %v or above, and the run's is %s", s.Control, s.Share, s.Minimum, shareText(s.Value))
		}
	}
	switch {
	case len(unattributed) > 0:
		return RowIncomplete, fmt.Sprintf("%d receipts are unattributed: %s", len(unattributed), unattributed[0])
	case e.Delivered == nil:
		return RowIncomplete, "the program's delivered was not read"
	}
	program := *e.Delivered - float64(e.DistinctPairs)
	if math.Abs(program-float64(e.Total)) > relativeTolerance*math.Abs(*e.Delivered) {
		return RowFail, fmt.Sprintf("delivered %v less %d distinct pairs is %v, more than 1%% of delivered from the excess %d", *e.Delivered, e.DistinctPairs, program, e.Total)
	}
	return RowPass, fmt.Sprintf("delivered %v less %d distinct pairs is %v, within 1%% of delivered of the excess %d", *e.Delivered, e.DistinctPairs, program, e.Total)
}

// forgetCase is forget_then_complete's relay of session, nil where the run has none: its one
// relay, which must hold a forget record of cause pause and end with a relay end, and the open sets
// of its replica while it lived and at its end.
func (st *receiptState) forgetCase(session string, sets []OpenSet) *ForgetCase {
	if session == "" {
		return nil
	}
	fc := &ForgetCase{SessionID: session, Problems: []string{}, OpenSets: []OpenSet{}}
	var rels []*relayState
	for _, rel := range st.relays.order {
		if rel.view.SessionID == session {
			rels = append(rels, rel)
		}
	}
	if len(rels) == 0 {
		fc.Problems = append(fc.Problems, "the forget case's session has no relay")
		return fc
	}
	if len(rels) > 1 {
		fc.Problems = append(fc.Problems, fmt.Sprintf("the forget case's session has %d relays, and a relay start between a message's two frames fails the case", len(rels)))
	}
	rel := rels[0]
	fc.RelayID = new(rel.id())
	if !slices.ContainsFunc(rel.forgets, func(f RelayRecord) bool { return f.Cause == "pause" }) {
		fc.Problems = append(fc.Problems, "relay "+rel.id()+" has no forget record of cause pause")
	}
	if rel.endRec == nil {
		fc.Problems = append(fc.Problems, "relay "+rel.id()+" wrote no relay end")
	}
	for _, o := range sets {
		if o.InstanceID == rel.instance() && (o.Kind == openAtRelayEnd && o.RelayID != nil && *o.RelayID == rel.id() || o.Kind == openAtScrape && rel.liveAt(o.At)) {
			fc.OpenSets = append(fc.OpenSets, o)
		}
	}
	return fc
}

// receiptsOf is the record's comparison.receipts, or why it has none to read.
func receiptsOf(rec *ComparisonRecord) (*ReceiptsRecord, string) {
	if !presentJSON(rec.Receipts) {
		return nil, "comparison.receipts is null: receipts.go recorded no receipt comparison"
	}
	var r ReceiptsRecord
	if err := json.Unmarshal(rec.Receipts, &r); err != nil {
		return nil, "comparison.receipts, which receipts.go writes, does not read: " + err.Error()
	}
	return &r, ""
}

// readRelayRecords is events.records: each record a caused event must cause found, every relay id
// and process id by the rules, and each relay start's and recreation's reading inside its
// bracket.
func readRelayRecords(rec *ComparisonRecord) ClauseVerdict {
	const id = "events.records"
	r, why := receiptsOf(rec)
	if r == nil {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	parts := []ClauseVerdict{{ID: id, Status: ClausePass, Detail: fmt.Sprintf("%d relays, %d brackets and %d caused records, each by the rules", len(r.Relays), len(r.Brackets), len(r.MissingRecords))}}
	for _, p := range r.RelayProblems {
		parts = append(parts, ClauseVerdict{ID: id, Status: ClauseFail, Detail: p})
	}
	for _, u := range r.UnlocatedRecords {
		parts = append(parts, ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: u})
	}
	for _, m := range r.MissingRecords {
		if !m.Found {
			parts = append(parts, ClauseVerdict{ID: id, Status: ClauseFail, Detail: fmt.Sprintf("the event %s caused no record: %s", m.Event, m.Expected)})
		}
	}
	for _, b := range r.Brackets {
		status := map[string]ClauseStatus{VerdictPass: ClausePass, VerdictFail: ClauseFail}[b.Verdict]
		if status == "" {
			status = ClauseIncomplete
		}
		if status != ClausePass {
			parts = append(parts, ClauseVerdict{ID: id, Status: status, Detail: fmt.Sprintf("the %s of relay %s at %s: %s", b.Event, b.RelayID, b.RecordAt.Format(time.RFC3339Nano), b.Reason)})
		}
	}
	return worstVerdict(id, parts)
}

// readMoveExcess is events.excess, judged again from the excess's values.
func readMoveExcess(rec *ComparisonRecord) ClauseVerdict {
	const id = "events.excess"
	r, why := receiptsOf(rec)
	if r == nil {
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	}
	verdict, reason := judgeExcess(r.Excess, r.Unattributed, r.Shares)
	status, _ := rowStatus(verdict)
	return ClauseVerdict{ID: id, Status: status, Detail: reason}
}

// readMoveKinds is a moves clause's reading of the relay starts' move kinds: a start that names
// no kind cannot be counted as a true, false or missed machine move, and fails the comparison.
func readMoveKinds(clause string) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		r, why := receiptsOf(rec)
		if r == nil {
			return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: why}
		}
		if len(r.UnlocatedRecords) > 0 {
			return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "relay records with no line, which the record leaves out, so no relay start's move kind can be read whole: " + strings.Join(r.UnlocatedRecords, "; ")}
		}
		m := machineMoveCounts(r.Relays)
		if len(m.StartsWithoutKind) > 0 {
			return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: "relay starts that name no move kind, which no machine count can take: " + strings.Join(m.StartsWithoutKind, ", ")}
		}
		return ClauseVerdict{ID: clause, Status: ClausePass, Detail: fmt.Sprintf("each relay start names its move kind: %d true, %d false and %d missed machine moves", m.True, m.False, m.Missed)}
	}
}

// readForgetCase is counters.forget-case: forget_then_complete's one relay with its forget record
// and its end, each open set of its replica judged again from its values.
func readForgetCase(rec *ComparisonRecord) ClauseVerdict {
	const id = "counters.forget-case"
	r, why := receiptsOf(rec)
	switch {
	case r == nil:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: why}
	case r.ForgetCase == nil:
		return ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: "receipts.go recorded no forget case: the run names no forget_then_complete session"}
	}
	fc := r.ForgetCase
	var parts []ClauseVerdict
	for _, p := range fc.Problems {
		parts = append(parts, ClauseVerdict{ID: id, Status: ClauseFail, Detail: p})
	}
	ended, tapReason := false, tapIncompleteReason(r.Tap.Problems)
	for _, o := range fc.OpenSets {
		ended = ended || o.Kind == openAtRelayEnd
		verdict, reason := judgeOpenSet(o, tapReason)
		status, _ := rowStatus(verdict)
		parts = append(parts, ClauseVerdict{ID: id, Status: status, Detail: fmt.Sprintf("the %s at %s: %s", o.Kind, o.At.Format(time.RFC3339Nano), reason)})
	}
	if !ended && len(fc.Problems) == 0 {
		parts = append(parts, ClauseVerdict{ID: id, Status: ClauseIncomplete, Detail: "the forget case's relay end has no open set"})
	}
	return worstVerdict(id, parts)
}

// dropMoveKind is the copy CopyDropMoveKind (Verification, h-v-events): the move kind dropped from
// the relay start of the first machine move a kill_delivering_replica event caused. The run then
// cannot count that start as a true, false or missed machine move, and the moves comparison fails.
func dropMoveKind(rec *EndRecord) (*EndRecord, error) {
	c, err := ParseComparison(rec.Comparison)
	if err != nil {
		return nil, err
	}
	r, why := receiptsOf(c)
	if r == nil {
		return nil, errors.New(why)
	}
	i := slices.IndexFunc(r.Moves, func(m RelayMove) bool {
		return m.Kind == moveMachine && m.CausedBy != nil && strings.Contains(*m.CausedBy, killEvent)
	})
	if i < 0 {
		return nil, fmt.Errorf("comparison.receipts holds no machine move a %s event caused", killEvent)
	}
	relay := r.Moves[i].RelayID
	j := slices.IndexFunc(r.Relays, func(rel ReceiptRelay) bool { return rel.RelayID == relay })
	if j < 0 {
		return nil, fmt.Errorf("comparison.receipts holds no relay %s of its move", relay)
	}
	k := slices.IndexFunc(r.Relays[j].Records, func(row ReceiptRecordRow) bool { return row.Event == relayEventStart })
	if k < 0 {
		return nil, fmt.Errorf("relay %s holds no relay_start record", relay)
	}
	r.Relays[j].Records[k].MoveKind = nil
	if c.Receipts, err = json.Marshal(r); err != nil {
		return nil, err
	}
	if rec.Comparison, err = c.Extension(); err != nil {
		return nil, err
	}
	return rec, nil
}

// CopyDropMoveKind is the copy kind that drops the move kind of one relay start a kill caused.
const CopyDropMoveKind = "drop-move-kind"

// shutdownRelayEndFinalizerName is the shutdown relay ends' finalizer's name.
const shutdownRelayEndFinalizerName = "counters.shutdown_relay_end"

// ShutdownRelayEndFinalizer is the counters observer's finalizer of the relay ends the listeners
// write as the run's end stops them (COUNTERS.md, "Open receipts" and "The never-relayed
// population", the order of the finalization): once every listener's output is final, it takes
// each listener's whole output as evidence read it from the attempt's store, and compares each
// relay end written after the workload cut at its own time, by the receipts evidence evidence
// gives as the still running taps and transcripts hold it, with the workload cut. It fails where
// an end's count lies outside its bounds, which fails the final result; it is incomplete where an
// output does not read or the taps are incomplete; and it passes otherwise.
func ShutdownRelayEndFinalizer(evidence func(context.Context, *FinalizationInput) (ReceiptsInput, time.Time, []listenerOutput, error)) Finalizer {
	return Finalizer{Name: shutdownRelayEndFinalizerName, Observer: "counters", Run: func(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
		in, cut, outputs, err := evidence(ctx, fin)
		if err != nil {
			return FinalizerResult{}, err
		}
		seen := map[string]bool{}
		for _, r := range in.Records {
			seen[recordIdentity(r)] = true
		}
		for _, o := range fin.Outputs {
			if o.Program != programListener {
				continue
			}
			var whole []byte
			for _, s := range o.Streams {
				i := slices.IndexFunc(outputs, func(read listenerOutput) bool { return read.Instance == o.InstanceID && read.Stream == s.Stream })
				if i < 0 {
					return FinalizerResult{Verdict: VerdictIncomplete, Record: map[string]any{"error": fmt.Sprintf("the %s of %s did not read from the attempt's store", s.Stream, o.InstanceID)}}, nil
				}
				whole = append(whole, outputs[i].Data...)
			}
			log, err := ParseListenerLog(whole)
			if err != nil {
				return FinalizerResult{Verdict: VerdictIncomplete, Record: map[string]any{"error": fmt.Sprintf("the output of %s: %v", o.InstanceID, err)}}, nil
			}
			for _, r := range log.Records {
				if !seen[recordIdentity(r)] {
					seen[recordIdentity(r)] = true
					in.Records = append(in.Records, r)
				}
			}
		}
		sets := newReceiptState(in).endOpenSets(func(rel *relayState) bool { return rel.endRec.At.After(cut) })
		verdict := VerdictPass
		for _, o := range sets {
			switch {
			case o.Verdict == RowFail:
				verdict = VerdictFail
			case o.Verdict != RowPass && verdict == VerdictPass:
				verdict = VerdictIncomplete
			}
		}
		return FinalizerResult{Verdict: verdict, Record: map[string]any{"workload_cut_at": cut, "open_sets": nonNilSlice(sets)}}, nil
	}}
}

// recordIdentity names a relay log record by its process, kind, relay and time.
func recordIdentity(r RelayRecord) string {
	return r.ProcessID + "\x00" + r.Event + "\x00" + r.RelayID + "\x00" + r.BindID + "\x00" + r.At.Format(time.RFC3339Nano)
}

func init() {
	RegisterCountersClauseReader("events.records", readRelayRecords)
	RegisterCountersClauseReader("events.excess", readMoveExcess)
	RegisterCountersClauseReader("counters.forget-case", readForgetCase)
	for _, clause := range []string{"events.machine-moves", "probe.moves", "counters.no-move"} {
		RegisterCountersClauseReader(clause, readMoveKinds(clause))
	}
	RegisterCopyKind(CopyDropMoveKind, dropMoveKind)
}
