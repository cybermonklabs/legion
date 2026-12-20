// Package longtx holds the records Dispatch's server writes about its database transactions and
// the coverage of the observer that classifies them, and the reader that judges a span of a log.
//
// The server's store writes them (store.transactionWatch, store.transactionObserver). A
// long-transaction record (OpenMessage) says that Postgres's own view of one identified
// transaction showed it open longer than After; the record repeats at each further After while
// the transaction stays open, and EndMessage follows once it has ended. A transaction is
// identified by its backend session (the backend's pid and start time) and its virtual
// transaction, never by a client's span or by its xact_start alone. A transaction known to
// have ended within After writes nothing, but for one whose other bounds lie on both sides of
// After and that its backend's state_change, read with the backend idle, proves ended within
// After: that writes a short record (ShortMessage), which names the evidence and is no failure.
// Evidence that cannot settle which side of After a transaction fell on, an observation that
// failed or came too late among them, writes a coverage record (CoverageMessage) instead: never
// a long-transaction record, and never a pass.
//
// Each serving process also writes lifecycle records: StartedMessage when its observer starts,
// CoveredMessage every CoverageInterval while it runs, each naming the moment the record before
// it was written, and StoppedMessage when it stops with every connection closed. A chain of
// these records with no break is the evidence that the process was observed over that time; a
// break, a process that stops with no stop record, or a process the log does not hold at all is a
// coverage gap (Judge).
//
// Read finds the records in a log: an export of Cloud Logging, or the stderr of a local Dispatch.
package longtx

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// After is the length past which a transaction is long, and the span between two records of a
// long transaction that stays open.
const After = 5 * time.Second

// CoverageInterval is how often a serving process writes CoveredMessage. It is shorter than
// After, so any After-wide margin an export keeps around a span holds a record.
const CoverageInterval = 4 * time.Second

// ProductionRoundTrip is production's p95 time of one round trip from Dispatch's server to its
// database: the cheapest one-statement request through the database proxy, over an hour, as INFRA
// read it (dispatch://LINUX-2878/comment/e6277333-6426-49e1-a589-a33eca53de45).
const ProductionRoundTrip = 57 * time.Millisecond

// SpanRoundTripsCeiling is the most the span round-trip threshold may be beside the span
// threshold spansAfter: (After - spansAfter) / ProductionRoundTrip, rounded down, 70 at 1 s. A
// transaction shorter than spansAfter writes no span record unless its round trips reach that
// threshold, and one of at most this many round trips stays within After even at
// ProductionRoundTrip each: a threshold at or under the ceiling records every such transaction
// that could pass After.
func SpanRoundTripsCeiling(spansAfter time.Duration) int {
	return int((After - spansAfter) / ProductionRoundTrip)
}

// The messages of the records.
const (
	OpenMessage     = "dispatch: transaction open longer than 5s"
	EndMessage      = "dispatch: long transaction ended"
	ShortMessage    = "dispatch: transaction ended within 5s"
	CoverageMessage = "dispatch: transaction observation incomplete"
	StartedMessage  = "dispatch: transaction observer started"
	CoveredMessage  = "dispatch: transaction observer covered"
	StoppedMessage  = "dispatch: transaction observer stopped"
	// EvidenceMessage is the record a serving process writes only where a test run sets the
	// evidence threshold (store.WithTransactionEvidenceAfter): a transaction a read of Postgres's
	// view proved open at least that long. kinds leaves it out, so Read and Judge skip it and the
	// transaction log's records and verdicts are the same with it or without it; Each reads it.
	EvidenceMessage = "dispatch: transaction open past the evidence threshold"
	// SpanOpenMessage and SpanEndMessage are the records a serving process writes only where a
	// test run sets the span threshold (store.WithTransactionSpansAfter): a candidate's client span,
	// from the start of the call that opened it to the server's answer that no transaction is open,
	// that reached the threshold, written by a timer of its own, and that span's end. A span that
	// ended under the threshold writes its end record alone where its round trips reach the span
	// round-trip threshold (store.WithTransactionSpansRoundTripsAfter). kinds leaves both out, so
	// Read and Judge skip them; Each reads them.
	SpanOpenMessage = "dispatch: transaction span open"
	SpanEndMessage  = "dispatch: transaction span ended"
)

