package envoyload

// counters_observer.go is side B's observer, counters (COUNTERS.md, "Interfaces side B adds
// through"; "The comparison record"). It starts the taps, the stream reader and the binding reads
// before any compared program starts, and opens no subscription on a session's relay subject: the
// relay frames are side A's record of each session's own subscription (DriverRecord.Arrivals). It
// keeps the run's book of the holds of its sessions' registrations (keepRegistrationHolds). It
// scrapes each program once the programs run, as each phase starts and every 10 seconds between
// the programs' start and the end stop, each scrape after a sample of the request tap, and at each
// 10-second round first reads the registry of each session under a hold; it runs the census case,
// the binding freshness case or the probe stops a knob names at the time "Run rules of side B"
// gives, the stops on the run's probe control; it reads the run's own settle before the end stop;
// and its finalizers, in order, admit the never-relayed population (a run of the variant
// unrelayed_plant), compare every shutdown relay end (ShutdownRelayEndFinalizer) and write the
// comparison object, every section its run makes.
//
// It acts at the moments of side A's driver (ObserverContext.Driver, LoadDriver.On) and reads the
// run through the driver's view (DriverView): the observer connection, the servers' monitors, each
// generation's /metrics, the settle, the record so far, which it keeps as the end stop finds it for
// its finalizers, the reader cases' parts, the probe, the results folder and the servers' logs.
// Invalid or missing evidence is incomplete in the record, never dropped or read as zero.

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/replyholdrelay"
)

// The checks that hold the reader cases: the census cases are h-v-recipients', the binding
// freshness cases and the series counts h-v-traffic's.
const (
	censusCheck  = "h-v-recipients"
	trafficCheck = "h-v-traffic"
)

// The counters observer's finalizers other than receipts.go's shutdown relay end, which runs
// between them.
const (
	neverRelayedFinalizerName = "counters.never_relayed"
	comparisonFinalizerName   = "counters.comparison"
)

// driverReads is what the counters observer reads of side A's driver (DriverView): the observer
// connection, the harness identities and listener operation clients the program map files, the
// servers and their monitors, each running generation's /metrics, the run's settle, its record so
// far, the reader cases' driver parts, the probe and the evaluator's scrapes of it, the results
// folder and the servers' logs. A *DriverView is one; the observer's tests give a double of their
// own.
type driverReads interface {
	HarnessIdentities() []ObserverIdentity
	OperationIdentities() map[string]OperationIdentity
	ObserverConn(ctx context.Context) (*nats.Conn, error)
	Servers() []string
	Connz(ctx context.Context, server string) ([]json.RawMessage, error)
	Varz(ctx context.Context, server string) (json.RawMessage, error)
	Generations() []DriverGeneration
	Metrics(ctx context.Context, instanceID string) ([]byte, error)
	Settle(ctx context.Context) (DriverSettle, error)
	PauseRegistrations() (resume func(), err error)
	StoredThrough(ctx context.Context, seq uint64) ([]StoredMessage, error)
	Record() DriverRecord
	ReaderCases() *ReaderCaseDriver
	Probe() ProbeControl
	LastScrapes(ctx context.Context) ([]GenerationScrape, error)
	ResultsFolder() (*ResultsFolder, error)
	ServerLogs(ctx context.Context) ([]ServerLog, error)
}

var _ driverReads = (*DriverView)(nil)

// ProgramMetrics is one program generation's /metrics answer: the program as the run names it,
// the generation, when the read started and ended, and the body, or the read's error with no body.
type ProgramMetrics struct {
	Program     string    `json:"program"`
	InstanceID  string    `json:"instance_id"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Body        []byte    `json:"-"`
	Error       string    `json:"error,omitempty"`
}

// runRecord is side A's record of the run as the comparison reads it (countersRecordOf), each
// input with its source in the record:
//   - Frames and Replies: the frames the run's sessions read and their answers, each step's in its
//     phase's recipient_transcripts and the current step's in DriverRecord.Frames;
//   - Arrivals: each frame the sessions' own subscriptions received (DriverRecord.Arrivals), with
//     the reply subject of its session's transcript of it (arrivalFrames);
//   - SessionGaps: each gap of those subscriptions, from the phases' session_stops, the run's
//     registrations and the records of the events that close a session's connection
//     (sessionGapsOf);
//   - States: each session's registry state, from the run's registrations and the phases'
//     session_stops, with side B's own holds of the sessions' registrations and the observer's
//     reads of the held sessions' registries (sessionStatesOf);
//   - Processes: each listener generation the program map lists, its machine from the run file,
//     its process id from its own relay log records, or where it wrote none from the lifetime id
//     its /metrics served (countersAttempt.recordOf), and its kill from kill_delivering_replica's
//     record;
//   - Events: every event, fault and drive record;
//   - Moves: each session a move event moved, to the listener that answered its next registration
//     (kill_delivering_replica's and rolling_restart's moved_registration_transcripts,
//     reconnect_all's registration_transcripts), from the event's start;
//   - Expected: the records each caused event must cause, from each event's record, the run's
//     registrations and its relay log records (expectedRecordsOf);
//   - Consumers: each consumer of the last consumer read, at its end;
//   - Phases: each phase's live_sessions axis;
//   - ForgetCaseSession: forget_then_complete's session;
//   - BaselineServed: the series each generation of a baseline build served at the evaluator's
//     start, by program;
//   - Evaluator: the rule evaluator's section, nil where the run starts none;
//   - ListenerBuild: the commit the run builds its listener from;
//   - Stopping: when the run sent each listener generation SIGTERM (rolling_restart, run_end_stop).
//
// An unavailable input stays incomplete, with its source's concrete error.
type runRecord struct {
	Frames            []ReceiptFrame
	Replies           []ReceiptReply
	Arrivals          []OwedFrame
	SessionGaps       []OwedGap
	Processes         []RelayProcess
	Events            []EventRecord
	Moves             []HarnessMove
	Expected          []ExpectedRecord
	Consumers         []BindingConsumerRead
	Phases            []countersPhase
	ForgetCaseSession string
	BaselineServed    map[string][]string
	Evaluator         *EvaluatorRecord
	States            []OwedStateSpan
	Owed              []OwedInterval
	ListenerBuild     *OwedAgeBuild
	Stored            []StoredMessage
	RoleSends         []RoleSend
	RoleSendAttempts  []DriverRoleSend
	Ledger            []countersLedgerCount
	Stopping          map[string]time.Time
	SessionLedger     DriverLedger
	ConnectionGaps    []ConnectionGap
	SubscriptionDrops []SubscriptionDrop
	Operations        []APIOperationEvidence

	// absent is each input of recordGaps the record has no source of, with why.
	absent map[string]string
}

// countersLedgerCount is the harness's ledger count, from At on, of one label set of
// envoy_live_sessions (its sessions registered with the listener generation, by plugin and plugin
// version) or envoy_roles_held (its roles), for one listener generation.
type countersLedgerCount struct {
	InstanceID string
	At         time.Time
	Series     string
	Labels     map[string]string
	Count      float64
}

// countersPhase is one phase as its script offered it: its live sessions and each value of a
// label kept whole its drivers offered.
type countersPhase struct {
	Name         string
	LiveSessions *float64
	Offered      []CardinalityOffered
}

// The inputs of the comparison that may have no source (runRecord.absent).
const (
	inputExpected   = "the records each caused event must cause"
	inputServed     = "the listener build's served-series list"
	inputStored     = "the independent stream consumer's stored messages"
	inputRoleSends  = "the harness's role sends"
	inputLedger     = "the registration and role ledger's counts"
	inputOperations = "the API operations' evidence"
	inputOffered    = "each phase's offered label values"
)

// recordGaps maps required inputs to the clauses that cannot compare without their evidence.
// The records each caused
// event must cause are read from the run (expectedRecordsOf): they are absent only where an event
// of the run has no row to read, or its record does not name what its row needs, and their gap
// then names each such event.
var recordGaps = map[string]struct {
	why     string
	clauses []string
}{
	inputExpected: {"side B cannot read the records an event of the run must cause", []string{"events.records"}},
	inputServed:   {"the listener BuildResult holds no served-series file", []string{"counters.owed-age"}},
	inputStored: {"the run has no completed DriverView.StoredThrough read at its fence", []string{"counters.minute-stored", "recipients.completion", "recipients.committed-uncounted", "recipients.record-loss",
		"recipients.full-erasure", "recipients.baseline-clock"}},
	inputRoleSends: {"DriverRecord.RoleSends is absent", []string{"traffic.role-sends", "traffic.role-caller-log"}},
	inputLedger:    {"DriverRecord.Ledger is absent", []string{"traffic.live-sessions", "traffic.roles"}},
	inputOperations: {"no event of the run is a scripted one-operation event: no maker runs one operation through a listener's observation control " +
		"(POST /test/jsapi) and keeps its native result and its api-operation-settled report", []string{"traffic.operation-outcomes"}},
	inputOffered: {"a phase has no readable offered_labels", []string{"traffic.cardinality"}},
}

// gap is why the record has no source of input, "" where it has one.
func (r *runRecord) gap(input string) string {
	if why, ok := r.absent[input]; ok {
		return input + ": " + why
	}
	return ""
}

// missingFor names each input the record has no source of that a clause of one of checks reads.
func (r *runRecord) missingFor(checks []string, variant string) []string {
	var needed []string
	for _, check := range checks {
		manifest, ok := CheckClauseManifest(check)
		if !ok {
			continue
		}
		clauses, _ := manifest.RequiredClauses(variant)
		needed = append(needed, clauses...)
	}
	var missing []string
	for _, input := range slices.Sorted(maps.Keys(r.absent)) {
		if slices.ContainsFunc(recordGaps[input].clauses, func(c string) bool { return slices.Contains(needed, c) }) {
			missing = append(missing, r.gap(input))
		}
	}
	return missing
}

// countersRecordOf decodes side A's record of run, rec, with the record's load sections load where
// the finalization gives them, which stand for rec's parts of the same name, and every listener's
// relay log records, which name each generation's process and the relays each caused event must
// end; it builds each session's registry state from that record and held, side B's own holds and
// reads of the held sessions' registries. It names each part that does not read.
func countersRecordOf(run *EffectiveRun, rec DriverRecord, load *LoadSections, relay []LocatedRecord, held heldRegistries) (runRecord, []string) {
	if load != nil {
		rec.Programs, rec.Processes, rec.Events, rec.Faults, rec.Drives = load.Programs, load.Processes, load.Events, load.Faults, load.Drives
		rec.ConsumerReads, rec.Phases, rec.Evaluator = load.ConsumerReads, load.Phases, load.Evaluator
	}
	out := runRecord{BaselineServed: map[string][]string{}, absent: map[string]string{}}
	out.ConnectionGaps, out.SubscriptionDrops = rec.ConnectionGaps, rec.SubscriptionDrops
	for input, gap := range recordGaps {
		out.absent[input] = gap.why
	}
	var problems []string
	section := func(name string, raw json.RawMessage, into any) bool {
		if !presentJSON(raw) {
			return false
		}
		if err := json.Unmarshal(raw, into); err != nil {
			problems = append(problems, fmt.Sprintf("side A's record: its %s does not read: %v", name, err))
			return false
		}
		return true
	}
	for _, part := range []struct {
		name string
		raw  json.RawMessage
	}{{"events", rec.Events}, {"faults", rec.Faults}, {"drives", rec.Drives}} {
		events, err := eventRecordsOf(part.raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("side A's record: its %s do not read: %v", part.name, err))
		}
		out.Events = append(out.Events, events...)
	}
	slices.SortStableFunc(out.Events, func(a, b EventRecord) int { return a.StartedAt.Compare(b.StartedAt) })

	var phases []struct {
		jvPhase
		Offered json.RawMessage `json:"offered_labels"`
	}
	offered := section("phases", rec.Phases, &phases) && len(phases) > 0
	frames := slices.Clone(rec.Frames)
	registrations := slices.Clone(rec.Registrations)
	var stops []StopTranscript
	for _, p := range phases {
		var step []FrameTranscript
		section("phase "+p.Name+"'s recipient_transcripts", p.Frames, &step)
		frames = append(frames, step...)
		var answers []RegistrationTranscript
		section("phase "+p.Name+"'s registration_transcripts", p.Registrations, &answers)
		registrations = append(registrations, answers...)
		var stopped []StopTranscript
		section("phase "+p.Name+"'s session_stops", p.Stops, &stopped)
		stops = append(stops, stopped...)
		c := countersPhase{Name: p.Name}
		if v, ok := p.Profile.Axes["live_sessions"]; ok {
			c.LiveSessions = new(v)
		}
		if !presentJSON(p.Offered) || !section("phase "+p.Name+"'s offered_labels", p.Offered, &c.Offered) || c.Offered == nil {
			offered = false
		}
		out.Phases = append(out.Phases, c)
	}
	if offered {
		delete(out.absent, inputOffered)
	}
	out.Frames, out.Replies = receiptTranscripts(frames)
	out.Arrivals = arrivalFrames(rec.Arrivals, frames)
	out.SessionGaps = append(sessionGapsOf(stops, registrations, out.Events, rec.At), connectionGapsOf(rec, stops, registrations)...)
	slices.SortStableFunc(out.SessionGaps, func(a, b OwedGap) int { return cmp.Or(a.From.Compare(b.From), strings.Compare(a.Session, b.Session)) })
	stateRegistrations, stateStops := ledgerStateInputs(rec.Ledger, slices.Clone(registrations), slices.Clone(stops))
	out.SessionLedger = rec.Ledger
	out.States = sessionStatesOf(stateRegistrations, stateStops, held)
	if rec.Ledger.Sessions != nil && rec.Ledger.Roles != nil {
		var err error
		out.Ledger, err = ledgerCountsOf(rec.Ledger)
		if err == nil {
			delete(out.absent, inputLedger)
		} else {
			out.absent[inputLedger] = err.Error()
		}
	}
	out.RoleSendAttempts = rec.RoleSends
	if rec.RoleSends != nil {
		delete(out.absent, inputRoleSends)
		for _, send := range rec.RoleSends {
			switch {
			case send.Status == 0 || send.At.IsZero():
				out.absent[inputRoleSends] = fmt.Sprintf("role %s's send through %s has no native answer or answer time", send.Role, send.Instance)
			case send.Status >= 200 && send.Status < 300:
				out.RoleSends = append(out.RoleSends, RoleSend{At: send.At, Instance: send.Instance, Path: send.Path, CallerClass: send.CallerClass, Caller: send.Caller})
			}
		}
	}
	operations, operationProblems := apiOperationsOf(out.Events)
	out.Operations = operations
	problems = append(problems, operationProblems...)
	if slices.Contains(run.Run.Checks, trafficCheck) && len(operationProblems) == 0 && slices.ContainsFunc(operations, func(op APIOperationEvidence) bool {
		return op.Coverage.Kind == APICoverageOneOperation && op.Event != "" && op.Settled != nil && op.SettledReport != nil && op.ProgramDelta != nil
	}) {
		delete(out.absent, inputOperations)
	}
	expected, unread := expectedRecordsOf(out.Events, registrations, relay, run.Settle)
	out.Expected = expected
	if len(unread) == 0 {
		delete(out.absent, inputExpected)
	} else {
		out.absent[inputExpected] = recordGaps[inputExpected].why + ": " + strings.Join(unread, "; ")
	}

	var programs []jvProgram
	section("programs", rec.Programs, &programs)
	out.Processes = relayProcesses(run, programs, out.Events, relay)
	out.Moves, out.Stopping = harnessMoves(out.Events), listenerStops(out.Events)
	if i := slices.IndexFunc(out.Events, func(r EventRecord) bool { return r.Name == forgetThenCompleteEvent }); i >= 0 {
		decodeField(out.Events[i].Fields, "session_id", &out.ForgetCaseSession)
	}
	var consumers ConsumerReadRecord
	if section("last consumer read", rec.LastConsumerRead, &consumers) {
		out.Consumers = consumerReadsOf(consumers)
	}
	var evaluator EvaluatorRecord
	if section("evaluator", rec.Evaluator, &evaluator) {
		out.Evaluator = &evaluator
	}
	programOf := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			programOf[g.InstanceID] = cmp.Or(comparatorPrograms[p.Program], p.Program)
		}
	}
	for _, instance := range slices.Sorted(maps.Keys(rec.BaselineSeries)) {
		program := programOf[instance]
		for _, s := range rec.BaselineSeries[instance] {
			if !slices.Contains(out.BaselineServed[program], s) {
				out.BaselineServed[program] = append(out.BaselineServed[program], s)
			}
		}
	}
	return out, problems
}

// eventCommonFields are the fields every event record holds (EventRecord's own), the rest of a
// record's fields being its maker's (EventRecord.Fields).
var eventCommonFields = sync.OnceValue(func() map[string]bool {
	data, _ := json.Marshal(EventRecord{})
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	common := map[string]bool{}
	for name := range fields {
		common[name] = true
	}
	return common
})

// eventRecordsOf reads raw, a record's events, faults or drives as results.json holds them, each
// name's records (EventRecord.MarshalJSON): each record with its name and its maker's fields.
func eventRecordsOf(raw json.RawMessage) ([]EventRecord, error) {
	if !presentJSON(raw) {
		return nil, nil
	}
	var byName map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &byName); err != nil {
		return nil, err
	}
	var out []EventRecord
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		for _, data := range byName[name] {
			var r EventRecord
			var fields map[string]any
			if err := errors.Join(json.Unmarshal(data, &r), json.Unmarshal(data, &fields)); err != nil {
				return out, fmt.Errorf("a record of %s: %w", name, err)
			}
			r.Name, r.Fields = name, map[string]any{}
			for field, value := range fields {
				if !eventCommonFields()[field] {
					r.Fields[field] = value
				}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// receiptTranscripts is each frame of frames once, as the receipts read it, and the answer its
// session sent on it. Side A's sessions answer each frame themselves, so no answer is an edge's
// withheld reply.
func receiptTranscripts(frames []FrameTranscript) ([]ReceiptFrame, []ReceiptReply) {
	type key struct {
		session, reply string
		seq            uint64
		at             time.Time
	}
	seen := map[key]bool{}
	var out []ReceiptFrame
	var replies []ReceiptReply
	for _, f := range frames {
		k := key{f.SessionID, f.ReplySubject, f.StreamSeq, f.ReceivedAt}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, ReceiptFrame{SessionID: f.SessionID, ReplySubject: f.ReplySubject, StreamSeq: f.StreamSeq, At: f.ReceivedAt})
		if f.AnswerWord != "" && f.AnswerErr == "" {
			replies = append(replies, ReceiptReply{SessionID: f.SessionID, ReplySubject: f.ReplySubject, StreamSeq: f.StreamSeq, Word: f.AnswerWord, At: f.AnsweredAt})
		}
	}
	return out, replies
}

// arrivalFrames is each frame of arrivals, side A's record of what the sessions' own subscriptions
// received, as the oldest owed age reads it (OwedFrame), in the order the frames arrived, with the
// reply subject of its session's transcript of it among transcripts, each read once. A session
// reads its frames one at a time and records a frame it reads after its arrival, so its
// transcripts in the order it read them are its arrivals of the same stream identity, stored
// sequence and delivery count in order, each arrived no later than its transcript. An arrival no
// transcript holds, an absent session's or one the admission filter rejected, keeps no reply
// subject.
func arrivalFrames(arrivals []RelayFrameArrival, transcripts []FrameTranscript) []OwedFrame {
	type read struct {
		session, reply string
		seq            uint64
		at             time.Time
	}
	seen := map[read]bool{}
	bySession := map[string][]FrameTranscript{}
	for _, f := range transcripts {
		k := read{f.SessionID, f.ReplySubject, f.StreamSeq, f.ReceivedAt}
		if !seen[k] {
			seen[k] = true
			bySession[f.SessionID] = append(bySession[f.SessionID], f)
		}
	}
	out := make([]OwedFrame, len(arrivals))
	positions := map[string][]int{}
	for i, a := range arrivals {
		out[i] = OwedFrame{SessionID: a.SessionID, StreamID: a.StreamID, StreamSeq: a.StreamSeq, StoredAt: a.StoredAt, Delivered: a.Delivered, At: a.ArrivedAt}
		positions[a.SessionID] = append(positions[a.SessionID], i)
	}
	for session, reads := range bySession {
		slices.SortStableFunc(reads, func(a, b FrameTranscript) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
		indices, from := positions[session], 0
		for _, f := range reads {
			for j := from; j < len(indices); j++ {
				if a := arrivals[indices[j]]; a.StreamID == f.StreamID && a.StreamSeq == f.StreamSeq && a.Delivered == f.Delivered && !a.ArrivedAt.After(f.ReceivedAt) {
					out[indices[j]].ReplySubject, from = f.ReplySubject, j+1
					break
				}
			}
		}
	}
	return out
}

// The events and stored faults whose makers close sessions' connections at the same listener and
// open others there, and those that close connections of sessions their record does not name.
var (
	// reconnectEvents close the connection of each session their record names (ownSessions) and
	// open another: side A's reconnect and side B's resume_session.
	reconnectEvents = []string{"reconnect", resumeSessionEvent}
	// pausingFaults close their act's target's connection and open another later (StoreFaultAct's
	// target, disconnected_at and reconnected_at, in their fault_act evidence).
	pausingFaults = []string{"paused_former_holder", "expired_or_restored_stream"}
	// unnamedCloses close connections of sessions their record does not name: kill_nats_server's
	// kill of a server the sessions' connections may be to, and role_holder_kill's close of its
	// holder's.
	unnamedCloses = []string{"kill_nats_server", "role_holder_kill"}
)

// sessionGapsOf is each gap of a session's own subscription on its deliver subject that side A's
// record shows, in time order: each from a moment the session's connection was still open, or
// already closed, to one by which its next connection had subscribed, or to end, the record's
// time, where none had by then (OwedGap, Session set):
//   - each stop of stops (each phase's session_stops): StopSession closes the connection once its
//     delete is answered, so from that answer, or the stop's start where it holds no answer time,
//     to the session's next registration answered after it, a start's, which subscribes first;
//   - each move (MoveSession), two registrations of a session in a row at two listener
//     generations: from the first's answer, which came while that connection was open, to the
//     second's, which the next connection subscribed before;
//   - each session an event of reconnectEvents acted on, from the event's start to its end;
//   - a stored fault of pausingFaults, its target from its act to its reconnect;
//   - an event of unnamedCloses, a gap of every session's subscription (Session "") from its start.
func sessionGapsOf(stops []StopTranscript, registrations []RegistrationTranscript, events []EventRecord, end time.Time) []OwedGap {
	answered := map[string][]RegistrationTranscript{}
	for _, g := range registrations {
		answered[g.SessionID] = append(answered[g.SessionID], g)
	}
	var out []OwedGap
	for session, list := range answered {
		slices.SortStableFunc(list, func(a, b RegistrationTranscript) int { return a.At.Compare(b.At) })
		for i := 1; i < len(list); i++ {
			if prev, next := list[i-1], list[i]; prev.ListenerInstance != next.ListenerInstance {
				out = append(out, OwedGap{Session: session, From: prev.At, To: next.At,
					Cause: fmt.Sprintf("the move of %s from %s to %s closed its connection", session, prev.ListenerInstance, next.ListenerInstance)})
			}
		}
	}
	for _, s := range stops {
		from, to := s.Delete.AnsweredAt, end
		if from.IsZero() {
			from = s.StartedAt
		}
		if i := slices.IndexFunc(answered[s.SessionID], func(g RegistrationTranscript) bool { return g.At.After(from) }); i >= 0 {
			to = answered[s.SessionID][i].At
		}
		out = append(out, OwedGap{Session: s.SessionID, From: from, To: to, Cause: fmt.Sprintf("the stop of %s at %s closed its connection", s.SessionID, s.ListenerInstance)})
	}
	for _, r := range events {
		switch {
		case slices.Contains(reconnectEvents, r.Name):
			to := end
			if r.EndedAt != nil {
				to = *r.EndedAt
			}
			for _, session := range ownSessions(r) {
				out = append(out, OwedGap{Session: session, From: r.StartedAt, To: to, Cause: fmt.Sprintf("%s closed the connection of %s and opened another", r.Name, session)})
			}
		case slices.Contains(pausingFaults, r.Name):
			for _, e := range r.Evidence {
				var act StoreFaultAct
				if e.Kind != "fault_act" || json.Unmarshal([]byte(e.Detail), &act) != nil || act.Target == "" || act.DisconnectedAt == nil {
					continue
				}
				to := end
				if act.ReconnectedAt != nil {
					to = *act.ReconnectedAt
				}
				out = append(out, OwedGap{Session: act.Target, From: act.ActedAt, To: to, Cause: fmt.Sprintf("%s closed the connection of %s", r.Name, act.Target)})
			}
		case slices.Contains(unnamedCloses, r.Name):
			out = append(out, OwedGap{From: r.StartedAt, To: end, Cause: fmt.Sprintf("%s closed connections of sessions its record does not name, from its start", r.Name)})
		}
	}
	slices.SortStableFunc(out, func(a, b OwedGap) int { return cmp.Or(a.From.Compare(b.From), strings.Compare(a.Session, b.Session)) })
	return out
}

// heldRegistries is side B's own evidence of its sessions' registry states: each hold of a
// session's registrations (RegistrationHold) and each of the observer's reads of a held session's
// registry (RegistryRead).
type heldRegistries struct {
	holds []RegistrationHold
	reads []RegistryRead
}

// RegistryRead is one of the counters observer's reads of a held session's registry at a scrape
// round, as readRegistry reads it: the session, the listener generation read, the host's readings
// just before and just after the read, the state the answer's body names, "" for none, the answer,
// and the error of a read that got none.
type RegistryRead struct {
	SessionID string        `json:"session_id"`
	Listener  string        `json:"listener"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at"`
	State     string        `json:"state"`
	Answer    RefusalAnswer `json:"answer"`
	Error     string        `json:"error"`
}

