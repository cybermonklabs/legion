package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// bindT0 is the clock origin of the fake records, reads, deliveries and consumer infos, one clock
// for the servers and the harness unless a /varz read says otherwise.
var bindT0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// bat is bindT0 and s seconds.
func bat(s float64) time.Time { return bindT0.Add(time.Duration(s * float64(time.Second))) }

// bindSubject is the deliver subject every process of machine m0 binds its durable on.
const bindSubject = "_INBOX.m0.binding"

// fakeListener is one listener process generation of the fake records.
type fakeListener struct{ instance, machine, process string }

var (
	listenerA = fakeListener{"m0a", "m0", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	listenerB = fakeListener{"m0b", "m0", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	listenerC = fakeListener{"m1a", "m1", "cccccccccccccccccccccccccccccccc"}
)

// record is a record of the process at time at.
func (l fakeListener) record(event string, at float64) RelayRecord {
	return RelayRecord{At: bat(at), Event: event, MachineID: l.machine, Instance: l.instance, ProcessID: l.process}
}

// bind is the process's bind record id of branch, started at start, judged by a read at readAt
// from source, written half a second after it.
func (l fakeListener) bind(id, branch string, start, readAt float64, source string) RelayRecord {
	r := l.record(relayEventBind, readAt+0.5)
	r.BindID, r.Branch, r.DeliverSubject, r.ProcessStart, r.ReadAt, r.ReadAtSource = id, branch, bindSubject, new(bat(start)), new(bat(readAt)), source
	return r
}

// holderBind is a holder bind whose evidence is the durable push-bound on bindSubject, created at
// created.
func (l fakeListener) holderBind(id string, start, readAt, created float64) RelayRecord {
	r := l.bind(id, bindHolder, start, readAt, readAtConsumerInfo)
	r.HolderPushBound, r.HolderDeliverSubject, r.HolderCreated = new(true), bindSubject, new(bat(created))
	return r
}

// start is a relay start of session no gain made.
func (l fakeListener) start(session, relay string, at float64) RelayRecord {
	r := l.record(relayEventStart, at)
	r.SessionID, r.RelayID, r.RunID, r.Cause, r.LastSeq, r.MoveKind = session, relay, relay+"-run", "registration", 1, "none"
	return r
}

// gain is a relay start of session a gain of bindID made, its consumer created at created with
// delivered messages delivered.
func (l fakeListener) gain(session, relay, bindID string, at, created float64, delivered uint64) RelayRecord {
	r := l.start(session, relay, at)
	r.Cause, r.BindID, r.ConsumerCreated, r.ConsumerDelivered, r.MoveCounted = "binding", bindID, new(bat(created)), new(delivered), new(false)
	return r
}

// end is a relay end of session's relay of cause.
func (l fakeListener) end(session, relay, cause string, at float64) RelayRecord {
	r := l.record(relayEventEnd, at)
	r.SessionID, r.RelayID, r.RunID, r.Cause = session, relay, relay+"-run", cause
	return r
}

// located gives each record its line: in its process's stderr, in the order given.
func located(records ...RelayRecord) []LocatedRecord {
	out := make([]LocatedRecord, len(records))
	offsets := map[string]int64{}
	for i, r := range records {
		out[i] = LocatedRecord{RelayRecord: r, Line: RecordLine{InstanceID: r.Instance, Stream: "stderr", Offset: offsets[r.Instance]}}
		offsets[r.Instance] += 200
	}
	return out
}

// heldRead is one fake binding read of machine m0: when it started; the durable as it answered,
// push-bound or not, created at created, on bindSubject; the instances whose main listener
// connection subscribes the deliver subject; a failed durable read; and the offset of the
// servers' clock from the harness's in its /varz read, or a failed /varz read.
type heldRead struct {
	at        float64
	bound     bool
	created   float64
	holders   []string
	failed    bool
	offset    float64
	varzError bool
}

// bindingReadsOf is the binding reads reads, each read taking 0.3 s: the durable's answer at 0.05
// s on the servers' clock and 0.1 s on the harness's, then /connz, then /varz.
func bindingReadsOf(reads ...heldRead) BindingReads {
	var out BindingReads
	for _, h := range reads {
		r := BindingRead{StartedAt: bat(h.at)}
		d := BindingDurableRead{MachineID: "m0", Durable: "listener-m0", SentAt: bat(h.at)}
		if h.failed {
			d.Error = new("nats: timeout")
		} else {
			d.AnsweredAt, d.AnswerTimestamp, d.Found = new(bat(h.at+0.1)), new(bat(h.at+0.05)), true
			d.PushBound, d.Created, d.DeliverSubject = h.bound, new(bat(h.created)), bindSubject
		}
		r.Durables = []BindingDurableRead{d}
		page := ConnzRead{ServerID: "NSERVER0", Now: bat(h.at + 0.15), Connections: []ConnzConnection{
			{CID: 1, Name: "envoy-listener-session-consumers", Subscriptions: []string{"_INBOX.m0a.>"}},
		}}
		for i, instance := range h.holders {
			page.Connections = append(page.Connections, ConnzConnection{CID: uint64(10 + i), Name: "envoy-listener " + instance, Subscriptions: []string{bindSubject}})
		}
		r.Connz = []BindingConnzRead{{Server: "nats-0", SentAt: bat(h.at + 0.1), AnsweredAt: new(bat(h.at + 0.2)), Pages: []ConnzRead{page}}}
		v := BindingVarzRead{Server: "nats-0", SentAt: bat(h.at + 0.2)}
		if h.varzError {
			v.Error = new("connection refused")
		} else {
			v.AnsweredAt, v.Now = new(bat(h.at+0.3)), new(bat(h.at+0.25+h.offset))
		}
		r.Varz = []BindingVarzRead{v}
		out = append(out, r)
	}
	return out
}

// tapDeliveries is a delivery of session's consumer, generation 1, taken at each of times, its
// consumer sequences from 1.
func tapDeliveries(session string, times ...float64) []PulledDelivery {
	var out []PulledDelivery
	for i, at := range times {
		out = append(out, PulledDelivery{Reply: ReplyObservation{Taken: bat(at)}, Listener: ProgramLifetime{InstanceID: "m0a"}, Generations: []int{1},
			AckSubject: AckSubject{Stream: "ENVOY_NOTIFICATIONS", Consumer: "s-" + session, Delivered: 1, StreamSeq: uint64(100 + i), ConsumerSeq: uint64(i + 1), Stored: bat(at - 1)}})
	}
	return out
}

// bindOf is the bind record id of the comparison.
func bindOf(t *testing.T, c BindingComparison, id string) BindRecordCheck {
	t.Helper()
	i := slices.IndexFunc(c.Binds, func(b BindRecordCheck) bool { return b.BindID == id })
	if i < 0 {
		t.Fatalf("the comparison holds no bind %s: %+v", id, c.Binds)
	}
	return c.Binds[i]
}

// checkOf is the check of rule of bind, the first whose detail names relay where relay is given.
func checkOf(t *testing.T, b BindRecordCheck, rule, relay string) BindCheck {
	t.Helper()
	for _, ch := range b.Checks {
		if ch.Rule == rule && (relay == "" || strings.Contains(ch.Detail, relay)) {
			return ch
		}
	}
	t.Fatalf("bind %s has no check %s of %q: %+v", b.BindID, rule, relay, b.Checks)
	return BindCheck{}
}

// bindingVerdicts is the verdicts of events.binding-rule and events.bind-records that the judge
// reads from a record holding c and, where given, the binding series' rows.
func bindingVerdicts(t *testing.T, c BindingComparison, rows []SeriesRow) map[string]ClauseVerdict {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	rec.Binding, rec.Series = data, nonNilSlice(rows)
	if err := comparisonSchemaError(t, "#/$defs/binding", c); err != nil {
		t.Errorf("the binding comparison violates comparison-v1: %v", err)
	}
	return sideBVerdicts(t, "h-v-events", VariantNormal, countersRecord(t, "h-v-events", rec, nil), "events.binding-rule", "events.bind-records")
}

// sideBVerdicts is side B's judge's verdict of each of clauses of check from record, read as a
// run of variant.
func sideBVerdicts(t *testing.T, check, variant string, record *EndRecord, clauses ...string) map[string]ClauseVerdict {
	t.Helper()
	got, err := judgeCountersCheck(check)(context.Background(), &JudgeInput{Check: check, Variant: variant, Required: clauses, Record: record})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ClauseVerdict{}
	for _, v := range got {
		out[v.ID] = v
	}
	return out
}

// bindingSeriesRow is the binding series' row of a scrape that served served against c's count.
func bindingSeriesRow(t *testing.T, served float64, c BindingComparison) []SeriesRow {
	t.Helper()
	labels := map[string]string{"kind": "binding"}
	rows, err := CompareSeries([]ServedSample{{Program: cmdListener, InstanceID: "m0b", Series: bindingSeries, Type: "counter", Labels: labels, Value: served, Baseline: f64(0)}},
		nil, []HarnessValue{c.HarnessValue()})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// R1's rule over the bind records, each relay start joined to its bind by its bind id (rows B1 to
// B7 of the state table "Bind records"): under holder each relay the gain starts counts, under
// same none, under none a relay whose consumer was created before the process's start or has
// delivered a message; a start whose bind id no bind record holds fails the comparison; and a
// start of an earlier bind's gain written after a later bind joins its own bind. The binding
// series within 1% of the rule's count passes, beyond it fails. Beside the count, the harness's
// true, false and missed binding moves.
func TestTheBindRuleCountsEachGainsStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		records []RelayRecord
		rule    int
	}{
		{"B1: a holder bind's gain starts three relays, each counts", []RelayRecord{
			listenerB.holderBind("b1", 10, 11, 1), listenerB.gain("s1", "r1", "b1", 12, 2, 4), listenerB.gain("s2", "r2", "b1", 12, 15, 0), listenerB.gain("s3", "r3", "b1", 12, 20, 0),
		}, 3},
		{"B2: a same bind's gain starts relays, none counts", []RelayRecord{
			listenerB.bind("b0", bindNone, 10, 11, readAtStreamInfo), listenerB.bind("b1", bindSame, 10, 30, readAtStreamInfo),
			listenerB.gain("s1", "r1", "b1", 31, 2, 4), listenerB.gain("s2", "r2", "b1", 31, 5, 0),
		}, 0},
		{"B3: a none bind's relay whose consumer was created before the process's start counts", []RelayRecord{
			listenerB.bind("b1", bindNone, 10, 11, readAtStreamInfo), listenerB.gain("s1", "r1", "b1", 12, 9.9, 0),
		}, 1},
		{"B4: a none bind's relay whose consumer was created at or after the process's start and delivered nothing does not count", []RelayRecord{
			listenerB.bind("b1", bindNone, 10, 11, readAtStreamInfo), listenerB.gain("s1", "r1", "b1", 12, 10, 0), listenerB.gain("s2", "r2", "b1", 12, 10.5, 0),
		}, 0},
		{"B5: a none bind's relay whose consumer was created after the process's start and delivered a message counts", []RelayRecord{
			listenerB.bind("b1", bindNone, 10, 11, readAtStreamInfo), listenerB.gain("s1", "r1", "b1", 12, 10.5, 1),
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := BindingMoves(row.records); got.Rule != row.rule || len(got.Unjoined) != 0 {
				t.Errorf("R1's rule counts %d with unjoined starts %v, want %d", got.Rule, got.Unjoined, row.rule)
			}
			c := CompareBinding(BindingEvidence{Records: located(row.records...)})
			if c.RuleCount != row.rule || c.HarnessValue().Value == nil || *c.HarnessValue().Value != float64(row.rule) {
				t.Errorf("the comparison counts %d, the series' harness value %+v, want %d", c.RuleCount, c.HarnessValue(), row.rule)
			}
		})
	}

	t.Run("B6: a relay start whose bind id no bind record holds fails the comparison", func(t *testing.T) {
		t.Parallel()
		records := []RelayRecord{listenerB.holderBind("b1", 10, 11, 1), listenerB.gain("s1", "r1", "b1", 12, 2, 4), listenerB.gain("s2", "r2", "b9", 12, 2, 4),
			listenerA.holderBind("b8", 10, 11, 1), listenerB.gain("s3", "r3", "b8", 12, 2, 4)}
		if got := BindingMoves(records); got.Rule != 1 || !slices.Equal(got.Unjoined, []string{"r2", "r3"}) {
			t.Errorf("R1's rule counts %d with unjoined starts %v, want 1 with r2, whose bind no record holds, and r3, whose bind is another process's", got.Rule, got.Unjoined)
		}
		c := CompareBinding(BindingEvidence{Records: located(records...)})
		if len(c.UnjoinedStarts) != 2 || c.Verdict != RowFail || c.HarnessValue().Value != nil {
			t.Errorf("the comparison holds the unjoined starts %+v, verdict %s and the series' harness value %+v, want both starts, fail and no value", c.UnjoinedStarts, c.Verdict, c.HarnessValue())
		}
		if v := bindingVerdicts(t, c, nil)["events.binding-rule"]; v.Status != ClauseFail || !strings.Contains(v.Detail, "r2") {
			t.Errorf("events.binding-rule reads %s (%s), want a fail naming r2", v.Status, v.Detail)
		}
	})

	t.Run("B7: a start of the first bind's gain written after the second bind joins the first by its id", func(t *testing.T) {
		t.Parallel()
		records := []RelayRecord{listenerB.holderBind("b1", 10, 11, 1), listenerB.bind("b2", bindSame, 10, 20, readAtStreamInfo), listenerB.gain("s1", "r1", "b1", 25, 2, 4)}
		if got := BindingMoves(records); got.Rule != 1 {
			t.Errorf("R1's rule counts %d, want 1: the start joins the holder bind b1, not the later same bind", got.Rule)
		}
		c := CompareBinding(BindingEvidence{Records: located(records...)})
		if b1, b2 := bindOf(t, c, "b1"), bindOf(t, c, "b2"); len(b1.Starts) != 1 || b1.Starts[0].RelayID != "r1" || !b1.Starts[0].CountedByRule || len(b2.Starts) != 0 {
			t.Errorf("b1 holds the starts %+v and b2 %+v, want r1 counted under b1 alone", b1.Starts, b2.Starts)
		}
	})

	t.Run("the binding series within 1% of the rule's count passes, beyond it fails", func(t *testing.T) {
		t.Parallel()
		records := []RelayRecord{listenerB.holderBind("b1", 10, 11, 1)}
		for i := range 100 {
			records = append(records, listenerB.gain(fmt.Sprintf("s%d", i), fmt.Sprintf("r%d", i), "b1", 12, 2, 1))
		}
		c := CompareBinding(BindingEvidence{Records: located(records...)})
		for served, want := range map[float64]ClauseStatus{100: ClausePass, 100.5: ClausePass, 99.5: ClausePass, 102: ClauseFail, 97: ClauseFail} {
			rows := bindingSeriesRow(t, served, c)
			if v := readBindingRule(bindingRecord(t, c, rows)); v.Status != ClausePass {
				t.Errorf("served %g: the section's own reading of events.binding-rule is %s (%s), want pass: its rows hold R1's count", served, v.Status, v.Detail)
			}
			if v := bindingVerdicts(t, c, rows)["events.binding-rule"]; v.Status != want {
				t.Errorf("served %g against R1's 100: events.binding-rule reads %s (%s), want %s", served, v.Status, v.Detail, want)
			}
		}
	})

	t.Run("beside the count, the harness's true, false and missed binding moves", func(t *testing.T) {
		t.Parallel()
		// s1 and s2 ran at a, then moved to b in the same machine: true moves. s3 never ran before
		// b's holder bind counted it: a false move. s4 moved from a to b under b's later same bind,
		// which counts none: a missed move. s5 came from another machine: no binding move.
		records := []RelayRecord{
			listenerA.start("s1", "a1", 1), listenerA.start("s2", "a2", 1), listenerA.start("s4", "a4", 1), listenerC.start("s5", "c5", 1),
			listenerB.holderBind("b1", 10, 11, 0.5), listenerB.gain("s1", "r1", "b1", 12, 0.8, 3), listenerB.gain("s2", "r2", "b1", 12, 0.8, 3), listenerB.gain("s3", "r3", "b1", 12, 11, 0),
			listenerB.bind("b2", bindSame, 10, 20, readAtStreamInfo), listenerB.gain("s4", "r4", "b2", 21, 0.8, 3), listenerB.gain("s5", "r5", "b2", 21, 0.8, 3),
		}
		got := BindingMoves(records)
		if got.Rule != 3 || got.True != 3 || got.False != 1 || got.Missed != 1 || !maps.Equal(got.TrueMoveRelays, map[string]bool{"r1": true, "r2": true, "r4": true}) {
			t.Errorf("BindingMoves gives %+v, want R1's 3, the true moves r1, r2 and r4, the false r3 and the missed r4", got)
		}
		c := CompareBinding(BindingEvidence{Records: located(records...)})
		if c.TrueMoves != 3 || c.FalseMoves != 1 || c.MissedMoves != 1 {
			t.Errorf("the comparison reports %d true, %d false and %d missed moves, want 3, 1 and 1", c.TrueMoves, c.FalseMoves, c.MissedMoves)
		}
	})
}

// bindingRecord is a comparison of h-v-events holding c and rows.
func bindingRecord(t *testing.T, c BindingComparison, rows []SeriesRow) *ComparisonRecord {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	rec.Binding, rec.Series = data, rows
	return rec
}

// readsEvidence is the evidence of one bind record checked against reads, with its process b
// started at 9 and every process of m0 known to the driver.
func readsEvidence(records []RelayRecord, reads ...heldRead) BindingEvidence {
	return BindingEvidence{Records: located(records...), Reads: bindingReadsOf(reads...), Processes: []BindingProcess{
		{Instance: listenerA.instance, MachineID: "m0", ProcessID: listenerA.process}, {Instance: listenerB.instance, MachineID: "m0", ProcessID: listenerB.process},
		{Instance: listenerC.instance, MachineID: "m1", ProcessID: listenerC.process},
	}}
}

// Each bind record and each relay start joined to it agrees with the harness's own observations
// (rows B8 to B18 of the state table "Bind records", on fake records, fake binding reads, a fake
// delivery tap and fake /varz reads): a holder record's evidence matches the durable as a read
// around the judgment saw it, with another process's one connection on the deliver subject, or
// with none or more than one, which names the holder ambiguously; a none record, and a same
// record, which also follows an earlier bind of its process, agree with the reads unless both
// show one other process holding the binding with one creation time and that process neither
// stopped nor wrote a binding_lost relay end between them; each carried creation time is the
// server's, read after the start with no recreation between; each carried delivered count lies
// between the tap's deliveries before the judging read less the margin and those by the start;
// the margin is 1 s plus the largest /varz offset; a judgment timed by a stream info read is
// checked between the last read before the process's start and the first after that read; and a
// missing surrounding read or a missing clock sample is incomplete. On the head capture, the
// rolling restart's holder bind agrees with the reads around it and its gain's start carries the
// server's creation time.
func TestEachBindRecordAgreesWithTheHarnessReads(t *testing.T) {
	t.Parallel()
	aHolds := func(at float64) heldRead { return heldRead{at: at, bound: true, created: 1, holders: []string{"m0a"}} }
	holder := listenerB.holderBind("b1", 9, 10, 1)
	recordsVerdict := func(t *testing.T, ev BindingEvidence) ClauseVerdict {
		t.Helper()
		return bindingVerdicts(t, CompareBinding(ev), nil)["events.bind-records"]
	}
	for _, row := range []struct {
		name      string
		ev        BindingEvidence
		want      ClauseStatus
		detail    string
		ambiguous bool
	}{
		{"a holder record whose evidence matches the reads around it, held by another process, agrees", readsEvidence([]RelayRecord{holder}, aHolds(9.5), aHolds(10.5)), ClausePass, "", false},
		{"B8: in the read that matches its evidence the only connection is the recording process's own", readsEvidence([]RelayRecord{holder},
			heldRead{at: 9.5, bound: true, created: 1, holders: []string{"m0b"}}, heldRead{at: 10.5, bound: true, created: 1, holders: []string{"m0b"}}), ClauseFail, "recording process", false},
		{"B9: its evidence's creation time matches the durable in neither read", readsEvidence([]RelayRecord{listenerB.holderBind("b1", 9, 10, 2)}, aHolds(9.5), aHolds(10.5)), ClauseFail, "neither read", false},
		{"B9: in the reads with its deliver subject and creation time the durable is not push-bound", readsEvidence([]RelayRecord{holder},
			heldRead{at: 9.5, created: 1, holders: []string{"m0a"}}, heldRead{at: 10.5, created: 1, holders: []string{"m0a"}}), ClauseFail, "neither read", false},
		{"B17: the read that matches its evidence names no connection on the deliver subject", readsEvidence([]RelayRecord{holder},
			heldRead{at: 9.5, bound: true, created: 1}, heldRead{at: 10.5, bound: true, created: 1}), ClausePass, "", true},
		{"B17: the read that matches its evidence names two connections on the deliver subject", readsEvidence([]RelayRecord{holder},
			heldRead{at: 9.5, bound: true, created: 1, holders: []string{"m0a", "m1a"}}, heldRead{at: 10.5, created: 1}), ClausePass, "", true},
		{"B10: a none record whose reads both show another process holding with one creation time, which neither stopped nor lost the binding", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 9, 10, readAtConsumerInfo)}, aHolds(9.5), aHolds(10.5)), ClauseFail, "neither stopped nor wrote a binding_lost", false},
		{"B11: a none record whose reads both show another holder that wrote a binding_lost relay end between them", readsEvidence(
			[]RelayRecord{listenerA.end("s1", "a1", "binding_lost", 10.2), listenerB.bind("b1", bindNone, 9, 10, readAtConsumerInfo)}, aHolds(9.5), aHolds(10.5)), ClausePass, "", false},
		{"B11: a none record whose other holder stopped between the reads", func() BindingEvidence {
			ev := readsEvidence([]RelayRecord{listenerB.bind("b1", bindNone, 9, 10, readAtConsumerInfo)}, aHolds(9.5), aHolds(10.5))
			ev.Processes[0].StoppedAt = new(bat(10.2))
			return ev
		}(), ClausePass, "", false},
		{"a none record whose reads show the durable created again between them agrees", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 9, 10, readAtConsumerInfo)}, aHolds(9.5), heldRead{at: 10.5, bound: true, created: 10.1, holders: []string{"m0a"}}), ClausePass, "", false},
		{"B12: a same record with no earlier bind of its process", readsEvidence([]RelayRecord{listenerB.bind("b2", bindSame, 9, 10, readAtStreamInfo)},
			heldRead{at: 8.5}, heldRead{at: 10.5}), ClauseFail, "no earlier bind", false},
		{"a same record that follows an earlier bind of its process, with reads that show no other holder, agrees", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 9, 9.2, readAtStreamInfo), listenerB.bind("b2", bindSame, 9, 20, readAtStreamInfo)},
			heldRead{at: 8.5}, heldRead{at: 9.5, bound: true, created: 9.3, holders: []string{"m0b"}}, heldRead{at: 20.5, bound: true, created: 9.3, holders: []string{"m0b"}}), ClausePass, "", false},
		{"a same record that follows an earlier bind, whose reads both show another process holding throughout, fails", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 9, 9.2, readAtStreamInfo), listenerB.bind("b2", bindSame, 9, 20, readAtConsumerInfo)},
			heldRead{at: 8.5}, heldRead{at: 9.5}, aHolds(19.5), aHolds(20.5)), ClauseFail, "neither stopped nor wrote a binding_lost", false},
		{"a same record that follows an earlier bind, whose other holder wrote a binding_lost relay end between the reads, agrees", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 9, 9.2, readAtStreamInfo), listenerA.end("s1", "a1", "binding_lost", 20.1), listenerB.bind("b2", bindSame, 9, 20, readAtConsumerInfo)},
			heldRead{at: 8.5}, heldRead{at: 9.5}, aHolds(19.5), aHolds(20.5)), ClausePass, "", false},
		{"B18: a judgment timed by the stream read after a not-found answer is checked between the last read before the process's start and the first after that read", readsEvidence(
			[]RelayRecord{listenerB.bind("b1", bindNone, 5, 10, readAtStreamInfo)}, heldRead{at: 4.5}, aHolds(7), aHolds(10.5)), ClausePass, "", false},
		{"no binding read after the judgment is incomplete", readsEvidence([]RelayRecord{holder}, aHolds(9.5)), ClauseIncomplete, "after", false},
		{"the read just before the judgment that failed is incomplete", readsEvidence([]RelayRecord{holder}, aHolds(8.5), heldRead{at: 9.5, failed: true}, aHolds(10.5)), ClauseIncomplete, "no answer", false},
		{"no /varz read that measured the clock offset is incomplete", readsEvidence([]RelayRecord{holder},
			heldRead{at: 9.5, bound: true, created: 1, holders: []string{"m0a"}, varzError: true}, heldRead{at: 10.5, bound: true, created: 1, holders: []string{"m0a"}, varzError: true}), ClauseIncomplete, "clock offset", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := CompareBinding(row.ev)
			if v := recordsVerdict(t, row.ev); v.Status != row.want || row.detail != "" && !strings.Contains(v.Detail, row.detail) {
				t.Errorf("events.bind-records reads %s (%s), want %s naming %q", v.Status, v.Detail, row.want, row.detail)
			}
			if got := slices.ContainsFunc(c.Binds, func(b BindRecordCheck) bool { return b.AmbiguousHolder }); got != row.ambiguous {
				t.Errorf("a bind reports an ambiguous holder: %v, want %v (%+v)", got, row.ambiguous, c.Binds)
			}
		})
	}

	// The carried values of a gain's start: b's holder bind judged at 10 from a consumer info
	// answer, its gain starting s1's relay at 11; the tap saw s1's consumer deliver at 2, 4, 6,
	// 8.7 and 10.5; the server's consumer info of s1, read at 12, says it was created at 3.
	startEvidence := func(created float64, delivered uint64, offset float64) BindingEvidence {
		ev := readsEvidence([]RelayRecord{holder, listenerB.gain("s1", "r1", "b1", 11, created, delivered)},
			heldRead{at: 9.5, bound: true, created: 1, holders: []string{"m0a"}, offset: offset}, aHolds(10.5))
		ev.Deliveries = tapDeliveries("s1", 2, 4, 6, 8.7, 10.5)
		ev.Consumers = []BindingConsumerRead{{Consumer: "s-s1", AnsweredAt: bat(12), Created: bat(3)}}
		return ev
	}
	for _, row := range []struct {
		name string
		ev   BindingEvidence
		want ClauseStatus
		rule string
	}{
		{"B13: a carried creation time equal to the server's agrees", startEvidence(3, 4, 0), ClausePass, ""},
		{"B13: a carried creation time other than the server's fails", startEvidence(3.5, 4, 0), ClauseFail, bindRuleStartCreation},
		{"B14: a carried delivered count below the tap's deliveries before the judging read less the margin fails", startEvidence(3, 3, 0), ClauseFail, bindRuleStartDelivered},
		{"B14: a carried delivered count above the tap's deliveries by the start fails", startEvidence(3, 6, 0), ClauseFail, bindRuleStartDelivered},
		{"B14: a carried delivered count between the two agrees", startEvidence(3, 5, 0), ClausePass, ""},
		{"B14: a delivery the tap left between two generations counts toward the upper bound alone, so a count below the settled deliveries before the read still fails", func() BindingEvidence {
			ev := startEvidence(3, 2, 0)
			ev.Deliveries[2].Generations = []int{1, 2}
			return ev
		}(), ClauseFail, bindRuleStartDelivered},
		{"B14: a delivery the tap left between two generations counts toward the upper bound alone, so it lowers the lower bound by one", func() BindingEvidence {
			ev := startEvidence(3, 3, 0)
			ev.Deliveries[2].Generations = []int{1, 2}
			return ev
		}(), ClausePass, ""},
		{"B14: a carried count above every delivery that can be of the generation still fails", func() BindingEvidence {
			ev := startEvidence(3, 6, 0)
			ev.Deliveries[2].Generations = []int{1, 2}
			return ev
		}(), ClauseFail, bindRuleStartDelivered},
		{"B15: a /varz offset of 0.4 s makes the margin 1.4 s, so the delivery at 8.7 is no longer before the read less the margin", startEvidence(3, 3, 0.4), ClausePass, ""},
		{"B16: a consumer advisory of a recreation between the start and the harness's read is incomplete", func() BindingEvidence {
			ev := startEvidence(3, 4, 0)
			ev.Advisories = []AdvisoryObservation{{Event: "CREATED", ConsumerAdvisory: ConsumerAdvisory{Type: "io.nats.jetstream.advisory.v1.consumer_action", ID: "a1", Timestamp: bat(11.5), Stream: "ENVOY_NOTIFICATIONS", Consumer: "s-s1", Action: "CREATE"}}}
			return ev
		}(), ClauseIncomplete, bindRuleStartCreation},
		{"no read of the consumer's info after the start is incomplete", func() BindingEvidence {
			ev := startEvidence(3, 4, 0)
			ev.Consumers[0].AnsweredAt = bat(10.9)
			return ev
		}(), ClauseIncomplete, bindRuleStartCreation},
		{"an incomplete delivery tap is incomplete", func() BindingEvidence {
			ev := startEvidence(3, 4, 0)
			ev.TapErr = ErrTapIncomplete
			return ev
		}(), ClauseIncomplete, bindRuleStartDelivered},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := CompareBinding(row.ev)
			if v := recordsVerdict(t, row.ev); v.Status != row.want {
				t.Errorf("events.bind-records reads %s (%s), want %s", v.Status, v.Detail, row.want)
			}
			if row.rule != "" {
				if ch := checkOf(t, bindOf(t, c, "b1"), row.rule, "r1"); string(ch.Verdict) != string(row.want) {
					t.Errorf("the check %s reads %s (%s), want %s", row.rule, ch.Verdict, ch.Detail, row.want)
				}
			}
		})
	}
	t.Run("B15: the margin is 1 s plus the largest offset a /varz read measured", func(t *testing.T) {
		t.Parallel()
		c := CompareBinding(startEvidence(3, 4, 0.4))
		if c.Clock.LargestOffsetS < 0.399 || c.Clock.LargestOffsetS > 0.401 || c.Clock.MarginS < 1.399 || c.Clock.MarginS > 1.401 {
			t.Errorf("the clock is %+v, want an offset of 0.4 s and a margin of 1.4 s", c.Clock)
		}
		if s := bindOf(t, c, "b1").Starts[0]; s.TapDeliveredBeforeRead == nil || *s.TapDeliveredBeforeRead != 3 || *s.TapDeliveredByStart != 5 {
			t.Errorf("the start's tap counts are %v and %v, want 3 before 10 less 1.4 s and 5 by the start", s.TapDeliveredBeforeRead, s.TapDeliveredByStart)
		}
	})
	t.Run("B18: the delivered count's lower bound counts the deliveries before the process's start less the margin", func(t *testing.T) {
		t.Parallel()
		ev := readsEvidence([]RelayRecord{listenerB.bind("b1", bindNone, 5, 10, readAtStreamInfo), listenerB.gain("s1", "r1", "b1", 11, 3, 1)}, heldRead{at: 4.5}, heldRead{at: 10.5})
		ev.Deliveries = tapDeliveries("s1", 3, 4.5, 6, 8)
		ev.Consumers = []BindingConsumerRead{{Consumer: "s-s1", AnsweredAt: bat(12), Created: bat(3)}}
		if v := recordsVerdict(t, ev); v.Status != ClausePass {
			t.Errorf("a delivered count of 1, the deliveries before the start at 5 less 1 s, reads %s (%s), want pass", v.Status, v.Detail)
		}
		s := bindOf(t, CompareBinding(ev), "b1").Starts[0]
		if s.TapDeliveredBeforeRead == nil || *s.TapDeliveredBeforeRead != 1 || *s.TapDeliveredByStart != 4 {
			t.Errorf("the start's tap counts are %v and %v, want 1 before the process's start less the margin and 4 by the start", s.TapDeliveredBeforeRead, s.TapDeliveredByStart)
		}
	})

	t.Run("the head capture's rolling restart: m1b's holder bind agrees with the reads around it, and its gain carries the server's creation time", func(t *testing.T) {
		t.Parallel()
		var records []LocatedRecord
		for _, instance := range []string{"m1a", "m1b"} {
			dir := headCapture + "/processes/" + instance
			_, got, err := ReadRelayLog(instance, "stderr", capturedFixture(t, dir+"/stderr"))
			if err != nil {
				t.Fatal(err)
			}
			records = append(records, got...)
		}
		var reads BindingReads
		for _, step := range []string{"1-one-process-holds", "2-two-processes-run", "3-after-the-holders-stop", "4-moved-session"} {
			reads = append(reads, capturedBindingRead(t, headCapture+"/binding-reads/"+step, "machine-1"))
		}
		var moved struct {
			Created time.Time `json:"created"`
		}
		if err := json.Unmarshal(capturedFixture(t, headCapture+"/binding-reads/4-moved-session/consumer-info-s-cap-rel-a.json"), &moved); err != nil {
			t.Fatal(err)
		}
		ev := BindingEvidence{Records: records, Reads: reads, Consumers: []BindingConsumerRead{{Consumer: "s-cap-rel-a", AnsweredAt: reads[3].StartedAt, Created: moved.Created}},
			Processes: []BindingProcess{{Instance: "m1a", MachineID: "machine-1", ProcessID: "47ec6fc14eb9bd4ff5006b76665f2def"}, {Instance: "m1b", MachineID: "machine-1", ProcessID: "0eb2bb36a994e7b91c68be30e2df2a15"}}}
		c := CompareBinding(ev)
		b := bindOf(t, c, "OQe60Jf7HgZsL1cHS76buX")
		if ch := checkOf(t, b, bindRuleHolderEvidence, ""); ch.Verdict != RowPass || !strings.Contains(ch.Detail, "m1a") || b.AmbiguousHolder {
			t.Errorf("m1b's holder bind's evidence check reads %s (%s), ambiguous %v; want a pass held by m1a", ch.Verdict, ch.Detail, b.AmbiguousHolder)
		}
		if ch := checkOf(t, b, bindRuleNoOtherHolder, ""); ch.Verdict != RowFail {
			t.Errorf("the reads around m1b's judgment, both showing m1a holding the binding, read %s (%s), want the fail a none or same branch would meet", ch.Verdict, ch.Detail)
		}
		if ch := checkOf(t, b, bindRuleStartCreation, "OQe60Jf7HgZsL1cHS76cGE"); ch.Verdict != RowPass {
			t.Errorf("the gain's start's creation check reads %s (%s), want pass", ch.Verdict, ch.Detail)
		}
		if len(b.Starts) != 1 || !b.Starts[0].CountedByRule || c.RuleCount != 1 || c.TrueMoves != 1 || c.FalseMoves != 0 || c.MissedMoves != 0 {
			t.Errorf("the capture gives %d starts under m1b's bind, R1's count %d and %d true, %d false and %d missed moves; want cap-rel-a's start counted, a true move", len(b.Starts), c.RuleCount,
				c.TrueMoves, c.FalseMoves, c.MissedMoves)
		}
	})
}