// The attributes of the records.
const (
	// ProcessKey is the writing process's random id, the same on every record it writes.
	ProcessKey = "process"
	// TxKey is the transaction's identity (TxID): its backend's pid and start time and its
	// virtual transaction id.
	TxKey = "tx"
	// PathKey is the code path that opened the client's work: its first four frames outside the
	// runtime, pgx and the store's own plumbing, the first with its file and line.
	PathKey = "path"
	// PIDKey is the Postgres backend's pid.
	PIDKey = "pid"
	// BackendStartKey is the backend's start, as pg_stat_activity reports it.
	BackendStartKey = "backend_start"
	// VXIDKey is the transaction's virtual transaction id, from its own lock in pg_locks.
	VXIDKey = "vxid"
	// XactStartKey is the transaction's xact_start, as pg_stat_activity reports it.
	XactStartKey = "xact_start"
	// EarliestStartKey is the earliest the transaction can have started on the serving process's
	// clock, not the database's clock. It bounds overlap even when an observation or its log is late.
	EarliestStartKey = "earliest_start"
	// ApplicationKey is the connection's application_name, empty where it has none.
	ApplicationKey = "application"
	// AgeKey is the transaction's supported age when the record was written, in whole
	// milliseconds: how long Postgres's view proves it had been open.
	AgeKey = "age_ms"
	// LengthKey is the most the transaction can have lasted, in whole milliseconds, from the
	// earliest it can have started to the earliest evidence that it had ended.
	LengthKey = "length_ms"
	// LengthMinKey is the least the transaction lasted, in whole milliseconds, as Postgres's view
	// proves it.
	LengthMinKey = "length_min_ms"
	// EndKey is how the transaction ended: Commit, Rollback or Unknown.
	EndKey = "end"
	// SeenKey is the evidence its end was found by: SeenReady, SeenObserved or SeenClosed.
	SeenKey = "seen"
	// ClosedKey is true where the connection closed with the transaction open.
	ClosedKey = "closed"
	// ReasonKey is why a coverage record was written.
	ReasonKey = "reason"
	// FromKey is, on a coverage record, the start of the time it covers, and on a covered or a
	// stopped record, the moment the record before it was written.
	FromKey = "from"
	// ErrorKey is the error of a failed observation.
	ErrorKey = "error"
	// ObservationsKey is how many reads of Postgres's view the observer made since its previous
	// record.
	ObservationsKey = "observations"
	// FailuresKey is how many coverage records the process wrote since its previous record.
	FailuresKey = "failures"
	// IncompleteKey counts candidates whose latest observation failed, is the observer's own read
	// still open, or found a changing transaction that may have begun After or more before it,
	// until a read settles them or they end.
	IncompleteKey = "incomplete"
	// CandidatesKey is, on a covered or a stopped record that counts incomplete candidates, each
	// of them, "; " between two: its backend's pid and start, the virtual transaction id each of
	// the latest read's two looks at the backend's lock found ("-" for none, or where no read
	// answered), the earliest its work can have begun on the serving process's clock, and why it
	// is incomplete.
	CandidatesKey = "incomplete_candidates"
	// StateChangeKey is, on a short record and on an unresolved coverage record of a tracked
	// transaction, the state_change of the transaction's backend that a read found idle, with no
	// transaction and no transaction id: no earlier than the transaction's end.
	StateChangeKey = "state_change"
	// BoundKey is, beside StateChangeKey, that state_change less the transaction's xact_start, in
	// whole milliseconds rounded up: the most the transaction can have lasted.
	BoundKey = "bound_ms"
	// UnresolvedKey is, on a stop record, how many transactions were still unclassified.
	UnresolvedKey = "unresolved"
	// IntervalKey is, on a start record, CoverageInterval in milliseconds.
	IntervalKey = "interval_ms"
	// ThresholdKey is, on an evidence record and on a span record, the threshold of its setting,
	// in whole milliseconds.
	ThresholdKey = "threshold_ms"
	// InitiatingPathKey is, on an evidence record and on a span record, every frame captured of
	// the stack that opened the client's work, by function name, from the first frame PathKey
	// names on, " < " between two.
	InitiatingPathKey = "initiating_path"
	// ExemptKey is, on a span record, whether the call that opened the span ran under the store's
	// withoutTransactionWatch mark (the migration runner's, a concurrent index build's) or was the
	// HNSW freeze's VACUUM, which the transaction log leaves out.
	ExemptKey = "exempt"
	// SpanKey is a span's id, "<process>/<pid>/<seq>": the writing process, the backend's pid and
	// the span's number in the process.
	SpanKey = "span"
	// SpanStartKey and SpanEndKey are the wall times of a span's start and end, RFC 3339 in UTC to
	// the microsecond.
	SpanStartKey = "span_start"
	SpanEndKey   = "span_end"
	// LengthUSKey is a span's end less its start on the serving process's monotonic clock, in
	// whole microseconds.
	LengthUSKey = "length_us"
	// RoundTripsKey is, on a span's end record, how many round trips its connection made on the
	// wire while the span was open: each first read after a write, so a prepare, a describe, a
	// batch's prepares before it, each turn of a copy and BEGIN, COMMIT, ROLLBACK and savepoints
	// each count as one, and a batch sent in one write counts one. An end record without it comes
	// from a server before it, and its round trips are unknown.
	RoundTripsKey = "round_trips"
	// OpenSpansKey is, on a stop record while the span threshold is set, how many spans wrote
	// their open record and no end record, and OpenSpanIDsKey their ids, "; " between two.
	OpenSpansKey   = "open_spans"
	OpenSpanIDsKey = "open_span_ids"
)