// names is the state the read names: its answer's (registryRead.names), none for a read that got
// no answer.
func (r RegistryRead) names() (string, bool) {
	if r.Error != "" {
		return "", false
	}
	return registryRead{State: r.State, Answer: r.Answer}.names()
}

// The kinds of moment of a session's registry state, in the order sessionStatesOf takes two at
// one instant: an accepted registration, a stop's start, a hold's start, a read of the registry
// and a stop's accepted delete.
const (
	stateRegistered = iota
	stateStopping
	stateHeld
	stateRead
	stateDeleted
)

// stateMoment is one moment of a session's registry state: when, its kind, and the state it
// starts, "" for an unknown one.
type stateMoment struct {
	at    time.Time
	kind  int
	state string
}

// sessionStatesOf is each session's registry state as the harness knows it (OwedStateSpan), in
// session and time order, by the rule of a span:
//   - a session is live from each registration its listener accepted (status 200) while the driver
//     keeps registering it;
//   - a stop ends its registrations at its start, and the session is gone from its delete's answer
//     only where the listener answered deleted:true; a kept or unknown delete leaves it unknown;
//   - from the start of a hold of its registrations its state is unknown until one of the
//     observer's reads of its registry names one, from the read's end; the state a read named
//     holds until the next read, stop or hold, or the next accepted registration, and a read that
//     names none, or got no answer, leaves the state unknown from its end. The release of a hold
//     changes nothing until the session's next registration.
//
// Two spans of one state in a row are one. A moment no span covers is unknown.
func sessionStatesOf(registrations []RegistrationTranscript, stops []StopTranscript, held heldRegistries) []OwedStateSpan {
	moments := map[string][]stateMoment{}
	add := func(session string, at time.Time, kind int, state string) {
		moments[session] = append(moments[session], stateMoment{at: at, kind: kind, state: state})
	}
	for _, g := range registrations {
		if g.Status == http.StatusOK {
			add(g.SessionID, g.At, stateRegistered, registryLive)
		}
	}
	for _, s := range stops {
		add(s.SessionID, s.StartedAt, stateStopping, "")
		if s.Delete.Status == http.StatusOK && s.Deleted != nil && *s.Deleted {
			add(s.SessionID, cmp.Or(s.Delete.AnsweredAt, s.StartedAt), stateDeleted, registryGone)
		}
	}
	for _, h := range held.holds {
		add(h.SessionID, h.HeldAt, stateHeld, "")
	}
	for _, r := range held.reads {
		state, _ := r.names()
		add(r.SessionID, r.EndedAt, stateRead, state)
	}
	var out []OwedStateSpan
	for _, session := range slices.Sorted(maps.Keys(moments)) {
		list := moments[session]
		slices.SortStableFunc(list, func(a, b stateMoment) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.kind, b.kind)) })
		open := -1
		for _, m := range list {
			if open >= 0 && out[open].State == m.state {
				continue
			}
			if open >= 0 {
				out[open].To, open = new(m.at), -1
			}
			if m.state != "" {
				out = append(out, OwedStateSpan{SessionID: session, State: m.state, From: m.at})
				open = len(out) - 1
			}
		}
	}
	return slices.DeleteFunc(out, func(s OwedStateSpan) bool { return s.To != nil && !s.To.After(s.From) })
}

// relayProcesses is each listener generation programs lists: its machine from run's file, its
// process id from its own relay log records (the program map's r7_process_id is null), and when
// kill_delivering_replica killed it. A generation that wrote no relay log record has no process id
// here; fillServedProcessIDs gives it the one its scrapes served.
func relayProcesses(run *EffectiveRun, programs []jvProgram, events []EventRecord, relay []LocatedRecord) []RelayProcess {
	machines := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			if p.Program == programListener {
				machines[g.InstanceID] = p.MachineID
			}
		}
	}
	processIDs := map[string]string{}
	for _, r := range relay {
		if _, ok := processIDs[r.Instance]; !ok {
			processIDs[r.Instance] = r.ProcessID
		}
	}
	killed := map[string]time.Time{}
	for _, r := range events {
		var instance string
		var at *time.Time
		decodeField(r.Fields, "instance_id", &instance)
		decodeField(r.Fields, "killed_at", &at)
		if r.Name == "kill_delivering_replica" && instance != "" && at != nil {
			killed[instance] = *at
		}
	}
	var out []RelayProcess
	for _, p := range programs {
		machine, listener := machines[p.InstanceID]
		if p.Program != programListener || !listener {
			continue
		}
		process := RelayProcess{InstanceID: p.InstanceID, MachineID: machine, ProcessID: processIDs[p.InstanceID]}
		if at, ok := killed[p.InstanceID]; ok {
			process.KilledAt = new(at)
		}
		out = append(out, process)
	}
	return out
}

// fillServedProcessIDs gives each listener generation of processes whose relay log records name no
// process id the lifetime id it served in any of scrapes (servedLifetimeID), which is the relay
// log's process_id (metrics.ProcessIdentity), and names each generation whose served lifetime is
// not its records' process id, and each that served two lifetimes.
func fillServedProcessIDs(processes []RelayProcess, scrapes [][]ProgramMetrics) []string {
	served := map[string]string{}
	twice := map[string]bool{}
	var problems []string
	for _, scrape := range scrapes {
		for _, m := range scrape {
			if m.Program != programListener || m.Error != "" {
				continue
			}
			id, ok := servedLifetimeID(m.Body)
			if !ok {
				continue
			}
			switch prev, seen := served[m.InstanceID]; {
			case !seen:
				served[m.InstanceID] = id
			case prev != id && !twice[m.InstanceID]:
				twice[m.InstanceID] = true
				problems = append(problems, fmt.Sprintf("listener generation %s served two lifetimes, %s and %s, where one process serves one", m.InstanceID, prev, id))
			}
		}
	}
	for i := range processes {
		p := &processes[i]
		switch id, ok := served[p.InstanceID]; {
		case !ok:
		case p.ProcessID == "":
			p.ProcessID = id
		case p.ProcessID != id:
			problems = append(problems, fmt.Sprintf("listener generation %s served the lifetime %s, and its relay log records name the process %s", p.InstanceID, id, p.ProcessID))
		}
	}
	return problems
}

// servedLifetimeID is the lifetime id body, a /metrics answer, serves: its four
// envoy_jetstream_api_lifetime_id parts (metrics.LifetimeParts), each once and each an unsigned
// 32-bit whole number, as ServedLifetime.ID writes them; false where body serves no such four.
func servedLifetimeID(body []byte) (string, bool) {
	exp, err := parseExposition(body)
	if err != nil {
		return "", false
	}
	var lifetime ServedLifetime
	seen := map[string]bool{}
	for _, s := range exp.samples {
		if s.name != metrics.LifetimeIDMetric {
			continue
		}
		part := s.labels["part"]
		i := slices.Index(metrics.LifetimeParts, part)
		if i < 0 || len(s.labels) != 1 || seen[part] || s.value < 0 || s.value > math.MaxUint32 || s.value != math.Trunc(s.value) {
			return "", false
		}
		seen[part], lifetime.Parts[i] = true, uint32(s.value)
	}
	if len(seen) != len(metrics.LifetimeParts) {
		return "", false
	}
	return lifetime.ID(), true
}

// moveRegistrations is, for each event that moves sessions, its evidence that holds the
// registrations after its move.
var moveRegistrations = map[string]string{
	"kill_delivering_replica": "moved_registration_transcripts",
	"rolling_restart":         "moved_registration_transcripts",
	"reconnect_all":           "registration_transcripts",
}

// harnessMoves is each session each move event moved: to the listener that answered its first
// registration at or after the event's start, as the event's evidence holds it, from that start.
func harnessMoves(events []EventRecord) []HarnessMove {
	var out []HarnessMove
	for _, r := range events {
		kind, ok := moveRegistrations[r.Name]
		if !ok {
			continue
		}
		moved := map[string]bool{}
		for _, e := range r.Evidence {
			var registrations []RegistrationTranscript
			if e.Kind != kind || json.Unmarshal([]byte(e.Detail), &registrations) != nil {
				continue
			}
			for _, g := range registrations {
				if g.Status != http.StatusOK || g.At.Before(r.StartedAt) || moved[g.SessionID] {
					continue
				}
				moved[g.SessionID] = true
				out = append(out, HarnessMove{Event: r.Name, SessionID: g.SessionID, To: g.ListenerInstance, At: r.StartedAt})
			}
		}
	}
	return out
}

// listenerStops is when the run sent each listener generation SIGTERM: rolling_restart's stop of
// the generation it replaced, and run_end_stop's of each listener left.
func listenerStops(events []EventRecord) map[string]time.Time {
	out := map[string]time.Time{}
	for _, r := range events {
		switch r.Name {
		case "rolling_restart":
			var instance string
			var at *time.Time
			decodeField(r.Fields, "old_instance_id", &instance)
			decodeField(r.Fields, "sigterm_at", &at)
			if instance != "" && at != nil {
				out[instance] = *at
			}
		case "run_end_stop":
			var listeners []struct {
				InstanceID string    `json:"instance_id"`
				SIGTERMAt  time.Time `json:"sigterm_at"`
			}
			decodeField(r.Fields, "listeners", &listeners)
			for _, l := range listeners {
				out[l.InstanceID] = l.SIGTERMAt
			}
		}
	}
	return out
}

// stopEndCauses are the causes a relay end that a listener's stop makes may name: listener_stopping,
// or binding_lost where the stop's drain cleared the binding first (COUNTERS.md, "The records each
// caused event must cause", rolling_restart and run_end_stop).
var stopEndCauses = []string{"listener_stopping", "binding_lost"}

// noRecordEvents are the events and makers whose row of COUNTERS.md's table "The records each
// caused event must cause" asks for no record: a record one of them causes is held to the id rules
// alone.
var noRecordEvents = append([]string{"reconnect", "kill_nats_server", "revoke_credential", "nojs_requests", restartLostEvent, repairAtConfirmEvent,
	resumeSessionEvent, uncountedWindowEvent, registrationRefusalEvent, sendsUnresponsiveEvent, fanoutUnresponsiveEvent, reapSessionsEvent,
	nakRecipientEvent, expireKeptCopiesEvent, deadLettersEvent, "api_operation"}, plantedFaultNames...)

// expectations is a reading of the records each caused event must cause: each session's accepted
// registrations in time order, every relay log record, the run's end, the run's settle bound, the
// records read so far and each event whose records cannot be read, named.
type expectations struct {
	accepted map[string][]RegistrationTranscript
	relay    []RelayRecord
	end      time.Time
	settle   time.Duration
	out      []ExpectedRecord
	unread   []string
}

// expectedRecordsOf is the records each event of events must cause (COUNTERS.md, "The records each
// caused event must cause"), read from the event's own record, from registrations, every
// registration answer the run's record holds, and from relay, every listener's relay log records,
// with settle the run's settle bound; and each event whose records cannot be read, named: one no
// row of the table reads, and one whose record does not name what its row needs. Each record must
// lie from its event's start, or from the SIGTERM that makes it, to the run's end, the end of
// run_end_stop or the last relay log record, whichever is later; rolling_restart's gain starts lie
// within the settle bound of its end, and a pause's records before the session's next accepted
// registration at another listener.
func expectedRecordsOf(events []EventRecord, registrations []RegistrationTranscript, relay []LocatedRecord, settle time.Duration) ([]ExpectedRecord, []string) {
	x := &expectations{accepted: map[string][]RegistrationTranscript{}, settle: settle}
	accept := func(answers []RegistrationTranscript) {
		for _, g := range answers {
			if g.Status == http.StatusOK && g.SessionID != "" && g.ListenerInstance != "" {
				x.accepted[g.SessionID] = append(x.accepted[g.SessionID], g)
			}
		}
	}
	accept(registrations)
	for _, r := range events {
		accept(evidenceRegistrations(r, "registration_transcripts"))
		accept(evidenceRegistrations(r, "moved_registration_transcripts"))
		if r.Name == "run_end_stop" && r.EndedAt != nil && r.EndedAt.After(x.end) {
			x.end = *r.EndedAt
		}
	}
	for session := range x.accepted {
		slices.SortStableFunc(x.accepted[session], func(a, b RegistrationTranscript) int { return a.At.Compare(b.At) })
	}
	for _, r := range relay {
		x.relay = append(x.relay, r.RelayRecord)
		if r.At.After(x.end) {
			x.end = r.At
		}
	}
	seen := map[string]int{}
	for _, r := range events {
		seen[r.Name]++
		x.event(r, fmt.Sprintf("%s#%d", r.Name, seen[r.Name]))
	}
	return x.out, x.unread
}

// event reads the records r, labelled label, must cause, by its row of the table.
func (x *expectations) event(r EventRecord, label string) {
	from := r.StartedAt
	switch r.Name {
	case "register":
		started := acceptedFrom(r, "registration_transcripts", nil)
		x.counted(label, "sessions", fieldInt(r, "sessions"), len(started))
		for _, g := range started {
			x.expect(label, g.ListenerInstance, g.SessionID, relayEventStart, []string{"registration"}, from, x.end, "the registration's answer, from that listener")
		}
	case "clean_stop", "new_delivery_epoch":
		deleted := deletedSessions(r)
		x.counted(label, "sessions", fieldInt(r, "sessions"), len(deleted))
		for _, session := range deleted {
			if r.Name == "new_delivery_epoch" {
				g, ok := x.firstAccepted(session, from)
				if !ok {
					x.cannot(label, "no registration of session %s accepted from its start names the listener of its new epoch", session)
					continue
				}
				x.expect(label, g.ListenerInstance, session, relayEventRunReplaced, []string{"new_epoch"}, from, x.end, "the registration's answer")
				continue
			}
			instance, ok := x.listenerAt(session, from, false)
			if !ok {
				x.cannot(label, "no registration of session %s accepted by its start names the listener whose relay it ends", session)
				continue
			}
			x.expect(label, instance, session, relayEventEnd, nil, from, x.end, "the delete's answer")
		}
	case "reconnect_all":
		moved := acceptedFrom(r, "registration_transcripts", nil)
		x.counted(label, "sessions", fieldInt(r, "sessions"), len(moved))
		for _, g := range moved {
			x.expect(label, g.ListenerInstance, g.SessionID, relayEventStart, []string{"registration"}, from, x.end, "each registration's answer; frames from the new listener's reply inbox")
			old, ok := x.listenerAt(g.SessionID, from, true)
			switch {
			case !ok:
				x.cannot(label, "no registration of session %s accepted before its start names the listener it moved from", g.SessionID)
			case old != g.ListenerInstance:
				x.expect(label, old, g.SessionID, relayEventEnd, nil, from, x.end, "each registration's answer")
			}
		}
	case "slow_recipients", "absent_recipients":
		own := ownSessions(r)
		x.counted(label, "sessions", fieldInt(r, "sessions"), len(own))
		for _, session := range own {
			x.paused(label, session, "", from)
		}
	case pauseRelaysEvent:
		var sessions []string
		decodeField(r.Fields, "session_ids", &sessions)
		x.counted(label, "sessions", fieldInt(r, "sessions"), len(sessions))
		for _, session := range sessions {
			x.paused(label, session, "", from)
		}
	case keepOwedRecipientEvent:
		session, instance := fieldString(r, "session_id"), fieldString(r, "listener")
		if session == "" || instance == "" {
			x.cannot(label, "its record names no kept recipient and its listener")
			return
		}
		x.paused(label, session, instance, from)
	case "kill_delivering_replica":
		killed := fieldString(r, "instance_id")
		moved := acceptedFrom(r, "moved_registration_transcripts", func(g RegistrationTranscript) bool { return g.ListenerInstance != killed })
		x.counted(label, "moved_sessions", fieldInt(r, "moved_sessions"), len(moved))
		for _, g := range moved {
			x.expect(label, g.ListenerInstance, g.SessionID, relayEventStart, []string{"registration"}, from, x.end,
				"the process's Wait result; registration answers at the survivors; frames from their reply inboxes")
		}
	case "rolling_restart":
		old, replacement := fieldString(r, "old_instance_id"), fieldString(r, "new_instance_id")
		if old == "" || replacement == "" {
			x.cannot(label, "its record names no old generation and no replacement")
			return
		}
		x.expect(label, replacement, "", relayEventBind, nil, from, x.end, "both processes' starts and Wait results; the new process's /v1 answer")
		moved := acceptedFrom(r, "moved_registration_transcripts", func(g RegistrationTranscript) bool { return g.ListenerInstance == replacement })
		x.counted(label, "moved_sessions", fieldInt(r, "moved_sessions"), len(moved))
		ended := from
		if r.EndedAt != nil {
			ended = *r.EndedAt
		}
		for _, g := range moved {
			x.expect(label, replacement, g.SessionID, relayEventStart, []string{"binding"}, from, ended.Add(x.settle), "registration answers at the new address")
		}
		for _, session := range x.running(old, from) {
			x.expect(label, old, session, relayEventEnd, stopEndCauses, from, x.end, "both processes' starts and Wait results")
		}
	case "run_end_stop":
		var listeners []struct {
			InstanceID string    `json:"instance_id"`
			SIGTERMAt  time.Time `json:"sigterm_at"`
		}
		decodeField(r.Fields, "listeners", &listeners)
		for _, l := range listeners {
			for _, session := range x.running(l.InstanceID, l.SIGTERMAt) {
				x.expect(label, l.InstanceID, session, relayEventEnd, stopEndCauses, l.SIGTERMAt, x.end, "each child's Wait result and both output EOFs")
			}
		}
	case plantGapEvent:
		var answer *RegistrationTranscript
		decodeField(r.Fields, "answer", &answer)
		session := fieldString(r, "session_id")
		if session == "" || answer == nil || answer.ListenerInstance == "" {
			x.cannot(label, "its record names no session and no listener that answered its registration")
			return
		}
		x.expect(label, answer.ListenerInstance, session, relayEventStart, []string{"registration"}, from, x.end, "side B's catalogue")
	case forgetThenCompleteEvent:
		session, instance := fieldString(r, "session_id"), fieldString(r, "listener")
		if session == "" || instance == "" {
			x.cannot(label, "its record names no session and no listener")
			return
		}
		x.expect(label, instance, session, relayEventStart, nil, from, x.end, "side B's catalogue")
		x.expect(label, instance, session, relayEventForget, []string{"pause"}, from, x.end, "side B's catalogue")
		x.expect(label, instance, session, relayEventEnd, nil, from, x.end, "side B's catalogue")
	case plantUnrelayedAtBindEvent:
		replacement := fieldString(r, "new_instance_id")
		var planted []string
		decodeField(r.Fields, "planted", &planted)
		if replacement == "" {
			x.cannot(label, "its record names no replacement")
			return
		}
		x.expect(label, replacement, "", relayEventBind, nil, from, x.end, "side B's catalogue")
		for _, session := range planted {
			x.expect(label, replacement, session, relayEventStart, nil, from, x.end, "side B's catalogue")
		}
	case relayRefusalEvent:
		if _, notExercised := r.Fields["not_exercised"]; notExercised {
			return
		}
		session, instance := fieldString(r, "session_id"), fieldString(r, "listener")
		if session == "" || instance == "" {
			x.cannot(label, "its record names no session and no listener")
			return
		}
		x.expect(label, instance, session, relayEventStart, []string{"registration"}, from, x.end,
			"each stored message as the stream reader holds it; the session consumer's acknowledgement floor; the session's transcript")
	default:
		if !slices.Contains(noRecordEvents, r.Name) {
			x.cannot(label, "no row of COUNTERS.md's table \"The records each caused event must cause\" reads its records")
		}
	}
}

// expect adds one record label's event must cause: of kind, with one of causes (none for any), at
// instance, of session ("" for any), from from to to, and the event's evidence outside the records.
func (x *expectations) expect(label, instance, session, kind string, causes []string, from, to time.Time, evidence string) {
	x.out = append(x.out, ExpectedRecord{Event: label, Instance: instance, SessionID: session, Kind: kind, Causes: causes, From: from, To: to, Evidence: []string{evidence}})
}

// cannot names label's event as one whose records cannot be read, and why.
func (x *expectations) cannot(label, format string, args ...any) {
	x.unread = append(x.unread, label+": "+fmt.Sprintf(format, args...))
}

// counted names label's event as unread where its record names fewer sessions than its field
// field counts.
func (x *expectations) counted(label, field string, want, named int) {
	if named < want {
		x.cannot(label, "its record names %d of the %d sessions its %s counts", named, want, field)
	}
}

// paused adds the forget of cause pause and the recreation of the consumer that a pause of
// session's relay makes, at instance, or where instance is "" at the listener that accepted the
// session's latest registration by from, between from and its next accepted registration at
// another listener.
func (x *expectations) paused(label, session, instance string, from time.Time) {
	if instance == "" {
		var ok bool
		if instance, ok = x.listenerAt(session, from, false); !ok {
			x.cannot(label, "no registration of session %s accepted by its start names the listener of its relay", session)
			return
		}
	}
	to := x.stays(session, instance, from)
	x.expect(label, instance, session, relayEventForget, []string{"pause"}, from, to, "the transcripts; the consumer advisories")
	x.expect(label, instance, session, relayEventConsumerRecreated, nil, from, to, "the transcripts; the consumer advisories")
}

// listenerAt is the listener that accepted session's latest registration at or before t, before t
// where strict.
func (x *expectations) listenerAt(session string, t time.Time, strict bool) (string, bool) {
	instance := ""
	for _, g := range x.accepted[session] {
		if g.At.After(t) || strict && g.At.Equal(t) {
			break
		}
		instance = g.ListenerInstance
	}
	return instance, instance != ""
}

// firstAccepted is session's first accepted registration at or after t.
func (x *expectations) firstAccepted(session string, t time.Time) (RegistrationTranscript, bool) {
	for _, g := range x.accepted[session] {
		if !g.At.Before(t) {
			return g, true
		}
	}
	return RegistrationTranscript{}, false
}

// stays is when session leaves instance after from: its first registration a listener other than
// instance accepted after from, else the run's end.
func (x *expectations) stays(session, instance string, from time.Time) time.Time {
	for _, g := range x.accepted[session] {
		if g.At.After(from) && g.ListenerInstance != instance {
			return g.At
		}
	}
	return x.end
}

// running is the session of each relay at instance that the relay log records show started and
// not ended at at, sorted.
func (x *expectations) running(instance string, at time.Time) []string {
	type span struct {
		session    string
		start, end *time.Time
	}
	relays := map[string]*span{}
	for _, r := range x.relay {
		if r.Instance != instance || r.RelayID == "" {
			continue
		}
		s := relays[r.RelayID]
		if s == nil {
			s = &span{session: r.SessionID}
			relays[r.RelayID] = s
		}
		switch {
		case r.Event == relayEventStart && (s.start == nil || r.At.Before(*s.start)):
			s.start = new(r.At)
		case r.Event == relayEventEnd && (s.end == nil || r.At.Before(*s.end)):
			s.end = new(r.At)
		}
	}
	var sessions []string
	for _, s := range relays {
		if s.start != nil && !s.start.After(at) && (s.end == nil || s.end.After(at)) && !slices.Contains(sessions, s.session) {
			sessions = append(sessions, s.session)
		}
	}
	slices.Sort(sessions)
	return sessions
}

// evidenceRegistrations is every registration answer r's evidence of kind holds.
func evidenceRegistrations(r EventRecord, kind string) []RegistrationTranscript {
	var out []RegistrationTranscript
	for _, e := range r.Evidence {
		var answers []RegistrationTranscript
		if e.Kind == kind && json.Unmarshal([]byte(e.Detail), &answers) == nil {
			out = append(out, answers...)
		}
	}
	return out
}