// capturedBindingRead is the binding read of machine the head capture holds in dir: the binding
// durable's consumer info, every server's /connz pages and /varz, between the host clock's reads
// before and after them.
func capturedBindingRead(t *testing.T, dir, machine string) BindingRead {
	t.Helper()
	clock := func(name string) time.Time {
		at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(capturedFixture(t, dir+"/"+name))))
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	before, after := clock("clock-before.txt"), clock("clock-after.txt")
	answer, err := ParseBindingDurable(capturedFixture(t, dir+"/consumer-info-listener-"+machine+".json"))
	if err != nil {
		t.Fatal(err)
	}
	d := BindingDurableRead{MachineID: machine, Durable: "listener-" + machine, SentAt: before, AnsweredAt: new(after), Found: answer.Found, PushBound: answer.PushBound,
		DeliverSubject: answer.DeliverSubject, AnswerTimestamp: new(answer.Timestamp)}
	if answer.Found {
		d.Created = new(answer.Created)
	}
	r := BindingRead{StartedAt: before, Durables: []BindingDurableRead{d}}
	for n := range 3 {
		var page ConnzRead
		if err := json.Unmarshal(capturedFixture(t, fmt.Sprintf("%s/connz-server-%d-offset-0.json", dir, n)), &page); err != nil {
			t.Fatal(err)
		}
		r.Connz = append(r.Connz, BindingConnzRead{Server: fmt.Sprintf("nats-%d", n), SentAt: before, AnsweredAt: new(after), Pages: []ConnzRead{page}})
		var varz struct {
			Now time.Time `json:"now"`
		}
		if err := json.Unmarshal(capturedFixture(t, fmt.Sprintf("%s/varz-server-%d.json", dir, n)), &varz); err != nil {
			t.Fatal(err)
		}
		r.Varz = append(r.Varz, BindingVarzRead{Server: fmt.Sprintf("nats-%d", n), SentAt: before, AnsweredAt: new(after), Now: new(varz.Now)})
	}
	return r
}