// The values of EndKey.
const (
	Commit   = "commit"
	Rollback = "rollback"
	Unknown  = "unknown"
)

// The values of EndKey on a span's end record beside Commit, Rollback and Unknown, which a
// ReadyForQuery that says no transaction is open gives: SpanClosed where the client wrote
// Terminate or closed the connection while the span was open, and SpanTransportError where a read
// or a write on the connection failed, or the server ended the session, while it was open, with
// ErrorKey. Neither bounds the transaction.
const (
	SpanClosed         = "closed"
	SpanTransportError = "transport_error"
)

// The values of SeenKey.
const (
	// SeenReady is the server's ReadyForQuery saying no transaction is open, which carries every
	// answer of the message or pipeline before it.
	SeenReady = "ready"
	// SeenObserved is a read of Postgres's view that no longer held the transaction.
	SeenObserved = "observed"
	// SeenClosed is a read of Postgres's view after the connection closed.
	SeenClosed = "closed"
)

// The values of ReasonKey.
const (
	// ReasonFailed is an observation that failed.
	ReasonFailed = "failed"
	// ReasonUnresolved is a transaction whose end came before any evidence settled which side of
	// After it fell on: its length's bounds straddle After, an observation that came late among
	// the causes.
	ReasonUnresolved = "unresolved"
	// ReasonUnseen is a transaction that may have run, unseen, before the one an observation
	// found, in a time longer than After.
	ReasonUnseen = "unseen"
	// ReasonUnsettled is a backend whose transaction changed during each of a run of reads.
	ReasonUnsettled = "unsettled"
	// ReasonStopped is a transaction still unclassified when the observer stopped.
	ReasonStopped = "stopped"
	// ReasonOwnRead is an observer's own read still open at its first look, 4.5 s after it began:
	// the observer never reads a backend through that backend's own connection.
	ReasonOwnRead = "own read"
)

// TxID is a transaction's identity: the backend's pid, its start in microseconds since the Unix
// epoch, and the virtual transaction id.
func TxID(pid int, backendStart time.Time, vxid string) string {
	return strconv.Itoa(pid) + "@" + strconv.FormatInt(backendStart.UnixMicro(), 10) + "#" + vxid
}

// Kind is which record a Line is.
type Kind string

const (
	// OpenLine is a record of OpenMessage.
	OpenLine Kind = "open"
	// EndLine is a record of EndMessage.
	EndLine Kind = "end"
	// ShortLine is a record of ShortMessage.
	ShortLine Kind = "short"
	// CoverageLine is a record of CoverageMessage.
	CoverageLine Kind = "coverage"
	// StartedLine is a record of StartedMessage.
	StartedLine Kind = "started"
	// CoveredLine is a record of CoveredMessage.
	CoveredLine Kind = "covered"
	// StoppedLine is a record of StoppedMessage.
	StoppedLine Kind = "stopped"
)

var kinds = map[string]Kind{
	OpenMessage: OpenLine, EndMessage: EndLine, ShortMessage: ShortLine, CoverageMessage: CoverageLine,
	StartedMessage: StartedLine, CoveredMessage: CoveredLine, StoppedMessage: StoppedLine,
}

// Line is one record as Read found it. A field a record of its kind does not carry is zero.
type Line struct {
	// Time is when the record was written: its own time= attribute, or the log entry's timestamp
	// where the record carries none.
	Time time.Time
	// Source is the process's host: the Kubernetes pod of a Cloud Logging entry, or the source
	// Read was given.
	Source        string
	Kind          Kind
	Process       string
	Tx            string
	Path          string
	Application   string
	PID           int
	BackendStart  string
	VXID          string
	XactStart     string
	StateChange   string
	BoundMs       int64
	EarliestStart time.Time
	AgeMs         int64
	LengthMs      int64
	LengthMinMs   int64
	End           string
	Seen          string
	Closed        bool
	Reason        string
	From          time.Time
	Error         string
	Observations  int64
	Failures      int64
	Incomplete    int64
	Candidates    string
	Unresolved    int64
	IntervalMs    int64
}