// acceptedFrom is each session's first registration that r's evidence of kind holds accepted at or
// after r's start, of those keep keeps (all where keep is nil), by session.
func acceptedFrom(r EventRecord, kind string, keep func(RegistrationTranscript) bool) []RegistrationTranscript {
	first := map[string]RegistrationTranscript{}
	for _, g := range evidenceRegistrations(r, kind) {
		if g.Status != http.StatusOK || g.At.Before(r.StartedAt) || keep != nil && !keep(g) {
			continue
		}
		if prev, ok := first[g.SessionID]; !ok || g.At.Before(prev.At) {
			first[g.SessionID] = g
		}
	}
	out := make([]RegistrationTranscript, 0, len(first))
	for _, session := range slices.Sorted(maps.Keys(first)) {
		out = append(out, first[session])
	}
	return out
}

// deletedSessions is each session whose delete answer r's evidence holds (session_delete_answer).
func deletedSessions(r EventRecord) []string {
	var out []string
	for _, e := range r.Evidence {
		var answer struct {
			SessionID string `json:"session_id"`
		}
		if e.Kind == "session_delete_answer" && json.Unmarshal([]byte(e.Detail), &answer) == nil && answer.SessionID != "" {
			out = append(out, answer.SessionID)
		}
	}
	return out
}

// ownSessions is each session r's evidence holds a registration answer or a frame of, the sessions
// side A's event acted on (EventContext.ownRegistrations and ownFrames), sorted.
func ownSessions(r EventRecord) []string {
	var out []string
	for _, e := range r.Evidence {
		var items []struct{ SessionID string }
		if e.Kind != "registration_transcripts" && e.Kind != "recipient_transcripts" || json.Unmarshal([]byte(e.Detail), &items) != nil {
			continue
		}
		for _, item := range items {
			if item.SessionID != "" && !slices.Contains(out, item.SessionID) {
				out = append(out, item.SessionID)
			}
		}
	}
	slices.Sort(out)
	return out
}

// fieldInt is r's field name as a whole number, 0 where it is absent.
func fieldInt(r EventRecord, name string) int {
	var n int
	decodeField(r.Fields, name, &n)
	return n
}

// fieldString is r's field name as a string, "" where it is absent.
func fieldString(r EventRecord, name string) string {
	var s string
	decodeField(r.Fields, name, &s)
	return s
}

// consumerReadsOf is each consumer read lists (each a jetstream.ConsumerInfo of its consumer-list
// pages), answered by the read's end.
func consumerReadsOf(read ConsumerReadRecord) []BindingConsumerRead {
	data, err := json.Marshal(read.Values)
	if err != nil {
		return nil
	}
	var infos []struct {
		Name    string    `json:"name"`
		Created time.Time `json:"created"`
	}
	if json.Unmarshal(data, &infos) != nil {
		return nil
	}
	out := make([]BindingConsumerRead, 0, len(infos))
	for _, c := range infos {
		out = append(out, BindingConsumerRead{Consumer: c.Name, AnsweredAt: read.At, Created: c.Created})
	}
	return out
}

// relayRefusals is each message the run's relay refusals stored that a relay refused, by reason:
// the listener counts the refused outcome and its reason only for a relay's first refusal of a
// message, which the harness's relay_refusal makes and no other event of a run does.
type relayRefusals map[string][]RelayRefusal

// relayRefusalsOf reads the relay_refusal records of events: each message of each record's reason
// whose frame reached no session. A record of a reason the harness does not exercise holds no
// message.
func relayRefusalsOf(events []EventRecord) relayRefusals {
	out := relayRefusals{}
	for _, r := range events {
		if r.Name != relayRefusalEvent {
			continue
		}
		var reason string
		var messages []RelayRefusal
		decodeField(r.Fields, "reason", &reason)
		decodeField(r.Fields, "refused", &messages)
		for _, m := range messages {
			if !m.FrameSeen {
				out[reason] = append(out[reason], m)
			}
		}
	}
	return out
}

// in is how many of the refused messages were stored in [from, to).
func (r relayRefusals) in(from, to time.Time) int {
	n := 0
	for _, messages := range r {
		for _, m := range messages {
			if !m.StoredAt.Before(from) && m.StoredAt.Before(to) {
				n++
			}
		}
	}
	return n
}

// values is the harness's value of envoy_session_delivery_refusals_total for each reason of its
// label, the refused messages of that reason, and of envoy_session_delivery_outcomes_total's
// refused outcome, all of them: 0 for a reason, or a run, of none.
func (r relayRefusals) values() []HarnessValue {
	total := 0.0
	var out []HarnessValue
	for _, reason := range fixedLabel(relayRefusalReasons...).values {
		n := float64(len(r[reason]))
		total += n
		out = append(out, HarnessValue{Program: cmdListener, Series: deliveryRefusalsSeries, Labels: map[string]string{"reason": reason}, Value: new(n)})
	}
	return append(out, HarnessValue{Program: cmdListener, Series: deliveryOutcomesSeries, Labels: map[string]string{"outcome": "refused"}, Value: new(total)})
}

// relayRefusalNotExercised is one refusal reason no harness input causes, and why.
type relayRefusalNotExercised struct {
	Reason string `json:"reason"`
	Cause  string `json:"cause"`
}

// relayRefusalsNotExercisedList is notExercised, each refusal reason no harness input causes with
// its cause, by reason: the harness's value of each is 0, as of a reason the run made none of.
func relayRefusalsNotExercisedList(notExercised map[string]string) []relayRefusalNotExercised {
	out := []relayRefusalNotExercised{}
	for _, reason := range slices.Sorted(maps.Keys(notExercised)) {
		out = append(out, relayRefusalNotExercised{Reason: reason, Cause: notExercised[reason]})
	}
	return out
}

// CountersEvidence is what the comparison writer read of one run: the run; the settle; the
// baseline scrape, each phase's start scrape, the observer's own 10-second rounds and the settled
// cut's scrape; the served samples of that cut; side A's record of the run; the workload cut the
// record holds; every listener's relay log records; the stream readings; the binding reads; the
// acknowledgement tap's observation, nil where it is incomplete (AckErr); the census and binding
// freshness cases' records; each hold of the run's sessions' registrations and each of the
// rounds' reads of a held session's registry; and each listener output stream read whole, with
// whether every one of them read.
type CountersEvidence struct {
	Run              *EffectiveRun
	Settle           *SettleResult
	Baseline         []ProgramMetrics
	Phases           []CountersPhaseScrape
	Rounds           []CountersRound
	Final            []ProgramMetrics
	Served           []ServedSample
	Records          runRecord
	Cut              time.Time
	Relay            []LocatedRecord
	Readings         StreamReadings
	Binding          BindingReads
	Acks             *AckTapObservation
	AckErr           error
	Census           *CensusCaseRecord
	Gauge            *GaugeCaseRecord
	Holds            []RegistrationHold
	RegistryReads    []RegistryRead
	BindingProcesses []BindingGaugeProcess

	outputs      []listenerOutput
	outputsWhole bool
}

// CountersPhaseScrape is the scrape the observer took as a phase started, or its error.
type CountersPhaseScrape struct {
	Phase   string
	At      time.Time
	Metrics []ProgramMetrics
	Error   string
}

// CountersRound is one of the observer's own scrape rounds: when it began, and each program's
// /metrics answer, or the error of a scrape that failed.
type CountersRound struct {
	At      time.Time
	Metrics []ProgramMetrics
	Error   string
}

// countersRoundInterval is the pace of the observer's own scrape rounds, the driver's 10-second
// scrapes of COUNTERS.md ("Exercised", "The oldest owed age").
const countersRoundInterval = 10 * time.Second

func init() {
	RegisterObserverImpl(&countersObserver{clock: clock.Real()})
}

// countersObserver is the observer counters. Each attempt it prepares keeps its own state, by run
// id and pod uid, which its finalizers find again from their input.
type countersObserver struct {
	clock clock.Clock

	mu       sync.Mutex
	attempts map[countersKey]*countersAttempt
}

type countersKey struct{ run, pod string }

func (o *countersObserver) Name() string { return countersObserverName }

// Prepare registers the attempt's acts on the run's driver (ObserverContext.Driver) at their
// moments: the taps and readers once the servers serve, before any program; the baseline scrape,
// the scrape rounds and the probe's pacer once the first generations answer; a scrape and any probe
// stop at each phase's start; the census or binding freshness case once the producers stop; and
// the end of the rounds and the settle before the end stop. A run with no driver, of an executor
// other than load, is refused.
func (o *countersObserver) Prepare(_ context.Context, oc *ObserverContext) error {
	if oc == nil || oc.Run == nil || oc.Recorder == nil {
		return errors.New("counters: the observer needs the run and its recorder")
	}
	if oc.Driver == nil {
		return fmt.Errorf("counters: the run gives the observer no driver (ObserverContext.Driver), which only a run of executor %s has, "+
			"so no moment of the run reaches it", ExecutorLoad)
	}
	a, err := newCountersAttempt(oc.Run, o.clock)
	if err != nil {
		return err
	}
	a.store, a.harnessCommit = oc.Recorder.Store, oc.Recorder.Harness.Commit
	key := countersKey{oc.Recorder.RunID, oc.Recorder.PodUID}
	o.mu.Lock()
	if o.attempts == nil {
		o.attempts = map[countersKey]*countersAttempt{}
	}
	_, taken := o.attempts[key]
	if !taken {
		o.attempts[key] = a
	}
	o.mu.Unlock()
	if taken {
		return fmt.Errorf("counters: the attempt of run %s on pod %s is prepared twice", key.run, key.pod)
	}
	for _, m := range a.moments() {
		oc.Driver.On(m, func(ctx context.Context, v *DriverView) error { return a.act(ctx, m, v.Phase, v) })
	}
	if a.gaugeCase == GaugeCaseBindingEvidenceExpiry {
		oc.Driver.InterposeListenerNATS(a.interposeListenerNATS)
	}
	return nil
}

// moments are the driver's moments the attempt acts at: once the producers stop only in a run of a
// census or binding freshness case.
func (a *countersAttempt) moments() []DriverMoment {
	moments := []DriverMoment{MomentServersServe, MomentFirstGenerationsReady, MomentPhaseStart}
	if a.censusCase != "" || a.gaugeCase != "" {
		moments = append(moments, MomentProducersStopped)
	}
	return append(moments, MomentBeforeEndStop, MomentProgramsStopped)
}

// act is the attempt's act at the driver's moment m, on v, the driver's view then; phase is the
// phase whose start MomentPhaseStart is.
func (a *countersAttempt) act(ctx context.Context, m DriverMoment, phase string, v driverReads) error {
	switch m {
	case MomentServersServe:
		return a.start(ctx, v)
	case MomentFirstGenerationsReady:
		return a.afterPrograms(ctx, v)
	case MomentPhaseStart:
		return a.atPhase(ctx, phase)
	case MomentProducersStopped:
		return a.afterProducers(ctx, v)
	case MomentBeforeEndStop:
		return a.beforeEndStop(ctx, v)
	case MomentProgramsStopped:
		return a.cutTaps(ctx)
	}
	return fmt.Errorf("counters: no act at the driver's moment %s", m)
}

// Finalizers are the never-relayed admission, the shutdown relay ends and the comparison writer,
// in that order.
func (o *countersObserver) Finalizers() []Finalizer {
	return []Finalizer{
		{Name: neverRelayedFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return a.admitNeverRelayed(ctx, fin)
		})},
		{Name: shutdownRelayEndFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return ShutdownRelayEndFinalizer(a.shutdownEvidence).Run(ctx, fin)
		})},
		{Name: comparisonFinalizerName, Observer: countersObserverName, Run: o.finalizer(func(ctx context.Context, a *countersAttempt, fin *FinalizationInput) (FinalizerResult, error) {
			return a.writeComparison(ctx, fin)
		})},
	}
}

// attempt is the prepared attempt of run on pod.
func (o *countersObserver) attempt(run, pod string) (*countersAttempt, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := o.attempts[countersKey{run, pod}]
	if !ok {
		return nil, fmt.Errorf("counters: no prepared attempt of run %s on pod %s", run, pod)
	}
	return a, nil
}

// finalizer runs fn on the attempt its input names.
func (o *countersObserver) finalizer(fn func(context.Context, *countersAttempt, *FinalizationInput) (FinalizerResult, error)) func(context.Context, *FinalizationInput) (FinalizerResult, error) {
	return func(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
		a, err := o.attempt(fin.RunID, fin.PodUID)
		if err != nil {
			return FinalizerResult{}, err
		}
		return fn(ctx, a, fin)
	}
}

// The shutdown cut includes acknowledgements after the earlier settled workload cut.
func (a *countersAttempt) shutdownEvidence(ctx context.Context, fin *FinalizationInput) (ReceiptsInput, time.Time, []listenerOutput, error) {
	if fin.WorkloadCutAt.IsZero() {
		return ReceiptsInput{}, time.Time{}, nil, errors.New("counters: the record holds no workload cut to divide the shutdown relay ends from the others")
	}
	ev, _ := a.evidence(ctx, fin)
	in, _, _ := a.receiptsInput(ev)
	return in, fin.WorkloadCutAt, ev.outputs, nil
}

// countersAttempt is one attempt's observer state.
type countersAttempt struct {
	run   *EffectiveRun
	clock clock.Clock
	// store is the attempt's object store, where a census or binding freshness case keeps each raw
	// read its record names, and the API section each cut's answer; read back, it holds the
	// probe's spooled output.
	store ObjectStore
	// harnessCommit is the run's harness commit, whose h-v-api-accounting proof the API section
	// needs.
	harnessCommit string

	censusCase, gaugeCase string
	stopsByPhase          map[string]string

	// scrapeMu orders the scrapes, so each one's request tap sample comes just before it.
	scrapeMu      sync.Mutex
	serverLogsMu  sync.Mutex
	serverLogRefs map[string]ObjectRef
	// finalMu guards final, the listeners' output and its relay log records as the finalization
	// read them once for every finalizer of the attempt: each child's output is final once the
	// finalization collected it.
	finalMu sync.Mutex
	final   *finalOutputs

	mu sync.Mutex
	// view is the driver's view the attempt reads the run through, from the moment the servers
	// serve on: each read answers the run as it stands at the read.
	view          driverReads
	lifetimes     *ProgramLifetimes
	observers     []HarnessObserverIdentity
	operations    map[string]OperationIdentity
	servers       []string
	requests      *RequestTap
	subscribedAt  time.Time
	replies       *ReplyTap
	acks          *AckTap
	tapsCut       bool
	tapsDrainAt   time.Time
	tapsFlushErr  error
	requestHealth *TapHealth
	stream        *StreamReader
	binding       *BindingReader
	stopReaders   context.CancelFunc
	readers       sync.WaitGroup
	readerErrs    []string

	// fences is the run's kill fences, which its session driver keeps (MakerFences).
	fences KillFences

	baseline      []ProgramMetrics
	baselineErr   string
	phases        []CountersPhaseScrape
	rounds        []CountersRound
	apiScrapes    []APIScrape
	stopRounds    context.CancelFunc
	roundsRunning sync.WaitGroup
	census        *CensusCaseRecord
	gauge         *GaugeCaseRecord
	probe         ProbeControl
	probeStops    ProbeStops
	paced         *PacedProbe
	probeErr      string
	stops         []countersStop
	stopsRunning  sync.WaitGroup
	settle        *SettleResult
	lastScrape    []ProgramMetrics
	neverRelayed  *NeverRelayed
	// holds is the run's book of the holds of its sessions' registrations, which the attempt keeps
	// from its start (keepRegistrationHolds) until stopHolds; registryReads is each read of a held
	// session's registry its rounds made (readHeldRegistries).
	holds         *registrationHolds
	stopHolds     func()
	registryReads []RegistryRead
	// endRecord is side A's record as the attempt read it before the end stop, once the settle
	// returned: the run abandons its sessions at the workload cut, so a read after the cut holds no
	// frame, registration or live session, and the finalizers read this one.
	endRecord *DriverRecord
	// stableProfileDone closes once C0, which startStableProfile starts once the first generations
	// answer, has kept its record; nil where the run's census case is another or C0 did not start.
	stableProfileDone chan struct{}
	stored            []StoredMessage
	storedErr         string
	listenerLogs      map[string]*listenerLogFollow
	controls          *listenerControls
	bindingRelays     map[string]*replyholdrelay.Relay
	bindingProcesses  []BindingGaugeProcess
}