// plantedEvidence is the binding evidence of a never-relayed control's restart on machine m0: a,
// the old holder, bound with no holder at 0.5 and relays the ordinary sessions s1 and s2; b, the
// replacement started at 20, judges its holder bind from the durable's info answer at 21 and,
// once a stops at 30, its gain starts s1, s2 and the planted p1 and p2, whose consumers were
// created after b's start and delivered nothing. Where contradicted, both reads around b's
// judgment show a holding the binding, so a none branch would not agree with them; otherwise the
// read after it sees the durable released.
func plantedEvidence(contradicted bool) BindingEvidence {
	after := heldRead{at: 21.5, created: 0.2}
	if contradicted {
		after = heldRead{at: 21.5, bound: true, created: 0.2, holders: []string{"m0a"}}
	}
	ev := readsEvidence([]RelayRecord{
		listenerA.bind("a0", bindNone, 0, 0.5, readAtStreamInfo), listenerA.start("s1", "a1", 1), listenerA.start("s2", "a2", 2),
		listenerB.holderBind("b1", 20, 21, 0.2),
		listenerB.gain("s1", "r1", "b1", 31, 1, 5), listenerB.gain("s2", "r2", "b1", 31, 2, 3), listenerB.gain("p1", "r3", "b1", 31, 25, 0), listenerB.gain("p2", "r4", "b1", 31, 25, 0),
	}, heldRead{at: -0.5}, heldRead{at: 1, bound: true, created: 0.2, holders: []string{"m0a"}}, heldRead{at: 20.5, bound: true, created: 0.2, holders: []string{"m0a"}}, after)
	ev.Processes[0].StoppedAt = new(bat(30))
	ev.Deliveries = append(tapDeliveries("s1", 3, 4, 5, 6, 7), tapDeliveries("s2", 3, 4, 5)...)
	for session, created := range map[string]float64{"s1": 1, "s2": 2, "p1": 25, "p2": 25} {
		ev.Consumers = append(ev.Consumers, BindingConsumerRead{Consumer: "s-" + session, AnsweredAt: bat(32), Created: bat(created)})
	}
	ev.Series = f64(4)
	return ev
}

