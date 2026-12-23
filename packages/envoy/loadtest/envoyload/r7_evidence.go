package envoyload

// r7_evidence.go is the never-relayed population of h-v-events' plant control (COUNTERS.md, "The
// never-relayed population"), admitted only after the final drain from finalized evidence, never
// from the setup's readiness: every listener generation's whole process_output, each part read
// back with its length and SHA-256 checked, both streams at EOF and flushed with no spool error
// and the child's Wait returned; every raw relay log record of those streams, read line by line,
// never a grep-selected fragment; the exact arm acknowledgement of every earlier process that ran
// when plant_unrelayed_at_bind armed relay-before-first-start; and the old holder's engaged report
// of each planted id before its SIGTERM. Incomplete evidence is incomplete, never read as an
// absence of records; any relay record of a planted id at an earlier process fails the
// population; and the replacement's planted starts must join its holder bind, judged from a
// consumer info answer, with consumers created at or after its start and nothing delivered, at
// least a tenth of the restart's moves. It fills comparison.never_relayed and registers the
// reader of events.unrelayed-population, which judges the section again from its fields. It also
// reads each relay log record with its line (ReadRelayLog), which comparison-v1's records name.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
)

// The stages of a run at which the population is admitted, comparison-v1's admission_stage: the
// setup's readiness, the run before the final drain, and the finalization after it, the only one
// that admits.
const (
	AdmissionSetup     = "setup"
	AdmissionPreDrain  = "pre_drain"
	AdmissionPostDrain = "post_drain"
)

// The states of an engaged entry: an attempt met the gate before the old holder's SIGTERM, or a
// discard marked the hold denied for good.
const (
	engagedState   = "engaged"
	discardedState = "discarded"
)

// RecordLine is where a relay log record is in a listener generation's output, comparison-v1's
// log_line: the generation's instance id, its stream and the byte offset of the record's line in
// the whole stream.
type RecordLine struct {
	InstanceID string `json:"instance_id"`
	Stream     string `json:"stream"`
	Offset     int64  `json:"offset"`
}

// LocatedRecord is a relay log record with its line.
type LocatedRecord struct {
	RelayRecord
	Line RecordLine
}

// ReadRelayLog reads data, one stream of instance's whole output, as ParseListenerLog reads a
// log, and gives each relay log record with the offset of its line's first byte in the stream.
// A line that does not read fails as ParseListenerLog's does, naming its line.
func ReadRelayLog(instance, stream string, data []byte) (ListenerLog, []LocatedRecord, error) {
	var log ListenerLog
	var located []LocatedRecord
	for n, offset := 1, 0; offset < len(data); n++ {
		line, _, _ := bytes.Cut(data[offset:], []byte{'\n'})
		before := len(log.Records)
		if err := log.take(line); err != nil {
			return ListenerLog{}, nil, fmt.Errorf("%s's %s, line %d: %w", instance, stream, n, err)
		}
		if len(log.Records) > before {
			located = append(located, LocatedRecord{RelayRecord: log.Records[before], Line: RecordLine{InstanceID: instance, Stream: stream, Offset: int64(offset)}})
		}
		offset += len(line) + 1
	}
	return log, located, nil
}

// NeverRelayed is comparison-v1's never_relayed: the planted ids, each arm acknowledgement, the
// old holder's engaged reports, each earlier listener generation's spool, the stage the admission
// ran at, the admitted count (nil where none was admitted), the restart's moves, each relay record
// of a planted id at an earlier process, the verdict (incomplete where only evidence is missing)
// and each failure.
type NeverRelayed struct {
	PlantedIDs     []string              `json:"planted_ids"`
	Arm            []NeverRelayedArm     `json:"arm"`
	Engaged        []NeverRelayedEngaged `json:"engaged"`
	Spool          []NeverRelayedSpool   `json:"spool"`
	AdmissionStage string                `json:"admission_stage"`
	Count          *int                  `json:"count"`
	RestartMoves   int                   `json:"restart_moves"`
	EarlierRecords []NeverRelayedRecord  `json:"earlier_records"`
	Verdict        RowVerdict            `json:"verdict"`
	Failures       []string              `json:"failures"`
}