// newCountersAttempt reads the knobs of side B's run rules: census_case, gauge_case and
// probe_stops, which the run rules have already checked.
func newCountersAttempt(run *EffectiveRun, clk clock.Clock) (*countersAttempt, error) {
	a := &countersAttempt{run: run, clock: clk, stopsByPhase: map[string]string{}}
	rf := &run.Run
	var errs []error
	// The case actions exist only in a run of the check that holds the reader cases.
	if _, ok := rf.Knobs[censusCaseKnob]; ok && slices.Contains(rf.Checks, censusCheck) {
		v, err := knobValue(rf, censusCaseKnob, censusCases)
		a.censusCase, errs = v, append(errs, err)
	}
	if _, ok := rf.Knobs[gaugeCaseKnob]; ok && slices.Contains(rf.Checks, trafficCheck) {
		v, err := knobValue(rf, gaugeCaseKnob, gaugeCases)
		a.gaugeCase, errs = v, append(errs, err)
	}
	if value, ok := rf.Knobs[probeStopsKnob]; ok {
		stops, isMap := value.(map[string]any)
		if !isMap {
			errs = append(errs, fmt.Errorf("knobs.%s %v is not a mapping of a phase to its stop", probeStopsKnob, value))
		}
		for phase, stop := range stops {
			s, _ := stop.(string)
			if !slices.Contains(probeStops, s) {
				errs = append(errs, fmt.Errorf("knobs.%s: the phase %s's stop %v is none of %s", probeStopsKnob, phase, stop, strings.Join(probeStops, ", ")))
			}
			a.stopsByPhase[phase] = s
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("counters: %w", err)
	}
	return a, nil
}

// start starts the taps, the stream reader and the binding reads, in that order, on the run's
// observer connection, each with one reading taken before it returns, so every compared program's
// first request, delivery and bind fall inside them, and keeps the run's book of the holds of its
// sessions' registrations from before any session starts; the attempt reads the run through v from
// then on. The readers run on a lifetime of their own, past the work deadline until every
// measured program has stopped. No reader subscribes a session's relay subject: the send route's
// probe reads a relay subject no subscription holds as a stopped session
// (cmd/listener/connection_probe.go), so the relay frames are side A's record of the sessions' own
// subscriptions.
func (a *countersAttempt) start(ctx context.Context, v driverReads) (err error) {
	conn, err := v.ObserverConn(ctx)
	if err != nil {
		return fmt.Errorf("counters: the observer connection: %w", err)
	}
	servers := v.Servers()
	if len(servers) == 0 {
		return errors.New("counters: the driver names no server for the binding reads")
	}
	var observers []HarnessObserverIdentity
	for _, id := range v.HarnessIdentities() {
		observers = append(observers, HarnessObserverIdentity{Name: id.ConnectionName, NATSUser: id.User, InboxPrefixes: []string{id.InboxPrefix}})
	}
	operations := v.OperationIdentities()
	lifetimes, err := runLifetimes(a.run, observers, operations, nil)
	if err != nil {
		return fmt.Errorf("counters: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.view, a.lifetimes, a.observers, a.operations, a.servers = v, lifetimes, observers, operations, slices.Clone(servers)
	defer func() {
		if err != nil {
			a.closeTaps()
		}
	}()
	if a.requests, err = StartRequestTap(conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the request tap: %w", err)
	}
	a.subscribedAt = a.clock.Now()
	if a.replies, err = StartReplyTap(conn, lifetimes); err != nil {
		return fmt.Errorf("counters: the reply tap: %w", err)
	}
	if a.acks, err = StartAckTap(conn); err != nil {
		return fmt.Errorf("counters: the acknowledgement tap: %w", err)
	}
	a.stream = NewStreamReader(StreamInfoOf(conn, bus.Stream), a.clock.Now, a.clock.Sleep)
	a.binding = &BindingReader{Machines: listenerMachines(a.run), Servers: slices.Clone(servers), Durable: NATSBindingDurable(conn),
		Connz: viewConnz(v), Varz: viewVarzNow(v), Now: a.clock.Now, Sleep: a.clock.Sleep}
	a.stream.readOnce(ctx, StreamReadPeriodic, "")
	a.binding.ReadOnce(ctx)
	if a.holds, a.stopHolds, err = keepRegistrationHolds(a.run); err != nil {
		return fmt.Errorf("counters: %w", err)
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.stopReaders = cancel
	// The stream reader reads as the reader of this run (RunFor), so the event bracket hook reads
	// around each event of the run with it.
	streamReads := func(ctx context.Context) error { return a.stream.RunFor(ctx, a.run) }
	for name, run := range map[string]func(context.Context) error{"the stream reader": streamReads, "the binding reads": a.binding.Run} {
		a.readers.Go(func() {
			if err := run(life); err != nil {
				a.mu.Lock()
				a.readerErrs = append(a.readerErrs, name+": "+err.Error())
				a.mu.Unlock()
			}
		})
	}
	runAttempts.Store(a.run, a)
	return nil
}

// runAttempts is the counters attempt of each run, by the run as the driver applies it
// (EffectiveRun), from its start until it stops: the attempt whose acknowledgement tap and kill
// fences side B's makers reach through the run's session driver (workloadSessions' MakerAcks and
// MakerFences). A run with no counters observer has none.
var runAttempts sync.Map

// attemptOf is the counters attempt of run, nil where run has none.
func attemptOf(run *EffectiveRun) *countersAttempt {
	a, _ := runAttempts.Load(run)
	attempt, _ := a.(*countersAttempt)
	return attempt
}

// observeAcks is the acknowledgement tap's record so far (AckTap.Observe).
func (a *countersAttempt) observeAcks() (AckTapObservation, error) {
	a.mu.Lock()
	acks := a.acks
	a.mu.Unlock()
	if acks == nil {
		return AckTapObservation{}, errors.New("counters: the acknowledgement tap is not running")
	}
	return acks.Observe()
}

// snapshotTaps flushes each tap and counts what each has taken, for a kill fence.
func (a *countersAttempt) snapshotTaps(ctx context.Context) (TapsSnapshot, error) {
	a.mu.Lock()
	requests, replies, acks := a.requests, a.replies, a.acks
	a.mu.Unlock()
	if requests == nil || replies == nil || acks == nil {
		return TapsSnapshot{}, errors.New("counters: the taps are not running")
	}
	if err := errors.Join(requests.Flush(ctx), replies.Flush(ctx), acks.Flush(ctx)); err != nil {
		return TapsSnapshot{}, err
	}
	snap := TapsSnapshot{At: a.clock.Now(), Taken: map[string]int{}}
	for _, n := range requests.Counts() {
		snap.Taken["requests"] += n
	}
	if err := errors.Join(replies.taken(func() { snap.Taken["replies"] = len(replies.replies) }),
		acks.taken(func() { snap.Taken["acknowledgements"] = len(acks.record) })); err != nil {
		return TapsSnapshot{}, err
	}
	return snap, nil
}

// viewConnz is v's /connz?subs=1&auth=true of a server, every page, each read as a ConnzRead.
func viewConnz(v driverReads) func(context.Context, string) ([]ConnzRead, error) {
	return func(ctx context.Context, server string) ([]ConnzRead, error) {
		raw, err := v.Connz(ctx, server)
		if err != nil {
			return nil, err
		}
		pages := make([]ConnzRead, len(raw))
		for i, page := range raw {
			if err := json.Unmarshal(page, &pages[i]); err != nil {
				return nil, fmt.Errorf("%s's /connz page %d: %w", server, i+1, err)
			}
		}
		return pages, nil
	}
}

// viewVarzNow is the time v's /varz of a server answered at.
func viewVarzNow(v driverReads) func(context.Context, string) (time.Time, error) {
	return func(ctx context.Context, server string) (time.Time, error) {
		raw, err := v.Varz(ctx, server)
		if err != nil {
			return time.Time{}, err
		}
		varz, err := ParseVarz(raw)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s's /varz: %w", server, err)
		}
		return varz.Now, nil
	}
}

// closeTaps closes each tap started, once; a.mu is held.
func (a *countersAttempt) closeTaps() {
	if a.requests != nil {
		_ = a.requests.Close()
	}
	if a.replies != nil {
		_ = a.replies.Close()
	}
	if a.acks != nil {
		_ = a.acks.Close()
	}
	a.requests, a.replies, a.acks = nil, nil, nil
}

func (a *countersAttempt) endReaders() {
	a.endRounds()
	a.mu.Lock()
	cancel := a.stopReaders
	a.stopReaders = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.readers.Wait()
}

// The connection owner closes it after this hook; reading live health after that would reject
// every complete record along with genuinely lost observations.
func (a *countersAttempt) cutTaps(ctx context.Context) error {
	a.endReaders()
	a.mu.Lock()
	if a.tapsCut {
		a.mu.Unlock()
		return nil
	}
	requests, replies, acks := a.requests, a.replies, a.acks
	a.mu.Unlock()
	if requests == nil || replies == nil || acks == nil {
		return nil
	}
	flushErr := errors.Join(requests.Flush(ctx), replies.Flush(ctx), acks.Flush(ctx))
	health := requests.Health()
	drainedAt := a.clock.Now()
	closeErr := errors.Join(requests.Close(), replies.Close(), acks.Close())
	a.mu.Lock()
	a.tapsCut, a.requestHealth = true, &health
	a.tapsFlushErr = errors.Join(flushErr, closeErr)
	if a.tapsFlushErr == nil {
		a.tapsDrainAt = drainedAt
	}
	if a.tapsFlushErr != nil {
		a.readerErrs = append(a.readerErrs, "the taps' shutdown cut: "+a.tapsFlushErr.Error())
	}
	a.mu.Unlock()
	return nil
}

// stop ends the scrape rounds, the readers, the taps and the run's book of holds, once the
// comparison is written.
func (a *countersAttempt) stop() {
	runAttempts.CompareAndDelete(a.run, a)
	a.endReaders()
	a.mu.Lock()
	a.closeTaps()
	stopHolds := a.stopHolds
	a.stopHolds = nil
	a.mu.Unlock()
	if stopHolds != nil {
		stopHolds()
	}
	a.closeInputs()
}

// scrape reads the /metrics of every program generation running now through the driver, each
// with the host's readings just before and after its read and its error where it failed, just after
// the request tap's sample of the requests it recorded so far, and keeps both as one round of the
// API section's cuts. Scrapes run one at a time.
func (a *countersAttempt) scrape(ctx context.Context) ([]ProgramMetrics, error) {
	a.scrapeMu.Lock()
	defer a.scrapeMu.Unlock()
	a.mu.Lock()
	v := a.view
	a.mu.Unlock()
	if v == nil {
		return nil, errors.New("the taps and readers did not start, so the observer holds no view of the run's driver")
	}
	before := a.requestSample(ctx)
	var metrics []ProgramMetrics
	for _, g := range v.Generations() {
		m := ProgramMetrics{Program: g.Program, InstanceID: g.InstanceID, StartedAt: a.clock.Now()}
		body, err := v.Metrics(ctx, g.InstanceID)
		m.CompletedAt = a.clock.Now()
		if err != nil {
			m.Error = err.Error()
		}
		m.Body = body
		metrics = append(metrics, m)
	}
	a.mu.Lock()
	a.apiScrapes = append(a.apiScrapes, APIScrape{Before: before, Metrics: metrics})
	a.mu.Unlock()
	return metrics, nil
}

// requestSample is the request tap's count of the requests it recorded under each prefix once a
// flush returned, with why it may have lost requests by then; nil where the tap did not start.
func (a *countersAttempt) requestSample(ctx context.Context) *APIRecorderSample {
	a.mu.Lock()
	requests := a.requests
	a.mu.Unlock()
	if requests == nil {
		return nil
	}
	s := &APIRecorderSample{StartedAt: a.clock.Now()}
	if err := requests.Flush(ctx); err != nil {
		s.Lost = fmt.Errorf("the request tap's flush: %w", err)
	}
	s.Counts, s.EndedAt = requests.Counts(), a.clock.Now()
	if err := requests.Health().Check("request tap"); err != nil && s.Lost == nil {
		s.Lost = err
	}
	return s
}

// startRounds takes a scrape round before it returns, so the first is the programs' start's, and
// then one every countersRoundInterval until endRounds; a scrape endRounds cut short is no round.
func (a *countersAttempt) startRounds(ctx context.Context) {
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.mu.Lock()
	a.stopRounds = cancel
	a.mu.Unlock()
	at := a.clock.Now()
	a.takeRound(life, at)
	a.roundsRunning.Go(func() {
		for a.clock.Sleep(life, at.Add(countersRoundInterval).Sub(a.clock.Now())) == nil {
			at = a.clock.Now()
			a.takeRound(life, at)
		}
	})
}

// takeRound takes the scrape round that began at at, its reads of the held sessions' registries
// first, unless life ended during its scrape.
func (a *countersAttempt) takeRound(life context.Context, at time.Time) {
	a.readHeldRegistries(life)
	metrics, err := a.scrape(life)
	if life.Err() != nil {
		return
	}
	round := CountersRound{At: at, Metrics: metrics}
	if err != nil {
		round.Error = err.Error()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rounds = append(a.rounds, round)
}

// readHeldRegistries reads the registry of each session under a hold now (registrationHolds.held),
// one at a time, at the listener it registers with, each read bounded by bus.RequestTimeout and
// kept with the host's readings just before and just after it, its answer and its error. A session
// that no longer runs is read no more, and a read life cut short is no read.
func (a *countersAttempt) readHeldRegistries(life context.Context) {
	a.mu.Lock()
	holds := a.holds
	a.mu.Unlock()
	for _, h := range holds.held() {
		listener, requests, running := h.listener()
		if !running {
			continue
		}
		read := RegistryRead{SessionID: h.SessionID, Listener: listener, StartedAt: a.clock.Now()}
		ctx, cancel := context.WithTimeout(life, bus.RequestTimeout)
		got, err := readRegistry(ctx, requests, silencedSession{SessionID: h.SessionID, Listener: listener})
		cancel()
		read.EndedAt, read.State, read.Answer = a.clock.Now(), got.State, got.Answer
		if err != nil {
			read.Error = err.Error()
		}
		if life.Err() != nil {
			return
		}
		a.mu.Lock()
		a.registryReads = append(a.registryReads, read)
		a.mu.Unlock()
	}
}

// endRounds ends the scrape rounds and waits for the one in flight.
func (a *countersAttempt) endRounds() {
	a.mu.Lock()
	cancel := a.stopRounds
	a.stopRounds = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.roundsRunning.Wait()
}

// afterPrograms takes the baseline scrape, after the programs start and before any load, starts
// the scrape rounds, starts C0 where the run's census case is the stable profile
// (startStableProfile), and starts the stops' paced probe on the run's probe control (v.Probe)
// where the run makes the probe stops: its first process is the generation the run started
// (ProbeStarterOf), and P5 times its restarts by the evaluator's scrapes of each generation
// (v.LastScrapes). A failed scrape is kept as missing evidence; a probe that does not start fails
// the run, whose stops it was for.
func (a *countersAttempt) afterPrograms(ctx context.Context, v driverReads) error {
	metrics, err := a.scrape(ctx)
	a.mu.Lock()
	a.baseline = metrics
	if err != nil {
		a.baselineErr = err.Error()
	}
	a.mu.Unlock()
	a.startRounds(ctx)
	if a.censusCase == CensusCaseStableProfile {
		if err := a.startStableProfile(ctx, v); err != nil {
			return err
		}
	}
	if len(a.stopsByPhase) == 0 {
		return nil
	}
	control := v.Probe()
	if control == nil {
		return errors.New("counters: the run makes probe stops, and the driver gives no probe control: the run names no probe")
	}
	reader, ok := a.store.(ObjectReader)
	if !ok {
		return errors.New("counters: the attempt's store cannot be read back, so no probe generation's spooled output can be followed")
	}
	life := context.WithoutCancel(ctx)
	stops := ProbeStops{Clock: a.clock, Scrapes: probeLastScrapes(life, v, control)}
	paced, _, err := stops.StartProbe(life, ProbeStarterOf(control, a.clock, reader))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.probe, a.probeStops, a.paced = control, stops, paced
	if err != nil {
		a.probeErr = err.Error()
		return fmt.Errorf("counters: the probe: %w", err)
	}
	return nil
}

// probeLastScrapes is ProbeStops.Scrapes on v: the lastScrape the rule evaluator's Prometheus
// reports, as v reads its targets at the call, of the target of the probe generation generation
// that control started; none where Prometheus has not scraped it yet or its targets do not read,
// which the stops read again.
func probeLastScrapes(ctx context.Context, v driverReads, control ProbeControl) func(generation int) []time.Time {
	return func(generation int) []time.Time {
		generations := control.Generations()
		if generation < 1 || generation > len(generations) {
			return nil
		}
		read, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
		scrapes, err := v.LastScrapes(read)
		if err != nil {
			return nil
		}
		for _, s := range scrapes {
			if s.Program == programProbe && s.InstanceID == generations[generation-1].InstanceID && !s.LastScrape.IsZero() {
				return []time.Time{s.LastScrape}
			}
		}
		return nil
	}
}

// countersStop is one probe stop's record and the phase that made it.
type countersStop struct {
	Phase  string
	Record ProbeStopRecord
}

// atPhase scrapes every program as phase starts, and starts the probe stop the phase makes, from
// the probe's line mark now; the stop runs through the phase on its own.
func (a *countersAttempt) atPhase(ctx context.Context, phase string) error {
	at := a.clock.Now()
	metrics, err := a.scrape(ctx)
	mark := CountersPhaseScrape{Phase: phase, At: at, Metrics: metrics}
	if err != nil {
		mark.Error = err.Error()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.phases = append(a.phases, mark)
	stop, ok := a.stopsByPhase[phase]
	if !ok {
		return nil
	}
	if a.paced == nil {
		return fmt.Errorf("counters: phase %s makes the probe stop %s, and no probe runs", phase, stop)
	}
	from := a.paced.Current().Lines.Mark()
	life := context.WithoutCancel(ctx)
	a.stopsRunning.Go(func() {
		record := a.runStop(life, stop, from)
		a.mu.Lock()
		a.stops = append(a.stops, countersStop{Phase: phase, Record: record})
		a.mu.Unlock()
	})
	return nil
}

// runStop is one probe stop of probe_control.go.
func (a *countersAttempt) runStop(ctx context.Context, stop string, from LineMark) ProbeStopRecord {
	s, paced := a.probeStops, a.paced
	switch stop {
	case stopRolePath:
		return s.RolePath(ctx, paced.Current(), from)
	case stopBothPaths:
		return s.BothPaths(ctx, paced.Current(), from)
	case stopSends:
		return s.Sends(ctx, paced.Current(), from)
	case stopProcess:
		return s.ProcessEnd(ctx, paced, from)
	default:
		return s.LateReceipts(ctx, paced, from)
	}
}

// afterProducers runs the census case or the binding freshness case the knobs name, now that the
// profile's producers have stopped, through census_cases.go's and binding_gauge_cases.go's runs,
// built from the reader-case parts side A's driver gives (v.ReaderCases); C0, which started once
// the first generations answered, it waits for instead. A case whose run lacks a part no source
// gives does not run: its record is incomplete and names each part.
func (a *countersAttempt) afterProducers(ctx context.Context, v driverReads) error {
	stopped := a.clock.Now()
	parts := v.ReaderCases()
	if parts == nil {
		return errors.New("counters: the run names a reader case, and the driver gives no reader-case parts, which it gives only in a run whose check's manifest names one")
	}
	switch a.censusCase {
	case "":
	case CensusCaseStableProfile:
		a.mu.Lock()
		done := a.stableProfileDone
		a.mu.Unlock()
		if done == nil {
			return errors.New("counters: C0 did not start once the first generations answered")
		}
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("counters: C0 had not ended by the work deadline: %w", ctx.Err())
		}
	default:
		run, missing := a.censusCaseRun(ctx, v, parts, stopped)
		a.keepCensus(run, missing, func() CensusCaseRecord { return run.Run(ctx) })
	}
	if a.gaugeCase != "" {
		run, missing := a.gaugeCaseRun(ctx, v, parts)
		record := GaugeCaseRecord{Case: run.Case, Steps: []CaseStep{}, Processes: []BindingGaugeProcess{}, Verdict: VerdictIncomplete, Problems: missing}
		if len(missing) == 0 {
			record = run.Run(ctx)
		}
		a.mu.Lock()
		a.gauge = &record
		a.mu.Unlock()
	}
	return nil
}

// startStableProfile starts C0, the stable profile, on a goroutine of its own, once the first
// generations answer and before the profile's first phase: its reads before it calls
// ReaderCaseDriver.Profile, which waits until the last phase settled, come before the run offers
// any load, and its reads after come once the profile ran, while the act once the producers stop
// waits for it (stableProfileDone). A C0 whose run lacks a part keeps its incomplete record at once.
func (a *countersAttempt) startStableProfile(ctx context.Context, v driverReads) error {
	parts := v.ReaderCases()
	if parts == nil {
		return errors.New("counters: the run names C0, and the driver gives no reader-case parts, which it gives only in a run whose check's manifest names one")
	}
	run, missing := a.censusCaseRun(ctx, v, parts, time.Time{})
	done := make(chan struct{})
	a.mu.Lock()
	a.stableProfileDone = done
	a.mu.Unlock()
	life := context.WithoutCancel(ctx)
	go func() {
		defer close(done)
		a.keepCensus(run, missing, func() CensusCaseRecord { return run.Run(life) })
	}()
	return nil
}

// keepCensus keeps the census case's record: run's incomplete record naming missing where a part
// is missing, else the record runCase answers.
func (a *countersAttempt) keepCensus(run *CensusCaseRun, missing []string, runCase func() CensusCaseRecord) {
	record := newCensusCase(run).rec
	if len(missing) > 0 {
		record.Verdict, record.Problems = VerdictIncomplete, missing
	} else {
		record = runCase()
	}
	a.mu.Lock()
	a.census = &record
	a.mu.Unlock()
}

// readerCaseListeners is each listener generation v's driver runs now, as the reader cases name
// a replica.
func readerCaseListeners(v driverReads) []ReplicaProcess {
	var out []ReplicaProcess
	for _, g := range v.Generations() {
		if g.Program == programListener {
			out = append(out, ReplicaProcess{MachineID: g.MachineID, InstanceID: g.InstanceID, Address: g.Address, InboxPrefix: g.InboxPrefix})
		}
	}
	return out
}

// censusCaseRun is census_case's run of the knob's case: the listeners v's driver runs, the
// replica controller, the next generation's name, the registrations and the profile's wait of side
// A's reader-case parts, each listener's census scrape through v, the build's kind, the case's own
// subject and the controller lane C1 excludes (census_cases.go, censusCaseSubject and
// C1ControllerLane), for a case that holds the census durable's pin TTL as the observer
// connection reads it (ReadCensusPinnedTTL), the run's settle bound, when the producers stopped,
// the attempt's store and the host clock. C0 changes nothing, so its stream is the observer
// connection's reads (ObserverCensusStream); mutation cases use the driver's harness connection.
func (a *countersAttempt) censusCaseRun(ctx context.Context, v driverReads, parts *ReaderCaseDriver, stopped time.Time) (*CensusCaseRun, []string) {
	run := &CensusCaseRun{Case: a.censusCase, Listeners: readerCaseListeners(v), NextInstance: parts.NextInstance, Processes: parts.Replicas,
		Scrape: func(ctx context.Context, instance string) (CensusScrape, error) {
			started := a.clock.Now()
			body, err := v.Metrics(ctx, instance)
			if err != nil {
				return CensusScrape{}, err
			}
			return ObserveCensusScrape(instance, body, started, a.clock.Now())
		},
		Register: func(ctx context.Context, instance string, r CaseRegistration) error {
			return parts.Register(ctx, instance, r.SessionID, r.SelfSubscribed, r.Topics)
		},
		Profile: parts.Profile, Build: censusBuildOf(a.run), Subject: censusCaseSubject, ControllerLane: C1ControllerLane(),
		Bound: a.run.Settle, ProducersStopped: stopped, StoreObject: a.storeObject, Now: a.clock.Now, Sleep: a.clock.Sleep}
	var missing []string
	name := func(part string) { missing = append(missing, "census case "+a.censusCase+": "+part) }
	conn, connErr := v.ObserverConn(ctx)
	switch {
	case a.censusCase != CensusCaseStableProfile && parts.HarnessConn == nil:
		name("ReaderCaseDriver.HarnessConn is nil (CensusCaseRun.Stream)")
	case a.censusCase != CensusCaseStableProfile:
		run.Stream = harnessCensusStream{ObserverCensusStream{Conn: parts.HarnessConn, Now: a.clock.Now}}
	case connErr != nil:
		name("the observer connection, which C0 reads on (CensusCaseRun.Stream): " + connErr.Error())
	default:
		run.Stream = ObserverCensusStream{Conn: conn, Now: a.clock.Now}
	}
	if run.Build == CensusTagged || len(censusCaseScopes[a.censusCase]) > 0 {
		run.Control = a.listenerControls(v)
		for _, listener := range run.Listeners {
			if _, err := run.Control.Seq(ctx, listener.InstanceID); err != nil {
				name("CensusCaseRun.Control: " + err.Error())
			}
		}
	}
	if slices.Contains(censusCaseScopes[a.censusCase], MutationHold) {
		err := connErr
		if err == nil {
			run.PinnedTTL, err = ReadCensusPinnedTTL(ctx, conn)
		}
		if err != nil {
			name("the census durable's pin TTL does not read: " + err.Error())
		}
	}
	return run, missing
}

// censusBuildOf is the kind of the run's listener build: tagged where it carries the observation
// build's tag.
func censusBuildOf(run *EffectiveRun) CensusBuildKind {
	if slices.ContainsFunc(run.Run.Builds, func(b RunBuild) bool {
		return b.Program == programListener && slices.Contains(b.Tags, observationBuildTag)
	}) {
		return CensusTagged
	}
	return CensusNormal
}

// gaugeCaseRun takes its counts and role from the driver's ledger, not a measured gauge.
func (a *countersAttempt) gaugeCaseRun(ctx context.Context, v driverReads, parts *ReaderCaseDriver) (*GaugeCaseRun, []string) {
	run := &GaugeCaseRun{Case: a.gaugeCase, Processes: parts.Replicas, Control: a.listenerControls(v),
		Scrape: func(ctx context.Context, instance string) (GaugeScrape, error) {
			started := a.clock.Now()
			body, err := v.Metrics(ctx, instance)
			if err != nil {
				return GaugeScrape{}, err
			}
			return ObserveGaugeScrape(instance, body, started, a.clock.Now())
		},
		Relaying: func(ctx context.Context, instance string) ([]bool, error) {
			log, err := a.listenerLog(ctx, v, instance)
			return log.Relaying, err
		},
		StoreObject: a.storeObject, Bound: a.run.Settle, Now: a.clock.Now, Sleep: a.clock.Sleep}
	var missing []string
	name := func(detail string) { missing = append(missing, "binding freshness case "+a.gaugeCase+": "+detail) }
	listeners := readerCaseListeners(v)
	if len(listeners) == 0 {
		name("the driver gives no running listener generation for A")
		return run, missing
	}
	run.A = listeners[0]
	if parts.NextInstance != nil {
		run.A2Instance = parts.NextInstance(run.A)
	}
	if run.A2Instance == "" {
		name("the run file has no generation that replaces A")
	}
	if parts.RecreateDurable != nil {
		run.RecreateDurable = func(ctx context.Context) error { return parts.RecreateDurable(ctx, run.A.MachineID) }
	}
	if a.gaugeCase == GaugeCaseBindingEvidenceExpiry {
		run.HoldBindingReplies = func(ctx context.Context) error { return a.holdBindingReplies(ctx, run.A.InstanceID) }
		run.RepliesHeld = func() bool { return a.bindingRepliesHeld(run.A.InstanceID) }
		a.mu.Lock()
		prepared := a.bindingRelays[run.A.InstanceID] != nil
		a.mu.Unlock()
		if !prepared {
			name("GaugeCaseRun.HoldBindingReplies: A has no prepared reply relay")
		}
	}
	rec := v.Record()
	var sessions []LedgerSession
	selected := map[string]bool{}
	for _, session := range rec.Ledger.Sessions {
		if slices.ContainsFunc(session.Listeners, func(span LedgerSpan) bool { return span.Instance == run.A.InstanceID && span.To == nil }) {
			sessions = append(sessions, session)
			selected[session.SessionID] = true
		}
	}
	var roles []LedgerRole
	for _, role := range rec.Ledger.Roles {
		if role.To == nil && selected[role.SessionID] {
			roles = append(roles, role)
		}
	}
	run.Sessions, run.Roles = len(sessions), len(roles)
	if run.Sessions == 0 || run.Roles == 0 {
		name("DriverRecord.Ledger gives no nonzero session and role set held by A")
	} else if parts.Register == nil || parts.ClaimRole == nil || parts.DeliverRole == nil {
		name("the reader-case driver lacks Register, ClaimRole or DeliverRole")
	} else {
		specs := map[string]SessionSpec{}
		for _, spec := range rec.LiveSessions {
			specs[spec.ID] = spec
		}
		run.Setup = func(ctx context.Context, instance string) error {
			for _, session := range sessions {
				if err := parts.Register(ctx, instance, session.SessionID, true, specs[session.SessionID].Topics); err != nil {
					return err
				}
			}
			for _, role := range roles {
				if err := parts.ClaimRole(ctx, instance, role.SessionID, role.Role); err != nil {
					return err
				}
			}
			return nil
		}
		run.DeliverRole = func(ctx context.Context, instance string) error {
			return parts.DeliverRole(ctx, instance, roles[0].Role)
		}
	}
	if _, err := run.Control.Seq(ctx, run.A.InstanceID); err != nil {
		name("GaugeCaseRun.Control and GaugeCaseRun.Relaying: " + err.Error())
	}
	return run, missing
}

// storeObject keeps one raw read of a case as a JSON object of the attempt, and answers its
// reference.
func (a *countersAttempt) storeObject(ctx context.Context, name string, data []byte) (ObjectRef, error) {
	return a.store.InsertOnce(ctx, name, "application/json", data)
}

// beforeEndStop ends the scrape rounds, waits for the probe stops, settles the comparison on the
// run's own settle (v.Settle) within the run's settle bound, and then keeps side A's record as v
// reads it (endRecord), which the finalizers read; side A records the workload cut once it
// returns. A settle that fails is kept with its reason: the comparison is then incomplete.
func (a *countersAttempt) beforeEndStop(ctx context.Context, v driverReads) error {
	a.endRounds()
	waited := make(chan struct{})
	go func() {
		a.stopsRunning.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-ctx.Done():
		return fmt.Errorf("counters: the probe stops had not ended by the work deadline: %w", ctx.Err())
	}
	if bindingInputsRequired(a.run.Run) && !beforeCounters(a.run) && a.gaugeCase == "" && censusBuildOf(a.run) == CensusTagged {
		problems := a.captureBindings(ctx, v)
		a.mu.Lock()
		a.readerErrs = append(a.readerErrs, problems...)
		a.mu.Unlock()
	}
	source := countersSettleSource{a: a, v: v}
	var census *SettleCensus
	if slices.Contains(a.run.Run.Checks, censusCheck) && (a.censusCase == "" || a.censusCase == CensusCaseStableProfile) {
		source.census, census = true, a.settleCensus(v)
	}
	s := Settle{Bound: a.run.Settle, Now: a.clock.Now, Sleep: a.clock.Sleep, Source: source, Census: census}
	result := s.Run(ctx)
	fence := uint64(0)
	driverSettle, err := v.Settle(ctx)
	if err == nil {
		fence = driverSettle.Fence
		a.mu.Lock()
		if a.census != nil && a.census.Fence != nil {
			fence = max(fence, a.census.Fence.LastSeq)
		}
		a.mu.Unlock()
		a.readStored(ctx, v, fence)
	} else {
		a.mu.Lock()
		a.storedErr = err.Error()
		a.mu.Unlock()
	}
	record := v.Record()
	a.mu.Lock()
	a.settle, a.endRecord = &result, &record
	a.mu.Unlock()
	return nil
}

// settleCensus reads a current committed snapshot on the observer connection. A stale snapshot
// captured by the workload's earlier settle cannot prove that an awaited count has since ended.
func (a *countersAttempt) settleCensus(v driverReads) *SettleCensus {
	return &SettleCensus{Build: censusBuildOf(a.run),
		Identities: func(ctx context.Context, fence SettleFence) ([]uint64, error) {
			stored, err := storedAtFence(ctx, v, fence.StreamSeq)
			if err != nil {
				return nil, err
			}
			identities := make([]uint64, len(stored))
			for i, m := range stored {
				identities[i] = m.StreamSeq
			}
			return identities, nil
		},
		Control: func(ctx context.Context, instance string) (CensusControlRead, error) {
			record, err := a.listenerControls(v).CensusRecord(ctx, instance)
			return ControlReadOf(record, a.clock.Now()), err
		},
		ReadCommitted: func(ctx context.Context) (CensusCommitted, error) {
			conn, err := v.ObserverConn(ctx)
			if err != nil {
				return CensusCommitted{}, err
			}
			return (ObserverCensusStream{Conn: conn, Now: a.clock.Now}).ReadCommitted(ctx)
		}}
}

// countersSettleSource is the settle's source: the run's own settle (v.Settle), the observer's
// taps and its scrape through v, with each listener's census observation where census is set.
type countersSettleSource struct {
	a      *countersAttempt
	v      driverReads
	census bool
}

// Workload is the run's own settle after its last phase: its fence, as it stopped the producers;
// the deliveries it left outstanding as the live work, and its intentionally absent work; and its
// consumer read, which the run records only once every page answered.
func (s countersSettleSource) Workload(ctx context.Context) (SettleWorkload, error) {
	settle, err := s.v.Settle(ctx)
	if err != nil {
		return SettleWorkload{}, err
	}
	w := SettleWorkload{Fence: SettleFence{At: settle.ProducersStoppedAt, StreamSeq: settle.Fence},
		Work: SettleWork{Live: len(settle.Outstanding), Absent: settle.LiveWork.Absent}}
	if !presentJSON(settle.Consumers) {
		w.Consumers = errors.New("the run's settle holds no consumer read")
	}
	return w, nil
}

// TapSnapshot flushes every tap and counts the relevant events the acknowledgement tap has taken:
// each acknowledgement and consumer advisory. The API requests and replies count none, since the
// API fields wait for no background API silence ("Settle, then compare").
func (s countersSettleSource) TapSnapshot(ctx context.Context) (TapSnapshot, error) {
	a := s.a
	a.mu.Lock()
	requests, replies, acks := a.requests, a.replies, a.acks
	a.mu.Unlock()
	if requests == nil || replies == nil || acks == nil {
		return TapSnapshot{}, errors.New("the taps did not start")
	}
	snap := TapSnapshot{At: a.clock.Now(), Flushed: true}
	for _, flush := range []func(context.Context) error{requests.Flush, replies.Flush, acks.Flush} {
		if err := flush(ctx); err != nil {
			snap.Flushed = false
			return snap, err
		}
	}
	var taken int
	if err := acks.taken(func() { taken = len(acks.record) }); err != nil {
		snap.Flushed = false
		return snap, err
	}
	snap.Relevant = uint64(taken)
	return snap, nil
}

// Scrape is the observer's scrape (countersAttempt.scrape), with each listener's census
// observation in a run that compares the census; the metrics of the last scrape are the settled
// cut's once the settle compares.
func (s countersSettleSource) Scrape(ctx context.Context) (SettleScrape, error) {
	a := s.a
	if slices.Contains(a.run.Run.Checks, trafficCheck) && a.gaugeCase == "" {
		resume, err := s.v.PauseRegistrations()
		if err != nil {
			return SettleScrape{}, fmt.Errorf("pause registrations for the settled traffic cut: %w", err)
		}
		defer resume()
	}
	started := a.clock.Now()
	metrics, err := a.scrape(ctx)
	completed := a.clock.Now()
	if err != nil {
		return SettleScrape{}, err
	}
	a.mu.Lock()
	a.lastScrape = metrics
	a.mu.Unlock()
	scrape := SettleScrape{StartedAt: started, CompletedAt: completed}
	if !s.census {
		return scrape, nil
	}
	for _, m := range metrics {
		if m.Program != programListener {
			continue
		}
		if m.Error != "" {
			return SettleScrape{}, fmt.Errorf("%s's /metrics: %s", m.InstanceID, m.Error)
		}
		c, err := ObserveCensusScrape(m.InstanceID, m.Body, m.StartedAt, m.CompletedAt)
		if err != nil {
			return SettleScrape{}, err
		}
		scrape.Census = append(scrape.Census, c.Observation)
	}
	return scrape, nil
}

// runLifetimes keeps the driver's registered identities unchanged while adding the host readings
// before each measured process started.
func runLifetimes(run *EffectiveRun, observers []HarnessObserverIdentity, operations map[string]OperationIdentity, started map[string]time.Time) (*ProgramLifetimes, error) {
	var generations []ProgramLifetime
	ordinals := map[string]int{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			ordinals[p.Program]++
			prefixes, users := []string{g.InboxPrefix}, []string(nil)
			if operation, ok := operations[g.InstanceID]; ok {
				prefixes = append(prefixes, operation.InboxPrefix)
				users = append(users, operation.NATSUser)
			}
			generations = append(generations, ProgramLifetime{
				ProgramGeneration: ProgramGeneration{Program: p.Program, Generation: ordinals[p.Program]},
				MachineID:         p.MachineID, InstanceID: g.InstanceID, NATSUser: g.NATSUser,
				InboxPrefixes: prefixes, AdditionalNATSUsers: users, ConnectionNames: []string{programConnectionName(p, g)}, Started: started[g.InstanceID],
			})
		}
	}
	return NewProgramLifetimes(generations, observers)
}

// listenerMachines is each machine id of the run's listeners, once, in order.
func listenerMachines(run *EffectiveRun) []string {
	var machines []string
	for _, p := range run.Run.Programs {
		if p.Program == programListener && !slices.Contains(machines, p.MachineID) {
			machines = append(machines, p.MachineID)
		}
	}
	return machines
}

// beforeCounters is whether the run's listener build predates the delivery change.
func beforeCounters(run *EffectiveRun) bool {
	return slices.ContainsFunc(run.Run.Builds, func(b RunBuild) bool { return b.Program == programListener && b.BeforeCounters })
}

// admitNeverRelayed is the never-relayed admission (r7_evidence.go), from the finalized outputs,
// in a run of the variant unrelayed_plant; any other run plants no population and admits none.
func (a *countersAttempt) admitNeverRelayed(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
	variant := cmp.Or(a.run.Run.Variant, VariantNormal)
	if variant != VariantUnrelayedPlant {
		return FinalizerResult{Verdict: VerdictPass, Record: map[string]any{"variant": variant,
			"admission": "none: only a run of the variant " + VariantUnrelayedPlant + " plants a never-relayed population"}}, nil
	}
	reader, ok := fin.Store.(ObjectReader)
	if !ok {
		return FinalizerResult{}, errors.New("the attempt's store cannot be read back, so no listener's output can be read")
	}
	a.mu.Lock()
	v := a.view
	a.mu.Unlock()
	records, problems := a.recordOf(v, fin, nil)
	plant := slices.IndexFunc(records.Events, func(r EventRecord) bool { return r.Name == plantUnrelayedAtBindEvent })
	if plant < 0 {
		nr := NeverRelayed{PlantedIDs: []string{}, Arm: []NeverRelayedArm{}, Engaged: []NeverRelayedEngaged{}, Spool: []NeverRelayedSpool{},
			AdmissionStage: AdmissionPostDrain, EarlierRecords: []NeverRelayedRecord{}, Verdict: RowIncomplete,
			Failures: append([]string{"the run holds no record of " + plantUnrelayedAtBindEvent}, problems...)}
		a.keepNeverRelayed(&nr)
		return FinalizerResult{Verdict: VerdictIncomplete, Record: map[string]any{"never_relayed": nr}}, nil
	}
	ev := plantEvidence(records.Events[plant])
	ev.Stage, ev.Outputs, ev.Reader = AdmissionPostDrain, fin.Outputs, reader
	ev.Listeners = listenerGenerations(a.run, fin.Outputs, records.Events[plant].StartedAt)
	nr := AdmitNeverRelayed(ctx, ev)
	a.keepNeverRelayed(&nr)
	verdict := VerdictIncomplete
	switch nr.Verdict {
	case RowPass:
		verdict = VerdictPass
	case RowFail:
		verdict = VerdictFail
	}
	return FinalizerResult{Verdict: verdict, Record: map[string]any{"never_relayed": nr}}, nil
}

func (a *countersAttempt) keepNeverRelayed(nr *NeverRelayed) {
	a.mu.Lock()
	a.neverRelayed = nr
	a.mu.Unlock()
}

// plantEvidence reads plant_unrelayed_at_bind's record: its planted ids, its old holder and
// replacement, each arm acknowledgement with the time the harness had it, the old holder's engaged
// report, and the sessions the restart moved.
func plantEvidence(r EventRecord) NeverRelayedEvidence {
	var ev NeverRelayedEvidence
	decodeField(r.Fields, "planted", &ev.Planted)
	decodeField(r.Fields, "old_instance_id", &ev.OldHolder)
	decodeField(r.Fields, "new_instance_id", &ev.Replacement)
	decodeField(r.Fields, "engaged", &ev.Engaged)
	decodeField(r.Fields, "moved_sessions", &ev.RestartMoves)
	var arms []plantArm
	decodeField(r.Fields, "arms", &arms)
	for _, arm := range arms {
		ev.Arms = append(ev.Arms, ArmAcknowledgement{Ack: arm.StartHoldAck, At: arm.AcknowledgedAt})
	}
	return ev
}

// decodeField decodes fields[name] into into through its JSON, leaving into as it is where the
// field is absent or does not decode.
func decodeField(fields map[string]any, name string, into any) {
	v, ok := fields[name]
	if !ok || v == nil {
		return
	}
	data, err := json.Marshal(v)
	if err == nil {
		_ = json.Unmarshal(data, into)
	}
}

// listenerGenerations is the run's spawn and exit inventory of listener generations: each
// generation with an output, whether its build had the relay log on at its launch (a build with
// the delivery change), and whether it ran when the plant armed at armedAt: started before it and
// not ended by then.
func listenerGenerations(run *EffectiveRun, outputs []ProcessOutput, armedAt time.Time) []ListenerGeneration {
	relayLog := !beforeCounters(run)
	var out []ListenerGeneration
	for _, o := range outputs {
		if o.Program != programListener {
			continue
		}
		live := o.StartedAt.Before(armedAt) && (o.WaitResult == nil || o.WaitResult.At.After(armedAt))
		out = append(out, ListenerGeneration{Instance: o.InstanceID, RelayLog: relayLog, LiveAtArm: live})
	}
	return out
}

// evidence is what the observer read of the run, with fin's finalized outputs, its workload cut and
// its load sections where given: each missing or invalid input is named in the returned list.
func (a *countersAttempt) evidence(ctx context.Context, fin *FinalizationInput) (*CountersEvidence, []string) {
	a.mu.Lock()
	ev := &CountersEvidence{Run: a.run, Settle: a.settle, Baseline: a.baseline, Phases: slices.Clone(a.phases), Rounds: slices.Clone(a.rounds), Census: a.census, Gauge: a.gauge}
	ev.BindingProcesses = slices.Clone(a.bindingProcesses)
	requests, acks, stream, binding, view := a.requests, a.acks, a.stream, a.binding, a.view
	flushErr := a.tapsFlushErr
	var missing []string
	if a.settle != nil && a.settle.State == SettleCompared {
		ev.Final = a.lastScrape
	}
	if a.baselineErr != "" {
		missing = append(missing, "the baseline scrape: "+a.baselineErr)
	}
	missing = append(missing, a.readerErrs...)
	if a.probeErr != "" {
		missing = append(missing, "the probe: "+a.probeErr)
	}
	a.mu.Unlock()
	switch {
	case ev.Settle == nil:
		missing = append(missing, "the settle: the run reached no settle before its end stop")
	case ev.Settle.State != SettleCompared:
		missing = append(missing, "the settle: "+ev.Settle.Reason)
	}
	if fin != nil {
		ev.Cut = fin.WorkloadCutAt
		final := a.finalOutputsOf(ctx, fin)
		ev.outputs, ev.outputsWhole, ev.Relay = final.outputs, final.outputsWhole, final.relay
		missing = append(missing, final.problems...)
	}
	records, problems := a.recordOf(view, fin, ev.Relay)
	ev.Records = records
	held := a.held()
	ev.Holds, ev.RegistryReads = held.holds, held.reads
	missing = append(missing, problems...)
	if requests == nil || acks == nil || stream == nil || binding == nil {
		missing = append(missing, "the taps and readers: they did not start")
		return ev, missing
	}
	ev.Readings, ev.Binding = stream.Readings(), binding.Reads()
	obs, err := acks.Observe()
	if flushErr != nil {
		err = errors.Join(err, fmt.Errorf("the shutdown tap cut: %v: %w", flushErr, ErrTapIncomplete))
	}
	if err != nil {
		ev.AckErr = err
		missing = append(missing, "the acknowledgement tap: "+err.Error())
	} else {
		ev.Acks = &obs
	}
	if ev.Final != nil {
		served, err := servedSamples(ev.Final, ev.Baseline, a.allScrapes())
		if err != nil {
			missing = append(missing, "the settled scrape: "+err.Error())
		}
		ev.Served = served
	}
	return ev, missing
}

// recordOf is side A's record of the run (countersRecordOf): as v reads it now, or in the
// finalization, fin set, as the attempt read it before the end stop (endRecord), with fin's load
// sections; with the listeners' relay log records relay; with side B's own holds and reads of the
// held sessions' registries so far (held); with each listener generation's process id, where its
// records name none, from the lifetime id its scrapes served (fillServedProcessIDs); and with the
// commit the run builds its listener from. It names each part that does not read, and the record
// at the end stop of an attempt that reached none.
func (a *countersAttempt) recordOf(v driverReads, fin *FinalizationInput, relay []LocatedRecord) (runRecord, []string) {
	if v == nil {
		return runRecord{}, []string{"side A's record: the taps and readers did not start, so the observer holds no view of the run's driver"}
	}
	var load *LoadSections
	var problems []string
	var rec DriverRecord
	if fin == nil {
		rec = v.Record()
	} else {
		load = fin.Load
		a.mu.Lock()
		kept := a.endRecord
		a.mu.Unlock()
		if kept != nil {
			rec = *kept
		} else {
			problems = append(problems, "side A's record at the end stop: the attempt reached no end stop, and a read after the workload cut holds no frame, registration or live session")
		}
	}
	out, more := countersRecordOf(a.run, rec, load, relay, a.held())
	problems = append(append(problems, more...), fillServedProcessIDs(out.Processes, a.allScrapes())...)
	a.buildInput(&out, fin)
	a.mu.Lock()
	out.Stored = a.stored
	if a.stored != nil && a.storedErr == "" {
		delete(out.absent, inputStored)
	} else if a.storedErr != "" {
		out.absent[inputStored] = a.storedErr
	}
	a.mu.Unlock()
	return out, problems
}

// held is side B's own evidence of its sessions' registry states so far: each hold of the run's
// book and each read of a held session's registry the rounds made.
func (a *countersAttempt) held() heldRegistries {
	a.mu.Lock()
	defer a.mu.Unlock()
	return heldRegistries{holds: a.holds.record(), reads: slices.Clone(a.registryReads)}
}

// allScrapes is every scrape the observer took: the baseline, each phase's, each round's and the
// last.
func (a *countersAttempt) allScrapes() [][]ProgramMetrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := [][]ProgramMetrics{a.baseline}
	for _, p := range a.phases {
		all = append(all, p.Metrics)
	}
	for _, r := range a.rounds {
		all = append(all, r.Metrics)
	}
	return append(all, a.lastScrape)
}

// listenerOutput is one output stream of a listener generation, read whole from its finalized
// spool.
type listenerOutput struct {
	Instance, Stream string
	Data             []byte
}

// listenerOutputs reads every stream of each listener's finalized output, naming each that does
// not read.
func listenerOutputs(ctx context.Context, fin *FinalizationInput) ([]listenerOutput, []string) {
	reader, ok := fin.Store.(ObjectReader)
	if !ok {
		return nil, []string{"the listeners' output: the attempt's store cannot be read back"}
	}
	var out []listenerOutput
	var problems []string
	for _, o := range fin.Outputs {
		if o.Program != programListener {
			continue
		}
		for _, s := range o.Streams {
			data, err := ReconstructStream(ctx, reader, s)
			if err != nil {
				problems = append(problems, fmt.Sprintf("the %s of %s: %v", s.Stream, o.InstanceID, err))
				continue
			}
			out = append(out, listenerOutput{Instance: o.InstanceID, Stream: s.Stream, Data: data})
		}
	}
	return out, problems
}

// relayRecords reads every relay log record of each listener output, with its line.
func relayRecords(outputs []listenerOutput) ([]LocatedRecord, []string) {
	var located []LocatedRecord
	var problems []string
	for _, o := range outputs {
		_, records, err := ReadRelayLog(o.Instance, o.Stream, o.Data)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		located = append(located, records...)
	}
	return located, problems
}

// finalOutputs is a finalization's read of the listeners' output (listenerOutputs) and of their
// relay log records (relayRecords), with the problems of both in that order.
type finalOutputs struct {
	fin          *FinalizationInput
	outputs      []listenerOutput
	outputsWhole bool
	relay        []LocatedRecord
	problems     []string
}

// finalOutputsOf is fin's read of the listeners' output, made by the finalization's first
// finalizer that asks and kept for each later one's.
func (a *countersAttempt) finalOutputsOf(ctx context.Context, fin *FinalizationInput) *finalOutputs {
	a.finalMu.Lock()
	defer a.finalMu.Unlock()
	if a.final != nil && a.final.fin == fin {
		return a.final
	}
	f := &finalOutputs{fin: fin}
	var relayProblems []string
	f.outputs, f.problems = listenerOutputs(ctx, fin)
	f.outputsWhole = len(f.problems) == 0
	f.relay, relayProblems = relayRecords(f.outputs)
	f.problems = append(f.problems, relayProblems...)
	a.final = f
	return f
}

// receiptsInput is the receipt comparison's input from ev, the taps and the driver's records, each
// of its inputs that is missing, and why the delivery tap gives no pulled delivery, nil where it
// gives them: each session acknowledgement at the time the tap took it, and the open sets
// incomplete where one has no time, as is every comparison the brackets need where no side A
// event is read around.
func (a *countersAttempt) receiptsInput(ev *CountersEvidence) (ReceiptsInput, []string, error) {
	a.mu.Lock()
	lifetimes, replies := a.lifetimes, a.replies
	a.mu.Unlock()
	in := ReceiptsInput{
		Checks: slices.Clone(a.run.Run.Checks), BeforeCounters: beforeCounters(a.run), Processes: ev.Records.Processes,
		Lifetimes: lifetimes, Connz: connzPages(ev.Binding), Frames: ev.Records.Frames, Replies: ev.Records.Replies,
		Readings: ev.Readings, Expected: ev.Records.Expected, HarnessMoves: ev.Records.Moves, Controls: slices.Clone(a.run.Run.Harness.Controls),
		ForgetCaseSession: ev.Records.ForgetCaseSession,
	}
	in.Records, in.Lines = RecordLines(ev.Relay)
	in.BindingMoveRelays = BindingMoves(in.Records).TrueMoveRelays
	var missing []string
	problem := func(p string) {
		in.Taps.Problems = append(in.Taps.Problems, p)
		missing = append(missing, p)
	}
	if ev.Acks != nil {
		for _, s := range ev.Acks.SessionAcks {
			if s.Taken.IsZero() {
				problem(fmt.Sprintf("the acknowledgement on %s has no time the tap took it at", s.Subject))
				continue
			}
			in.Acks = append(in.Acks, ReceiptAck{SessionAck: s, At: s.Taken})
		}
	}
	if ev.AckErr != nil {
		problem("the acknowledgement tap: " + ev.AckErr.Error())
	}
	var deliveriesErr error
	switch {
	case replies == nil || lifetimes == nil:
		deliveriesErr = errors.New("the reply tap did not start")
	case ev.Acks == nil:
		deliveriesErr = fmt.Errorf("the acknowledgement tap gives no consumer advisory to place a delivery by: %v", ev.AckErr)
	default:
		taken, err := replies.Replies()
		if err == nil {
			margin := time.Duration(ev.Binding.Clock().MarginS * float64(time.Second))
			in.Deliveries, err = ObservePulledDeliveries(lifetimes, taken, ev.Acks.Advisories, margin)
		}
		if err != nil {
			problem("the delivery tap: " + err.Error())
			deliveriesErr = err
		}
	}
	if ev.Final != nil {
		in.FinalScrapeAt = ev.Settle.Cut.Scrape.CompletedAt
		in.Delivered = servedSum(ev.Served, cmdListener, receivedSeries, map[string]string{"outcome": bus.RelayReplyReceived})
	}
	return in, missing, deliveriesErr
}

// connzPages is every /connz page of the binding reads.
func connzPages(reads BindingReads) []ConnzRead {
	var out []ConnzRead
	for _, r := range reads {
		for _, c := range r.Connz {
			out = append(out, c.Pages...)
		}
	}
	return out
}

// servedSum is the sum over program's generations of series with labels at the settled scrape,
// nil where no generation served it.
func servedSum(served []ServedSample, program, series string, labels map[string]string) *float64 {
	var sum *float64
	for _, s := range served {
		if s.Program == program && s.Series == series && maps.Equal(s.Labels, labels) {
			if sum == nil {
				sum = new(0.0)
			}
			*sum += s.Value
		}
	}
	return sum
}

// comparatorPrograms are the comparator's names of the programs a run names otherwise.
var comparatorPrograms = map[string]string{programProbe: cmdProbe}

// servedSamples are the samples of final, the settled cut's scrape, each with its value at the
// baseline scrape and whether any scrape the observer took read a gauge above zero. A generation
// the baseline scrape did not read begins at zero (ServedSample.Baseline nil). A scrape that failed
// or whose body does not read is an error naming it, and gives no sample.
func servedSamples(final, baseline []ProgramMetrics, scrapes [][]ProgramMetrics) ([]ServedSample, error) {
	type key struct{ instance, series string }
	var problems []error
	read := func(m ProgramMetrics) (exposition, bool) {
		if m.Error != "" {
			problems = append(problems, fmt.Errorf("%s's /metrics: %s", m.InstanceID, m.Error))
			return exposition{}, false
		}
		exp, err := parseExposition(m.Body)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s's /metrics: %w", m.InstanceID, err))
			return exposition{}, false
		}
		return exp, true
	}
	before := map[key]float64{}
	for _, m := range baseline {
		if exp, ok := read(m); ok {
			for _, s := range exp.samples {
				before[key{m.InstanceID, seriesName(s.name, s.labels)}] = s.value
			}
		}
	}
	above := map[key]bool{}
	for _, scrape := range scrapes {
		for _, m := range scrape {
			exp, err := parseExposition(m.Body)
			if m.Error != "" || err != nil {
				continue
			}
			for _, s := range exp.samples {
				if s.value > 0 {
					above[key{m.InstanceID, seriesName(s.name, s.labels)}] = true
				}
			}
		}
	}
	var out []ServedSample
	for _, m := range final {
		exp, ok := read(m)
		if !ok {
			continue
		}
		program := cmp.Or(comparatorPrograms[m.Program], m.Program)
		for _, s := range exp.samples {
			k := key{m.InstanceID, seriesName(s.name, s.labels)}
			sample := ServedSample{Program: program, InstanceID: m.InstanceID, Series: s.name, Labels: s.labels, Type: exp.typeOf(s.name), Value: s.value, AboveZero: above[k]}
			if v, ok := before[k]; ok {
				sample.Baseline = new(v)
			} else if slices.ContainsFunc(baseline, func(b ProgramMetrics) bool { return b.InstanceID == m.InstanceID && b.Error == "" }) {
				sample.Baseline = new(0.0)
			}
			out = append(out, sample)
		}
	}
	return out, errors.Join(problems...)
}

// typeOf is the type the exposition declares of sample's family: a histogram's for its _bucket,
// _count and _sum.
func (e exposition) typeOf(sample string) string {
	if t, ok := e.types[sample]; ok {
		return t
	}
	for _, part := range histogramParts {
		if family, ok := strings.CutSuffix(sample, part); ok && e.types[family] == "histogram" {
			return "histogram"
		}
	}
	return "untyped"
}

// countersHarnessValues gathers each source's harness values for CompareSeries. Where two sources
// give the value of one row, a series of a program with its labels and window (the receipts count
// every session's replies and outcomes from the transcripts, a lifecycle maker's sessions among
// them), both are compared: equal within the row's tolerance, the row compares the first and the
// record lists both sources; otherwise the row has no value and names both. None is kept silently.
type countersHarnessValues struct {
	values []HarnessValue
	index  map[string]int
	shared []countersSharedValue
}

// countersSharedValue is one row two sources or more gave the value of: each source with its
// value, and whether they agree within the row's tolerance.
type countersSharedValue struct {
	Series  string     `json:"series"`
	Window  string     `json:"window"`
	Sources []string   `json:"sources"`
	Values  []*float64 `json:"values"`
	Agree   bool       `json:"agree"`
}

func (h *countersHarnessValues) add(source string, values ...HarnessValue) {
	if h.index == nil {
		h.index = map[string]int{}
	}
	for _, v := range values {
		i, held := h.index[v.key()]
		if !held {
			h.index[v.key()] = len(h.values)
			h.values = append(h.values, v)
			h.shared = append(h.shared, countersSharedValue{Series: seriesName(v.Series, v.Labels), Window: v.Window, Sources: []string{source}, Values: []*float64{v.Value}})
			continue
		}
		s := &h.shared[i]
		s.Sources, s.Values = append(s.Sources, source), append(s.Values, v.Value)
		s.Agree = valuesAgree(h.values[i], v) && (len(s.Values) == 2 || s.Agree)
		if !s.Agree {
			first := h.values[i]
			h.values[i] = HarnessValue{Program: first.Program, InstanceID: first.InstanceID, Series: first.Series, Labels: first.Labels, Window: first.Window,
				ProgramValue: first.ProgramValue, Reason: fmt.Sprintf("the sources of this row's harness value disagree: %s", s.text())}
		}
	}
}

// sharedRows is each row two sources or more gave the value of.
func (h *countersHarnessValues) sharedRows() []countersSharedValue {
	return slices.DeleteFunc(slices.Clone(h.shared), func(s countersSharedValue) bool { return len(s.Sources) < 2 })
}

// text names each source with its value.
func (s countersSharedValue) text() string {
	parts := make([]string, len(s.Sources))
	for i, source := range s.Sources {
		value := "no value"
		if s.Values[i] != nil {
			value = fmt.Sprint(*s.Values[i])
		}
		parts[i] = source + " gives " + value
	}
	return strings.Join(parts, ", ")
}

// valuesAgree is whether a and b, two harness values of one row, are equal within the row's
// tolerance: a value class's rule holding one against the other, else equal values. A value that
// is missing, or a range, agrees with nothing.
func valuesAgree(a, b HarnessValue) bool {
	if a.Value == nil || b.Value == nil {
		return false
	}
	if row, ok := LookupComparatorRow(a.Program, a.Series, a.Labels, a.Window); ok && valueClass(row.Class) {
		return JudgeSeries(SeriesEvidence{Class: row.Class, Program: a.Value, Harness: b.Value}).Verdict == RowPass
	}
	return *a.Value == *b.Value
}

// writeComparison writes comparison: the receipts, the binding, the never-relayed population, the
// restart reasons and their windows, the lifecycle makers' feeds, the relay refusals, the oldest
// owed age, the probe, the alert rows, the per-minute readings, the role-send log, the binding
// gauges' harness values, the census, the series counts at two session cardinalities, the API
// section and every series of the settled scrape; its record lists each gap of the sessions'
// subscriptions with the branch the again count read it by, and lists the harness's registration
// holds and registry reads. It returns the comparison object as its result's once
// the record validates against comparison-v1, and stops the taps and readers. It passes where the
// record validates and the settle compared; otherwise it is incomplete with each missing input,
// each required input that could not be read, and each refusal.
func (a *countersAttempt) writeComparison(ctx context.Context, fin *FinalizationInput) (FinalizerResult, error) {
	defer a.stop()
	ev, missing := a.evidence(ctx, fin)
	missing = append(missing, ev.Records.missingFor(a.run.Run.Checks, a.run.Run.Variant)...)
	run := a.run.Run
	checks := slices.DeleteFunc(slices.Clone(run.Checks), func(c string) bool { _, ok := CountersCheckClauses(c); return !ok && c != productionCheck })
	rec := NewComparisonRecord(checks, a.run.Observers, beforeCounters(a.run))
	var harness countersHarnessValues
	record := map[string]any{}
	listeners := owedListeners(a.run, fin)

	in, receiptsMissing, deliveriesErr := a.receiptsInput(ev)
	missing = append(missing, receiptsMissing...)
	receipts := BuildReceipts(in)
	section, err := receipts.Section()
	if err != nil {
		return FinalizerResult{}, err
	}
	rec.Receipts, rec.NotAvailable = section, nonNilSlice(receipts.NotAvailable)
	harness.add("receipts.go", receipts.Harness...)

	if !rec.BeforeCounters {
		binding := CompareBinding(a.bindingEvidence(ev, in))
		if rec.Binding, err = json.Marshal(binding); err != nil {
			return FinalizerResult{}, err
		}
		harness.add("binding.go", binding.HarnessValue())
	}
	a.mu.Lock()
	neverRelayed := a.neverRelayed
	a.mu.Unlock()
	if neverRelayed != nil && !rec.BeforeCounters {
		if rec.NeverRelayed, err = json.Marshal(neverRelayed); err != nil {
			return FinalizerResult{}, err
		}
	}

	windows, windowRecords := restartWindows(run.Phases, ev)
	record["restart_windows"] = windowRecords
	restarts, err := ConsumerRestartValues(restartEvidence(ev, windows))
	if err != nil {
		missing = append(missing, "the restart reasons: "+err.Error())
	}
	harness.add("compare.go (restart reasons)", restarts...)
	harness.add("events_lifecycle.go (feeds)", lifecycleFeedValues(ev.Records.Events)...)
	refusals := relayRefusalsOf(ev.Records.Events)
	harness.add("the relay refusals (relay_refusal)", refusals.values()...)
	record["relay_refusals_not_exercised"] = relayRefusalsNotExercisedList(RelayRefusalsNotExercised())

	owedIn := a.owedAgeInput(ev, in, listeners)
	owedAge := BuildOwedAge(owedIn)
	if rec.OwedAge, err = owedAge.Section(); err != nil {
		return FinalizerResult{}, err
	}
	harness.add("owed_age.go", owedAge.Harness...)
	gaps := judgeSubscriptionGaps(ev.Records.SessionGaps, buildRelays(in.Records, in.Processes), ev.Records.Arrivals, in.Deliveries, deliveriesErr)
	record["subscription_gaps"] = gaps
	record["connection_losses_observed"] = true
	record["role_send_attempts"] = nonNilSlice(ev.Records.RoleSendAttempts)
	record["registration_holds"], record["registry_reads"] = nonNilSlice(ev.Holds), nonNilSlice(ev.RegistryReads)
	record["connection_gaps"], record["subscription_drops"] = nonNilSlice(ev.Records.ConnectionGaps), nonNilSlice(ev.Records.SubscriptionDrops)
	record["registration_role_ledger"], record["ledger_counts"] = ev.Records.SessionLedger, nonNilSlice(ev.Records.Ledger)
	record["binding_observations"] = nonNilSlice(ev.BindingProcesses)

	if len(a.stopsByPhase) > 0 {
		var problems []string
		if rec.Probe, problems, err = a.probeRecord(ctx, ev.Records.Evaluator); err != nil {
			return FinalizerResult{}, err
		}
		missing = append(missing, problems...)
	}
	alerts, problems := a.alertRows(ev)
	rec.Alerts = nonNilSlice(alerts)
	missing = append(missing, problems...)
	if !rec.BeforeCounters && slices.Contains(run.Checks, countersValuesCheck) {
		var firsts []FirstReceipt
		if receipts.Record != nil {
			firsts = receipts.Record.Receipts
		}
		rec.Minutes = nonNilSlice(minuteReadingsOf(ev, firsts, ev.Records.Arrivals, gaps, listeners))
	}
	if !rec.BeforeCounters && slices.Contains(run.Checks, trafficCheck) {
		var generations []string
		hasProbe := false
		for _, p := range run.Programs {
			switch p.Program {
			case programListener:
				for _, g := range p.Generations {
					generations = append(generations, g.InstanceID)
				}
			case programProbe:
				hasProbe = true
			}
		}
		ledgerValues, ledgerProblems := TrafficLedgerValues(TrafficLedgerInput{
			Ledger: ev.Records.SessionLedger, Events: ev.Records.Events, Cut: ev.Final, Listeners: generations,
		})
		if hasProbe {
			ledgerProblems = append(ledgerProblems, "the probe registers a session the driver's ledger does not hold")
			ledgerValues = nil
		}
		harness.add("traffic_ledger.go (registration and session ledger)", ledgerValues...)
		for _, p := range ledgerProblems {
			missing = append(missing, "the registration and session ledger: "+p)
		}
		rec.RoleSends, problems = roleSendLogOf(ev)
		missing = append(missing, problems...)
		if ev.Records.gap(inputRoleSends) == "" {
			values, err := RoleSendValues(ev.Records.RoleSends)
			if err != nil {
				missing = append(missing, "the role ledger's role sends: "+err.Error())
			}
			harness.add("the role ledger (role sends)", values...)
		}
	}
	if !rec.BeforeCounters && ev.Final != nil {
		harness.add("binding_gauges.go (contributions)", bindingGaugeValues(a.run, ev, listeners)...)
	}
	values, problems := censusSection(ev, rec)
	missing = append(missing, problems...)
	harness.add("census_compare.go", values...)
	rec.Cardinality = cardinalityOf(run, ev)
	if ev.Gauge != nil {
		if err := NewBindingGaugeComparison(*ev.Gauge).Write(rec); err != nil {
			return FinalizerResult{}, err
		}
	}
	if apiSectionNeeded(checks) {
		apiIn, problems := a.apiInput(ctx, ev, fin)
		missing = append(missing, problems...)
		api, reasons := AssembleAPIEvidence(ctx, apiIn)
		if rec.API, err = json.Marshal(api); err != nil {
			return FinalizerResult{}, err
		}
		for _, r := range reasons {
			missing = append(missing, "the api section: "+r)
		}
	}

	if ev.Final != nil {
		rows, err := CompareSeries(ev.Served, ev.Records.BaselineServed, harness.values)
		if err != nil {
			missing = append(missing, "the series: "+err.Error())
		}
		rec.Series = nonNilSlice(rows)
	}
	record["shared_values"] = nonNilSlice(harness.sharedRows())
	record["missing"] = nonNilSlice(missing)
	ext, err := rec.Extension()
	if err != nil {
		return FinalizerResult{}, err
	}
	if err := validateComparison(ext); err != nil {
		record["schema"] = err.Error()
		return FinalizerResult{Verdict: VerdictIncomplete, Record: record}, nil
	}
	comparison, err := json.Marshal(ext)
	if err != nil {
		return FinalizerResult{}, err
	}
	verdict := VerdictPass
	if len(missing) > 0 {
		verdict = VerdictIncomplete
	}
	return FinalizerResult{Verdict: verdict, Record: record, Comparison: comparison}, nil
}

// bindingEvidence is the binding comparison's input: every listener's relay log records, the
// driver's processes, the binding reads, the moved sessions' consumer reads, the advisories and
// deliveries the taps took, and the binding series the listeners served at the settled scrape.
func (a *countersAttempt) bindingEvidence(ev *CountersEvidence, in ReceiptsInput) BindingEvidence {
	b := BindingEvidence{Records: ev.Relay, Reads: ev.Binding, Consumers: ev.Records.Consumers, Deliveries: in.Deliveries, TapErr: ev.AckErr}
	if ev.Acks != nil {
		b.Advisories = ev.Acks.Advisories
	}
	for _, p := range ev.Records.Processes {
		b.Processes = append(b.Processes, BindingProcess{Instance: p.InstanceID, MachineID: p.MachineID, ProcessID: p.ProcessID, StoppedAt: p.KilledAt})
	}
	if ev.Final != nil {
		b.Series = servedSum(ev.Served, cmdListener, movesSeries, map[string]string{"kind": moveBinding})
	}
	return b
}

// probeRecord is comparison.probe (ProbeSection): the pacer's record, each stop's in the order of
// their phases, the evaluator's intervals (ProbeIntervalsOf), nil where the run has none, and the
// sends, receipts and overdue counts of the lines of each generation the run's probe control
// started (AddLines), read from the generation's spooled standard output. It names each
// generation whose output does not read.
func (a *countersAttempt) probeRecord(ctx context.Context, evaluator *EvaluatorRecord) (json.RawMessage, []string, error) {
	a.mu.Lock()
	paced, control, stops := a.paced, a.probe, slices.Clone(a.stops)
	a.mu.Unlock()
	if paced == nil || control == nil {
		return jsonNull, nil, nil
	}
	slices.SortStableFunc(stops, func(x, y countersStop) int { return x.Record.PhaseStartedAt.Compare(y.Record.PhaseStartedAt) })
	section := ProbeSection{Pacer: paced.Record(), Stops: []ProbeStopRecord{}, Paths: []ProbePath{}}
	for _, s := range stops {
		section.Stops = append(section.Stops, s.Record)
	}
	if evaluator != nil {
		section.Intervals = ProbeIntervalsOf(evaluator.Intervals)
	}
	var problems []string
	reader, readable := a.store.(ObjectReader)
	for i, g := range control.Generations() {
		var data []byte
		err := errors.New("the attempt's store cannot be read back")
		switch {
		case g.Spool == nil:
			err = errors.New("the probe control gives no spool of it")
		case readable:
			data, err = g.Spool.StreamSince(ctx, reader, "stdout", 0)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("the probe's generation %d (%s): its standard output: %v", i+1, g.InstanceID, err))
			continue
		}
		lines := NewProbeLines(a.clock)
		_, _ = lines.Write(data)
		section.AddLines(i+1, lines.All())
	}
	data, err := json.Marshal(section)
	return data, problems, err
}

