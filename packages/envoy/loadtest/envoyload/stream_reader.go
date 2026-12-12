package envoyload

// stream_reader.go is H10's bracket (COUNTERS.md, "The bracket check"). The stream reader reads
// the notification stream's last sequence with $JS.API.STREAM.INFO.<stream>, as the harness's
// admin user (HarnessAdminUser) on one of the harness's own connections to the observer server,
// outside every measured program and connection, once a second, and once just before and once
// just after each event the harness causes, and records each reading with its start and end on
// the Job's one clock. Side B's makers read around their own events (Around); every event RunEvent
// makes, side A's among them, is read around by the event bracket hook this file registers with
// events.go (RegisterEventBracketHook), in a run of the counters observer whose stream reader
// reads (RunFor). A relay_start or consumer_recreated record's reading must lie from the later of
// the last reading that started at least 2 s before the record's time and, for an event the
// harness caused, its reading just before that event, to the first reading that started after the
// record's time. A failed read records its error and no sequence: it leaves a gap, and a record
// whose bracket spans it is incomplete, never judged on the readings further out.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// The purposes of a stream reading (comparison-v1's receipts.stream_readings[].purpose).
const (
	StreamReadPeriodic    = "periodic"
	StreamReadBeforeEvent = "before_event"
	StreamReadAfterEvent  = "after_event"
)

const (
	// streamReadInterval is the pace of the periodic readings.
	streamReadInterval = time.Second
	// bracketLookBack is how long before a record's time the lower reading of its bracket starts
	// at the latest: the listener reads the last sequence before it writes its record, and a read
	// it shares with other calls can start earlier still (internal/bus/stream_state.go).
	bracketLookBack = 2 * time.Second
	// countersObserverName is the observer of side B's counters, whose runs the bracket hook reads in.
	countersObserverName = "counters"
)

// How a bracket's lower reading was taken (comparison-v1's receipts.brackets[].lower.taken).
const (
	bracketTwoSecondsBefore = "two_seconds_before"
	bracketJustBeforeEvent  = "just_before_event"
)

// StreamReading is one read of the stream's last sequence: when it started and ended, the
// sequence, why it was read, the event it was read around and the error of a failed read, which
// has no end and no sequence.
type StreamReading struct {
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	LastSeq     *uint64    `json:"last_seq"`
	Purpose     string     `json:"purpose"`
	Event       *string    `json:"event"`
	Error       *string    `json:"error"`
}

func (r StreamReading) ok() bool { return r.Error == nil && r.LastSeq != nil }

// StreamReader reads the stream's last sequence with read, on the clock now and sleep.
type StreamReader struct {
	read  func(context.Context) (uint64, error)
	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	mu        sync.Mutex
	readings  StreamReadings
	events    map[string]bool
	bracketed int
}

// NewStreamReader is a reader whose reads are read, timed on now, which waits with sleep.
func NewStreamReader(read func(context.Context) (uint64, error), now func() time.Time, sleep func(context.Context, time.Duration) error) *StreamReader {
	return &StreamReader{read: read, now: now, sleep: sleep, events: map[string]bool{}}
}

// readOnce takes and records one reading.
func (r *StreamReader) readOnce(ctx context.Context, purpose, event string) StreamReading {
	reading := StreamReading{StartedAt: r.now(), Purpose: purpose}
	if event != "" {
		reading.Event = new(event)
	}
	seq, err := r.read(ctx)
	if err != nil {
		reading.Error = new(err.Error())
	} else {
		reading.CompletedAt, reading.LastSeq = new(r.now()), new(seq)
	}
	r.mu.Lock()
	r.readings = append(r.readings, reading)
	r.mu.Unlock()
	return reading
}

// Run reads once a second, each read starting a second after the one before or at once where
// that read took longer, until ctx ends, and then answers nil.
func (r *StreamReader) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		started := r.readOnce(ctx, StreamReadPeriodic, "").StartedAt
		if err := r.sleep(ctx, started.Add(streamReadInterval).Sub(r.now())); err != nil && ctx.Err() == nil {
			return fmt.Errorf("stream reader: %w", err)
		}
	}
	return nil
}