// NeverRelayedArm is one earlier process's acknowledgement of the arm: its instance and process
// id, the ids it holds and their count, and when the harness had the answer.
type NeverRelayedArm struct {
	InstanceID     string    `json:"instance_id"`
	ProcessID      *string   `json:"process_id"`
	ArmedIDs       []string  `json:"armed_ids"`
	Count          int       `json:"count"`
	AcknowledgedAt time.Time `json:"acknowledged_at"`
}

// NeverRelayedEngaged is one planted id in the old holder's report before its SIGTERM.
type NeverRelayedEngaged struct {
	InstanceID     string     `json:"instance_id"`
	SessionID      string     `json:"session_id"`
	State          string     `json:"state"`
	FirstAttemptAt *time.Time `json:"first_attempt_at"`
}

// NeverRelayedSpool is one earlier listener generation's finalized output: whether it is
// complete, its parts, whether each part's bytes hash as recorded, the child's Wait, each
// stream's EOF, the flush, the relay log setting at its launch, and its positive witnesses, a
// bind record and a relay record of a session that was not planted.
type NeverRelayedSpool struct {
	InstanceID    string `json:"instance_id"`
	Complete      bool   `json:"complete"`
	Parts         int    `json:"parts"`
	HashesMatch   bool   `json:"hashes_match"`
	Wait          bool   `json:"wait"`
	EOFStdout     bool   `json:"eof_stdout"`
	EOFStderr     bool   `json:"eof_stderr"`
	Flushed       bool   `json:"flushed"`
	RelayLogOn    bool   `json:"relay_log_on"`
	PositiveBind  bool   `json:"positive_bind"`
	PositiveRelay bool   `json:"positive_relay"`
}

// demonstrated is whether the spool is complete evidence of its process's every relay record.
func (s NeverRelayedSpool) demonstrated() bool {
	return s.Complete && s.HashesMatch && s.Wait && s.EOFStdout && s.EOFStderr && s.Flushed && s.RelayLogOn && s.PositiveBind && s.PositiveRelay
}

// NeverRelayedRecord is a relay record of a planted id that an earlier process wrote.
type NeverRelayedRecord struct {
	InstanceID string     `json:"instance_id"`
	SessionID  string     `json:"session_id"`
	Event      string     `json:"event"`
	Line       RecordLine `json:"line"`
}

// ListenerGeneration is one listener generation of the run's spawn and exit inventory: its
// instance, whether its relay log setting was on at its launch, and whether it ran when
// plant_unrelayed_at_bind armed relay-before-first-start, so that its acknowledgement is owed.
type ListenerGeneration struct {
	Instance  string
	RelayLog  bool
	LiveAtArm bool
}

// ArmAcknowledgement is one answer to plant_unrelayed_at_bind's arm and when the harness had it.
type ArmAcknowledgement struct {
	Ack listenertest.StartHoldAck
	At  time.Time
}

// NeverRelayedEvidence is what the admission reads: Stage, the stage it runs at; Planted,
// OldHolder and Replacement, from plant_unrelayed_at_bind's record, with its Arms and the old
// holder's report Engaged, read before its SIGTERM; Listeners, the run's spawn and exit inventory
// of listener generations; Outputs, every child's finalized process_output, whose parts Reader
// reads; and RestartMoves, the restart's moves.
type NeverRelayedEvidence struct {
	Stage        string
	Planted      []string
	OldHolder    string
	Replacement  string
	Arms         []ArmAcknowledgement
	Engaged      *listenertest.StartHoldReport
	Listeners    []ListenerGeneration
	Outputs      []ProcessOutput
	Reader       ObjectReader
	RestartMoves int
}

