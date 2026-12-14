package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// rcT0 is the start of each fake run the receipt tests write.
var rcT0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// rcAt is s seconds after rcT0.
func rcAt(s float64) time.Time { return rcT0.Add(time.Duration(s * float64(time.Second))) }

// rcProcessID is a process id of 32 hexadecimal digits made of c.
func rcProcessID(c byte) string { return strings.Repeat(string(c), 32) }

// rcProcesses are the listener processes of each fake run: two machines, the second with a
// replacement process, and a third machine.
var rcProcesses = []RelayProcess{
	{InstanceID: "m0a", MachineID: "machine-0", ProcessID: rcProcessID('0')},
	{InstanceID: "m1a", MachineID: "machine-1", ProcessID: rcProcessID('1')},
	{InstanceID: "m1b", MachineID: "machine-1", ProcessID: rcProcessID('2')},
	{InstanceID: "m2a", MachineID: "machine-2", ProcessID: rcProcessID('3')},
}

// rcReplyInbox is the reply inbox a fake listener process's session-consumer connection
// subscribes: a plain inbox outside its inbox prefix, as cmd/listener's sessionReplyInbox makes it.
func rcReplyInbox(instance string) string { return "_INBOX.R" + strings.ToUpper(instance) }

// rcWorld writes one fake run's evidence for the receipt comparison.
type rcWorld struct {
	t      *testing.T
	in     ReceiptsInput
	tokens int
	cseq   map[string]uint64
}

// newRCWorld is a run of check with the four fake listener processes, each process's reply inbox
// subscribed by its own connection in one /connz read, binding.go's verdicts naming no move, and
// two stream readings, one long before and one long after every record, that bracket any reading.
func newRCWorld(t *testing.T, check string) *rcWorld {
	t.Helper()
	var generations []ProgramLifetime
	read := ConnzRead{ServerID: "NSERVER0", Now: rcT0}
	for i, p := range rcProcesses {
		generations = append(generations, ProgramLifetime{ProgramGeneration: ProgramGeneration{Program: ProgramListener, Generation: i},
			MachineID: p.MachineID, InstanceID: p.InstanceID, NATSUser: "listener-" + p.InstanceID, InboxPrefixes: []string{"_INBOX." + p.InstanceID}})
		read.Connections = append(read.Connections, ConnzConnection{CID: uint64(10 + i), Name: "envoy-session-consumers", AuthorizedUser: "listener-" + p.InstanceID,
			Subscriptions: []string{rcReplyInbox(p.InstanceID) + ".>", "_INBOX." + p.InstanceID + ".x.*"}})
	}
	lifetimes, err := NewProgramLifetimes(generations, nil)
	if err != nil {
		t.Fatal(err)
	}
	wide := StreamReadings{
		{StartedAt: rcAt(-10), CompletedAt: new(rcAt(-9.9)), LastSeq: new(uint64(0)), Purpose: StreamReadPeriodic},
		{StartedAt: rcAt(2000), CompletedAt: new(rcAt(2000.1)), LastSeq: new(uint64(1 << 20)), Purpose: StreamReadPeriodic},
	}
	return &rcWorld{t: t, cseq: map[string]uint64{}, in: ReceiptsInput{
		Checks: []string{check}, Processes: slices.Clone(rcProcesses), Lifetimes: lifetimes, Connz: []ConnzRead{read},
		BindingMoveRelays: map[string]bool{}, FinalScrapeAt: rcAt(1000), Readings: wide, Lines: map[string]RecordLine{},
	}}
}

func rcProcess(instance string) RelayProcess {
	i := slices.IndexFunc(rcProcesses, func(p RelayProcess) bool { return p.InstanceID == instance })
	return rcProcesses[i]
}

// record adds a relay log record of event at instance, with a line of its own in the instance's
// stderr.
func (w *rcWorld) record(at float64, instance, event, session, relay string, change func(*RelayRecord)) {
	p := rcProcess(instance)
	r := RelayRecord{At: rcAt(at), Event: event, MachineID: p.MachineID, Instance: instance, ProcessID: p.ProcessID, SessionID: session, RelayID: relay, RunID: relay + "-run"}
	if change != nil {
		change(&r)
	}
	w.in.Records = append(w.in.Records, r)
	w.in.Lines[recordIdentity(r)] = RecordLine{InstanceID: instance, Stream: "stderr", Offset: int64(len(w.in.Lines)) * 512}
}

// headRecordLines is each relay log record of the head capture's listeners instances, by its
// identity, with its line in the listener's captured output.
func headRecordLines(t *testing.T, instances ...string) map[string]RecordLine {
	t.Helper()
	lines := map[string]RecordLine{}
	for _, instance := range instances {
		for _, stream := range []string{"stdout", "stderr"} {
			_, located, err := ReadRelayLog(instance, stream, capturedFixture(t, headCapture+"/processes/"+instance+"/"+stream))
			if err != nil {
				t.Fatal(err)
			}
			_, of := RecordLines(located)
			maps.Copy(lines, of)
		}
	}
	return lines
}

func (w *rcWorld) start(at float64, instance, session, relay string, lastSeq uint64, kind string) {
	w.record(at, instance, relayEventStart, session, relay, func(r *RelayRecord) { r.Cause, r.LastSeq, r.MoveKind = "registration", lastSeq, kind })
}

func (w *rcWorld) recreated(at float64, instance, session, relay string, lastSeq uint64) {
	w.record(at, instance, relayEventConsumerRecreated, session, relay, func(r *RelayRecord) { r.LastSeq, r.Boundary = lastSeq, lastSeq })
}

func (w *rcWorld) forget(at float64, instance, session, relay string, seqs ...uint64) {
	w.record(at, instance, relayEventForget, session, relay, func(r *RelayRecord) { r.Cause, r.StreamSeqs = "pause", seqs })
}

func (w *rcWorld) replaced(at float64, instance, session, relay string) {
	w.record(at, instance, relayEventRunReplaced, session, relay, func(r *RelayRecord) { r.Cause, r.RunID = "new_epoch", relay+"-run2" })
}

func (w *rcWorld) end(at float64, instance, session, relay string, open int) {
	w.record(at, instance, relayEventEnd, session, relay, func(r *RelayRecord) { r.Cause, r.OpenReceipts = "session_gone", open })
}

// frame adds a frame of the message at seq that session took from instance, and answers its
// reply subject.
func (w *rcWorld) frame(at float64, instance, session string, seq uint64) string {
	w.tokens++
	subject := fmt.Sprintf("%s.%s.T%03d", rcReplyInbox(instance), session, w.tokens)
	w.in.Frames = append(w.in.Frames, ReceiptFrame{SessionID: session, ReplySubject: subject, StreamSeq: seq, At: rcAt(at)})
	return subject
}

// reply adds session's reply word on subject, a frame of the message at seq.
func (w *rcWorld) reply(at float64, session, subject string, seq uint64, word string) {
	w.in.Replies = append(w.in.Replies, ReceiptReply{SessionID: session, ReplySubject: subject, StreamSeq: seq, Word: word, At: rcAt(at)})
}

// answered adds a frame and its one reply word, a moment after it.
func (w *rcWorld) answered(at float64, instance, session string, seq uint64, word string) string {
	subject := w.frame(at, instance, session, seq)
	w.reply(at+0.001, session, subject, seq, word)
	return subject
}

// ack adds the delivery of the message at seq that instance pulled for session at pulled, and the
// acknowledgement of kind the tap took on it at at.
func (w *rcWorld) ack(pulled, at float64, instance, session string, seq uint64, kind AckKind) {
	consumer := sessionConsumerNamePrefix + session
	w.cseq[consumer]++
	subject := fmt.Sprintf("%s%s.%s.1.%d.%d.%d.0", ackSubjectPrefix, bus.Stream, consumer, seq, w.cseq[consumer], rcT0.UnixNano())
	parsed, err := ParseAckSubject(subject)
	if err != nil {
		w.t.Fatal(err)
	}
	listener, _, ok := w.in.Lifetimes.ByReply("_INBOX." + instance + ".x")
	if !ok {
		w.t.Fatalf("no generation of %s", instance)
	}
	w.in.Deliveries = append(w.in.Deliveries, PulledDelivery{Reply: ReplyObservation{Source: liveReplySource, Via: "_INBOX." + instance, Taken: rcAt(pulled),
		Subject: "notifications.agent." + session, Reply: subject}, Listener: listener, Generations: []int{1}, AckSubject: parsed})
	w.in.Acks = append(w.in.Acks, ReceiptAck{SessionAck: SessionAck{SessionID: session, AckObservation: AckObservation{Source: liveAckSource, Subject: subject, Kind: kind, AckSubject: parsed}}, At: rcAt(at)})
}

func (w *rcWorld) build() ReceiptsComparison {
	w.t.Helper()
	return BuildReceipts(w.in)
}

func (w *rcWorld) rec() *ReceiptsRecord {
	w.t.Helper()
	c := w.build()
	if c.Record == nil {
		w.t.Fatal("the comparison has no receipts record")
	}
	return c.Record
}

// rcClass is each first receipt of rec by relay and sequence: its class.
func rcClasses(rec *ReceiptsRecord) map[string]string {
	out := map[string]string{}
	for _, r := range rec.Receipts {
		out[fmt.Sprintf("%s/%d", r.RelayID, r.StreamSeq)] = r.Class
	}
	return out
}

// rcHarness is c's harness value of series with labels, and whether c gives one.
func rcHarness(c ReceiptsComparison, series string, labels map[string]string) (HarnessValue, bool) {
	key := rowKey(cmdListener, "", series, labels, "")
	for _, h := range c.Harness {
		if h.key() == key {
			return h, true
		}
	}
	return HarnessValue{}, false
}

var (
	rcReceived = map[string]string{"outcome": "received"}
	rcMachine  = map[string]string{"kind": "machine"}
)