// Read reads one log from r and answers each record whose time is in [from, to], both ends
// included, in the order the log holds them. It reads three forms, told apart by the log's first
// character that is not white space:
//
//   - '[': a JSON array of Cloud Logging LogEntry objects, as `gcloud logging read --format=json`
//     prints them;
//   - '{': LogEntry objects one after another, as a Cloud Logging sink's export writes them, one
//     per line;
//   - anything else: the lines of slog's TextHandler, as Dispatch writes them to stderr
//     (`time=2026-12-06T12:55:59.997Z level=WARN msg="…" key=value …`).
//
// In a LogEntry the record is its textPayload, read as a line of TextHandler, or its jsonPayload,
// whose message is the record's message and whose other keys are its attributes. A record's time
// is its own time attribute where it carries one, and otherwise the entry's timestamp; its Source
// is the entry's resource.labels.pod_name where the entry names one, and otherwise source.
//
// A line that is no record, and a record that does not parse (a time, a number or a value that
// does not read, or an identity it must carry and does not), is skipped and is no error. A log
// that starts as JSON and is not valid JSON is an error. The JSON forms are decoded one entry at
// a time rather than loading the entire export.
func Read(r io.Reader, source string, from, to time.Time) ([]Line, error) {
	found, _, err := read(r, source, from, to, from, to)
	return found, err
}

// read is Read for the records in [from, to], which also answers each source that wrote any line
// in [seenFrom, seenTo], a record or not.
func read(r io.Reader, source string, from, to, seenFrom, seenTo time.Time) ([]Line, map[string]bool, error) {
	s := span{source: source, from: from, to: to, seenFrom: seenFrom, seenTo: seenTo, sources: map[string]bool{}}
	if err := s.read(r); err != nil {
		return nil, nil, err
	}
	return s.found, s.sources, nil
}

// Entry is one line of a log as Each reads it: its time and its source, as Read gives them to a
// record, and, where the line reads as a record of slog's TextHandler or as a jsonPayload, its
// message and its attributes.
type Entry struct {
	Time       time.Time
	Source     string
	Message    string
	Attributes map[string]string
}

// Each reads one log from r in the forms Read reads and calls fn with every line of it that
// carries a time, whether or not it is a record of the transaction log, in the order the log holds
// them: the access log's lines and the observer's lifecycle records among them. It answers the
// error Read would, and keeps nothing of the log.
func Each(r io.Reader, source string, fn func(Entry)) error {
	s := span{source: source, from: endOfTime, sources: map[string]bool{}, each: fn}
	return s.read(r)
}

// read reads the log r holds, in whichever of Read's forms it starts with.
func (s *span) read(r io.Reader) error {
	reader := bufio.NewReader(r)
	first, err := firstNonSpace(reader)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	switch first {
	case '[', '{':
		if err := DecodeEntries(reader, s.readEntry); err != nil {
			return invalidJSON(err)
		}
		return nil
	default:
		return s.readText(reader)
	}
}

// firstNonSpace skips the white space reader starts with and answers the first byte after it,
// which it leaves unread.
func firstNonSpace(reader *bufio.Reader) (byte, error) {
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return b, reader.UnreadByte()
	}
}

// span is one read: the source and the span it reads records for, the records it found, each
// source that wrote a line in [seenFrom, seenTo], and, for Each, what it calls with every line.
type span struct {
	source           string
	from, to         time.Time
	seenFrom, seenTo time.Time
	found            []Line
	sources          map[string]bool
	each             func(Entry)
}

// DecodeEntries decodes JSON entries, as an array or one value after another, calling add with
// each. A value of another type is skipped. An array must be followed only by whitespace and EOF.
func DecodeEntries[T any](reader *bufio.Reader, add func(T)) error {
	first, err := firstNonSpace(reader)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(reader)
	next := func() error {
		var value T
		err := decoder.Decode(&value)
		if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); mistyped {
			return nil
		}
		if err != nil {
			return err
		}
		add(value)
		return nil
	}
	if first != '[' {
		for {
			err := next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	for decoder.More() {
		if err := next(); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("more JSON after the array")
		}
		return err
	}
	return nil
}

func invalidJSON(err error) error {
	return fmt.Errorf("the log starts as JSON and is not valid JSON: %w", err)
}

// entry is what Read reads of a Cloud Logging LogEntry.
type entry struct {
	TextPayload string          `json:"textPayload"`
	JSONPayload json.RawMessage `json:"jsonPayload"`
	Timestamp   string          `json:"timestamp"`
	Resource    struct {
		Labels struct {
			PodName string `json:"pod_name"`
		} `json:"labels"`
	} `json:"resource"`
}

// readEntry adds the record of e, one LogEntry, when it is one and falls in the span. A timestamp
// that does not parse is skipped, which leaves the record its own time alone.
func (s *span) readEntry(e entry) {
	source := cmp.Or(e.Resource.Labels.PodName, s.source)
	var stamped time.Time
	if parsed, err := time.Parse(time.RFC3339Nano, e.Timestamp); err == nil {
		stamped = parsed
	}
	switch {
	case e.TextPayload != "":
		if attributes, ok := textAttributes(strings.TrimRight(e.TextPayload, "\r\n")); ok {
			s.add(attributes, attributes["msg"], stamped, source)
		} else {
			s.unparsed(stamped, source)
		}
	case len(e.JSONPayload) > 0:
		if attributes, ok := jsonAttributes(e.JSONPayload); ok {
			s.add(attributes, attributes["message"], stamped, source)
		} else {
			s.unparsed(stamped, source)
		}
	default:
		s.unparsed(stamped, source)
	}
}