// AdmitNeverRelayed is the population's admission. Only at the post-drain stage, from every
// listener generation's finalized and complete output, may it admit a count; any failure or
// missing evidence admits none and lists why.
func AdmitNeverRelayed(ctx context.Context, ev NeverRelayedEvidence) NeverRelayed {
	nr := NeverRelayed{PlantedIDs: nonNilSlice(slices.Clone(ev.Planted)), Arm: []NeverRelayedArm{}, Engaged: []NeverRelayedEngaged{}, Spool: []NeverRelayedSpool{},
		AdmissionStage: ev.Stage, RestartMoves: ev.RestartMoves, EarlierRecords: []NeverRelayedRecord{}}
	var fails, gaps issueList
	if ev.Stage != AdmissionPostDrain {
		fails.addf("the admission ran at the %q stage: the population is admitted only after the final drain, from finalized evidence", ev.Stage)
	}
	planted := map[string]bool{}
	for _, id := range ev.Planted {
		planted[id] = true
	}
	if len(planted) == 0 || len(planted) != len(ev.Planted) {
		fails.addf("the plant names %d planted ids, %d of them distinct: it needs at least one, each once", len(ev.Planted), len(planted))
	}
	sorted := slices.Sorted(maps.Keys(planted))

	outputs := map[string]ProcessOutput{}
	for _, out := range ev.Outputs {
		if out.Program == programListener {
			outputs[out.InstanceID] = out
		}
	}
	inventory := map[string]ListenerGeneration{}
	for _, g := range ev.Listeners {
		inventory[g.Instance] = g
	}
	for _, instance := range slices.Sorted(maps.Keys(outputs)) {
		if _, ok := inventory[instance]; !ok {
			fails.addf("the listener generation %s ran with no place in the run's spawn and exit inventory", instance)
		}
	}
	if _, ok := inventory[ev.Replacement]; !ok {
		fails.addf("the replacement %q is no listener generation of the inventory", ev.Replacement)
	}
	if _, ok := inventory[ev.OldHolder]; !ok || ev.OldHolder == ev.Replacement {
		fails.addf("the old holder %q is no earlier listener generation of the inventory", ev.OldHolder)
	}

	processOf := map[string]string{}
	var replacement []LocatedRecord
	replacementGap := false
	for _, g := range ev.Listeners {
		out, ok := outputs[g.Instance]
		if !ok {
			gaps.addf("%s has no process output", g.Instance)
			if g.Instance != ev.Replacement {
				nr.Spool = append(nr.Spool, NeverRelayedSpool{InstanceID: g.Instance, RelayLogOn: g.RelayLog})
			}
			replacementGap = replacementGap || g.Instance == ev.Replacement
			continue
		}
		spool, streams, problems := readSpool(ctx, out, ev.Reader)
		spool.RelayLogOn = g.RelayLog
		for _, p := range problems {
			gaps.addf("%s: %s", g.Instance, p)
		}
		if !g.RelayLog {
			gaps.addf("%s ran with the relay log setting off", g.Instance)
		}
		var records []LocatedRecord
		for _, stream := range []string{"stdout", "stderr"} {
			log, located, err := ReadRelayLog(g.Instance, stream, streams[stream])
			if err != nil {
				gaps.addf("%v", err)
				spool.Complete = false
			}
			if log.ProcessID != "" {
				if held, ok := processOf[g.Instance]; ok && held != log.ProcessID {
					gaps.addf("%s's streams name two processes, %s and %s", g.Instance, held, log.ProcessID)
				}
				processOf[g.Instance] = log.ProcessID
			}
			records = append(records, located...)
		}
		if g.Instance == ev.Replacement {
			replacement, replacementGap = records, !spool.Complete || !g.RelayLog
			continue
		}
		for _, r := range records {
			switch {
			case r.Event == relayEventBind:
				spool.PositiveBind = true
			case planted[r.SessionID]:
				nr.EarlierRecords = append(nr.EarlierRecords, NeverRelayedRecord{InstanceID: g.Instance, SessionID: r.SessionID, Event: r.Event, Line: r.Line})
			default:
				spool.PositiveRelay = true
			}
		}
		if !spool.PositiveBind || !spool.PositiveRelay {
			gaps.addf("%s's relay log holds no bind record, or no relay record of an ordinary session, so it demonstrates no record stream", g.Instance)
		}
		nr.Spool = append(nr.Spool, spool)
	}
	for _, r := range nr.EarlierRecords {
		fails.addf("the earlier process %s wrote a %s record of the planted id %s", r.InstanceID, r.Event, r.SessionID)
	}

	acks := map[string]listenertest.StartHoldAck{}
	for _, a := range ev.Arms {
		nr.Arm = append(nr.Arm, NeverRelayedArm{InstanceID: a.Ack.Instance, ProcessID: optionalProcess(a.Ack.ProcessID), ArmedIDs: nonNilSlice(slices.Clone(a.Ack.SessionIDs)),
			Count: a.Ack.Count, AcknowledgedAt: a.At})
		acks[a.Ack.Instance] = a.Ack
	}
	for _, g := range ev.Listeners {
		ack, armed := acks[g.Instance]
		switch {
		case g.Instance == ev.Replacement:
			if armed {
				fails.addf("the replacement %s was armed", g.Instance)
			}
		case !g.LiveAtArm:
		case !armed:
			fails.addf("the earlier process %s, live at the arm, has no arm acknowledgement", g.Instance)
		case ack.Gate != listenertest.GateRelayBeforeFirstStart || ack.ProcessID == "":
			fails.addf("%s's arm acknowledgement names the gate %q and the process %q, not %s and a process", g.Instance, ack.Gate, ack.ProcessID, listenertest.GateRelayBeforeFirstStart)
		case ack.Count != len(sorted) || !slices.Equal(ack.SessionIDs, sorted):
			fails.addf("%s acknowledged %d holds %v, not the planted set %v", g.Instance, ack.Count, ack.SessionIDs, sorted)
		case processOf[g.Instance] == "":
			gaps.addf("%s's log names no process to match its arm acknowledgement's process %s", g.Instance, ack.ProcessID)
		case ack.ProcessID != processOf[g.Instance]:
			fails.addf("%s's arm acknowledgement names the process %s, not its log's process %s", g.Instance, ack.ProcessID, processOf[g.Instance])
		}
	}

	switch r := ev.Engaged; {
	case r == nil:
		fails.addf("no engaged report of the old holder %s before its SIGTERM", ev.OldHolder)
	case r.Instance != ev.OldHolder || r.ProcessID == "":
		fails.addf("the engaged report is %s's of process %q, not the old holder %s's", r.Instance, r.ProcessID, ev.OldHolder)
	default:
		switch held := processOf[ev.OldHolder]; {
		case held == "":
			gaps.addf("the old holder %s's log names no process to match its engaged report's process %s", ev.OldHolder, r.ProcessID)
		case r.ProcessID != held:
			fails.addf("the engaged report names the process %s, not the old holder %s's process %s", r.ProcessID, ev.OldHolder, held)
		}
		for _, hold := range r.Holds {
			if !hold.Engaged && !hold.Discarded {
				continue
			}
			state := engagedState
			if hold.Discarded {
				state = discardedState
			}
			nr.Engaged = append(nr.Engaged, NeverRelayedEngaged{InstanceID: r.Instance, SessionID: hold.SessionID, State: state, FirstAttemptAt: hold.FirstAttempt})
		}
	}
	for _, id := range sorted {
		if !slices.ContainsFunc(nr.Engaged, func(e NeverRelayedEngaged) bool { return e.SessionID == id && e.State == engagedState }) {
			fails.addf("the old holder %s has no engaged report of the planted id %s", ev.OldHolder, id)
		}
	}

	count, problems := replacementStarts(replacement, planted)
	judged := fails.addf
	if replacementGap {
		judged = gaps.addf
	}
	for _, p := range problems {
		judged("the replacement %s: %s", ev.Replacement, p)
	}
	if count == 0 || count*10 < ev.RestartMoves {
		judged("the replacement's %d never-relayed starts are none, or below a tenth of the restart's %d moves", count, ev.RestartMoves)
	}
	nr.Failures = nonNilSlice(append(slices.Clone(gaps), fails...))
	switch {
	case len(fails) > 0:
		nr.Verdict = RowFail
	case len(gaps) > 0:
		nr.Verdict = RowIncomplete
	default:
		nr.Verdict, nr.Count = RowPass, new(count)
	}
	return nr
}