// owedListeners is each listener generation of the finalized outputs: its instance, whether it is
// the edge listener, when the host started it, and when its process ended.
func owedListeners(run *EffectiveRun, fin *FinalizationInput) []OwedListener {
	if fin == nil {
		return nil
	}
	edge := map[string]bool{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			edge[g.InstanceID] = p.Program == programListener && p.Edge
		}
	}
	var out []OwedListener
	for _, o := range fin.Outputs {
		if o.Program != programListener {
			continue
		}
		l := OwedListener{InstanceID: o.InstanceID, Edge: edge[o.InstanceID], StartedAt: o.StartedAt}
		if o.WaitResult != nil {
			l.EndedAt = new(o.WaitResult.At)
		}
		out = append(out, l)
	}
	return out
}

// owedAgeInput is the oldest owed age's input (OwedAgeInput): the receipt comparison's input; the
// listener build of the driver's record, or why it has none; each listener generation of the
// finalized outputs; the observer's own rounds, each with every listener's answered scrape; the
// frames of the sessions' own subscriptions side A's record holds, and as gaps the spans the
// stream readings cannot name every removal of, each listener connection's reconnects and each
// gap of the sessions' subscriptions the record shows; the stream readings' removals; each
// session's registry state (sessionStatesOf); and the driver's owed messages.
func (a *countersAttempt) owedAgeInput(ev *CountersEvidence, in ReceiptsInput, listeners []OwedListener) OwedAgeInput {
	owed := OwedAgeInput{Receipts: in, Listeners: listeners, Frames: ev.Records.Arrivals, States: ev.Records.States, Owed: ev.Records.Owed}
	if b := ev.Records.ListenerBuild; b != nil {
		owed.Build = *b
	} else {
		owed.Build = OwedAgeBuild{Commit: a.listenerCommit(), ServedSeriesError: "the finalized build metadata gives no served-series list of the listener's build"}
	}
	for _, r := range ev.Rounds {
		round := OwedRound{At: r.At}
		for _, m := range r.Metrics {
			if m.Program == programListener && m.Error == "" {
				round.Scrapes = append(round.Scrapes, ListenerScrape{Instance: m.InstanceID, At: m.StartedAt, Status: http.StatusOK, Body: string(m.Body)})
			}
		}
		owed.Rounds = append(owed.Rounds, round)
	}
	removals, gaps := ev.Readings.Removals()
	owed.Removals = removals
	owed.Gaps = slices.Concat(gaps, listenerReconnects(ev.Binding, listeners, generationUsers(a.run)), ev.Records.SessionGaps)
	return owed
}