// readText reads slog's TextHandler records one line at a time.
func (s *span) readText(reader *bufio.Reader) error {
	for {
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if text := strings.TrimRight(line, "\r\n"); text != "" {
			if attributes, ok := textAttributes(text); ok {
				s.add(attributes, attributes["msg"], time.Time{}, s.source)
			}
		}
		if err != nil {
			return nil
		}
	}
}

// saw records that source wrote a line at at, when at is in [seenFrom, seenTo].
func (s *span) saw(at time.Time, source string) {
	if !at.IsZero() && !at.Before(s.seenFrom) && !at.After(s.seenTo) {
		s.sources[source] = true
	}
}

// unparsed is saw for an entry whose payload reads as no line of attributes: Each still gets its
// time and its source.
func (s *span) unparsed(at time.Time, source string) {
	s.saw(at, source)
	if s.each != nil && !at.IsZero() {
		s.each(Entry{Time: at, Source: source})
	}
}

// add adds the record of attributes and message, at its own time or at stamped where it carries
// none, when it is one, parses and falls in the span. Any line with a time marks its source as one
// that wrote then (saw), and is Each's.
func (s *span) add(attributes map[string]string, message string, stamped time.Time, source string) {
	line := Line{Source: source, Time: stamped}
	if written, ok := attributes["time"]; ok {
		parsed, err := time.Parse(time.RFC3339Nano, written)
		if err != nil {
			return
		}
		line.Time = parsed
	}
	s.saw(line.Time, source)
	if s.each != nil && !line.Time.IsZero() {
		s.each(Entry{Time: line.Time, Source: source, Message: message, Attributes: attributes})
	}
	kind, ok := kinds[message]
	if !ok || line.Time.IsZero() || line.Time.Before(s.from) || line.Time.After(s.to) {
		return
	}
	line.Kind = kind
	if parsed, ok := parseLine(attributes, line); ok {
		s.found = append(s.found, parsed)
	}
}

// parseLine reads attributes into line by its kind, and answers false for a record that does not
// parse.
func parseLine(attributes map[string]string, line Line) (Line, bool) {
	line.Process = attributes[ProcessKey]
	if line.Process == "" {
		return line, false
	}
	line.Tx = attributes[TxKey]
	line.Path = attributes[PathKey]
	line.Application = attributes[ApplicationKey]
	line.BackendStart = attributes[BackendStartKey]
	line.VXID = attributes[VXIDKey]
	line.XactStart = attributes[XactStartKey]
	line.StateChange = attributes[StateChangeKey]
	line.Candidates = attributes[CandidatesKey]
	line.End = attributes[EndKey]
	line.Seen = attributes[SeenKey]
	line.Reason = attributes[ReasonKey]
	line.Error = attributes[ErrorKey]
	ok := true
	integer := func(key string, target *int64) {
		if value, set := attributes[key]; set {
			parsed, err := strconv.ParseInt(value, 10, 64)
			ok = ok && err == nil
			*target = parsed
		}
	}
	var pid int64
	integer(PIDKey, &pid)
	line.PID = int(pid)
	integer(AgeKey, &line.AgeMs)
	integer(LengthKey, &line.LengthMs)
	integer(LengthMinKey, &line.LengthMinMs)
	integer(ObservationsKey, &line.Observations)
	integer(FailuresKey, &line.Failures)
	integer(UnresolvedKey, &line.Unresolved)
	integer(IncompleteKey, &line.Incomplete)
	integer(BoundKey, &line.BoundMs)
	integer(IntervalKey, &line.IntervalMs)
	if closed, set := attributes[ClosedKey]; set {
		parsed, err := strconv.ParseBool(closed)
		ok = ok && err == nil
		line.Closed = parsed
	}
	if from, set := attributes[FromKey]; set {
		parsed, err := time.Parse(time.RFC3339Nano, from)
		ok = ok && err == nil
		line.From = parsed
	}
	if earliest, set := attributes[EarliestStartKey]; set {
		parsed, err := time.Parse(time.RFC3339Nano, earliest)
		ok = ok && err == nil
		line.EarliestStart = parsed
	}
	if !ok {
		return line, false
	}
	switch line.Kind {
	case OpenLine:
		return line, line.Tx != "" && line.AgeMs > After.Milliseconds()-1
	case EndLine:
		return line, line.Tx != "" && (line.End == Commit || line.End == Rollback || line.End == Unknown)
	case ShortLine:
		_, bounded := attributes[BoundKey]
		return line, line.Tx != "" && line.StateChange != "" && bounded && line.BoundMs >= 0 && line.BoundMs <= After.Milliseconds()
	case CoverageLine:
		return line, line.Reason != "" && !line.From.IsZero()
	case CoveredLine, StoppedLine:
		return line, !line.From.IsZero()
	}
	return line, true
}