// readSpool checks out, one generation's finalized output: both streams, each stream's parts
// numbered from 0 and contiguous from offset 0 up to its bytes, each part read back through
// reader at the length and SHA-256 its manifest names, each stream at EOF and flushed with no
// error, and the child's Wait returned. It gives the spool's record, each stream's bytes and each
// problem.
func readSpool(ctx context.Context, out ProcessOutput, reader ObjectReader) (NeverRelayedSpool, map[string][]byte, []string) {
	spool := NeverRelayedSpool{InstanceID: out.InstanceID, HashesMatch: true, Wait: out.WaitResult != nil, Flushed: true}
	streams := map[string][]byte{}
	var problems issueList
	if !spool.Wait {
		problems.addf("the child's Wait has not returned")
	}
	for _, name := range []string{"stdout", "stderr"} {
		i := slices.IndexFunc(out.Streams, func(s OutputStream) bool { return s.Stream == name })
		if i < 0 {
			problems.addf("its %s was not captured", name)
			spool.Flushed = false
			continue
		}
		st := out.Streams[i]
		if name == "stdout" {
			spool.EOFStdout = st.EOF
		} else {
			spool.EOFStderr = st.EOF
		}
		if !st.EOF {
			problems.addf("its %s never reached EOF", name)
		}
		if !st.Flushed {
			spool.Flushed = false
			problems.addf("its %s's spool was not flushed", name)
		}
		for _, e := range st.Errors {
			problems.addf("its %s's spool failed to %s: %s", name, e.Op, e.Detail)
		}
		var data []byte
		var at int64
		for n, part := range st.Parts {
			spool.Parts++
			if part.Index != n || part.Offset != at {
				problems.addf("its %s's part %d is numbered %d at byte %d, not at byte %d", name, n, part.Index, part.Offset, at)
			}
			at = part.Offset + part.Length
			if reader == nil {
				problems.addf("no reader of its %s's parts", name)
				break
			}
			got, err := reader.ReadObject(ctx, part.Object, part.ObjectGeneration)
			if err != nil {
				problems.addf("its %s's part %d does not read: %v", name, n, err)
				continue
			}
			sum := sha256.Sum256(got)
			if int64(len(got)) != part.Length || hex.EncodeToString(sum[:]) != part.SHA256 {
				spool.HashesMatch = false
				problems.addf("its %s's part %d holds %d bytes of SHA-256 %x, not the %d of %s its manifest names", name, n, len(got), sum, part.Length, part.SHA256)
			}
			data = append(data, got...)
		}
		if at != st.Bytes {
			problems.addf("its %s's parts end at byte %d of its %d", name, at, st.Bytes)
		}
		streams[name] = data
	}
	spool.Complete = len(problems) == 0
	return spool, streams, problems
}