const (
	rcOutcomes = "envoy_session_delivery_outcomes_total"
	rcHandover = "envoy_session_delivery_handover_receipts_total"
	rcOpenEnd  = "envoy_session_delivery_open_receipts_total"
	rcOpenNow  = "envoy_session_delivery_open_receipts"
	rcMoves    = "envoy_session_relay_moves_total"
	rcReplies  = "envoy_relay_replies_total"
)

// rcValue is the value of c's harness value of series with labels, or fails.
func rcValue(t *testing.T, c ReceiptsComparison, series string, labels map[string]string) float64 {
	t.Helper()
	h, ok := rcHarness(c, series, labels)
	if !ok || h.Value == nil {
		t.Fatalf("no harness value of %s: %+v", seriesName(series, labels), h)
	}
	return *h.Value
}

// rcVerdicts judges check from a comparison whose series rows compare served, by series name, each
// harness value c gives (the harness's own value where served names none), and whose receipts
// section is c's.
func rcVerdicts(t *testing.T, check string, c ReceiptsComparison, served map[string]float64) map[string]ClauseVerdict {
	t.Helper()
	var samples []ServedSample
	for _, h := range c.Harness {
		v, ok := served[seriesName(h.Series, h.Labels)]
		switch {
		case ok:
		case h.Value != nil:
			v = *h.Value
		case h.Lower != nil:
			v = *h.Lower
		}
		samples = append(samples, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: h.Series, Labels: h.Labels, Type: seriesType(h.Series), Value: v, Baseline: f64(0)})
	}
	rows, err := CompareSeries(samples, nil, c.Harness)
	if err != nil {
		t.Fatal(err)
	}
	section, err := c.Section()
	if err != nil {
		t.Fatal(err)
	}
	return fieldVerdicts(t, check, func(rec *ComparisonRecord) {
		rec.Series, rec.Receipts, rec.NotAvailable = rows, section, nonNilSlice(c.NotAvailable)
	})
}

// seriesType is the type of a receipt series by its inventory row.
func seriesType(series string) string {
	for _, r := range seriesInventory {
		if r.Series == series {
			return r.Type
		}
	}
	return "counter"
}

// TestReceiptsSplitByEachRelaysBoundary holds the state table "Receipts in one relay" (H10, "The
// split"), rows R1 to R18, on records, transcripts and reads the test writes; and a count_at_send
// run, whose delivered above the receipts fails only the clauses its expect_fail names.
func TestReceiptsSplitByEachRelaysBoundary(t *testing.T) {
	t.Parallel()
	const s = "sess-1"
	t.Run("R1 a relay start gives a relay with its boundary", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		rec := w.rec()
		if len(rec.Relays) != 1 || rec.Relays[0].RelayID != "r1" || rec.Relays[0].Boundary == nil || *rec.Relays[0].Boundary != 10 ||
			rec.Relays[0].Process.InstanceID != "m0a" || rec.Relays[0].Process.MachineID != "machine-0" {
			t.Errorf("relays %+v, want r1 at m0a with boundary 10", rec.Relays)
		}
	})
	t.Run("R2 R3 R4 a first receipt at or below the boundary is a hand-over, above it ordinary, and another counts nothing", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 8, "received")
		w.answered(3, "m0a", s, 12, "received")
		w.answered(4, "m0a", s, 12, "done")
		w.answered(5, "m0a", s, 12, "received")
		c := w.build()
		if got := rcClasses(c.Record); len(got) != 2 || got["r1/8"] != "handover" || got["r1/12"] != "ordinary" {
			t.Errorf("first receipts %v, want r1/8 handover and r1/12 ordinary alone", got)
		}
		if rcValue(t, c, rcOutcomes, rcReceived) != 1 || rcValue(t, c, rcHandover, nil) != 1 {
			t.Errorf("delivered %v, hand-over %v; want 1 and 1", rcValue(t, c, rcOutcomes, rcReceived), rcValue(t, c, rcHandover, nil))
		}
	})
	t.Run("R5 a new pass of the same run keeps the relay and its boundary and makes no move", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 11, "done")
		w.answered(9, "m0a", s, 12, "done")
		rec := w.rec()
		if got := rcClasses(rec); len(rec.Relays) != 1 || len(rec.Moves) != 0 || got["r1/11"] != "ordinary" || got["r1/12"] != "ordinary" {
			t.Errorf("relays %d, moves %v, receipts %v", len(rec.Relays), rec.Moves, got)
		}
	})
	t.Run("R6 a recreation above the boundary raises it from its time", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 13, "received")
		w.recreated(3, "m0a", s, "r1", 15)
		w.answered(4, "m0a", s, 14, "received")
		w.answered(5, "m0a", s, 16, "received")
		rec := w.rec()
		if got := rcClasses(rec); got["r1/13"] != "ordinary" || got["r1/14"] != "handover" || got["r1/16"] != "ordinary" || *rec.Relays[0].Boundary != 15 {
			t.Errorf("receipts %v, boundary %d; want 13 ordinary, 14 handover, 16 ordinary, boundary 15", got, *rec.Relays[0].Boundary)
		}
	})
	t.Run("R7 a recreation below the boundary keeps it and is bracketed with its own reading", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(10, "m0a", s, "r1", 10, "none")
		w.recreated(20, "m0a", s, "r1", 7)
		w.answered(21, "m0a", s, 9, "received")
		rec := w.rec()
		i := slices.IndexFunc(rec.Brackets, func(b StreamBracket) bool { return b.Event == relayEventConsumerRecreated })
		if got := rcClasses(rec); got["r1/9"] != "handover" || *rec.Relays[0].Boundary != 10 || i < 0 || rec.Brackets[i].ReportedLastSeq != 7 {
			t.Errorf("receipts %v, boundary %d, brackets %+v; want 9 handover, boundary 10, the recreation bracketed with 7", got, *rec.Relays[0].Boundary, rec.Brackets)
		}
	})
	t.Run("R8 a relay start at another listener is a second relay counting its own receipts, and a move", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 12, "done")
		w.end(3, "m0a", s, "r1", 0)
		w.start(4, "m1a", s, "r2", 20, "machine")
		w.answered(5, "m1a", s, 12, "done")
		w.answered(6, "m1a", s, 22, "done")
		rec := w.rec()
		if got := rcClasses(rec); len(rec.Relays) != 2 || got["r1/12"] != "ordinary" || got["r2/12"] != "handover" || got["r2/22"] != "ordinary" ||
			len(rec.Moves) != 1 || rec.Moves[0].Kind != "machine" || rec.Moves[0].RelayID != "r2" {
			t.Errorf("relays %d, receipts %v, moves %+v", len(rec.Relays), got, rec.Moves)
		}
	})
	t.Run("R9 R10 a reply after a forget is one receipt, and a done to the forgotten frame is listed", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		first := w.frame(2, "m0a", s, 12)
		w.forget(5, "m0a", s, "r1", 12)
		w.reply(6, s, first, 12, "received")
		later := w.frame(7, "m0a", s, 12)
		w.reply(8, s, first, 12, "done")
		w.reply(9, s, later, 12, "done")
		rec := w.rec()
		if got := rcClasses(rec); len(got) != 1 || got["r1/12"] != "ordinary" || rec.Receipts[0].Word != "received" {
			t.Errorf("receipts %+v, want one ordinary received of 12", rec.Receipts)
		}
		if len(rec.DoneAfterForget) != 1 || rec.DoneAfterForget[0].At != rcAt(8) || rec.DoneAfterForget[0].StreamSeq != 12 || rec.DoneAfterForget[0].RelayID != "r1" {
			t.Errorf("done replies to forgotten frames %+v, want the one at 8 s", rec.DoneAfterForget)
		}
	})
	t.Run("R11 a relay start after a relay end at the same listener is a new relay with its own boundary and no move", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.end(2, "m0a", s, "r1", 0)
		w.start(3, "m0a", s, "r2", 30, "none")
		w.answered(4, "m0a", s, 25, "done")
		rec := w.rec()
		if got := rcClasses(rec); len(rec.Relays) != 2 || *rec.Relays[1].Boundary != 30 || got["r2/25"] != "handover" || len(rec.Moves) != 0 {
			t.Errorf("relays %+v, receipts %v, moves %v", rec.Relays, got, rec.Moves)
		}
	})
	t.Run("R12 a receipt whose frame names no reply inbox of the run is unattributed and the comparison incomplete", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 12, "done")
		w.reply(3, s, "_INBOX.NOBODY."+s+".T999", 13, "done")
		c := w.build()
		h, _ := rcHarness(c, rcOutcomes, rcReceived)
		if len(c.Record.Unattributed) != 1 || !strings.Contains(c.Record.Unattributed[0], "_INBOX.NOBODY") || h.Value != nil || h.Reason == "" {
			t.Errorf("unattributed %v, delivered %+v; want the reply named and delivered incomplete", c.Record.Unattributed, h)
		}
		if v := rcVerdicts(t, "h-v-events", c, nil)["events.receipts"]; v.Status != ClauseIncomplete {
			t.Errorf("events.receipts reads %s (%s), want incomplete", v.Status, v.Detail)
		}
	})
	t.Run("R13 a run replacement keeps the relay and its boundary, makes no move and compares no open receipts", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.replaced(2, "m0a", s, "r1")
		w.answered(3, "m0a", s, 9, "done")
		c := w.build()
		rec := c.Record
		if got := rcClasses(rec); len(rec.Relays) != 1 || got["r1/9"] != "handover" || len(rec.Moves) != 0 || len(rec.OpenSets) != 0 || len(rec.RelayProblems) != 0 {
			t.Errorf("relays %d, receipts %v, moves %v, open sets %v, problems %v", len(rec.Relays), got, rec.Moves, rec.OpenSets, rec.RelayProblems)
		}
		if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClausePass {
			t.Errorf("events.records reads %s (%s), want pass", v.Status, v.Detail)
		}
	})
	t.Run("R14 R15 a relay start of a relay id seen before, or a run replacement of another relay's id, fails", func(t *testing.T) {
		t.Parallel()
		again := newRCWorld(t, "h-v-events")
		again.start(1, "m0a", s, "r1", 10, "none")
		again.end(2, "m0a", s, "r1", 0)
		again.start(3, "m0a", s, "r1", 12, "none")
		other := newRCWorld(t, "h-v-events")
		other.start(1, "m0a", s, "r1", 10, "none")
		other.replaced(2, "m0a", s, "r9")
		for name, w := range map[string]*rcWorld{"seen before": again, "another relay's id": other} {
			c := w.build()
			if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClauseFail || len(c.Record.RelayProblems) == 0 {
				t.Errorf("%s: events.records reads %s (%s), problems %v; want fail", name, v.Status, v.Detail, c.Record.RelayProblems)
			}
		}
	})
	t.Run("R16 a caused event with its outside evidence and no record fails", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		registration := ExpectedRecord{Event: "register#1", Instance: "m0a", SessionID: s, Kind: relayEventStart, Causes: []string{"registration"},
			From: rcAt(0.5), To: rcAt(5), Evidence: []string{"the registration's 200 answer"}}
		stop := ExpectedRecord{Event: "rolling_restart#1", Instance: "m1a", SessionID: s, Kind: relayEventEnd, Causes: []string{"listener_stopping", "binding_lost"},
			From: rcAt(0), To: rcAt(10), Evidence: []string{"the old process's Wait result"}}
		w.in.Expected = []ExpectedRecord{registration}
		c := w.build()
		if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClausePass || len(c.Record.MissingRecords) != 1 || !c.Record.MissingRecords[0].Found {
			t.Errorf("with its record: events.records reads %s (%s), missing records %+v", v.Status, v.Detail, c.Record.MissingRecords)
		}
		w.in.Expected = append(w.in.Expected, stop)
		c = w.build()
		if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClauseFail || c.Record.MissingRecords[1].Found || c.Record.MissingRecords[1].Verdict != RowFail {
			t.Errorf("without the old process's relay end: events.records reads %s (%s), missing records %+v", v.Status, v.Detail, c.Record.MissingRecords)
		}
	})
	t.Run("R17 a relay in a process the harness killed ends at the kill and compares no open receipts", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		w.answered(2, "m0a", s, 12, "received")
		w.in.Processes[0].KilledAt = new(rcAt(5))
		w.answered(6, "m0a", s, 13, "received")
		rec := w.rec()
		if got := rcClasses(rec); !rec.Relays[0].EndedByKill || len(rec.OpenSets) != 0 || len(got) != 1 {
			t.Errorf("relay %+v, open sets %v, receipts %v; want ended by the kill, no open set, the reply after the kill no receipt", rec.Relays[0], rec.OpenSets, got)
		}
	})
	t.Run("R18 a build before the delivery change reports not_available, and one after it with no record fails", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-counters")
		w.in.BeforeCounters = true
		c := w.build()
		var clauses []string
		for _, row := range c.NotAvailable {
			clauses = append(clauses, row.Clause)
			if row.Comparison == "" || row.Reason == "" {
				t.Errorf("the not_available row %+v names no comparison or reason", row)
			}
		}
		if c.Record != nil || len(c.Harness) != 0 || !slices.Equal(clauses, prefixed("counters", "delivered", "handover", "open")) {
			t.Errorf("record %v, harness %v, not_available %v; want no record, no value, and counters.delivered, handover and open", c.Record, c.Harness, clauses)
		}
		if section, err := c.Section(); err != nil || string(section) != "null" {
			t.Errorf("the section of a build before the delivery change is %s (%v), want null", section, err)
		}
		none := newRCWorld(t, "h-v-events")
		if v := rcVerdicts(t, "h-v-events", none.build(), nil)["events.records"]; v.Status != ClauseFail {
			t.Errorf("a build with the delivery change and no record reads events.records %s (%s), want fail", v.Status, v.Detail)
		}
	})
	t.Run("a count_at_send run's delivered above the receipts fails only its expect_fail", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		for seq := uint64(11); seq <= 110; seq++ {
			w.answered(float64(seq-9), "m0a", s, seq, "done")
		}
		w.in.Delivered = f64(130)
		verdicts := rcVerdicts(t, "h-v-events", w.build(), map[string]float64{seriesName(rcOutcomes, rcReceived): 130})
		for id, want := range map[string]ClauseStatus{"events.receipts": ClauseFail, "events.excess": ClauseFail, "events.handover": ClausePass,
			"events.records": ClausePass, "events.machine-moves": ClausePass} {
			if v := verdicts[id]; v.Status != want {
				t.Errorf("%s reads %s (%s), want %s", id, v.Status, v.Detail, want)
			}
		}
	})
}