// Around reads once just before do and once just after it, both named by label, the event's
// label in the run, and answers do's error. A label the reader has already read around is
// refused before do runs: a bracket finds its event's reading by label.
func (r *StreamReader) Around(ctx context.Context, label string, do func(context.Context) error) error {
	r.mu.Lock()
	taken := label == "" || r.events[label]
	r.events[label] = true
	r.mu.Unlock()
	if taken {
		return fmt.Errorf("stream reader: the event label %q is empty or already read around", label)
	}
	r.readOnce(ctx, StreamReadBeforeEvent, label)
	err := do(ctx)
	r.readOnce(ctx, StreamReadAfterEvent, label)
	return err
}

// Readings is every reading so far, in the order they were taken.
func (r *StreamReader) Readings() StreamReadings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append(StreamReadings(nil), r.readings...)
}

// runReaders is the stream reader that reads in each run, by the run as the driver applies it
// (EffectiveRun), from the start of its RunFor to its return: the reader the event bracket hook
// reads around each event of that run with.
var runReaders sync.Map

func init() { RegisterEventBracketHook(bracketRunEvent) }

// RunFor is Run as the stream reader of run, the run as the driver applies it, which each of its
// observers is given (ObserverContext.Run): while it reads, the event bracket hook reads around
// each event of that run (bracketRunEvent). A run has one stream reader at a time, so a second one
// is refused before it reads.
func (r *StreamReader) RunFor(ctx context.Context, run *EffectiveRun) error {
	if _, taken := runReaders.LoadOrStore(run, r); taken {
		return errors.New("stream reader: the run already has a stream reader that reads")
	}
	defer runReaders.CompareAndDelete(run, r)
	return r.Run(ctx)
}

// bracketRunEvent is the event bracket hook (RegisterEventBracketHook), which runs around every
// event of every run: in a run whose observers include counters and whose stream reader reads
// (RunFor), it reads just before and just after the event and keeps both readings in its record
// (bracketEvent); in any other run it runs the maker alone and answers its record as it is.
func bracketRunEvent(ctx context.Context, e *EventContext, event ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
	if reader := runStreamReader(e); reader != nil {
		return reader.bracketEvent(ctx, e, event, run)
	}
	return run(ctx)
}

// runStreamReader is the stream reader of e's run, nil where e's session driver names no run
// (MakerRun), the run's observers do not include counters, or no stream reader of the run reads.
func runStreamReader(e *EventContext) *StreamReader {
	runs, ok := e.Sessions.(MakerRun)
	if !ok {
		return nil
	}
	run := runs.EffectiveRun()
	if run == nil || !slices.Contains(run.Observers, countersObserverName) {
		return nil
	}
	reader, _ := runReaders.Load(run)
	r, _ := reader.(*StreamReader)
	return r
}

// streamBracketEvidence is the kind of the evidence an event's record keeps of the readings the
// reader took around it.
const streamBracketEvidence = "stream_bracket"

// streamBracketDetail is the detail of an event's stream bracket evidence: the event's label and
// the readings taken just before and just after it.
type streamBracketDetail struct {
	Label  string         `json:"label"`
	Before *StreamReading `json:"before"`
	After  *StreamReading `json:"after"`
}