// listenerCommit is the commit the run builds its listener from, the harness commit for head.
func (a *countersAttempt) listenerCommit() string {
	for _, b := range a.run.Run.Builds {
		if b.Program == programListener {
			if b.Commit == headCommit {
				return a.harnessCommit
			}
			return b.Commit
		}
	}
	return ""
}

// generationUsers is each program generation's NATS user, by instance.
func generationUsers(run *EffectiveRun) map[string]string {
	users := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			users[g.InstanceID] = g.NATSUser
		}
	}
	return users
}

// listenerReconnects is a gap of a listener generation's connections for each reconnect the
// binding reads' /connz saw: a connection of the generation's NATS user that one complete read
// listed and the next did not, while the generation ran, from the read that last listed it to the
// first read that lists a connection of the generation none before listed, or to the last read.
func listenerReconnects(reads BindingReads, listeners []OwedListener, users map[string]string) []OwedGap {
	type conn struct {
		server string
		cid    uint64
	}
	var gaps []OwedGap
	for _, l := range listeners {
		user := users[l.InstanceID]
		if user == "" {
			continue
		}
		seen := map[conn]bool{}
		var prev map[conn]bool
		var prevAt time.Time
		var open *OwedGap
		for _, r := range reads {
			if !r.Complete() {
				continue
			}
			cur := map[conn]bool{}
			for _, c := range r.Connz {
				for _, page := range c.Pages {
					for _, x := range page.Connections {
						if x.AuthorizedUser == user {
							cur[conn{page.ServerID, x.CID}] = true
						}
					}
				}
			}
			if open == nil && l.runsAt(r.StartedAt) {
				for k := range prev {
					if !cur[k] {
						open = &OwedGap{Instance: l.InstanceID, From: prevAt, Cause: fmt.Sprintf("the connection cid %d of %s on server %s, listed at %s, is gone at %s",
							k.cid, l.InstanceID, k.server, prevAt.Format(time.RFC3339Nano), r.StartedAt.Format(time.RFC3339Nano))}
						break
					}
				}
			}
			if open != nil {
				for k := range cur {
					if !seen[k] {
						open.To = r.StartedAt
						gaps, open = append(gaps, *open), nil
						break
					}
				}
			}
			for k := range cur {
				seen[k] = true
			}
			prev, prevAt = cur, r.StartedAt
		}
		if open != nil {
			open.To = prevAt
			gaps = append(gaps, *open)
		}
	}
	return gaps
}

// The branches of a gap of the sessions' subscriptions as the minute again count reads it
// (subscriptionGapRecord.Branch).
const (
	// gapNoRelay: no relay of the gap's session ran during it, so none sent a frame it missed.
	gapNoRelay = "no_relay"
	// gapNoPull: every delivery the delivery tap saw pulled from the session's consumer by a relay
	// that ran during the gap, until that relay ended or the gap ended, had its frame arrive at the
	// session's subscription before the gap, so the gap missed none.
	gapNoPull = "no_pull"
	// gapPulled: the delivery tap saw such a delivery whose frame had not arrived before the gap.
	gapPulled = "pulled"
	// gapNoDeliveries: the delivery tap gives no record of the deliveries.
	gapNoDeliveries = "no_delivery_record"
	// gapEverySession: the gap names no session, so any relay may have sent a frame it missed.
	gapEverySession = "every_session"
)

// subscriptionGapRecord is one gap of the sessions' own subscriptions on their deliver subjects
// (OwedGap with no Instance) as the minute again count reads it, which the comparison writer's
// record lists: the gap, its session ("" for every session), each relay of that session that ran
// during it (OwedGap.ranDuring), which branch held and on what evidence, and the span in which it
// may have missed a frame, nil where it missed none.
type subscriptionGapRecord struct {
	SessionID  string     `json:"session_id"`
	From       time.Time  `json:"from"`
	To         time.Time  `json:"to"`
	Cause      string     `json:"cause"`
	Relays     []string   `json:"relays"`
	Branch     string     `json:"branch"`
	Evidence   string     `json:"evidence"`
	MissedFrom *time.Time `json:"missed_from"`
	MissedTo   *time.Time `json:"missed_to"`
}

// judgeSubscriptionGaps is each gap of gaps a session's or every session's subscription has, as
// the minute again count reads it (COUNTERS.md, "The per-minute readings"), with relays, the run's
// relays, arrivals, the frames the sessions' own subscriptions received (DriverRecord.Arrivals),
// and deliveries, the delivery tap's pulled deliveries, or deliveriesErr, why the tap gives none.
// A relay sends a frame only of a delivery it pulled from its session's consumer, so a gap of one
// session's subscription missed a frame only where a relay of that session that ran during it
// pulled a delivery, from that relay's start until it ended or the gap ended first, whose frame did
// not arrive at the session's subscription before the gap's start: the frame of a delivery pulled
// just before the gap may go out after its connection closed. A frame is the delivery's where its
// stored sequence, stored time and delivery count are the delivery's; the tap names the stream and
// not its identity, which the stored time stands for. Where every such delivery's frame arrived
// before the gap, the gap missed none. A gap of every session's subscription may have missed one
// over its whole span.
func judgeSubscriptionGaps(gaps []OwedGap, relays relayIndex, arrivals []OwedFrame, deliveries []PulledDelivery, deliveriesErr error) []subscriptionGapRecord {
	pulled := map[string][]PulledDelivery{}
	for _, d := range deliveries {
		pulled[d.Consumer] = append(pulled[d.Consumer], d)
	}
	arrived := map[string][]OwedFrame{}
	for _, f := range arrivals {
		arrived[f.SessionID] = append(arrived[f.SessionID], f)
	}
	bySession := map[string][]*relayState{}
	for _, rel := range relays.order {
		bySession[rel.view.SessionID] = append(bySession[rel.view.SessionID], rel)
	}
	out := []subscriptionGapRecord{}
	stamp := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	for _, g := range gaps {
		rec := subscriptionGapRecord{SessionID: g.Session, From: g.From, To: g.To, Cause: g.Cause, Relays: []string{}}
		missed := func(to time.Time) { rec.MissedFrom, rec.MissedTo = new(g.From), new(to) }
		if g.Session == "" {
			rec.Branch, rec.Evidence = gapEverySession, "the gap names no session, so a relay of any session may have sent a frame it missed"
			missed(g.To)
			out = append(out, rec)
			continue
		}
		// spans is each relay that ran during the gap from its start until it ended, or the gap
		// ended first; until is the latest of their ends.
		type span struct {
			from, to time.Time
			instance string
		}
		var spans []span
		var until time.Time
		for _, rel := range bySession[g.Session] {
			if !g.ranDuring(rel) {
				continue
			}
			rec.Relays = append(rec.Relays, rel.id())
			end := g.To
			if rel.ended && rel.end.Before(end) {
				end = rel.end
			}
			spans = append(spans, span{rel.start, end, rel.instance()})
			if end.After(until) {
				until = end
			}
		}
		consumer := sessionConsumerNamePrefix + g.Session
		switch {
		case len(rec.Relays) == 0:
			rec.Branch, rec.Evidence = gapNoRelay, fmt.Sprintf("no relay of %s ran during the gap, so none sent a frame it missed", g.Session)
		case deliveriesErr != nil:
			rec.Branch, rec.Evidence = gapNoDeliveries, "the delivery tap gives no record of the deliveries pulled from "+consumer+": "+deliveriesErr.Error()
			missed(until)
		default:
			// unseen is whether no frame of d arrived at the session's subscription before the gap.
			unseen := func(d PulledDelivery) bool {
				return !slices.ContainsFunc(arrived[g.Session], func(f OwedFrame) bool {
					return d.Stream == bus.Stream && f.StreamID != "" && f.At.Before(g.From) && f.StreamSeq == d.StreamSeq && f.StoredAt.Equal(d.Stored) && uint64(f.Delivered) == d.Delivered
				})
			}
			i := slices.IndexFunc(pulled[consumer], func(d PulledDelivery) bool {
				return d.Stream == bus.Stream && slices.ContainsFunc(spans, func(s span) bool {
					return d.Listener.InstanceID == s.instance && !d.Reply.Taken.Before(s.from) && !d.Reply.Taken.After(s.to)
				}) && unseen(d)
			})
			if i < 0 {
				rec.Branch, rec.Evidence = gapNoPull, fmt.Sprintf("the delivery tap saw no delivery pulled from %s while %s ran, to %s at the latest, whose frame had not arrived before the gap, so no relay sent a frame the gap missed",
					consumer, strings.Join(rec.Relays, ", "), stamp(until))
				break
			}
			d := pulled[consumer][i]
			rec.Branch, rec.Evidence = gapPulled, fmt.Sprintf("the delivery tap saw the delivery of stream sequence %d pulled from %s by %s at %s, and no frame of it had arrived before the gap, so a frame of it may be missed",
				d.StreamSeq, consumer, d.Listener.InstanceID, stamp(d.Reply.Taken))
			missed(until)
		}
		out = append(out, rec)
	}
	return out
}