// headProcessLifetimes is the program map of the head capture's listener processes: each one's
// instance, machine id and inbox prefix from its process.json, and the NATS user the capture gave
// it, envoy-listener-<instance>, which its /connz connections name.
func headProcessLifetimes(t *testing.T) *ProgramLifetimes {
	t.Helper()
	var generations []ProgramLifetime
	for i, instance := range []string{"c0a", "m0a", "m1a", "m1b", "m2a", "n0a"} {
		var process struct {
			Program string   `json:"program"`
			Env     []string `json:"env"`
		}
		if err := json.Unmarshal(capturedFixture(t, headCapture+"/processes/"+instance+"/process.json"), &process); err != nil {
			t.Fatal(err)
		}
		g := ProgramLifetime{ProgramGeneration: ProgramGeneration{Program: ProgramListener, Generation: i}, InstanceID: instance, NATSUser: "envoy-listener-" + instance}
		for _, kv := range process.Env {
			if v, ok := strings.CutPrefix(kv, "ENVOY_INBOX_PREFIX="); ok {
				g.InboxPrefixes = []string{v}
			}
			if v, ok := strings.CutPrefix(kv, "ENVOY_MACHINE_ID="); ok {
				g.MachineID = v
			}
		}
		generations = append(generations, g)
	}
	lifetimes, err := NewProgramLifetimes(generations, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lifetimes
}

// headConnz is the /connz reads of the head capture in files, each read with subs=1 and auth=true.
func headConnz(t *testing.T, files ...string) []ConnzRead {
	t.Helper()
	var reads []ConnzRead
	for _, f := range files {
		var read ConnzRead
		if err := json.Unmarshal(capturedFixture(t, headCapture+"/"+f), &read); err != nil {
			t.Fatal(err)
		}
		reads = append(reads, read)
	}
	return reads
}

// headSessionTranscript is the frames and replies of a session's captured transcript, each reply
// with the stored sequence of the frame whose reply subject it answers.
func headSessionTranscript(t *testing.T, rel, session string) ([]ReceiptFrame, []ReceiptReply) {
	t.Helper()
	var frames []ReceiptFrame
	var replies []ReceiptReply
	seqOf := map[string]uint64{}
	for line := range strings.Lines(string(capturedFixture(t, rel))) {
		var e struct {
			At        time.Time `json:"at"`
			Event     string    `json:"event"`
			Reply     string    `json:"reply"`
			StreamSeq uint64    `json:"stream_seq"`
			Word      string    `json:"word"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Event {
		case "frame":
			seqOf[e.Reply] = e.StreamSeq
			frames = append(frames, ReceiptFrame{SessionID: session, ReplySubject: e.Reply, StreamSeq: e.StreamSeq, At: e.At})
		case "answer":
			replies = append(replies, ReceiptReply{SessionID: session, ReplySubject: e.Reply, StreamSeq: seqOf[e.Reply], Word: e.Word, At: e.At})
		}
	}
	return frames, replies
}

// headRelayInput is the receipt comparison's input from the head capture's listeners m0a, m1a and
// m1b, which relayed cap-rel-a in turn: their records and processes, and the session's frames and
// replies.
func headRelayInput(t *testing.T) ReceiptsInput {
	t.Helper()
	in := ReceiptsInput{Checks: []string{"h-v-events"}, Lifetimes: headProcessLifetimes(t), BindingMoveRelays: map[string]bool{}, Lines: headRecordLines(t, "m0a", "m1a", "m1b"),
		Connz: headConnz(t, "relay-frames/connz-subs-server-0-both-listeners.json", "relay-frames/connz-subs-server-1-both-listeners.json",
			"relay-frames/connz-subs-server-2-both-listeners.json", "binding-reads/4-moved-session/connz-server-0-offset-0.json",
			"binding-reads/4-moved-session/connz-server-1-offset-0.json", "binding-reads/4-moved-session/connz-server-2-offset-0.json")}
	for _, instance := range []string{"m0a", "m1a", "m1b"} {
		log := capturedListenerLog(t, headCapture+"/processes/"+instance)
		in.Processes = append(in.Processes, RelayProcess{InstanceID: instance, MachineID: log.MachineID, ProcessID: log.ProcessID})
		for _, r := range log.Records {
			if r.SessionID == "cap-rel-a" || r.Event == relayEventBind {
				in.Records = append(in.Records, r)
			}
		}
	}
	in.Frames, in.Replies = headSessionTranscript(t, headCapture+"/relay-frames/rel-a-transcript.jsonl", "cap-rel-a")
	return in
}

// TestEachReceiptIsGivenItsRelay reads the head capture's relay-frames/ and listener-relay-events/:
// each frame's reply subject names the reply inbox a listener process's session-consumer
// connection subscribes in the /connz reads, so the receipt goes to that process's relay live at
// its time; a frame under an inbox no process of the run subscribes is unattributed.
func TestEachReceiptIsGivenItsRelay(t *testing.T) {
	t.Parallel()
	in := headRelayInput(t)
	c := BuildReceipts(in)
	if c.Record == nil {
		t.Fatal("no receipts record")
	}
	got := rcClasses(c.Record)
	want := map[string]string{
		"i3POmCF253Gg42efEeuAmt/12": "handover", "i3POmCF253Gg42efEeuAmt/13": "handover", "i3POmCF253Gg42efEeuAmt/14": "ordinary",
		"i3POmCF253Gg42efEeuAmt/15": "ordinary", "VgPPIU4lFWrorrncBsoMCu/16": "ordinary", "OQe60Jf7HgZsL1cHS76cGE/17": "handover",
		"OQe60Jf7HgZsL1cHS76cGE/19": "ordinary",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || len(c.Record.Unattributed) != 0 {
		t.Errorf("first receipts %v, unattributed %v; want %v", got, c.Record.Unattributed, want)
	}
	stray := slices.Clone(in.Replies)
	stray[len(stray)-1].ReplySubject = "_INBOX.nobody.cap-rel-a.STRAY"
	in.Replies = stray
	c = BuildReceipts(in)
	if h, _ := rcHarness(c, rcOutcomes, rcReceived); len(c.Record.Unattributed) != 1 || h.Value != nil {
		t.Errorf("a reply under no listener's inbox: unattributed %v, delivered %+v; want it named and delivered incomplete", c.Record.Unattributed, h)
	}
}

// headStepReadings is the stream's last sequence the head capture read just before and just after
// each step of listener-relay-events/, each with the times its manifest gives, and the step each
// record of cap-rel-a lies in, its cause.
func headStepReadings(t *testing.T) (StreamReadings, func(RelayRecord) RecordCause) {
	t.Helper()
	type entry struct {
		Path      string    `json:"path"`
		StartedAt time.Time `json:"started_at"`
		EndedAt   time.Time `json:"ended_at"`
	}
	type step struct {
		label    string
		from, to time.Time
	}
	var readings StreamReadings
	var steps []step
	for line := range strings.Lines(string(capturedFixture(t, headCapture+"/manifest.jsonl"))) {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		rest, ok := strings.CutPrefix(e.Path, "listener-relay-events/steps/")
		if !ok {
			continue
		}
		label, file, _ := strings.Cut(rest, "/")
		purpose := map[string]string{"stream-before.wire": StreamReadBeforeEvent, "stream-after.wire": StreamReadAfterEvent}[file]
		if purpose == "" {
			continue
		}
		frames, err := ReadWire(bytes.NewReader(capturedFixture(t, headCapture+"/"+e.Path)))
		if err != nil {
			t.Fatal(err)
		}
		var seq *uint64
		for _, f := range frames {
			if f.Op == WireMsg {
				if info, err := ParseStreamInfo(f.Payload); err == nil {
					seq = new(info.LastSeq)
				}
			}
		}
		if seq == nil {
			t.Fatalf("%s holds no stream info answer", e.Path)
		}
		readings = append(readings, StreamReading{StartedAt: e.StartedAt, CompletedAt: new(e.EndedAt), LastSeq: seq, Purpose: purpose, Event: new(label)})
		if purpose == StreamReadBeforeEvent {
			steps = append(steps, step{label: label, from: e.StartedAt})
		} else if n := len(steps); n > 0 && steps[n-1].label == label {
			steps[n-1].to = e.StartedAt
		}
	}
	return readings, func(r RelayRecord) RecordCause {
		for _, s := range steps {
			if !r.At.Before(s.from) && r.At.Before(s.to) {
				return RecordCause{CausedBy: s.label}
			}
		}
		return RecordCause{}
	}
}

// TestTheBoundaryLiesInsideTheHarnessesBracket judges each relay start's and recreation's reading
// against the harness's stream readings (H10, "The bracket check"): on the head capture's records
// and the readings it took around each step, a reading inside its bracket passes, and one below
// its lower reading or above its upper one fails events.records; on readings the test writes, a
// caused record's reading above its 2-second reading but below the harness's reading just before
// the event fails, a harness reading between the listener's read and its record, with a message
// stored between them, passes, and a restore's lower reading is checked in its own bracket.
func TestTheBoundaryLiesInsideTheHarnessesBracket(t *testing.T) {
	t.Parallel()
	t.Run("the head capture's readings bracket each record", func(t *testing.T) {
		t.Parallel()
		in := headRelayInput(t)
		in.Readings, in.Causes = headStepReadings(t)
		c := BuildReceipts(in)
		if len(c.Record.Brackets) != 5 {
			t.Fatalf("brackets %+v, want one for each start and recreation of cap-rel-a", c.Record.Brackets)
		}
		for _, b := range c.Record.Brackets {
			if b.Verdict != VerdictPass || b.Lower == nil || b.Upper == nil {
				t.Errorf("the bracket of %s %s at %s reads %s (%s)", b.RelayID, b.Event, b.RecordAt, b.Verdict, b.Reason)
			}
		}
		if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClausePass {
			t.Errorf("events.records reads %s (%s), want pass", v.Status, v.Detail)
		}
		first := c.Record.Brackets[0]
		for name, seq := range map[string]uint64{"below its lower reading": first.Lower.LastSeq - 1, "above its upper reading": first.Upper.LastSeq + 1} {
			edited := in
			edited.Records = slices.Clone(in.Records)
			i := slices.IndexFunc(edited.Records, func(r RelayRecord) bool { return r.Event == first.Event && r.At.Equal(first.RecordAt) })
			edited.Records[i].LastSeq = seq
			c := BuildReceipts(edited)
			if v := rcVerdicts(t, "h-v-events", c, nil)["events.records"]; v.Status != ClauseFail || c.Record.Brackets[0].Verdict != VerdictFail {
				t.Errorf("a reading %s: events.records reads %s (%s), bracket %+v; want fail", name, v.Status, v.Detail, c.Record.Brackets[0])
			}
		}
	})
	reading := func(at float64, seq uint64, purpose, event string) StreamReading {
		r := StreamReading{StartedAt: rcAt(at), CompletedAt: new(rcAt(at + 0.01)), LastSeq: new(seq), Purpose: purpose}
		if event != "" {
			r.Event = new(event)
		}
		return r
	}
	t.Run("a caused record's reading below the reading just before its event fails", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(10, "m0a", "s", "r1", 6, "none")
		w.in.Readings = StreamReadings{reading(5, 5, StreamReadPeriodic, ""), reading(9, 8, StreamReadBeforeEvent, "register#1"), reading(11, 9, StreamReadAfterEvent, "register#1")}
		uncaused := w.build()
		w.in.Causes = func(RelayRecord) RecordCause { return RecordCause{CausedBy: "register#1"} }
		caused := w.build()
		if b := uncaused.Record.Brackets[0]; b.Verdict != VerdictPass || b.Lower.Taken != bracketTwoSecondsBefore {
			t.Errorf("an uncaused record: %+v, want a pass on the 2-second reading", b)
		}
		if b := caused.Record.Brackets[0]; b.Verdict != VerdictFail || b.Lower.Taken != bracketJustBeforeEvent {
			t.Errorf("a caused record: %+v, want a fail on the reading just before its event", b)
		}
	})
	t.Run("a harness reading between the listener's read and its record passes", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(10, "m0a", "s", "r1", 5, "none")
		w.in.Readings = StreamReadings{reading(7, 5, StreamReadPeriodic, ""), reading(9, 9, StreamReadPeriodic, ""), reading(10.5, 9, StreamReadPeriodic, "")}
		if b := w.rec().Brackets[0]; b.Verdict != VerdictPass || b.Lower.LastSeq != 5 || b.Upper.LastSeq != 9 {
			t.Errorf("bracket %+v, want 5 in [5, 9]", b)
		}
	})
	t.Run("a restore's lower reading is checked in its own bracket, and the relay keeps its highest", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(10, "m0a", "s", "r1", 20, "none")
		w.recreated(30, "m0a", "s", "r1", 10)
		w.in.Readings = StreamReadings{reading(7, 20, StreamReadPeriodic, ""), reading(11, 20, StreamReadPeriodic, ""),
			reading(27, 10, StreamReadPeriodic, ""), reading(31, 11, StreamReadPeriodic, "")}
		rec := w.rec()
		for _, b := range rec.Brackets {
			if b.Verdict != VerdictPass {
				t.Errorf("bracket %+v, want pass", b)
			}
		}
		if *rec.Relays[0].Boundary != 20 {
			t.Errorf("boundary %d, want the highest, 20", *rec.Relays[0].Boundary)
		}
	})
}

// TestAReplyAfterAForgetCountsOnceThroughItsRelay holds H10, "Replies after a forget": a
// received after a forget record, the message's first reply in its relay, is one receipt; a done
// after it counts nothing more; a reply after a forget whose message already has a receipt counts
// nothing; a done to a forgotten frame with no acknowledgement seen leaves the receipt unsure and
// is listed; the reply's time against the forget record changes none of these; and each received
// and done adds one to envoy_relay_replies_total's value of its word, a withheld reply none.
func TestAReplyAfterAForgetCountsOnceThroughItsRelay(t *testing.T) {
	t.Parallel()
	const s = "sess-f"
	for _, beforeForget := range []bool{false, true} {
		t.Run(fmt.Sprintf("replies before the forget record %v", beforeForget), func(t *testing.T) {
			t.Parallel()
			w := newRCWorld(t, "h-v-events")
			w.start(1, "m0a", s, "r1", 10, "none")
			first := w.frame(2, "m0a", s, 12)
			replyAt, forgetAt := 4.0, 3.0
			if beforeForget {
				replyAt, forgetAt = 3.0, 4.0
			}
			w.forget(forgetAt, "m0a", s, "r1", 12, 13)
			w.reply(replyAt, s, first, 12, "received")
			w.reply(replyAt+0.5, s, first, 12, "done")
			answered := w.answered(5, "m0a", s, 13, "received")
			w.forget(6, "m0a", s, "r1", 13)
			w.reply(7, s, answered, 13, "done")
			w.end(9, "m0a", s, "r1", 1)
			c := w.build()
			if got := rcClasses(c.Record); len(got) != 2 || got["r1/12"] != "ordinary" || got["r1/13"] != "ordinary" {
				t.Errorf("first receipts %v, want 12 and 13 once each", got)
			}
			if n := len(c.Record.DoneAfterForget); n != 2 {
				t.Errorf("done replies to forgotten frames %+v, want both", c.Record.DoneAfterForget)
			}
			end := c.Record.OpenSets[0]
			if end.Unsure != 2 || end.OpenForCertain != 0 || end.Completed != 0 || end.Verdict != RowPass {
				t.Errorf("the relay end's classes %+v, want both unsure and the count 1 between 0 and 2", end)
			}
		})
	}
	t.Run("each received and done adds one to its word, a withheld reply none", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 10, "none")
		subject := w.answered(2, "m0a", s, 12, "received")
		w.forget(3, "m0a", s, "r1", 12)
		w.reply(4, s, subject, 12, "done")
		w.answered(5, "m0a", s, 13, "nak")
		w.answered(6, "m0a", s, 14, "progress")
		w.end(7, "m0a", s, "r1", 2)
		w.reply(8, s, subject, 12, "done")
		w.in.Replies = append(w.in.Replies, ReceiptReply{SessionID: s, ReplySubject: subject, StreamSeq: 12, Word: "done", At: rcAt(9), Withheld: true})
		c := w.build()
		for word, want := range map[string]float64{"received": 1, "done": 2, "nak": 1, "progress": 1, "other": 0} {
			if got := rcValue(t, c, rcReplies, map[string]string{"word": word}); got != want {
				t.Errorf("relay replies of %s: %v, want %v", word, got, want)
			}
		}
	})
}

// headAckCapture is relay-acks/'s acknowledgements on s-<session> consumers and the deliveries
// listener-0 (m0a) pulled, each taken at its frame's time in the session's transcript, read from
// relay-acks.wire, whose observer subscribed $JS.ACK.ENVOY_NOTIFICATIONS.> and _INBOX.m0a.>.
func headAckCapture(t *testing.T, lifetimes *ProgramLifetimes, sessions map[string][]ReceiptFrame) ([]SessionAck, []PulledDelivery) {
	t.Helper()
	const source = "relay-acks.wire"
	frames, err := ReadWire(bytes.NewReader(capturedFixture(t, headCapture+"/relay-acks/"+source)))
	if err != nil {
		t.Fatal(err)
	}
	m0a, _, ok := lifetimes.ByReply("_INBOX.m0a.x")
	if !ok {
		t.Fatal("no m0a in the program map")
	}
	var acks []AckObservation
	var deliveries []PulledDelivery
	for _, f := range frames {
		switch {
		case f.Op != WireMsg && f.Op != WireHMsg:
		case strings.HasPrefix(f.Subject, ackSubjectPrefix):
			a, err := AckFromFrame(source, f)
			if err != nil {
				t.Fatal(err)
			}
			acks = append(acks, a)
		case strings.HasPrefix(f.Reply, ackSubjectPrefix+bus.Stream+"."+sessionConsumerNamePrefix+"cap-ack-"):
			r, err := ReplyFromFrame(source, "_INBOX.m0a", f)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := ParseAckSubject(r.Reply)
			if err != nil {
				t.Fatal(err)
			}
			session, _ := sessionOfConsumer(subject.Consumer)
			for _, frame := range sessions[session] {
				if frame.StreamSeq == subject.StreamSeq {
					r.Taken = frame.At
					break
				}
			}
			deliveries = append(deliveries, PulledDelivery{Reply: r, Listener: m0a, Generations: []int{1}, AckSubject: subject})
		}
	}
	obs, err := ObserveAcks(acks, nil)
	if err != nil {
		t.Fatal(err)
	}
	return obs.SessionAcks, deliveries
}

// headAckCases are relay-acks/'s cases, each a session of its own on listener-0.
var headAckCases = []string{"a-done", "a-received", "a-nak", "a-received-nak", "a-received-pull-end", "a-progress-pull-end-done", "a-eleven"}

// headAckInput is the receipt comparison's input of relay-acks/: listener-0's records of the
// cases, each case's frames and replies, and the acknowledgements, each placed just before its
// case's relay end, since the capture's observer records no time and each case answers its frames
// and waits 2 s before its stop writes the end.
func headAckInput(t *testing.T) ReceiptsInput {
	t.Helper()
	log, err := ParseListenerLog(capturedFixture(t, headCapture+"/relay-acks/listener-0-relay-records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	m0a := capturedListenerLog(t, headCapture+"/processes/m0a")
	in := ReceiptsInput{Checks: []string{"h-v-events"}, Lifetimes: headProcessLifetimes(t), Records: log.Records, BindingMoveRelays: map[string]bool{}, Lines: headRecordLines(t, "m0a"),
		Processes: []RelayProcess{{InstanceID: "m0a", MachineID: m0a.MachineID, ProcessID: m0a.ProcessID}},
		Connz:     headConnz(t, "relay-frames/connz-subs-server-0-both-listeners.json")}
	sessions := map[string][]ReceiptFrame{}
	for _, name := range headAckCases {
		session := "cap-ack-" + strings.TrimPrefix(name, "a-")
		frames, replies := headSessionTranscript(t, headCapture+"/relay-acks/sessions/"+name+".jsonl", session)
		sessions[session] = frames
		in.Frames, in.Replies = append(in.Frames, frames...), append(in.Replies, replies...)
	}
	acks, deliveries := headAckCapture(t, in.Lifetimes, sessions)
	in.Deliveries = deliveries
	for _, a := range acks {
		i := slices.IndexFunc(log.Records, func(r RelayRecord) bool { return r.Event == relayEventEnd && r.SessionID == a.SessionID })
		in.Acks = append(in.Acks, ReceiptAck{SessionAck: a, At: log.Records[i].At.Add(-time.Millisecond)})
	}
	return in
}

// TestTheAckTapJoinsEachSessionAckToItsRelay reads the head capture's relay-acks/: each +ACK,
// +WPI and -NAK on an s-<session id> consumer joins to the delivery listener-0 pulled, whose
// acknowledgement subject it answers, and so to the relay of that session live at listener-0
// when it pulled; an acknowledgement with no pulled delivery seen is incomplete.
func TestTheAckTapJoinsEachSessionAckToItsRelay(t *testing.T) {
	t.Parallel()
	in := headAckInput(t)
	joined, err := joinSessionAcks(in.Acks, in.Deliveries, in.Records)
	if err != nil {
		t.Fatal(err)
	}
	relayOf := map[string]string{}
	for _, r := range in.Records {
		if r.Event == relayEventStart {
			relayOf[r.SessionID] = r.RelayID
		}
	}
	kinds := map[AckKind]int{}
	for _, a := range joined {
		kinds[a.Kind]++
		if a.Instance != "m0a" || a.RelayID == "" || a.RelayID != relayOf[a.SessionID] {
			t.Errorf("the acknowledgement on %s joined %s's relay %q, want m0a's %q", a.Subject, a.Instance, a.RelayID, relayOf[a.SessionID])
		}
	}
	if len(joined) != len(in.Acks) || kinds[AckPositive] == 0 || kinds[AckInProgress] == 0 || kinds[AckNegative] == 0 {
		t.Errorf("joined %d of %d acknowledgements, by kind %v; want each, +ACK, +WPI and -NAK among them", len(joined), len(in.Acks), kinds)
	}
	unseen := slices.DeleteFunc(slices.Clone(in.Deliveries), func(d PulledDelivery) bool { return d.Consumer == sessionConsumerNamePrefix+"cap-ack-done" })
	if _, err := joinSessionAcks(in.Acks, unseen, in.Records); !errors.Is(err, ErrTapIncomplete) || !strings.Contains(err.Error(), "s-cap-ack-done") {
		t.Errorf("an acknowledgement with no pulled delivery seen joins with %v, want it incomplete and named", err)
	}
	many := slices.Repeat(in.Acks, 50)
	if _, err := joinSessionAcks(many, nil, in.Records); !errors.Is(err, ErrTapIncomplete) ||
		strings.Count(err.Error(), "joins no pulled delivery") != 8 || !strings.Contains(err.Error(), fmt.Sprintf("and %d more", len(many)-8)) {
		t.Errorf("%d acknowledgements with no pulled delivery join with %v, want the first 8 named and the rest counted", len(many), err)
	}
}

// TestOpenReceiptsLieBetweenTheirSets holds the state table "Open receipts" (H10, "Open
// receipts"), rows O1 to O10, and the comparisons over its classes: at a relay end, its count
// between the open-for-certain count and that count with the unsure added, each end within 1%;
// a run replacement compares nothing; at a scrape, the gauge over the relays live then; a killed
// relay compares nothing; an incomplete tap fails as incomplete. Each case of the head capture's
// relay-acks/ is compared at its captured relay end and its scrape; the forget case's relay ends
// with no open receipt, which counters.forget-case reads; and the finalizer compares each orderly
// relay end the listeners write at the run's end, after the workload cut, failing the final result
// where its count lies outside its bounds.
func TestOpenReceiptsLieBetweenTheirSets(t *testing.T) {
	t.Parallel()
	const s = "sess-o"
	type classes struct{ open, unsure, completed int }
	for _, row := range []struct {
		name  string
		write func(w *rcWorld)
		want  classes
	}{
		{"O1 received only", func(w *rcWorld) { w.answered(2, "m0a", s, 12, "received") }, classes{1, 0, 0}},
		{"O2 received then nak", func(w *rcWorld) {
			f := w.answered(2, "m0a", s, 12, "received")
			w.reply(3, s, f, 12, "nak")
			w.ack(1.9, 3.1, "m0a", s, 12, AckNegative)
		}, classes{1, 0, 0}},
		{"O3 done with no acknowledgement", func(w *rcWorld) { w.answered(2, "m0a", s, 12, "done") }, classes{0, 1, 0}},
		{"O4 done and acknowledged before T", func(w *rcWorld) {
			w.answered(2, "m0a", s, 12, "done")
			w.ack(1.9, 3, "m0a", s, 12, AckPositive)
		}, classes{0, 0, 1}},
		{"O5 done then a forget record naming it", func(w *rcWorld) {
			w.answered(2, "m0a", s, 12, "done")
			w.forget(3, "m0a", s, "r1", 12)
		}, classes{0, 1, 0}},
		{"O6 forgotten, then a later frame done and acknowledged", func(w *rcWorld) {
			w.frame(2, "m0a", s, 12)
			w.forget(3, "m0a", s, "r1", 12)
			w.answered(4, "m0a", s, 12, "done")
			w.ack(3.9, 5, "m0a", s, 12, AckPositive)
		}, classes{0, 0, 1}},
		{"O7 forgotten, then a later frame done with no acknowledgement", func(w *rcWorld) {
			w.frame(2, "m0a", s, 12)
			w.forget(3, "m0a", s, "r1", 12)
			w.answered(4, "m0a", s, 12, "done")
		}, classes{0, 1, 0}},
		{"O8 done, acknowledged only after T", func(w *rcWorld) {
			w.answered(2, "m0a", s, 12, "done")
			w.ack(1.9, 20, "m0a", s, 12, AckPositive)
		}, classes{0, 1, 0}},
		{"O9 received, then a forget record naming it, then no other frame", func(w *rcWorld) {
			w.answered(2, "m0a", s, 12, "received")
			w.forget(3, "m0a", s, "r1", 12)
		}, classes{1, 0, 0}},
		{"O10 done and forgotten, then a later frame acknowledged", func(w *rcWorld) {
			w.answered(2, "m0a", s, 12, "done")
			w.forget(3, "m0a", s, "r1", 12)
			w.frame(4, "m0a", s, 12)
			w.ack(3.9, 5, "m0a", s, 12, AckPositive)
		}, classes{0, 0, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newRCWorld(t, "h-v-events")
			w.start(1, "m0a", s, "r1", 10, "none")
			row.write(w)
			w.end(10, "m0a", s, "r1", row.want.open)
			rec := w.rec()
			if len(rec.OpenSets) != 1 {
				t.Fatalf("open sets %+v, want the relay end's", rec.OpenSets)
			}
			got := rec.OpenSets[0]
			if (classes{got.OpenForCertain, got.Unsure, got.Completed}) != row.want || got.Kind != "relay_end" || got.Verdict != RowPass {
				t.Errorf("classes %+v, want %+v and a pass", got, row.want)
			}
		})
	}

	t.Run("each end within 1% passes and beyond it fails; a replacement, a kill and a scrape", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-events")
		w.start(1, "m0a", s, "r1", 1000, "none")
		for seq := uint64(1001); seq <= 1100; seq++ {
			w.answered(2, "m0a", s, seq, "received")
		}
		w.replaced(3, "m0a", s, "r1")
		w.start(1, "m1a", "killed", "rk", 1000, "none")
		w.answered(2, "m1a", "killed", 1200, "received")
		w.in.Processes[1].KilledAt = new(rcAt(4))
		w.in.Scrapes = []OpenGaugeScrape{{Instance: "m0a", At: rcAt(5), Value: f64(100)}, {Instance: "m0a", At: rcAt(6), Value: f64(103)}, {Instance: "m1a", At: rcAt(6), Value: f64(0)}}
		for _, row := range []struct {
			count int
			want  RowVerdict
		}{{99, RowPass}, {101, RowPass}, {98, RowFail}, {102, RowFail}} {
			end := *w
			end.in.Records = slices.Clone(w.in.Records)
			end.end(10, "m0a", s, "r1", row.count)
			rec := end.rec()
			var ends, scrapes []OpenSet
			for _, o := range rec.OpenSets {
				if o.Kind == "relay_end" {
					ends = append(ends, o)
				} else {
					scrapes = append(scrapes, o)
				}
			}
			if len(ends) != 1 || ends[0].Lower != 100 || ends[0].Upper != 100 || ends[0].Verdict != row.want {
				t.Errorf("an end counting %d: %+v, want one end of r1, [100, 100], %s; the replacement and the killed relay compare nothing", row.count, ends, row.want)
			}
			if len(scrapes) != 3 || scrapes[0].Verdict != RowPass || scrapes[1].Verdict != RowFail || scrapes[2].Verdict != RowPass {
				t.Errorf("scrapes %+v, want 100 in range, 103 outside, and m1a's 0 after its kill", scrapes)
			}
		}
		incomplete := *w
		incomplete.in.Taps = ReceiptTaps{SlowConsumerEvents: 1}
		incomplete.in.Records = slices.Clone(w.in.Records)
		incomplete.end(10, "m0a", s, "r1", 100)
		c := incomplete.build()
		h, _ := rcHarness(c, rcOpenEnd, nil)
		if c.Record.Tap.Complete || c.Record.OpenSets[0].Verdict != RowIncomplete || h.Lower != nil || h.Reason == "" {
			t.Errorf("a slow tap: tap %+v, end %+v, open total %+v; want incomplete", c.Record.Tap, c.Record.OpenSets[0], h)
		}
	})

	t.Run("each case of relay-acks/ at its captured relay end and scrape", func(t *testing.T) {
		t.Parallel()
		in := headAckInput(t)
		for _, name := range headAckCases {
			clock := strings.TrimSpace(string(capturedFixture(t, headCapture+"/relay-acks/metrics-after-"+name+".clock-before.txt")))
			at, err := time.Parse(time.RFC3339Nano, clock)
			if err != nil {
				t.Fatal(err)
			}
			gauge := 0.0
			for line := range strings.Lines(string(capturedFixture(t, headCapture+"/relay-acks/metrics-after-"+name+".prom"))) {
				if v, ok := strings.CutPrefix(strings.TrimSpace(line), rcOpenNow+" "); ok {
					if _, err := fmt.Sscan(v, &gauge); err != nil {
						t.Fatal(err)
					}
				}
			}
			in.Scrapes = append(in.Scrapes, OpenGaugeScrape{Instance: "m0a", At: at, Value: new(gauge)})
		}
		rec := BuildReceipts(in).Record
		want := map[string]classes{
			"cap-ack-done": {0, 0, 1}, "cap-ack-received": {1, 0, 0}, "cap-ack-nak": {0, 0, 1}, "cap-ack-received-nak": {0, 0, 1},
			"cap-ack-received-pull-end": {0, 0, 1}, "cap-ack-progress-pull-end-done": {0, 0, 1}, "cap-ack-eleven": {0, 0, 11},
		}
		session := map[string]string{}
		for _, r := range in.Records {
			session[r.RelayID] = r.SessionID
		}
		var ends, scrapes int
		for _, o := range rec.OpenSets {
			if o.Verdict != RowPass {
				t.Errorf("the %s at %s of %s: %+v, want a pass", o.Kind, o.At, o.InstanceID, o)
			}
			if o.Kind == "scrape" {
				scrapes++
				continue
			}
			ends++
			if got := (classes{o.OpenForCertain, o.Unsure, o.Completed}); got != want[session[*o.RelayID]] {
				t.Errorf("%s's relay end: classes %+v, want %+v", session[*o.RelayID], got, want[session[*o.RelayID]])
			}
		}
		if ends != len(headAckCases) || scrapes != len(headAckCases) {
			t.Errorf("%d ends and %d scrapes compared, want %d of each", ends, scrapes, len(headAckCases))
		}
		if len(rec.DoneAfterForget) != 1 || rec.DoneAfterForget[0].SessionID != "cap-ack-progress-pull-end-done" {
			t.Errorf("done replies to forgotten frames %+v, want the progress case's done on its forgotten first frame", rec.DoneAfterForget)
		}
	})

	t.Run("the forget case's relay ends with no open receipt, and counters.forget-case reads it", func(t *testing.T) {
		t.Parallel()
		w := newRCWorld(t, "h-v-counters")
		const fc = "forget-then-complete-1"
		w.in.ForgetCaseSession = fc
		w.start(1, "m2a", fc, "rf", 100, "none")
		var seqs []uint64
		for i := range uint64(11) {
			seq := 101 + i
			seqs = append(seqs, seq)
			if i < 10 {
				w.answered(2, "m2a", fc, seq, "received")
			} else {
				w.frame(2, "m2a", fc, seq)
			}
		}
		w.forget(5, "m2a", fc, "rf", seqs...)
		w.recreated(5.5, "m2a", fc, "rf", 111)
		for _, seq := range seqs {
			w.answered(6, "m2a", fc, seq, "done")
			w.ack(5.9, 6.5, "m2a", fc, seq, AckPositive)
		}
		w.in.Scrapes = []OpenGaugeScrape{{Instance: "m2a", At: rcAt(10), Value: f64(0)}}
		w.end(20, "m2a", fc, "rf", 0)
		c := w.build()
		if c.Record.ForgetCase == nil || c.Record.ForgetCase.RelayID == nil || *c.Record.ForgetCase.RelayID != "rf" || len(c.Record.ForgetCase.Problems) != 0 {
			t.Fatalf("forget case %+v, want relay rf with no problem", c.Record.ForgetCase)
		}
		verdicts := rcVerdicts(t, "h-v-counters", c, nil)
		if v := verdicts["counters.forget-case"]; v.Status != ClausePass {
			t.Errorf("counters.forget-case reads %s (%s), want pass", v.Status, v.Detail)
		}
		missing := *w
		missing.in.Records = slices.DeleteFunc(slices.Clone(w.in.Records), func(r RelayRecord) bool { return r.Event == relayEventForget })
		if v := rcVerdicts(t, "h-v-counters", missing.build(), nil)["counters.forget-case"]; v.Status != ClauseFail {
			t.Errorf("with no forget record counters.forget-case reads %s (%s), want fail", v.Status, v.Detail)
		}
		none := newRCWorld(t, "h-v-counters")
		if v := rcVerdicts(t, "h-v-counters", none.build(), nil)["counters.forget-case"]; v.Status != ClauseIncomplete {
			t.Errorf("with no forget case counters.forget-case reads %s (%s), want incomplete", v.Status, v.Detail)
		}
	})

	t.Run("an orderly end after the workload cut is compared by the finalizer, and fails the final result outside its bounds", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			count  int
			status string
			want   string
		}{{1, StatusComplete, VerdictPass}, {3, StatusIncomplete, VerdictFail}} {
			cut := time.Now().UTC()
			p := rcProcess("m0a")
			w := newRCWorld(t, "h-v-counters")
			w.record(0, "m0a", relayEventStart, s, "r1", func(r *RelayRecord) {
				r.At, r.Cause, r.LastSeq, r.MoveKind = cut.Add(-time.Minute), "registration", 10, "none"
			})
			w.in.Frames = append(w.in.Frames, ReceiptFrame{SessionID: s, ReplySubject: rcReplyInbox("m0a") + "." + s + ".T1", StreamSeq: 12, At: cut.Add(-30 * time.Second)})
			w.in.Replies = append(w.in.Replies, ReceiptReply{SessionID: s, ReplySubject: rcReplyInbox("m0a") + "." + s + ".T1", StreamSeq: 12, Word: "received", At: cut.Add(-29 * time.Second)})
			line, err := json.Marshal(map[string]any{"time": cut.Add(time.Second).Format(time.RFC3339Nano), "level": "INFO", "msg": relayRecordMessage,
				"machine_id": p.MachineID, "instance": "m0a", "event": relayEventEnd, "process_id": p.ProcessID, "session_id": s, "relay_id": "r1",
				"run_id": "r1-run", "cause": "listener_stopping", "open_receipts": row.count})
			if err != nil {
				t.Fatal(err)
			}
			store := newMemoryStore()
			rec := startedRecorder(t, store, fmt.Sprintf("shutdown-%d", row.count), "pod-1", time.Now().UTC(), ExecutorLoad)
			rec.Finalizers = []Finalizer{ShutdownRelayEndFinalizer(func(ctx context.Context, fin *FinalizationInput) (ReceiptsInput, time.Time, []listenerOutput, error) {
				outputs, problems := listenerOutputs(ctx, fin)
				if len(problems) > 0 {
					t.Errorf("the listener stand-in's output: %v", problems)
				}
				return w.in, cut, outputs, nil
			})}
			script := fmt.Sprintf("trap 'printf \"%%s\\n\" %q; exit 0' TERM\nprintf 'ready\\n'\nwhile :; do sleep 0.05; done", string(line))
			spool, err := rec.StartChild(context.Background(), programListener, "m0a", exec.Command("/bin/sh", "-c", script))
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(30 * time.Second); spool.Output().Streams[0].Bytes == 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the listener stand-in did not start")
				}
			}
			end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: 20 * time.Second, WorkloadCutAt: cut, LoadOffered: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(end.Finalizers) != 1 || end.Finalizers[0].Name != shutdownRelayEndFinalizerName || end.Finalizers[0].Verdict != row.want || end.Status != row.status {
				t.Errorf("an end counting %d after the cut: status %s, finalizers %+v; want %s and %s", row.count, end.Status, end.Finalizers, row.status, row.want)
			}
		}
	})
}

// TestTheMovesSeriesEqualsTheMovesTheHarnessMadeAndSaw holds H10, "Moves": the kill's and the
// reconnect's moves are machine moves; a rolling restart's moves to another process of the same
// machine are binding moves by binding.go's verdicts, reported beside and not in the machine
// series; a session whose previous relay ran in a killed process takes that process's ids from the
// driver's record; a move no event made is counted from its relay start; the machine series is
// compared within 1%; a run with no move gives none; and plan v3's three reported machine counts:
// a start naming machine with no previous relay on another machine is a false move, a true move
// whose start names none a missed one, and a start with no kind fails the comparison.
func TestTheMovesSeriesEqualsTheMovesTheHarnessMadeAndSaw(t *testing.T) {
	t.Parallel()
	w := newRCWorld(t, "h-v-events")
	w.start(1, "m0a", "killed", "k1", 10, "none")
	w.in.Processes[0].KilledAt = new(rcAt(5))
	w.start(6, "m1a", "killed", "k2", 10, "machine")
	w.start(1, "m1a", "reconnected", "c1", 10, "none")
	w.end(7, "m1a", "reconnected", "c1", 0)
	w.start(8, "m2a", "reconnected", "c2", 10, "machine")
	w.start(1, "m1a", "restarted", "b1", 10, "none")
	w.end(9, "m1a", "restarted", "b1", 0)
	w.start(10, "m1b", "restarted", "b2", 10, "binding")
	w.start(1, "m2a", "unseen", "u1", 10, "none")
	w.end(11, "m2a", "unseen", "u1", 0)
	w.start(12, "m1a", "unseen", "u2", 10, "none")
	w.start(13, "m2a", "fresh", "f1", 10, "machine")
	w.in.BindingMoveRelays = map[string]bool{"b2": true}
	w.in.HarnessMoves = []HarnessMove{{Event: "kill_delivering_replica#1", SessionID: "killed", To: "m1a", At: rcAt(5)},
		{Event: "reconnect_all#1", SessionID: "reconnected", To: "m2a", At: rcAt(7)}, {Event: "rolling_restart#1", SessionID: "restarted", To: "m1b", At: rcAt(9)}}
	c := w.build()
	moves := map[string]RelayMove{}
	for _, m := range c.Record.Moves {
		moves[m.RelayID] = m
	}
	for relay, want := range map[string][2]string{"k2": {"machine", "harness_event"}, "c2": {"machine", "harness_event"}, "b2": {"binding", "harness_event"}, "u2": {"machine", "relay_start_record"}} {
		if m := moves[relay]; m.Kind != want[0] || m.SeenBy != want[1] {
			t.Errorf("the move of %s: %+v, want %s seen by %s", relay, m, want[0], want[1])
		}
	}
	if len(moves) != 4 {
		t.Errorf("moves %+v, want four: f1 had no previous relay", c.Record.Moves)
	}
	if from := moves["k2"].From; from.ProcessID == nil || *from.ProcessID != rcProcessID('0') || from.InstanceID != "m0a" {
		t.Errorf("the killed process's ids %+v, want the driver's record of m0a", from)
	}
	if got := rcValue(t, c, rcMoves, rcMachine); got != 3 {
		t.Errorf("the machine series' harness value %v, want the three machine moves", got)
	}
	if m := c.Record.MachineMoves; m.True != 3 || m.False != 1 || m.Missed != 1 || len(m.StartsWithoutKind) != 0 || m.Verdict != RowPass {
		t.Errorf("machine counts %+v, want 3 true, f1 false, u2 missed", m)
	}
	if k := c.Record.Excess.MovesByKind; k.Machine != 3 || k.Binding != 1 {
		t.Errorf("moves by kind %+v, want 3 machine and 1 binding", k)
	}
	for served, want := range map[float64]ClauseStatus{3: ClausePass, 4: ClauseFail} {
		if v := rcVerdicts(t, "h-v-events", c, map[string]float64{seriesName(rcMoves, rcMachine): served})["events.machine-moves"]; v.Status != want {
			t.Errorf("a machine series of %v reads events.machine-moves %s (%s), want %s", served, v.Status, v.Detail, want)
		}
	}
	noKind := *w
	noKind.in.Records = slices.Clone(w.in.Records)
	i := slices.IndexFunc(noKind.in.Records, func(r RelayRecord) bool { return r.RelayID == "c2" && r.Event == relayEventStart })
	noKind.in.Records[i].MoveKind = ""
	nc := noKind.build()
	if m := nc.Record.MachineMoves; !slices.Equal(m.StartsWithoutKind, []string{"c2"}) || m.Verdict != RowFail || m.True != 2 {
		t.Errorf("a start with no kind: machine counts %+v, want c2 named, counted as none and the comparison failed", m)
	}
	if v := rcVerdicts(t, "h-v-events", nc, nil)["events.machine-moves"]; v.Status != ClauseFail {
		t.Errorf("a start with no kind reads events.machine-moves %s (%s), want fail", v.Status, v.Detail)
	}
	still := newRCWorld(t, "h-v-counters")
	still.start(1, "m0a", "s", "r1", 10, "none")
	sc := still.build()
	if len(sc.Record.Moves) != 0 || rcValue(t, sc, rcMoves, rcMachine) != 0 || rcValue(t, sc, rcMoves, map[string]string{"kind": "other"}) != 0 {
		t.Errorf("a run with no move: moves %+v, harness %+v", sc.Record.Moves, sc.Harness)
	}
}

// TestTheMoveExcessIsTheSumOfKMinusOne holds H10, "The move excess": a pair with ordinary
// receipts in one relay adds 0, in two relays 1 and in three 2, each given to the move that started
// the later relay; a pair whose only receipts are after a hand-over adds nothing and is counted
// apart; a kill adds 0; a run with no move has excess 0; and the excess against delivered less the
// distinct pairs within 1% passes, beyond it fails.
func TestTheMoveExcessIsTheSumOfKMinusOne(t *testing.T) {
	t.Parallel()
	w := newRCWorld(t, "h-v-events")
	w.start(1, "m0a", "s", "r0", 10, "none")
	w.answered(2, "m0a", "s", 11, "done")
	w.answered(2, "m0a", "s", 12, "done")
	w.answered(2, "m0a", "s", 13, "done")
	w.end(3, "m0a", "s", "r0", 0)
	w.start(4, "m1a", "s", "r1", 10, "machine")
	w.answered(5, "m1a", "s", 12, "done")
	w.answered(5, "m1a", "s", 13, "done")
	w.end(6, "m1a", "s", "r1", 0)
	w.start(7, "m2a", "s", "r2", 10, "machine")
	w.answered(8, "m2a", "s", 13, "done")
	w.answered(8, "m2a", "s", 9, "done")
	w.start(1, "m1b", "k", "q0", 50, "none")
	w.answered(2, "m1b", "k", 51, "done")
	w.in.Processes[2].KilledAt = new(rcAt(3))
	w.start(4, "m0a", "k", "q1", 51, "machine")
	w.answered(5, "m0a", "k", 51, "done")
	w.in.Delivered = f64(7)
	c := w.build()
	e := c.Record.Excess
	byMove := map[string]int{}
	for _, m := range e.ByMove {
		byMove[m.RelayID] = m.Excess
	}
	if e.Total != 3 || e.DistinctPairs != 4 || byMove["r1"] != 2 || byMove["r2"] != 1 || byMove["q1"] != 0 || e.PairsOnlyAfterHandover != 1 || e.Verdict != RowPass {
		t.Errorf("excess %+v, by move %v; want 3 over 4 pairs, 2 to r1 and 1 to r2, the kill none, one pair only after a hand-over, a pass", e, byMove)
	}
	if v := rcVerdicts(t, "h-v-events", c, map[string]float64{seriesName(rcOutcomes, rcReceived): 7})["events.excess"]; v.Status != ClausePass {
		t.Errorf("events.excess reads %s (%s), want pass", v.Status, v.Detail)
	}
	w.in.Delivered = f64(8)
	if c := w.build(); c.Record.Excess.Verdict != RowFail {
		t.Errorf("delivered less the pairs beyond 1%% of the excess: %+v, want a fail", c.Record.Excess)
	} else if v := rcVerdicts(t, "h-v-events", c, nil)["events.excess"]; v.Status != ClauseFail {
		t.Errorf("events.excess reads %s (%s), want fail", v.Status, v.Detail)
	}
	still := newRCWorld(t, "h-v-events")
	still.start(1, "m0a", "s", "r1", 10, "none")
	still.answered(2, "m0a", "s", 11, "done")
	still.in.Delivered = f64(1)
	if e := still.rec().Excess; e.Total != 0 || len(e.ByMove) != 0 || e.Verdict != RowPass {
		t.Errorf("a run with no move: excess %+v, want 0 and a pass", e)
	}
}

// TestTheMoveAndHandOverControlsReachTheirShare holds the judge rows of
// runs/controls/events-double-after-move.yaml, whose ordinary receipts at the listeners that took
// a session over must reach a tenth of the run's ordinary receipts, and of
// runs/controls/probe-handover-as-delivered.yaml, whose hand-over receipts must reach 2% of the
// ordinary ones: below its share each reports insufficient evidence, and at or above it the
// control's clauses fail.
func TestTheMoveAndHandOverControlsReachTheirShare(t *testing.T) {
	t.Parallel()
	moved := func(after int) *rcWorld {
		w := newRCWorld(t, "h-v-events")
		w.in.Controls = []string{"controls/h-v-events-double-after-move.patch"}
		w.start(1, "m0a", "s", "r0", 1000, "none")
		for seq := range uint64(100) {
			w.answered(2, "m0a", "s", 1001+seq, "done")
		}
		w.end(3, "m0a", "s", "r0", 0)
		w.start(4, "m1a", "s", "r1", 1100, "machine")
		for seq := range uint64(after) {
			w.answered(5, "m1a", "s", 1101+seq, "done")
		}
		w.in.Delivered = f64(float64(100 + 2*after))
		return w
	}
	handover := func(after int) *rcWorld {
		w := newRCWorld(t, "h-v-probe")
		w.in.Controls = []string{"controls/h-v-probe-handover-as-delivered.patch"}
		w.start(1, "m0a", "s", "r0", 1000, "none")
		for seq := range uint64(after) {
			w.answered(2, "m0a", "s", 1000-seq, "done")
		}
		for seq := range uint64(100) {
			w.answered(2, "m0a", "s", 1001+seq, "done")
		}
		w.in.Delivered = f64(float64(100 + after))
		return w
	}
	for _, row := range []struct {
		name    string
		w       *rcWorld
		check   string
		served  map[string]float64
		clauses []string
		want    ClauseStatus
	}{
		{"double after move below a tenth", moved(10), "h-v-events", map[string]float64{seriesName(rcOutcomes, rcReceived): 120}, prefixed("events", "receipts", "excess"), ClauseIncomplete},
		{"double after move at a tenth", moved(12), "h-v-events", map[string]float64{seriesName(rcOutcomes, rcReceived): 124}, prefixed("events", "receipts", "excess"), ClauseFail},
		{"hand-over as delivered below 2%", handover(1), "h-v-probe", map[string]float64{seriesName(rcOutcomes, rcReceived): 101, rcHandover: 0}, prefixed("probe", "receipts", "handover"), ClauseIncomplete},
		{"hand-over as delivered at 2%", handover(2), "h-v-probe", map[string]float64{seriesName(rcOutcomes, rcReceived): 102, rcHandover: 0}, prefixed("probe", "receipts", "handover"), ClauseFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := row.w.build()
			verdicts := rcVerdicts(t, row.check, c, row.served)
			for _, id := range row.clauses {
				if v := verdicts[id]; v.Status != row.want {
					t.Errorf("%s reads %s (%s), want %s", id, v.Status, v.Detail, row.want)
				}
			}
			if len(c.Record.Shares) != 1 || (c.Record.Shares[0].Verdict == RowInsufficientEvidence) != (row.want == ClauseIncomplete) {
				t.Errorf("shares %+v", c.Record.Shares)
			}
			if h, _ := rcHarness(c, rcOutcomes, rcReceived); row.want == ClauseIncomplete && (h.Value != nil || !strings.Contains(h.Reason, "insufficient evidence")) {
				t.Errorf("delivered's harness value %+v, want none, for insufficient evidence", h)
			}
		})
	}
}

// The copy that drops the move kind of a relay start a kill caused (Verification, h-v-events)
// fails events.machine-moves, where the original record does not, and a record with no receipts
// section has no copy.
func TestTheDropMoveKindCopyFailsTheMachineMoves(t *testing.T) {
	t.Parallel()
	w := newRCWorld(t, "h-v-events")
	w.start(1, "m0a", "s", "k1", 10, "none")
	w.in.Processes[0].KilledAt = new(rcAt(5))
	w.start(6, "m1a", "s", "k2", 10, "machine")
	w.in.HarnessMoves = []HarnessMove{{Event: "kill_delivering_replica#1", SessionID: "s", To: "m1a", At: rcAt(5)}}
	c := w.build()
	section, err := c.Section()
	if err != nil {
		t.Fatal(err)
	}
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	rec.Receipts = section
	end := countersRecord(t, "h-v-events", rec, nil)
	_, original := countersReport(t, "h-v-events", end)
	transform, ok := LookupCopyKind(CopyDropMoveKind)
	if !ok {
		t.Fatalf("the copy kind %s is not registered", CopyDropMoveKind)
	}
	copied, err := transform(end)
	if err != nil {
		t.Fatal(err)
	}
	_, verdicts := countersReport(t, "h-v-events", copied)
	if original["events.machine-moves"].Status == ClauseFail || verdicts["events.machine-moves"].Status != ClauseFail || !strings.Contains(verdicts["events.machine-moves"].Detail, "k2") {
		t.Errorf("events.machine-moves reads %s on the original and %s (%s) on the copy, want a fail naming k2 on the copy alone",
			original["events.machine-moves"].Status, verdicts["events.machine-moves"].Status, verdicts["events.machine-moves"].Detail)
	}
	if _, err := transform(countersRecord(t, "h-v-events", NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false), nil)); err == nil {
		t.Error("the copy of a record with no receipts section is made")
	}
}

// Each record row of each relay carries its record's line in its listener's captured output, as
// comparison-v1's relay_record requires. A record with no line is left out of its relay, never
// written without one, and named, which leaves the records and the move kinds incomplete.
func TestEachRelayRecordRowCarriesItsLine(t *testing.T) {
	t.Parallel()
	in := headRelayInput(t)
	c := BuildReceipts(in)
	rows := 0
	for _, rel := range c.Record.Relays {
		for _, row := range rel.Records {
			rows++
			if row.Line.InstanceID != rel.Process.InstanceID || row.Line.Stream != "stderr" {
				t.Errorf("the %s row of relay %s carries the line %+v, not one of %s's output", row.Event, rel.RelayID, row.Line, rel.Process.InstanceID)
			}
		}
	}
	if rows == 0 || len(c.Record.UnlocatedRecords) != 0 {
		t.Fatalf("%d rows, unlocated %v; want the capture's rows, each with its line", rows, c.Record.UnlocatedRecords)
	}
	if err := comparisonSchemaError(t, "#/$defs/receipts", c.Record); err != nil {
		t.Errorf("the receipts violate comparison-v1: %v", err)
	}
	for clause, v := range rcVerdicts(t, "h-v-events", c, nil) {
		if strings.Contains(v.Detail, "no line") {
			t.Errorf("with every line %s reads %s (%s)", clause, v.Status, v.Detail)
		}
	}

	start := slices.IndexFunc(in.Records, func(r RelayRecord) bool { return r.Event == relayEventStart })
	unlocated := in
	unlocated.Lines = maps.Clone(in.Lines)
	delete(unlocated.Lines, recordIdentity(in.Records[start]))
	u := BuildReceipts(unlocated)
	if len(u.Record.UnlocatedRecords) != 1 || !strings.Contains(u.Record.UnlocatedRecords[0], in.Records[start].RelayID) {
		t.Fatalf("a start with no line: unlocated %v", u.Record.UnlocatedRecords)
	}
	for _, rel := range u.Record.Relays {
		if rel.RelayID == in.Records[start].RelayID && slices.ContainsFunc(rel.Records, func(row ReceiptRecordRow) bool { return row.Event == relayEventStart }) {
			t.Errorf("relay %s still writes the start that has no line", rel.RelayID)
		}
	}
	if err := comparisonSchemaError(t, "#/$defs/receipts", u.Record); err != nil {
		t.Errorf("the receipts with a record left out violate comparison-v1: %v", err)
	}
	verdicts := rcVerdicts(t, "h-v-events", u, nil)
	for _, clause := range []string{"events.records", "events.machine-moves"} {
		if v := verdicts[clause]; v.Status != ClauseIncomplete || !strings.Contains(v.Detail, "no line") {
			t.Errorf("with a start that has no line %s reads %s (%s), want incomplete for it", clause, v.Status, v.Detail)
		}
	}
}