// bracketEvent reads around one event's maker, labelling the event by its phase, name, offset
// and place among the events the reader bracketed, so two events of one name never share a label.
// It runs run once and answers the record run answered, with the label and both readings added to
// its evidence (EventContext.AddEvidence), and run's error. Where the reader refuses the label,
// the maker still runs once, alone, and the refusal joins its error.
func (r *StreamReader) bracketEvent(ctx context.Context, e *EventContext, event ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
	r.mu.Lock()
	r.bracketed++
	label := fmt.Sprintf("%s/%s@%s#%d", event.Phase, event.Name, event.At, r.bracketed)
	r.mu.Unlock()
	var record EventRecord
	ran := false
	err := r.Around(ctx, label, func(ctx context.Context) error {
		var err error
		ran = true
		record, err = run(ctx)
		return err
	})
	if !ran {
		made, madeErr := run(ctx)
		return made, errors.Join(madeErr, err)
	}
	detail := streamBracketDetail{Label: label}
	for _, reading := range r.Readings() {
		if reading.Event == nil || *reading.Event != label {
			continue
		}
		if reading.Purpose == StreamReadBeforeEvent {
			detail.Before = new(reading)
		} else {
			detail.After = new(reading)
		}
	}
	e.AddEvidence(&record, streamBracketEvidence, detail)
	return record, err
}

// StreamBracketLabel is the label the stream reader read around record's event by, "" where its
// record keeps no stream bracket evidence.
func StreamBracketLabel(record EventRecord) string {
	for _, e := range record.Evidence {
		var detail streamBracketDetail
		if e.Kind == streamBracketEvidence && json.Unmarshal([]byte(e.Detail), &detail) == nil {
			return detail.Label
		}
	}
	return ""
}

// StreamReadings are a reader's readings.
type StreamReadings []StreamReading

// BracketRecord is a relay record whose reading is judged: its relay, its event (relay_start or
// consumer_recreated), its time, the last sequence it reports, and the label of the event the
// harness caused it by, "" for a record no harness event caused. SideAEvent names the side A event
// that caused it, where one did: its label is the one its event record's stream bracket evidence
// keeps (StreamBracketLabel), none where that record keeps no such evidence.
type BracketRecord struct {
	RelayID    string
	Event      string
	At         time.Time
	LastSeq    uint64
	CausedBy   string
	SideAEvent string
}

// BracketLower is a bracket's lower reading and which rule took it.
type BracketLower struct {
	StartedAt time.Time `json:"started_at"`
	LastSeq   uint64    `json:"last_seq"`
	Taken     string    `json:"taken"`
}

// BracketUpper is a bracket's upper reading.
type BracketUpper struct {
	StartedAt time.Time `json:"started_at"`
	LastSeq   uint64    `json:"last_seq"`
}

// StreamBracket is one record's bracket (comparison-v1's receipts.brackets[]): its readings, its
// verdict and, where it is not judged, why.
type StreamBracket struct {
	RelayID         string        `json:"relay_id"`
	Event           string        `json:"event"`
	RecordAt        time.Time     `json:"record_at"`
	ReportedLastSeq uint64        `json:"reported_last_seq"`
	Lower           *BracketLower `json:"lower"`
	Upper           *BracketUpper `json:"upper"`
	Verdict         string        `json:"verdict"`
	Reason          string        `json:"reason,omitempty"`
}