// plantedRecord is the never-relayed control's record of h-v-events: the binding comparison of
// plantedEvidence with the series' row the listeners served, 4, and the population nr.
func plantedRecord(t *testing.T, contradicted bool, nr NeverRelayed) *EndRecord {
	t.Helper()
	c := CompareBinding(plantedEvidence(contradicted))
	rec := bindingRecord(t, c, bindingSeriesRow(t, 4, c))
	data, err := json.Marshal(nr)
	if err != nil {
		t.Fatal(err)
	}
	rec.NeverRelayed = data
	return countersRecord(t, "h-v-events", rec, func(m jobj) {
		m["run"].(jobj)["variant"], m["run"].(jobj)["must_pass"] = VariantUnrelayedPlant, true
	})
}

// plantClauses are the clauses of h-v-events the binding copies change or keep.
var plantClauses = []string{"events.binding-rule", "events.bind-records", "events.unrelayed-population"}

// failing is each of plantClauses that verdicts do not pass, in plantClauses' order, with any
// that pass named apart.
func failing(t *testing.T, verdicts map[string]ClauseVerdict) []string {
	t.Helper()
	out := []string{}
	for _, id := range plantClauses {
		switch v := verdicts[id]; v.Status {
		case ClausePass:
		case ClauseFail:
			out = append(out, id)
		default:
			t.Errorf("%s reads %s (%s), want a pass or a fail", id, v.Status, v.Detail)
		}
	}
	return out
}