// replacementStarts is the count of planted ids whose relay start at the replacement joins its
// holder bind by bind_id, that bind judged from the durable's consumer info answer, with the
// consumer created at or after the process's start and nothing delivered, and each way the
// replacement's records break that.
func replacementStarts(records []LocatedRecord, planted map[string]bool) (int, []string) {
	var problems issueList
	binds := map[string]RelayRecord{}
	for _, r := range records {
		if r.Event == relayEventBind {
			binds[r.BindID] = r.RelayRecord
		}
	}
	seen := map[string]bool{}
	for _, r := range records {
		if r.Event != relayEventStart || !planted[r.SessionID] {
			continue
		}
		bind, ok := binds[r.BindID]
		switch {
		case r.BindID == "" || !ok:
			problems.addf("the planted %s's relay start joins no bind of the replacement by its bind id %q", r.SessionID, r.BindID)
		case bind.Branch != bindHolder || bind.ReadAtSource != readAtConsumerInfo:
			problems.addf("the planted %s's relay start joins the bind %s of branch %q judged from %q, not a holder bind judged from a consumer info answer",
				r.SessionID, bind.BindID, bind.Branch, bind.ReadAtSource)
		case r.ConsumerCreated == nil || bind.ProcessStart == nil || r.ConsumerCreated.Before(*bind.ProcessStart):
			problems.addf("the planted %s's consumer was created before the replacement's start", r.SessionID)
		case r.ConsumerDelivered == nil || *r.ConsumerDelivered != 0:
			problems.addf("the planted %s's consumer had delivered a message at its relay start", r.SessionID)
		default:
			seen[r.SessionID] = true
		}
	}
	return len(seen), problems
}