// textAttributes reads line as slog's TextHandler writes a record: key=value pairs apart by
// spaces, each key and value either bare or a quoted Go string (strconv.Quote). It answers false
// for a line that does not read so.
func textAttributes(line string) (map[string]string, bool) {
	attributes := map[string]string{}
	for {
		line = strings.TrimLeft(line, " ")
		if line == "" {
			return attributes, true
		}
		key, rest, ok := textToken(line, true)
		if !ok || !strings.HasPrefix(rest, "=") {
			return nil, false
		}
		value, rest, ok := textToken(rest[1:], false)
		if !ok {
			return nil, false
		}
		attributes[key] = value
		line = rest
	}
}

// textToken reads the key or the value line starts with: a quoted Go string, or bare text up to a
// space, for a key up to its "=" too, or to the line's end. It answers the token and the text
// after it.
func textToken(line string, key bool) (string, string, bool) {
	if !strings.HasPrefix(line, `"`) {
		for i := range len(line) {
			if line[i] == ' ' || key && line[i] == '=' {
				return line[:i], line[i:], true
			}
		}
		return line, "", true
	}
	for i := 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			i++
		case '"':
			token, err := strconv.Unquote(line[:i+1])
			if err != nil {
				return "", "", false
			}
			return token, line[i+1:], true
		}
	}
	return "", "", false
}

// jsonAttributes reads a jsonPayload: each key whose value is a string, a number or a boolean, as
// text. It answers false for a payload that is no JSON object.
func jsonAttributes(payload json.RawMessage) (map[string]string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil || values == nil {
		return nil, false
	}
	attributes := make(map[string]string, len(values))
	for key, value := range values {
		switch value := value.(type) {
		case string:
			attributes[key] = value
		case json.Number:
			attributes[key] = value.String()
		case bool:
			attributes[key] = strconv.FormatBool(value)
		}
	}
	return attributes, true
}

// Transaction is a long transaction a Verdict holds: one identity's records, open at some moment
// of the span.
type Transaction struct {
	Source, Process, Tx, Path, Application string
	PID                                    int
	VXID                                   string
	// Opened bounds the transaction's start from below on the serving process's clock. Older
	// records without EarliestStart retain the estimate from their log time less their supported age.
	Opened time.Time
	// First and Last are its first and last records' times.
	First, Last time.Time
	// AgeMs is the largest supported age its records carry.
	AgeMs int64
	// Ended is whether the log holds its end record, which End, Seen, LengthMs, LengthMinMs and
	// Closed are read from.
	Ended                 bool
	End, Seen             string
	LengthMs, LengthMinMs int64
	Closed                bool
}

// Gap is a stretch of the span in which a process's observation is not proven.
type Gap struct {
	Source, Process string
	From, To        time.Time
	Reason          string
	// Candidates is, on a GapIncomplete gap, the incomplete candidates its acknowledgement names
	// (CandidatesKey), empty where it names none.
	Candidates string
}

// The values of Gap.Reason.
const (
	// GapMissing is a process the caller expects that the log holds no coverage of.
	GapMissing = "missing process"
	// GapNoRecord is a stretch no coverage record of the process covers, the process still
	// writing records after it or not known to have started before it.
	GapNoRecord = "no coverage record"
	// GapInterrupted is a process whose records stop with no stop record.
	GapInterrupted = "interrupted"
	// GapUnresolved is a process that stopped with transactions still unclassified.
	GapUnresolved = "stopped unresolved"
	// GapUncovered is a source that wrote lines in the span with no observer coverage at all.
	GapUncovered = "no observer"
	// GapNoProcess is a stretch of the span no process's coverage records cover: before every
	// process started, after every one stopped, or between two.
	GapNoProcess = "no process"
	// GapFailureRecord is a coverage acknowledgement reporting more failures than the log holds.
	GapFailureRecord = "missing failure record"
	// GapIncomplete is an acknowledgement with candidates whose latest observation did not settle.
	GapIncomplete = "incomplete observation"
)

// ProcessCoverage is one process's lifecycle records as Judge read them.
type ProcessCoverage struct {
	Source, Process string
	// Started and Stopped are the times of its start and stop records, zero where the log holds
	// none.
	Started, Stopped time.Time
	// Covered is how many covered records it wrote in the span.
	Covered int
}

// Verdict is Judge's reading of a log for one span.
type Verdict struct {
	From, To time.Time
	// Records is every record in the span, in time order.
	Records []Line
	// Transactions is each long transaction open at some moment of the span, by first record.
	Transactions []Transaction
	// Coverage is each coverage record whose time, or the time it covers, meets the span.
	Coverage []Line
	// Gaps is each stretch of the span whose observation the log does not prove.
	Gaps []Gap
	// Processes is each process whose lifecycle records the log holds.
	Processes []ProcessCoverage
	// Acknowledgements is how many covered records are in the span, those that count failures
	// among them.
	Acknowledgements int
	// Pass is whether the span is proven: the processes' coverage holds the whole of it, no gap,
	// no long transaction and no coverage record.
	Pass bool
}