// minuteReadingsOf is comparison.minutes: the observer's own rounds in minute windows, from the
// first round to the first a minute or more after it, and on from that one; in each window each
// per-minute reading (minuteReadings), the served increase summed over the listeners against the
// harness's own count of its events in the window: the stream consumer's stored messages by family;
// the ordinary first receipts; the messages the run's relay refusals stored (relay_refusal), each
// of which a relay refused and no session read a frame of; the sessions' naks and the frames their
// own subscriptions received with a delivery count above 1; and the dead letters its makers stored.
// A count the evidence cannot place in the window has no value: a dead letter maker's record that
// spans the window's end, a gap of gaps that may have missed a frame inside it
// (judgeSubscriptionGaps), or stored messages side A's record gives none of.
func minuteReadingsOf(ev *CountersEvidence, firsts []FirstReceipt, frames []OwedFrame, gaps []subscriptionGapRecord, listeners []OwedListener) []MinuteReading {
	rounds := slices.Clone(ev.Rounds)
	slices.SortStableFunc(rounds, func(x, y CountersRound) int { return x.At.Compare(y.At) })
	refusals := relayRefusalsOf(ev.Records.Events)
	var out []MinuteReading
	for i := 0; i < len(rounds); {
		j := slices.IndexFunc(rounds[i+1:], func(r CountersRound) bool { return r.At.Sub(rounds[i].At) >= time.Minute })
		if j < 0 {
			break
		}
		j += i + 1
		out = append(out, minuteWindow(ev, rounds[i], rounds[j], firsts, frames, gaps, listeners, refusals)...)
		i = j
	}
	return out
}

// minuteWindow is each per-minute reading of the window from round from to round to.
func minuteWindow(ev *CountersEvidence, from, to CountersRound, firsts []FirstReceipt, frames []OwedFrame, gaps []subscriptionGapRecord, listeners []OwedListener, refusals relayRefusals) []MinuteReading {
	in := func(t time.Time) bool { return !t.Before(from.At) && t.Before(to.At) }
	count := func(n int) *float64 { return new(float64(n)) }
	var out []MinuteReading

	stored := minuteIncrease(from, to, listeners, censusStoredSeries, func(l map[string]string) (string, bool) { return l["family"], true })
	counted := map[string]int{}
	for _, m := range ev.Records.Stored {
		if in(m.StoredAt) {
			counted[m.Family]++
		}
	}
	families := slices.Collect(maps.Keys(counted))
	for family := range stored {
		if family != minuteUnknown && !slices.Contains(families, family) {
			families = append(families, family)
		}
	}
	slices.Sort(families)
	for _, family := range families {
		harness := count(counted[family])
		if ev.Records.gap(inputStored) != "" {
			harness = nil
		}
		out = append(out, NewMinuteReading("stored", from.At, to.At, map[string]string{"family": family}, stored.of(family), harness))
	}

	outcome := func(outcomes ...string) *float64 {
		return minuteIncrease(from, to, listeners, deliveryOutcomesSeries, func(l map[string]string) (string, bool) {
			return "", slices.Contains(outcomes, l["outcome"])
		}).of("")
	}
	delivered := 0
	for _, f := range firsts {
		if f.Class == receiptOrdinary && in(f.At) {
			delivered++
		}
	}
	out = append(out, NewMinuteReading("delivered", from.At, to.At, nil, outcome(bus.RelayReplyReceived), count(delivered)))

	out = append(out, NewMinuteReading("refused", from.At, to.At, nil, outcome("refused"), count(refusals.in(from.At, to.At))))

	var again *float64
	gap := slices.IndexFunc(gaps, func(g subscriptionGapRecord) bool {
		return g.MissedFrom != nil && g.MissedFrom.Before(to.At) && !g.MissedTo.Before(from.At)
	})
	if gap < 0 {
		n := 0
		for _, r := range ev.Records.Replies {
			if r.Word == bus.RelayReplyNak && !r.Withheld && in(r.At) {
				n++
			}
		}
		for _, f := range frames {
			if f.Delivered > 1 && in(f.At) {
				n++
			}
		}
		again = count(n)
	}
	reading := NewMinuteReading("again", from.At, to.At, nil, outcome("nak", "redelivered"), again)
	if gap >= 0 {
		g := gaps[gap]
		who := "every session's subscription"
		if g.SessionID != "" {
			who = "the subscription of " + g.SessionID
		}
		reading.Reason = new(fmt.Sprintf("the harness's count has no value: %s may have missed a frame from %s to %s (%s): %s",
			who, g.MissedFrom.Format(time.RFC3339Nano), g.MissedTo.Format(time.RFC3339Nano), g.Cause, g.Evidence))
	}
	out = append(out, reading)

	letters := new(0.0)
	for _, r := range ev.Records.Events {
		var feeds []LifecycleFeed
		decodeField(r.Fields, "feeds", &feeds)
		for _, f := range feeds {
			if f.Series != deliveryOutcomesSeries || f.Labels["outcome"] != "dead_letter" || f.Value == nil || *f.Value == 0 {
				continue
			}
			end := r.StartedAt
			if r.EndedAt != nil {
				end = *r.EndedAt
			}
			switch {
			case in(r.StartedAt) && in(end):
				if letters != nil {
					*letters += *f.Value
				}
			case !end.Before(from.At) && r.StartedAt.Before(to.At):
				letters = nil
			}
		}
	}
	return append(out, NewMinuteReading("deadletter", from.At, to.At, nil, outcome("dead_letter"), letters))
}

// minuteGroups is a served increase by group, nil for a group whose increase is unknown.
type minuteGroups map[string]*float64

// of is group's increase: 0 where no listener served the group at either end, nil where the
// increase is unknown.
func (g minuteGroups) of(group string) *float64 {
	if _, unknown := g[minuteUnknown]; unknown {
		return nil
	}
	if v, ok := g[group]; ok {
		return v
	}
	return new(0.0)
}

// minuteUnknown is the group under which minuteIncrease marks every increase unknown.
const minuteUnknown = "\x00unknown"

// minuteIncrease is the increase of series from round from to round to, summed over the listener
// generations, by the group keep gives each sample, which a sample it refuses adds nothing to. A
// generation absent at from that started inside the window starts at 0; any other absence, a failed
// scrape or an answer that does not read leaves every increase unknown.
func minuteIncrease(from, to CountersRound, listeners []OwedListener, series string, keep func(map[string]string) (string, bool)) minuteGroups {
	unknown := minuteGroups{minuteUnknown: nil}
	read := func(r CountersRound) (map[string]map[string]float64, bool) {
		if r.Error != "" {
			return nil, false
		}
		values := map[string]map[string]float64{}
		for _, m := range r.Metrics {
			if m.Program != programListener {
				continue
			}
			if m.Error != "" {
				return nil, false
			}
			exp, err := parseExposition(m.Body)
			if err != nil {
				return nil, false
			}
			groups := map[string]float64{}
			for _, s := range exp.samples {
				if group, ok := keep(s.labels); ok && s.name == series {
					groups[group] += s.value
				}
			}
			values[m.InstanceID] = groups
		}
		return values, true
	}
	before, ok := read(from)
	after, ok2 := read(to)
	if !ok || !ok2 {
		return unknown
	}
	out := minuteGroups{}
	for instance, groups := range after {
		start, held := before[instance]
		if !held {
			if !slices.ContainsFunc(listeners, func(l OwedListener) bool { return l.InstanceID == instance && l.StartedAt.After(from.At) }) {
				return unknown
			}
			start = map[string]float64{}
		}
		for group, v := range groups {
			if out[group] == nil {
				out[group] = new(0.0)
			}
			*out[group] += v - start[group]
		}
	}
	for instance := range before {
		if _, held := after[instance]; !held {
			return unknown
		}
	}
	return out
}

// roleSendLogOf is comparison.role_sends: each role send of the driver's role ledger matched to
// the role-send lines of every listener output (RoleSendLogRecord), the log complete where every
// listener output read whole and every role-send line of it read. A line that names no instance is
// the generation's whose output holds it. It names each output whose lines do not read.
func roleSendLogOf(ev *CountersEvidence) (*RoleSendLog, []string) {
	whole := ev.outputsWhole
	var lines []RoleSendLine
	var problems []string
	for _, o := range ev.outputs {
		read, err := ParseRoleSendLog(o.Data)
		if err != nil {
			whole = false
			problems = append(problems, fmt.Sprintf("the role-send lines of the %s of %s: %v", o.Stream, o.Instance, err))
			continue
		}
		for _, l := range read {
			l.Instance = cmp.Or(l.Instance, o.Instance)
			lines = append(lines, l)
		}
	}
	log := RoleSendLogRecord(ev.Records.RoleSends, lines, whole)
	return &log, problems
}

// bindingGaugeValues are the harness values of the live-session and role gauges at the settled
// scrape (BindingGaugeHarnessValue), one for each label set the ledger counts or a listener serves
// then. Each listener generation running at the scrape is a contributor: it owns delivery where the
// last complete binding read before the scrape saw its connection subscribe its machine's bound
// durable; it is stopping once the driver sent it SIGTERM; its evidence is fresh where a binding
// freshness case's record shows a positive read of its current binding under 90 seconds old at the
// scrape (bindingFreshAt); and it counts the ledger's sessions or roles of the label set then. The
// freshness of an owning, running generation no case recorded has no source: only the listener's
// own binding reads give it, which the observation build alone reports, so its rows have no value
// and name it; and so are every row's where side A's record gives no ledger counts.
func bindingGaugeValues(run *EffectiveRun, ev *CountersEvidence, listeners []OwedListener) []HarnessValue {
	at := ev.Settle.Cut.Scrape.StartedAt
	machines := map[string]string{}
	for _, p := range run.Run.Programs {
		for _, g := range p.Generations {
			machines[g.InstanceID] = p.MachineID
		}
	}
	var read *BindingRead
	for i := range ev.Binding {
		if r := &ev.Binding[i]; r.Complete() && !r.StartedAt.After(at) {
			read = r
		}
	}
	owns := func(instance string) bool {
		if read == nil {
			return false
		}
		return slices.ContainsFunc(read.Durables, func(d BindingDurableRead) bool {
			return d.MachineID == machines[instance] && d.Found && d.PushBound &&
				slices.ContainsFunc(read.Holders(d.DeliverSubject), func(h BindingHolder) bool { return h.Instance == instance })
		})
	}
	processes := ev.BindingProcesses
	if ev.Gauge != nil {
		processes = ev.Gauge.Processes
	}
	labelSets := map[string][]map[string]string{rolesHeldSeries: {{}}}
	addLabels := func(series string, labels map[string]string) {
		if series == liveSessionsSeries && !slices.ContainsFunc(labelSets[series], func(l map[string]string) bool { return maps.Equal(l, labels) }) {
			labelSets[series] = append(labelSets[series], nonNilMap(maps.Clone(labels)))
		}
	}
	for _, c := range ev.Records.Ledger {
		addLabels(c.Series, c.Labels)
	}
	for _, s := range ev.Served {
		if s.Program == cmdListener {
			addLabels(s.Series, s.Labels)
		}
	}
	var out []HarnessValue
	for _, series := range []string{liveSessionsSeries, rolesHeldSeries} {
		for _, labels := range labelSets[series] {
			if read == nil {
				out = append(out, HarnessValue{Program: cmdListener, Series: series, Labels: labels, Reason: "no complete binding read covers the settled scrape"})
				continue
			}
			if why := ev.Records.gap(inputLedger); why != "" {
				out = append(out, HarnessValue{Program: cmdListener, Series: series, Labels: labels, Reason: why})
				continue
			}
			var contributors []BindingContributor
			var unknown []string
			for _, l := range listeners {
				if !l.runsAt(at) {
					continue
				}
				count := ledgerCount(ev.Records.Ledger, l.InstanceID, series, labels, at)
				var ledgerUnknown string
				if ev.Records.SessionLedger.Sessions != nil {
					count, ledgerUnknown = liveLedgerCount(ev.Records, machines, l.InstanceID, series, labels, at)
				}
				c := BindingContributor{InstanceID: l.InstanceID, Owned: owns(l.InstanceID), Count: count}
				if ledgerUnknown != "" && c.Owned {
					unknown = append(unknown, ledgerUnknown)
				}
				if stopped, ok := ev.Records.Stopping[l.InstanceID]; ok && !stopped.After(at) {
					c.Stopping = true
				}
				if i := slices.IndexFunc(processes, func(p BindingGaugeProcess) bool { return p.InstanceID == l.InstanceID }); i >= 0 {
					freshness := bindingFreshAt(processes[i], at)
					c.Fresh = freshness.fresh
					if !freshness.has && c.Owned && !c.Stopping {
						unknown = append(unknown, l.InstanceID)
					}
				} else if c.Owned && !c.Stopping {
					unknown = append(unknown, l.InstanceID)
				}
				contributors = append(contributors, c)
			}
			if len(unknown) > 0 {
				out = append(out, HarnessValue{Program: cmdListener, Series: series, Labels: labels,
					Reason: "the binding contribution is incomplete for " + strings.Join(unknown, ", ") +
						": no current positive binding-read report or live-session state covers the settled scrape"})
				continue
			}
			out = append(out, BindingGaugeHarnessValue(series, labels, contributors))
		}
	}
	return out
}

// ledgerCount is the ledger's latest count at or before at of series with labels for instance, 0
// where it holds none.
func ledgerCount(ledger []countersLedgerCount, instance, series string, labels map[string]string, at time.Time) float64 {
	var latest *countersLedgerCount
	for i, c := range ledger {
		if c.InstanceID == instance && c.Series == series && maps.Equal(nonNilMap(c.Labels), labels) && !c.At.After(at) && (latest == nil || c.At.After(latest.At)) {
			latest = &ledger[i]
		}
	}
	if latest == nil {
		return 0
	}
	return latest.Count
}

// The bounds within which an alert of the probe fires after its stop's act (Verification,
// h-v-probe; alerts/README.md): 2 minutes for a delivery stop on one path or both, 2 minutes 30
// seconds for a stop of the probe's sends, with its process running or ended.
const (
	probeOverdueAlertBound = 2 * time.Minute
	probeStoppedAlertBound = 150 * time.Second
)

// The listener's alerts h-v-counters makes fire, and that check.
const (
	alertRegistrationRefused = "envoy_registration_refused"
	alertWithoutConsumer     = "envoy_session_without_consumer"
	alertConsumerRestart     = "envoy_session_consumer_restart"
	countersValuesCheck      = "h-v-counters"
)

// probeStopAlerts is each stop's alert and the clause its row serves; P5 makes none.
var probeStopAlerts = map[string]struct{ alert, clause string }{
	stopRolePath:  {alertProbeOverdue, "probe.role-stop-alert"},
	stopBothPaths: {alertProbeOverdue, "probe.both-stop-alert"},
	stopSends:     {alertProbeStopped, "probe.send-stop-alert"},
	stopProcess:   {alertProbeStopped, "probe.process-stop-alert"},
	stopLate:      {"", "probe.late-no-alert"},
}

// alertRows is comparison.alerts: each alert the run's phases expect, against the evaluator's
// record of its rule. A run of probe stops expects each stop's alert to fire within its bound of
// the stop's act (P1 to P4), no probe alert in P5's phase, and none in a phase with no stop. A run
// of h-v-counters expects the refusal alert after the registration_refusal of the most refusals,
// the missing-consumer alert after the restart_lost that waits for it, and the restart alert after
// the restart_lost of the most restarts, each within its rule's for, one scrape of the listener and
// one evaluation of its event: of its end, or of its start for the missing consumer, which the
// event deletes at its start. It names each input a row lacks.
func (a *countersAttempt) alertRows(ev *CountersEvidence) ([]AlertRow, []string) {
	evaluator := ev.Records.Evaluator
	var rows []AlertRow
	var missing []string
	if (len(a.stopsByPhase) > 0 || slices.Contains(a.run.Run.Checks, countersValuesCheck)) && evaluator == nil {
		missing = append(missing, "the alert rows: the driver's record holds no rule evaluator's record")
	}
	window := a.phaseWindows(ev)
	if len(a.stopsByPhase) > 0 {
		a.mu.Lock()
		stops := slices.Clone(a.stops)
		a.mu.Unlock()
		for _, phase := range a.run.Run.Phases {
			from, to := window(phase.Name)
			stop, ok := a.stopsByPhase[phase.Name]
			if !ok || stop == stopLate {
				clause := "probe.normal-no-alert"
				if ok {
					clause = probeStopAlerts[stop].clause
				}
				for _, alert := range []string{alertProbeOverdue, alertProbeStopped} {
					rows = append(rows, alertRow(evaluator, alert, phase.Name, "does_not_fire", clause, from, to, time.Time{}))
				}
				continue
			}
			s := probeStopAlerts[stop]
			var actedAt time.Time
			if i := slices.IndexFunc(stops, func(x countersStop) bool { return x.Phase == phase.Name }); i >= 0 && stops[i].Record.ActionAt != nil {
				actedAt = *stops[i].Record.ActionAt
			}
			bound := probeOverdueAlertBound
			if s.alert == alertProbeStopped {
				bound = probeStoppedAlertBound
			}
			rows = append(rows, alertRow(evaluator, s.alert, phase.Name, "fires", s.clause, actedAt, time.Time{}, actedAt.Add(bound)))
		}
	}
	if !slices.Contains(a.run.Run.Checks, countersValuesCheck) {
		return rows, missing
	}
	fors, err := alertFors(evaluator)
	if err != nil {
		missing = append(missing, "the listener's alert rows: "+err.Error())
	}
	waits := func(e PhaseEvent) float64 {
		if wait, _ := e.Params["wait_for_alert"].(bool); wait {
			return 1
		}
		return 0
	}
	for _, x := range []struct {
		alert, clause, event string
		weigh                func(PhaseEvent) float64
		fromStart            bool
	}{
		{alertRegistrationRefused, "counters.alert-refusal", registrationRefusalEvent, phaseEventCount, false},
		{alertWithoutConsumer, "counters.alert-missing", restartLostEvent, waits, true},
		{alertConsumerRestart, "counters.alert-restart", restartLostEvent, phaseEventCount, false},
	} {
		phase, record, ok := expectedAlertEvent(a.run.Run.Phases, ev.Records.Events, x.event, x.weigh)
		if !ok {
			continue
		}
		var anchor time.Time
		switch {
		case record == nil:
		case x.fromStart:
			anchor = record.StartedAt
		case record.EndedAt != nil:
			anchor = *record.EndedAt
		}
		f, known := fors[x.alert]
		if !known || evaluator == nil {
			anchor = time.Time{}
		}
		var deadline time.Time
		if !anchor.IsZero() {
			deadline = anchor.Add(f + time.Duration((evaluator.Intervals.ListenerScrapeS+evaluator.Intervals.EvaluationS)*float64(time.Second)))
		}
		rows = append(rows, alertRow(evaluator, x.alert, phase, "fires", x.clause, anchor, time.Time{}, deadline))
	}
	return rows, missing
}

// phaseWindows answers each phase's window: from the scrape the observer took as it started to
// the next phase's, or to the settled cut's scrape, or the workload cut the record holds, for the
// last; a zero end where neither is known.
func (a *countersAttempt) phaseWindows(ev *CountersEvidence) func(string) (time.Time, time.Time) {
	cut := ev.Cut
	if ev.Settle != nil && ev.Settle.Cut != nil {
		cut = ev.Settle.Cut.Scrape.StartedAt
	}
	return func(phase string) (time.Time, time.Time) {
		i := slices.IndexFunc(ev.Phases, func(p CountersPhaseScrape) bool { return p.Phase == phase })
		if i < 0 {
			return time.Time{}, time.Time{}
		}
		if i+1 < len(ev.Phases) {
			return ev.Phases[i].At, ev.Phases[i+1].At
		}
		return ev.Phases[i].At, cut
	}
}

// phaseEventCount is an event's count parameter, 1 where it names none.
func phaseEventCount(e PhaseEvent) float64 {
	n, err := eventCount(e.Params, "count", 1)
	if err != nil {
		return 0
	}
	return float64(n)
}

// expectedAlertEvent is the event named event of the run's phases that weigh weighs most, above 0,
// the first of those that tie: its phase, and its record, the record of that name in that phase at
// the same place among them, nil where the run holds none; false where no such event weighs above 0.
func expectedAlertEvent(phases []RunPhase, records []EventRecord, event string, weigh func(PhaseEvent) float64) (string, *EventRecord, bool) {
	best, phase, place := 0.0, "", 0
	for _, p := range phases {
		k := 0
		for _, e := range p.Events {
			if e.Event != event {
				continue
			}
			if w := weigh(e); w > best {
				best, phase, place = w, p.Name, k
			}
			k++
		}
	}
	if best == 0 {
		return "", nil, false
	}
	k := 0
	for i, r := range records {
		if r.Name != event || r.Phase == nil || *r.Phase != phase {
			continue
		}
		if k == place {
			return phase, &records[i], true
		}
		k++
	}
	return phase, nil, true
}

// alertRow is the row of rule in phase, expected to fire or not: each state the evaluator read the
// rule in from from to to (no end where to is zero), with the first pending and the first firing
// among them. An alert expected to fire passes where it fired by deadline, and one expected not to
// where it did not fire. The row is incomplete where the run has no evaluator's record, the record
// evaluates no rule of that name, the rule is not_run, or the row has no start; a rule whose series
// the build does not serve is not_served.
func alertRow(evaluator *EvaluatorRecord, rule, phase, expected, clause string, from, to, deadline time.Time) AlertRow {
	row := AlertRow{Rule: rule, Phase: new(phase), Expected: expected, States: []AlertState{}, Clause: clause, Verdict: RowIncomplete}
	if evaluator == nil || from.IsZero() {
		return row
	}
	i := slices.IndexFunc(evaluator.Rules, func(r EvaluatorRule) bool { return r.Alert == rule })
	switch {
	case i < 0 || evaluator.Rules[i].Status == ruleNotRun:
		return row
	case evaluator.Rules[i].Status == ruleNotServed:
		row.Verdict = RowNotServed
		return row
	}
	for _, t := range evaluator.Rules[i].Transitions {
		at := t.ReadAt
		if t.At != nil {
			at = *t.At
		}
		if t.State == ruleUnknown || at.Before(from) || !to.IsZero() && at.After(to) {
			continue
		}
		row.States = append(row.States, AlertState{State: t.State, At: at})
		switch {
		case t.State == rulePending && row.PendingAt == nil:
			row.PendingAt = new(at)
		case t.State == ruleFiring && row.FiringAt == nil:
			row.FiringAt = new(at)
		}
	}
	row.Verdict = RowFail
	if expected == "fires" && row.FiringAt != nil && !row.FiringAt.After(deadline) || expected == "does_not_fire" && row.FiringAt == nil {
		row.Verdict = RowPass
	}
	return row
}

// alertFors is each rule's for in the rules the run's evaluator rendered (its RulesRendered file),
// by alert.
func alertFors(evaluator *EvaluatorRecord) (map[string]time.Duration, error) {
	if evaluator == nil {
		return nil, errors.New("the run has no rule evaluator, so no rule's for is known")
	}
	data, err := os.ReadFile(evaluator.RulesRendered)
	if err != nil {
		return nil, fmt.Errorf("the evaluator's rendered rules: %w", err)
	}
	var rendered struct {
		Groups []alertrules.Group `yaml:"groups"`
	}
	if err := yaml.Unmarshal(data, &rendered); err != nil {
		return nil, fmt.Errorf("the evaluator's rendered rules %s: %w", evaluator.RulesRendered, err)
	}
	fors := map[string]time.Duration{}
	for _, g := range rendered.Groups {
		for _, r := range g.Rules {
			d := time.Duration(0)
			if r.For != "" {
				if d, err = time.ParseDuration(r.For); err != nil {
					return fors, fmt.Errorf("rule %s's for %q: %w", r.Alert, r.For, err)
				}
			}
			fors[r.Alert] = d
		}
	}
	return fors, nil
}

// censusSection writes comparison.census of a run of a census reader case: the comparison
// CensusComparisonOf builds from the case's record and the independent stream consumer's read of
// each stored message, with the harness values of the census rows (CensusHarnessValues). A run of
// no case writes none. It names each part the evidence cannot give, side A's record giving no
// stored message among them, and then writes no section.
func censusSection(ev *CountersEvidence, rec *ComparisonRecord) ([]HarnessValue, []string) {
	if ev.Census == nil {
		return nil, nil
	}
	if why := ev.Records.gap(inputStored); why != "" {
		return nil, []string{"the census: " + why}
	}
	census, err := CensusComparisonOf(ev.Census, ev.Records.Stored)
	if err == nil {
		err = census.Write(rec)
	}
	if err != nil {
		return nil, []string{"the census: " + err.Error()}
	}
	values, err := CensusHarnessValues(census)
	if err != nil {
		return values, []string{"the census rows: " + err.Error()}
	}
	return values, nil
}

// apiSectionNeeded is whether a record of checks needs comparison.api: a check of them holds a
// clause of the same-head API proof.
func apiSectionNeeded(checks []string) bool {
	return slices.ContainsFunc(checks, func(check string) bool {
		clauses, _ := CountersCheckClauses(check)
		return slices.ContainsFunc(clauses, func(c string) bool { return strings.HasSuffix(c, ".api-source-proof") })
	})
}