// optionalProcess is a process id as comparison-v1 holds one, nil for none.
func optionalProcess(id string) *string {
	if id == "" {
		return nil
	}
	return new(id)
}

func init() {
	RegisterCountersClauseReader("events.unrelayed-population", readNeverRelayed)
}

// readNeverRelayed reads events.unrelayed-population from comparison.never_relayed, judged again
// from its fields: the admission ran after the final drain; the plant names its ids; every arm
// acknowledgement holds exactly those ids with its process; each planted id has an engaged
// report; no earlier process wrote a record of a planted id; no failure is listed; and the count
// is at least one and a tenth of the restart's moves. A spool that is not complete evidence, with
// its relay log on and both positive witnesses, leaves the clause incomplete, never passed; a
// record with no section is incomplete.
func readNeverRelayed(rec *ComparisonRecord) ClauseVerdict {
	const clause = "events.unrelayed-population"
	if !presentJSON(rec.NeverRelayed) {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the record holds no never-relayed population: r7_evidence.go admits it into comparison.never_relayed after the final drain"}
	}
	var nr NeverRelayed
	if err := json.Unmarshal(rec.NeverRelayed, &nr); err != nil {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: fmt.Sprintf("comparison.never_relayed does not read: %v", err)}
	}
	var fails, gaps issueList
	if nr.AdmissionStage != AdmissionPostDrain {
		fails.addf("the population was admitted at the %q stage, not after the final drain", nr.AdmissionStage)
	}
	sorted := slices.Sorted(slices.Values(nr.PlantedIDs))
	if len(sorted) == 0 {
		fails.addf("the population names no planted id")
	}
	if len(nr.Arm) == 0 {
		fails.addf("the population holds no arm acknowledgement")
	}
	for _, a := range nr.Arm {
		if a.ProcessID == nil || a.Count != len(sorted) || !slices.Equal(slices.Sorted(slices.Values(a.ArmedIDs)), sorted) {
			fails.addf("%s's arm acknowledgement holds %d ids %v of the process %q, not the planted set", a.InstanceID, a.Count, a.ArmedIDs, deref(a.ProcessID))
		}
	}
	if len(nr.Engaged) == 0 {
		fails.addf("the population holds no engaged report")
	}
	for _, id := range sorted {
		if !slices.ContainsFunc(nr.Engaged, func(e NeverRelayedEngaged) bool { return e.SessionID == id && e.State == engagedState }) {
			fails.addf("the planted id %s has no engaged report", id)
		}
	}
	if len(nr.Spool) == 0 {
		gaps.addf("the population holds no earlier process's output")
	}
	for _, s := range nr.Spool {
		if !s.demonstrated() {
			gaps.addf("%s's output is not a complete relay log with both positive witnesses: %+v", s.InstanceID, s)
		}
	}
	for _, r := range nr.EarlierRecords {
		fails.addf("the earlier process %s wrote a %s record of the planted id %s", r.InstanceID, r.Event, r.SessionID)
	}
	if nr.Verdict == RowIncomplete {
		gaps = append(gaps, nr.Failures...)
	} else {
		fails = append(fails, nr.Failures...)
	}
	switch {
	case nr.Count != nil && (*nr.Count < 1 || *nr.Count*10 < nr.RestartMoves):
		fails.addf("the admitted count %d is below one, or below a tenth of the restart's %d moves", *nr.Count, nr.RestartMoves)
	case nr.Count == nil && len(fails) == 0 && len(gaps) == 0:
		fails.addf("no population was admitted")
	}
	switch {
	case len(fails) > 0:
		return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: joinIssues(fails)}
	case len(gaps) > 0:
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: joinIssues(gaps)}
	}
	return ClauseVerdict{ID: clause, Status: ClausePass, Detail: fmt.Sprintf("%d never-relayed sessions admitted after the final drain from %d complete earlier outputs, against %d restart moves",
		*nr.Count, len(nr.Spool), nr.RestartMoves)}
}