// Judge reads one or more logs and judges [from, to] (Verdict). Each log is read whole, since a
// record outside the span can be the evidence about it: a long transaction opened before it, a
// covered record after its end that covers its last seconds. expected names each source the
// caller knows served in the span, from rollout or lifecycle evidence: one the logs hold no
// coverage of is a gap. Every source that wrote any line in the span, a record or not, is expected
// too.
func Judge(logs []Log, from, to time.Time, expected []string) (Verdict, error) {
	verdict := Verdict{From: from, To: to}
	var all []Line
	sources := map[string]bool{}
	for _, log := range logs {
		lines, seen, err := read(log.Reader, log.Source, time.Time{}, endOfTime, from, to)
		if err != nil {
			return Verdict{}, fmt.Errorf("%s: %w", log.Source, err)
		}
		all = append(all, lines...)
		for source := range seen {
			sources[source] = true
		}
	}
	slices.SortStableFunc(all, func(a, b Line) int { return a.Time.Compare(b.Time) })
	for _, line := range all {
		if !line.Time.Before(from) && !line.Time.After(to) {
			verdict.Records = append(verdict.Records, line)
			if line.Kind == CoveredLine {
				verdict.Acknowledgements++
			}
		}
	}
	verdict.Transactions = transactionsIn(all, from, to)
	for _, line := range all {
		if line.Kind == CoverageLine && !line.Time.Before(from) && !line.From.After(to) {
			verdict.Coverage = append(verdict.Coverage, line)
		}
	}
	verdict.Processes, verdict.Gaps = coverageOf(all, from, to)
	for _, source := range expected {
		sources[source] = true
	}
	covered := map[string]bool{}
	for _, process := range verdict.Processes {
		covered[process.Source] = true
	}
	for _, source := range slices.Sorted(maps.Keys(sources)) {
		if covered[source] {
			continue
		}
		reason := GapUncovered
		if slices.Contains(expected, source) {
			reason = GapMissing
		}
		verdict.Gaps = append(verdict.Gaps, Gap{Source: source, From: from, To: to, Reason: reason})
	}
	verdict.Pass = len(verdict.Gaps) == 0 && len(verdict.Transactions) == 0 && len(verdict.Coverage) == 0
	return verdict, nil
}

// Log is one log Judge reads: the reader of its text, which Judge reads to its end and does not
// close, and the source a local log's records name.
type Log struct {
	Source string
	Reader io.Reader
}

// endOfTime is past every record a log holds.
var endOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// transactionsIn is each long transaction of lines possibly open at some moment of [from, to]:
// from its earliest supported start to its end record, or with no end record to the end of time.
func transactionsIn(lines []Line, from, to time.Time) []Transaction {
	byTx := map[string]*Transaction{}
	var order []string
	for _, line := range lines {
		if line.Kind != OpenLine && line.Kind != EndLine {
			continue
		}
		key := line.Source + "\x00" + line.Process + "\x00" + line.Tx
		opened := line.EarliestStart
		if opened.IsZero() {
			age := line.AgeMs
			if line.Kind == EndLine {
				age = line.LengthMinMs
			}
			opened = line.Time.Add(-time.Duration(age) * time.Millisecond)
		}
		tx, ok := byTx[key]
		if !ok {
			tx = &Transaction{Source: line.Source, Process: line.Process, Tx: line.Tx, Path: line.Path,
				Application: line.Application, PID: line.PID, VXID: line.VXID, First: line.Time,
				Opened: opened}
			byTx[key] = tx
			order = append(order, key)
		}
		tx.Last = line.Time
		if opened.Before(tx.Opened) {
			tx.Opened = opened
		}
		switch line.Kind {
		case OpenLine:
			tx.AgeMs = max(tx.AgeMs, line.AgeMs)
		case EndLine:
			tx.Ended, tx.End, tx.Seen, tx.Closed = true, line.End, line.Seen, line.Closed
			tx.LengthMs, tx.LengthMinMs = line.LengthMs, line.LengthMinMs
		}
	}
	var found []Transaction
	for _, key := range order {
		tx := byTx[key]
		if tx.Opened.After(to) || tx.Ended && tx.Last.Before(from) {
			continue
		}
		found = append(found, *tx)
	}
	return found
}