// Bracket judges rec's reading against the readings around it. It is incomplete where a side A
// event caused the record and its event record keeps no readings around it, where no reading
// started at least 2 s before the record, where a caused record's event has no successful reading
// just before it, where no reading started after the record, where a read that started between
// the bracket's two readings failed, or where the stream's last sequence moved back between them
// (a restored stream): each reading is judged in its own bracket, and a bracket across a move back
// bounds nothing.
func (rs StreamReadings) Bracket(rec BracketRecord) StreamBracket {
	b := StreamBracket{RelayID: rec.RelayID, Event: rec.Event, RecordAt: rec.At, ReportedLastSeq: rec.LastSeq}
	incomplete := func(format string, args ...any) StreamBracket {
		b.Lower, b.Upper, b.Verdict, b.Reason = nil, nil, VerdictIncomplete, fmt.Sprintf(format, args...)
		return b
	}
	if rec.SideAEvent != "" && rec.CausedBy == "" {
		return incomplete("the side A event %s has no readings around it: its event record keeps no %s evidence", rec.SideAEvent, streamBracketEvidence)
	}
	var lower, upper *StreamReading
	taken := bracketTwoSecondsBefore
	cutoff := rec.At.Add(-bracketLookBack)
	for i := range rs {
		r := &rs[i]
		if !r.ok() {
			continue
		}
		if !r.StartedAt.After(cutoff) && (lower == nil || r.StartedAt.After(lower.StartedAt)) {
			lower = r
		}
		if r.StartedAt.After(rec.At) && (upper == nil || r.StartedAt.Before(upper.StartedAt)) {
			upper = r
		}
	}
	if rec.CausedBy != "" {
		var before *StreamReading
		for i := range rs {
			if rs[i].Purpose == StreamReadBeforeEvent && rs[i].Event != nil && *rs[i].Event == rec.CausedBy {
				before = &rs[i]
			}
		}
		switch {
		case before == nil:
			return incomplete("the event %s has no reading just before it", rec.CausedBy)
		case !before.ok():
			return incomplete("the reading just before the event %s failed", rec.CausedBy)
		case lower == nil || before.StartedAt.After(lower.StartedAt):
			lower, taken = before, bracketJustBeforeEvent
		}
	}
	if lower == nil {
		return incomplete("no reading started at least %s before the record", bracketLookBack)
	}
	if upper == nil {
		return incomplete("no reading started after the record")
	}
	for _, r := range rs {
		if !r.ok() && !r.StartedAt.Before(lower.StartedAt) && !r.StartedAt.After(upper.StartedAt) {
			return incomplete("the read started at %s failed, so the record lies in a gap of the readings", r.StartedAt.Format(time.RFC3339Nano))
		}
	}
	if *lower.LastSeq > *upper.LastSeq {
		return incomplete("the stream's last sequence moved back from %d to %d inside the bracket", *lower.LastSeq, *upper.LastSeq)
	}
	b.Lower = &BracketLower{StartedAt: lower.StartedAt, LastSeq: *lower.LastSeq, Taken: taken}
	b.Upper = &BracketUpper{StartedAt: upper.StartedAt, LastSeq: *upper.LastSeq}
	b.Verdict = VerdictPass
	if rec.LastSeq < b.Lower.LastSeq || rec.LastSeq > b.Upper.LastSeq {
		b.Verdict, b.Reason = VerdictFail, fmt.Sprintf("the reported last sequence %d lies outside [%d, %d]", rec.LastSeq, b.Lower.LastSeq, b.Upper.LastSeq)
	}
	return b
}

// StreamInfoLastSequence is a read of stream's last sequence by one $JS.API.STREAM.INFO request
// on nc, one of the harness's own connections, which connects as the harness's admin user
// (HarnessAdminUser) and belongs to no measured program.
func StreamInfoLastSequence(nc *nats.Conn, stream string) func(context.Context) (uint64, error) {
	subject := apiSubjectPrefix + "STREAM.INFO." + stream
	return func(ctx context.Context) (uint64, error) {
		answer, err := nc.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", subject, err)
		}
		seq, err := ParseStreamInfoLastSequence(answer.Data)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", subject, err)
		}
		return seq, nil
	}
}

// ParseStreamInfoLastSequence is state.last_seq of a STREAM.INFO answer. An answer with a JSON
// error, or with no state.last_seq, is an error.
func ParseStreamInfoLastSequence(payload []byte) (uint64, error) {
	var answer struct {
		Error *struct {
			Code        int    `json:"code"`
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
		State *struct {
			LastSeq *uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return 0, fmt.Errorf("the stream info answer does not parse: %w", err)
	}
	if answer.Error != nil {
		return 0, fmt.Errorf("the stream info answer is the error %d (%d): %s", answer.Error.Code, answer.Error.ErrCode, answer.Error.Description)
	}
	if answer.State == nil || answer.State.LastSeq == nil {
		return 0, errors.New("the stream info answer has no state.last_seq")
	}
	return *answer.State.LastSeq, nil
}