// The copies of h-v-events' never-relayed control, on a record the test writes: each first needs
// the original's valid complete never-relayed population, and none rescues a failed one. The
// original passes events.binding-rule, events.bind-records and events.unrelayed-population. The
// copy that expects the harness's own binding moves fails events.binding-rule; the copy that
// changes the restart's bind record to none fails it too, and events.bind-records only where the
// unchanged reads around the judgment contradict a none branch; the copy that sets to 0 the
// carried delivered count of a start whose consumer the tap saw deliver before the judging read
// less the margin, and the copy that adds a same record by a process that bound before between two
// reads showing another process holding the binding throughout, each fail events.bind-records;
// each copy names those exact failures as its own expect_fail, keeps the population passing and
// leaves its original unchanged.
func TestTheBindingCopiesFail(t *testing.T) {
	t.Parallel()
	original := plantedRecord(t, true, validNeverRelayed("p1", "p2"))
	if got := failing(t, sideBVerdicts(t, "h-v-events", VariantUnrelayedPlant, original, plantClauses...)); len(got) != 0 {
		t.Fatalf("the original record fails %v, want each of %v passing", got, plantClauses)
	}
	if err := comparisonSchemaError(t, "#/$defs/never_relayed", validNeverRelayed("p1", "p2")); err != nil {
		t.Errorf("the population violates comparison-v1: %v", err)
	}
	for _, row := range []struct {
		kind         string
		contradicted bool
		want         []string
	}{
		{CopyOwnMoves, true, []string{"events.binding-rule"}},
		{CopyBranchNone, true, []string{"events.binding-rule", "events.bind-records"}},
		{CopyBranchNone, false, []string{"events.binding-rule"}},
		{CopyZeroDelivered, true, []string{"events.bind-records"}},
		{CopyAddedSame, true, []string{"events.bind-records"}},
	} {
		t.Run(fmt.Sprintf("%s, the reads contradicting a none branch %v", row.kind, row.contradicted), func(t *testing.T) {
			t.Parallel()
			rec := plantedRecord(t, row.contradicted, validNeverRelayed("p1", "p2"))
			if got := failing(t, sideBVerdicts(t, "h-v-events", VariantUnrelayedPlant, rec, plantClauses...)); len(got) != 0 {
				t.Fatalf("the original record fails %v", got)
			}
			before, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			transform, ok := LookupCopyKind(row.kind)
			if !ok {
				t.Fatalf("the copy kind %s is not registered", row.kind)
			}
			clone, err := deepCopyRecord(rec)
			if err != nil {
				t.Fatal(err)
			}
			copied, err := transform(clone)
			if err != nil {
				t.Fatalf("the copy %s: %v", row.kind, err)
			}
			if got := failing(t, sideBVerdicts(t, "h-v-events", VariantUnrelayedPlant, copied, plantClauses...)); !slices.Equal(got, row.want) {
				t.Errorf("the copy %s fails %v, want %v", row.kind, got, row.want)
			}
			if !slices.Equal(copied.Run.ExpectFail, row.want) || copied.Run.MustPass {
				t.Errorf("the copy %s expects %v with must_pass %v, want %v and no must_pass", row.kind, copied.Run.ExpectFail, copied.Run.MustPass, row.want)
			}
			if after, _ := json.Marshal(rec); string(after) != string(before) {
				t.Errorf("the copy %s changed its original", row.kind)
			}
		})
	}
	t.Run("a failed or missing population is rescued by no copy", func(t *testing.T) {
		t.Parallel()
		failed := validNeverRelayed("p1", "p2")
		failed.EarlierRecords = []NeverRelayedRecord{{InstanceID: "m0a", SessionID: "p1", Event: relayEventStart, Line: RecordLine{InstanceID: "m0a", Stream: "stderr", Offset: 4096}}}
		for _, kind := range countersCopyKinds {
			transform, _ := LookupCopyKind(kind)
			for name, rec := range map[string]*EndRecord{"an earlier record of a planted id": plantedRecord(t, true, failed), "no record": {}} {
				if _, err := transform(rec); err == nil || !strings.Contains(err.Error(), "never-relayed population") {
					t.Errorf("the copy %s of a record with %s makes a copy, or its error names no population: %v", kind, name, err)
				}
			}
		}
	})
}