// apiInput is comparison.api's evidence of the run (APIAssemblyInput): the harness commit; the
// run's programs; the lifetime map with each generation's host reading before its exec, its
// finalized output's start; the modes of the source inventory the run does not start; every
// scrape with the request tap's sample before it; the request tap's subscription time; the taps'
// records, read once both taps were flushed after the settle; the terminal fence: the settle's
// fence and its compared end, the driver's read of every server's log as it stood, and the taps'
// flush; the servers' log parts and the binding reads' clock margin; the operation evidence; and
// the newest normal h-v-api-accounting run of the harness commit the results folder holds. It names
// each input that is missing.
func (a *countersAttempt) apiInput(ctx context.Context, ev *CountersEvidence, fin *FinalizationInput) (APIAssemblyInput, []string) {
	a.mu.Lock()
	in := APIAssemblyInput{HarnessCommit: a.harnessCommit, Programs: a.run.Run.Programs, ModesNotRun: apiModesNotRun(a.run), Scrapes: slices.Clone(a.apiScrapes),
		RecorderSubscribedAt: a.subscribedAt, Servers: slices.Clone(a.servers), Store: a.store}
	requests, replies, observers, operations := a.requests, a.replies, a.observers, a.operations
	tapsCut, drainedAt, flushErr, requestHealth := a.tapsCut, a.tapsDrainAt, a.tapsFlushErr, a.requestHealth
	a.mu.Unlock()
	var missing []string
	started := map[string]time.Time{}
	if fin != nil {
		for _, o := range fin.Outputs {
			started[o.InstanceID] = o.StartedAt
		}
	}
	lifetimes, err := runLifetimes(a.run, observers, operations, started)
	if err != nil {
		missing = append(missing, "the api section's lifetime map: "+err.Error())
	}
	in.Lifetimes = lifetimes
	in.Connz, in.Operations = connzPages(ev.Binding), ev.Records.Operations
	in.ClockMargin = time.Duration(ev.Binding.Clock().MarginS * float64(time.Second))
	if s := ev.Settle; s != nil {
		if !s.Fence.At.IsZero() {
			in.Fence.ProducerStopAt = new(s.Fence.At)
		}
		if s.State == SettleCompared {
			in.Fence.NativeCompletionAt = new(s.EndedAt)
		}
	}
	a.mu.Lock()
	v := a.view
	a.mu.Unlock()
	if v == nil {
		missing = append(missing, "the servers' logs: the observer holds no view of the run's driver")
	} else if logs, err := v.ServerLogs(ctx); err != nil {
		missing = append(missing, "the servers' logs: "+err.Error())
	} else {
		var readAt time.Time
		var problems []string
		in.LogParts, readAt, problems = a.serverLogParts(ctx, logs)
		missing = append(missing, problems...)
		if len(in.Servers) > 0 && !slices.ContainsFunc(in.Servers, func(server string) bool {
			return !slices.ContainsFunc(in.LogParts, func(p ServerLogPart) bool { return p.Server == server })
		}) {
			in.Fence.LogEOFAt = new(readAt)
		}
	}
	if requests == nil || replies == nil {
		return in, append(missing, "the api section's taps: they did not start")
	}
	switch {
	case !tapsCut:
		missing = append(missing, "the api section's taps: no shutdown cut before the observer connection closed")
	case flushErr != nil:
		missing = append(missing, "the api section's taps' last flush: "+flushErr.Error())
	default:
		in.Fence.TransportDrainAt, in.Fence.CallbackFenceAt = new(drainedAt), new(drainedAt)
	}
	in.Requests = requests.Requests()
	if requestHealth != nil {
		in.RequestsLost = requestHealth.Check("request tap")
	} else {
		in.RequestsLost = requests.Health().Check("request tap")
	}
	in.Replies, in.RepliesLost = replies.Replies()
	in.RecordsReadAt = a.clock.Now()
	proof, problems := a.proofRun(ctx)
	in.Proof = proof
	return in, append(missing, problems...)
}

// apiModesNotRun are the modes of the API source inventory (COUNTERS.md, "Sources and lifetimes")
// the run starts no generation of: the listener's main and edge connections, Dispatch's server and
// redeliver-webhooks modes, and envoy-mcp and natstail, which no run file names a program of.
func apiModesNotRun(run *EffectiveRun) []APIModeNotRun {
	started := map[[2]string]bool{}
	for _, p := range run.Run.Programs {
		switch p.Program {
		case programListener:
			started[[2]string{cmdListener, map[bool]string{false: "main", true: "edge"}[p.Edge]}] = true
		case programDispatch:
			started[[2]string{cmdDispatch, cmp.Or(p.Mode, dispatchModeServer)}] = true
		}
	}
	var out []APIModeNotRun
	for _, m := range [][2]string{{cmdListener, "main"}, {cmdListener, "edge"}, {cmdDispatch, dispatchModeServer}, {cmdDispatch, "redeliver-webhooks"}} {
		if !started[m] {
			out = append(out, APIModeNotRun{Program: m[0], Mode: new(m[1]), Reason: fmt.Sprintf("the run starts no %s in the mode %s", m[0], m[1])})
		}
	}
	return append(out, APIModeNotRun{Program: cmdMCP, Reason: "a run file names no program envoy-mcp"},
		APIModeNotRun{Program: cmdNatstail, Reason: "a run file names no program natstail"})
}

// Snapshot names include the bytes' hash because the servers keep writing through finalization.
// A later read must not cite an earlier snapshot's generation.
func (a *countersAttempt) serverLogParts(ctx context.Context, logs []ServerLog) ([]ServerLogPart, time.Time, []string) {
	a.serverLogsMu.Lock()
	defer a.serverLogsMu.Unlock()
	parts := make([]ServerLogPart, 0, len(logs))
	var last time.Time
	var missing []string
	for _, l := range logs {
		object := fmt.Sprintf("api-server-logs/%s-%s.log", l.Server, sha256Hex(l.Lines))
		ref, stored := a.serverLogRefs[object]
		if !stored {
			if a.store == nil {
				missing = append(missing, "the server "+l.Server+"'s log snapshot: the attempt has no object store")
				continue
			}
			var err error
			ref, err = a.store.InsertOnce(ctx, object, octetStream, l.Lines)
			if err != nil {
				missing = append(missing, fmt.Sprintf("the server %s's log snapshot: %v", l.Server, err))
				continue
			}
			if a.serverLogRefs == nil {
				a.serverLogRefs = map[string]ObjectRef{}
			}
			a.serverLogRefs[object] = ref
		}
		parts = append(parts, ServerLogPart{Server: l.Server,
			OutputPart: OutputPart{Length: int64(ref.Bytes), Object: ref.Object, ObjectGeneration: ref.ObjectGeneration, SHA256: ref.SHA256},
			Data:       l.Lines, EOF: true})
		if l.ReadAt.After(last) {
			last = l.ReadAt
		}
	}
	return parts, last, missing
}

// The newest normal proof is authoritative even if it failed or is incomplete. A later control
// proves its fault, not the unmodified source that downstream load checks require.
func (a *countersAttempt) proofRun(ctx context.Context) (*APIProofRun, []string) {
	a.mu.Lock()
	v := a.view
	a.mu.Unlock()
	if v == nil {
		return nil, []string{"the results folder: the observer holds no view of the run's driver"}
	}
	folder, err := v.ResultsFolder()
	if err != nil {
		return nil, []string{"the results folder: " + err.Error()}
	}
	runs, err := folder.Runs(ctx)
	if err != nil {
		return nil, []string{"the results folder: " + err.Error()}
	}
	var best *APIProofRun
	var problems []string
	for _, id := range runs {
		results, err := folder.NewestResults(ctx, id)
		var r APIProofRun
		switch {
		case errors.Is(err, ErrNoResults):
			// A newest attempt that wrote failed.json still decides: an older pass of the same head
			// does not stand in for it. One still running or killed wrote no end record to read.
			state, stateErr := ReadAttemptState(ctx, folder.reader, RunPrefix(folder.folder, id), false)
			if stateErr != nil || state.Newest.EndObject != failedObject || state.Newest.End == nil {
				continue
			}
			r = APIProofRun{End: state.Newest.End, Record: ObjectRef{Object: AttemptPrefix(folder.folder, id, state.Newest.PodUID) + failedObject},
				Attempt: folderAttempt{}}
		case err == nil:
			r, err = apiProofRunOf(folder.Prefix(), results)
		}
		if err != nil && !errors.Is(err, ErrNoResults) {
			problems = append(problems, fmt.Sprintf("the results folder's run %s: %v", id, err))
			continue
		}
		if !slices.Contains(r.End.Run.Checks, apiProofCheck) || r.End.Harness.Commit != a.harnessCommit ||
			r.End.Execution.ExternalTest == nil || r.End.Execution.ExternalTest.Mode != apiProofModeNormal {
			continue
		}
		if best == nil || r.End.Attempt.StartedAt.After(best.End.Attempt.StartedAt) {
			best = &r
		}
	}
	return best, problems
}

// apiProofRunOf is results, a run's newest attempt as a results folder whose prefix is prefix read
// it, as the API section reads its proof: its end record, the object that record is stored as, and
// a reader of the objects the folder read of the attempt, by their names in the attempt's folder,
// each at the generation read.
func apiProofRunOf(prefix string, results FolderResults) (APIProofRun, error) {
	var end EndRecord
	if err := json.Unmarshal(results.Results.Data, &end); err != nil {
		return APIProofRun{}, fmt.Errorf("its %s: %w", resultsObject, err)
	}
	attempt := prefix + results.Run + "/" + results.PodUID + "/"
	objects := folderAttempt{}
	for _, o := range []*FolderObject{&results.Results, results.APIProof} {
		if o != nil {
			objects[strings.TrimPrefix(o.Object, attempt)] = *o
		}
	}
	r := results.Results
	return APIProofRun{End: &end, Record: ObjectRef{Object: strings.TrimPrefix(r.Object, attempt), Bytes: r.Bytes, SHA256: r.SHA256, ObjectGeneration: r.Generation},
		Attempt: objects}, nil
}

// folderAttempt is the objects a results folder read of one attempt, by name in its folder: an
// ObjectReader of those objects alone, each at the generation read.
type folderAttempt map[string]FolderObject

func (f folderAttempt) ReadObject(_ context.Context, object, generation string) ([]byte, error) {
	o, ok := f[object]
	if !ok || generation != "" && generation != o.Generation {
		return nil, fmt.Errorf("the results folder read no %s at generation %q of the attempt: %w", object, generation, ErrNotFound)
	}
	return bytes.Clone(o.Data), nil
}

func (f folderAttempt) ListObjects(_ context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	for _, name := range slices.Sorted(maps.Keys(f)) {
		if strings.HasPrefix(name, prefix) {
			out = append(out, ObjectInfo{Object: name, Generation: f[name].Generation})
		}
	}
	return out, nil
}

// restartEvidence is ConsumerRestartValues' input: the advisories the acknowledgement tap took,
// each reason's served value at the settled and the baseline scrape, and the windows.
func restartEvidence(ev *CountersEvidence, windows []RestartWindow) RestartEvidence {
	r := RestartEvidence{TapErr: ev.AckErr, Served: map[string]float64{}, Baseline: map[string]float64{}, Windows: windows}
	if ev.Acks != nil {
		r.Advisories = ev.Acks.Advisories
	} else if r.TapErr == nil {
		r.TapErr = errors.New("the acknowledgement tap gave no observation")
	}
	for _, s := range ev.Served {
		if s.Program == cmdListener && s.Series == restartSeries {
			reason := s.Labels[restartReasonLabel]
			r.Served[reason] += s.Value
			if s.Baseline != nil {
				r.Baseline[reason] += *s.Baseline
			}
		}
	}
	return r
}

// restartWindowRecord is one restart window as the comparison finalizer's record lists it: its
// reason and phase, its times, the restarts its maker made, the served values at its ends, every
// event of the window with the reasons it can make, and the contaminants among them.
type restartWindowRecord struct {
	Reason       string               `json:"reason"`
	Phase        string               `json:"phase"`
	From         time.Time            `json:"from"`
	To           *time.Time           `json:"to"`
	Made         int                  `json:"made"`
	ServedFrom   *float64             `json:"served_from"`
	ServedTo     *float64             `json:"served_to"`
	Events       []restartWindowEvent `json:"events"`
	Contaminants []string             `json:"contaminants"`
}

// restartWindowEvent is one event of a restart window and the restart reasons it can make.
type restartWindowEvent struct {
	Event     string    `json:"event"`
	StartedAt time.Time `json:"started_at"`
	Reasons   []string  `json:"reasons"`
}

// The restart reasons of envoy_session_consumer_restarts_total an event can make.
const (
	restartRedeliver = "redeliver"
	restartLost      = "lost"
	restartRepair    = "repair"
)

// restartReasonsOf is the restart reasons event can make (COUNTERS.md, "Consumer restart
// reasons"): a delete of a session's consumer by a maker, after which the session registers again,
// makes lost or repair; so does a kill, a stop or a start of a listener or a server, which moves or
// recreates consumers; a relay start that recreates a consumer with frames awaiting an
// acknowledgement makes redeliver. pause_relays makes redeliver alone. An event no catalogue names
// can make any reason, so it is never read as making none.
func restartReasonsOf(r EventRecord) []string {
	every := []string{restartLost, restartRepair, restartRedeliver}
	switch r.Name {
	case restartLostEvent, repairAtConfirmEvent, "new_delivery_epoch":
		return []string{restartLost, restartRepair}
	case pauseRelaysEvent, "reconnect_all":
		return []string{restartRedeliver}
	case "kill_delivering_replica", "rolling_restart", "kill_nats_server", "run_end_stop", plantUnrelayedAtBindEvent:
		return every
	case registrationRefusalEvent:
		var cause string
		decodeField(r.Params, "cause", &cause)
		if cause == "not_ready" {
			return every
		}
		return []string{}
	}
	if _, known := RegisteredEventMakers()[r.Name]; known || slices.Contains(sideAEventNames, r.Name) {
		return []string{}
	}
	return every
}

// restartWindows is the window of each restart reason the harness alone makes, lost and repair:
// the phase of the run that holds the reason's maker first, from its start scrape to the next
// phase's, or to the settled scrape for the last phase. Its served values are the reason's sum
// over the listeners at both ends; its restarts made are its maker's restarts whose CREATED
// advisory lies in it; its contaminants are its other events that can make its reason.
func restartWindows(phases []RunPhase, ev *CountersEvidence) ([]RestartWindow, []restartWindowRecord) {
	var windows []RestartWindow
	records := []restartWindowRecord{}
	for _, reason := range []string{restartLost, restartRepair} {
		maker := restartWindowMakers[reason]
		i := slices.IndexFunc(phases, func(p RunPhase) bool {
			return slices.ContainsFunc(p.Events, func(e PhaseEvent) bool { return e.Event == maker })
		})
		if i < 0 {
			continue
		}
		phase := phases[i].Name
		w := RestartWindow{Reason: reason, Contaminants: []string{}}
		rec := restartWindowRecord{Reason: reason, Phase: phase, Events: []restartWindowEvent{}, Contaminants: []string{}}
		start := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == phase })
		var to *time.Time
		var end []ProgramMetrics
		switch {
		case i+1 < len(phases):
			if next := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == phases[i+1].Name }); next >= 0 {
				to, end = new(ev.Phases[next].At), ev.Phases[next].Metrics
				if ev.Phases[next].Error != "" {
					end = nil
				}
			}
		case ev.Final != nil:
			to, end = new(ev.Settle.Cut.Scrape.StartedAt), ev.Final
		}
		if start >= 0 {
			w.From, rec.From = ev.Phases[start].At, ev.Phases[start].At
			if ev.Phases[start].Error == "" {
				w.ServedFrom = restartServed(ev.Phases[start].Metrics, reason)
			}
		}
		if to != nil {
			w.To, rec.To = *to, to
			w.ServedTo = restartServed(end, reason)
		}
		for _, r := range ev.Records.Events {
			if !inWindow(r, phase, w.From, w.To) {
				continue
			}
			reasons := restartReasonsOf(r)
			rec.Events = append(rec.Events, restartWindowEvent{Event: r.Name, StartedAt: r.StartedAt, Reasons: reasons})
			switch {
			case r.Name == maker:
				w.Made += madeRestarts(r, w.From, w.To)
			case slices.Contains(reasons, reason) && !slices.Contains(w.Contaminants, r.Name):
				w.Contaminants = append(w.Contaminants, r.Name)
			}
		}
		if start < 0 || to == nil {
			w.ServedFrom, w.ServedTo = nil, nil
		}
		rec.Made, rec.ServedFrom, rec.ServedTo, rec.Contaminants = w.Made, w.ServedFrom, w.ServedTo, w.Contaminants
		windows, records = append(windows, w), append(records, rec)
	}
	return windows, records
}

// inWindow is whether event record r belongs to the window of phase from from to to: the record
// names the phase, or, naming none, began inside the window.
func inWindow(r EventRecord, phase string, from, to time.Time) bool {
	if r.Phase != nil {
		return *r.Phase == phase
	}
	return !from.IsZero() && !r.StartedAt.Before(from) && (to.IsZero() || r.StartedAt.Before(to))
}

// madeRestarts is the restarts restart_lost's or repair_at_confirm's record r made in the window:
// each restart or repair whose consumer's CREATED advisory it recorded, timed inside the window.
func madeRestarts(r EventRecord, from, to time.Time) int {
	var restarts []struct {
		ConsumerCreated *ConsumerAdvisory `json:"consumer_created"`
	}
	decodeField(r.Fields, "restarts", &restarts)
	var repairs []struct {
		ConsumerCreated *ConsumerAdvisory `json:"consumer_created"`
	}
	decodeField(r.Fields, "repairs", &repairs)
	made := 0
	for _, c := range append(restarts, repairs...) {
		if c.ConsumerCreated == nil {
			continue
		}
		at := c.ConsumerCreated.Timestamp
		if !at.Before(from) && (to.IsZero() || !at.After(to)) {
			made++
		}
	}
	return made
}

// restartServed is reason's restarts summed over the listeners of one scrape, nil where a
// listener's scrape failed or does not read. A listener that serves no sample of the reason has
// counted none in its life: the counter's labelled series is served from its first restart.
func restartServed(scrape []ProgramMetrics, reason string) *float64 {
	if scrape == nil {
		return nil
	}
	sum := 0.0
	for _, m := range scrape {
		if m.Program != programListener {
			continue
		}
		if m.Error != "" {
			return nil
		}
		exp, err := parseExposition(m.Body)
		if err != nil {
			return nil
		}
		for _, s := range exp.samples {
			if s.name == restartSeries && s.labels[restartReasonLabel] == reason {
				sum += s.value
			}
		}
	}
	return &sum
}

// lifecycleFeedValues are the lifecycle makers' counts (events_lifecycle.go, feeds), summed by
// series and labels over every record that feeds them. A feed with no count is a series the
// comparator reads from its sessions' transcripts, which the owed-age reader gives.
func lifecycleFeedValues(events []EventRecord) []HarnessValue {
	sums := map[string]*HarnessValue{}
	var order []string
	for _, r := range events {
		var feeds []LifecycleFeed
		decodeField(r.Fields, "feeds", &feeds)
		for _, f := range feeds {
			if f.Value == nil {
				continue
			}
			v := HarnessValue{Program: cmdListener, Series: f.Series, Labels: nonNilMap(f.Labels)}
			k := v.key()
			if sums[k] == nil {
				v.Value = new(0.0)
				sums[k] = &v
				order = append(order, k)
			}
			*sums[k].Value += *f.Value
		}
	}
	out := make([]HarnessValue, 0, len(order))
	for _, k := range order {
		out = append(out, *sums[k])
	}
	return out
}

// cardinalityOf is comparison.cardinality of a run of h-v-traffic that reads the series counts at
// two session cardinalities: the phase whose live_sessions axis is above 1, and the phase before
// it. The low phase's samples are the scrape taken as the high phase started, the high phase's the
// settled scrape; each phase's live sessions and offered values are its script's, as the driver
// offered them, with the requests the observer made itself in the phase (ownRequestsOffered). A
// run that reads no series counts has none, and so has a run whose record gives no offered value,
// since an added series no offered value admits would fail.
func cardinalityOf(run RunFile, ev *CountersEvidence) *Cardinality {
	if !slices.Contains(run.Checks, trafficCheck) {
		return nil
	}
	high := slices.IndexFunc(run.Phases, func(p RunPhase) bool { return p.Axes["live_sessions"] > 1 })
	if high < 1 || ev.Records.gap(inputOffered) != "" {
		return nil
	}
	phaseOf := func(name string) CardinalityRun {
		c := CardinalityRun{Phase: name, Offered: []CardinalityOffered{}}
		if i := slices.IndexFunc(ev.Records.Phases, func(p countersPhase) bool { return p.Name == name }); i >= 0 {
			c.LiveSessions, c.Offered = ev.Records.Phases[i].LiveSessions, nonNilSlice(ev.Records.Phases[i].Offered)
		}
		c.Offered = ownRequestsOffered(c.Offered, name, ev)
		return c
	}
	var lowSamples, highSamples []ServedSample
	if i := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == run.Phases[high].Name }); i >= 0 && ev.Phases[i].Error == "" {
		if samples, err := servedSamples(ev.Phases[i].Metrics, nil, nil); err == nil {
			lowSamples = nonNilSlice(samples)
		}
	}
	if ev.Final != nil {
		highSamples = nonNilSlice(ev.Served)
	}
	c := CardinalityRecord(phaseOf(run.Phases[high-1].Name), lowSamples, phaseOf(run.Phases[high].Name), highSamples)
	return &c
}

// listenerRequestsSeries is the listener's count of the requests /v1 admitted, by the credential
// that admitted each and the route it reached (cmd/listener's newListenerRequests).
const listenerRequestsSeries = "envoy_listener_requests_total"

// ownRequestsOffered is offered, phase's offered values, with the requests the observer itself
// sent a listener in the phase: the registry route its reads of the held sessions' registries
// reached (readHeldRegistries) added to envoy_listener_requests_total's path, where it read one
// from the phase's start scrape to the next phase's, or to the end for the last. Side A's drivers
// offer their own requests alone, so without them the series the reads add would be no offer of
// the harness's. offered itself is left as it is.
func ownRequestsOffered(offered []CardinalityOffered, phase string, ev *CountersEvidence) []CardinalityOffered {
	i := slices.IndexFunc(ev.Phases, func(s CountersPhaseScrape) bool { return s.Phase == phase })
	if i < 0 {
		return offered
	}
	from, to := ev.Phases[i].At, time.Time{}
	if i+1 < len(ev.Phases) {
		to = ev.Phases[i+1].At
	}
	if !slices.ContainsFunc(ev.RegistryReads, func(r RegistryRead) bool {
		return !r.StartedAt.Before(from) && (to.IsZero() || r.StartedAt.Before(to))
	}) {
		return offered
	}
	out := slices.Clone(offered)
	j := slices.IndexFunc(out, func(o CardinalityOffered) bool { return o.Metric == listenerRequestsSeries && o.Label == "path" })
	switch {
	case j < 0:
		return append(out, CardinalityOffered{Metric: listenerRequestsSeries, Label: "path", Values: []string{registryRoute}})
	case !slices.Contains(out[j].Values, registryRoute):
		out[j].Values = append(slices.Clone(out[j].Values), registryRoute)
	}
	return out
}

// The schemas the comparison record validates against, which refer to each other by $id.
//
//go:embed testdata/comparison-v1.schema.json testdata/api-catalogue-v1.schema.json testdata/api-proof-v1.schema.json
var comparisonSchemaFiles embed.FS

var comparisonValidator = sync.OnceValues(func() (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	for _, s := range []struct{ file, id string }{
		{"testdata/comparison-v1.schema.json", "urn:envoyload:comparison-v1"},
		{"testdata/api-catalogue-v1.schema.json", "urn:envoyload:api-catalogue-v1"},
		{"testdata/api-proof-v1.schema.json", "urn:envoyload:api-proof-v1"},
	} {
		data, err := comparisonSchemaFiles.ReadFile(s.file)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if err := compiler.AddResource(s.id, doc); err != nil {
			return nil, err
		}
	}
	return compiler.Compile("urn:envoyload:comparison-v1")
})

// validateComparison is comparison-v1's refusal of ext, nil where it takes it.
func validateComparison(ext ExtensionObject) error {
	schema, err := comparisonValidator()
	if err != nil {
		return fmt.Errorf("comparison-v1 does not compile: %w", err)
	}
	data, err := json.Marshal(ext)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	return schema.Validate(value)
}