// coverageOf reads each process's lifecycle records of lines and answers them, with each gap in
// its observation of [from, to], and each stretch of [from, to] that no process's coverage holds.
func coverageOf(lines []Line, from, to time.Time) ([]ProcessCoverage, []Gap) {
	type history struct {
		coverage ProcessCoverage
		// spans is each [start, end] its covered and stopped records cover.
		spans [][2]time.Time
		last  time.Time
		// unresolved is the time of a stop record that names unclassified transactions.
		unresolved time.Time
	}
	byProcess := map[string]*history{}
	var order []string
	failureRecords := map[string][]time.Time{}
	for _, line := range lines {
		if line.Kind == CoverageLine {
			key := line.Source + "\x00" + line.Process
			failureRecords[key] = append(failureRecords[key], line.Time)
		}
	}
	var gaps []Gap
	for _, line := range lines {
		switch line.Kind {
		case StartedLine, CoveredLine, StoppedLine:
		default:
			continue
		}
		key := line.Source + "\x00" + line.Process
		h, ok := byProcess[key]
		if !ok {
			h = &history{coverage: ProcessCoverage{Source: line.Source, Process: line.Process}}
			byProcess[key] = h
			order = append(order, key)
		}
		if line.Failures > 0 && !line.Time.Before(from) && !line.From.After(to) {
			var recorded int64
			for _, at := range failureRecords[key] {
				if !at.Before(line.From) && !at.After(line.Time) {
					recorded++
				}
			}
			if recorded < line.Failures {
				gaps = append(gaps, Gap{Source: line.Source, Process: line.Process,
					From: line.From, To: line.Time, Reason: GapFailureRecord})
			}
		}
		if line.Incomplete > 0 && !line.Time.Before(from) && !line.From.After(to) {
			gaps = append(gaps, Gap{Source: line.Source, Process: line.Process,
				From: line.From, To: line.Time, Reason: GapIncomplete, Candidates: line.Candidates})
		}
		h.last = line.Time
		switch line.Kind {
		case StartedLine:
			h.coverage.Started = line.Time
		case CoveredLine:
			h.spans = append(h.spans, [2]time.Time{line.From, line.Time})
			if !line.Time.Before(from) && !line.Time.After(to) {
				h.coverage.Covered++
			}
		case StoppedLine:
			h.coverage.Stopped = line.Time
			h.spans = append(h.spans, [2]time.Time{line.From, line.Time})
			if line.Unresolved > 0 {
				h.unresolved = line.Time
			}
		}
	}
	var processes []ProcessCoverage
	var union [][2]time.Time
	for _, key := range order {
		h := byProcess[key]
		processes = append(processes, h.coverage)
		union = append(union, h.spans...)
		// The stretch of the span the process lived in: from its start record, or the span's
		// start where the log holds none, to its stop record, or the span's end where it holds
		// none.
		need := [2]time.Time{from, to}
		if !h.coverage.Started.IsZero() && h.coverage.Started.After(need[0]) {
			need[0] = h.coverage.Started
		}
		if !h.coverage.Stopped.IsZero() && h.coverage.Stopped.Before(need[1]) {
			need[1] = h.coverage.Stopped
		}
		if !h.unresolved.IsZero() && !h.unresolved.Before(from) && !h.unresolved.After(to) {
			gaps = append(gaps, Gap{Source: h.coverage.Source, Process: h.coverage.Process, From: h.unresolved, To: h.unresolved, Reason: GapUnresolved})
		}
		if need[0].After(need[1]) {
			continue
		}
		for _, stretch := range uncovered(h.spans, need) {
			reason := GapNoRecord
			if stretch[1].Equal(need[1]) && h.coverage.Stopped.IsZero() && h.last.Before(need[1]) {
				reason = GapInterrupted
			}
			gaps = append(gaps, Gap{Source: h.coverage.Source, Process: h.coverage.Process, From: stretch[0], To: stretch[1], Reason: reason})
		}
	}
	for _, stretch := range uncovered(union, [2]time.Time{from, to}) {
		gaps = append(gaps, Gap{From: stretch[0], To: stretch[1], Reason: GapNoProcess})
	}
	return processes, gaps
}

// uncovered is each stretch of need that no interval of spans holds.
func uncovered(spans [][2]time.Time, need [2]time.Time) [][2]time.Time {
	if need[0].Equal(need[1]) {
		if slices.ContainsFunc(spans, func(span [2]time.Time) bool {
			return !span[0].After(need[0]) && !span[1].Before(need[1])
		}) {
			return nil
		}
		return [][2]time.Time{need}
	}
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b [2]time.Time) int { return a[0].Compare(b[0]) })
	var stretches [][2]time.Time
	at := need[0]
	for _, covered := range sorted {
		if !at.Before(need[1]) {
			break
		}
		if covered[1].Before(at) {
			continue
		}
		if covered[0].After(at) {
			stretches = append(stretches, [2]time.Time{at, minTime(covered[0], need[1])})
		}
		if covered[1].After(at) {
			at = covered[1]
		}
	}
	if at.Before(need[1]) {
		stretches = append(stretches, [2]time.Time{at, need[1]})
	}
	return stretches
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Stamp is a time as the transaction reports print it, or "-" for a zero time.
func Stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}
