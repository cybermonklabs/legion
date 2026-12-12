package envoyload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
)

// validNeverRelayed is a population of planted, admitted after the final drain: armed at the old
// holder m0a and at the earlier m1a, each planted id engaged at m0a, both earlier outputs complete
// with their relay log on and both positive witnesses, no earlier record of a planted id, and the
// count at least a tenth of the restart's moves.
func validNeverRelayed(planted ...string) NeverRelayed {
	sorted := slices.Sorted(slices.Values(planted))
	nr := NeverRelayed{PlantedIDs: planted, AdmissionStage: AdmissionPostDrain, Count: new(len(planted)), RestartMoves: len(planted) + 2, EarlierRecords: []NeverRelayedRecord{},
		Verdict: RowPass, Failures: []string{}}
	for _, l := range []fakeListener{listenerA, listenerC} {
		nr.Arm = append(nr.Arm, NeverRelayedArm{InstanceID: l.instance, ProcessID: new(l.process), ArmedIDs: sorted, Count: len(planted), AcknowledgedAt: bat(15)})
		nr.Spool = append(nr.Spool, NeverRelayedSpool{InstanceID: l.instance, Complete: true, Parts: 2, HashesMatch: true, Wait: true, EOFStdout: true, EOFStderr: true, Flushed: true,
			RelayLogOn: true, PositiveBind: true, PositiveRelay: true})
	}
	for _, id := range planted {
		nr.Engaged = append(nr.Engaged, NeverRelayedEngaged{InstanceID: listenerA.instance, SessionID: id, State: engagedState, FirstAttemptAt: new(bat(19))})
	}
	return nr
}

// neverRelayedVerdict is events.unrelayed-population's verdict from a record holding nr.
func neverRelayedVerdict(t *testing.T, nr NeverRelayed) ClauseVerdict {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	data, err := json.Marshal(nr)
	if err != nil {
		t.Fatal(err)
	}
	rec.NeverRelayed = data
	return readNeverRelayed(rec)
}

// plantCapture is the head capture's never-relayed plant (testdata/captured/README.md, "Side B's
// head capture"): its processes' directory, the planted ids, the old holder and the replacement.
const plantCapture = headCapture + "/binding-never-relayed"

// capturedObjects reads a captured object by its path under testdata/captured, the object
// generation "1", and refuses any other.
type capturedObjects map[string][]byte

func (o capturedObjects) ReadObject(_ context.Context, object, generation string) ([]byte, error) {
	data, ok := o[object]
	if !ok || generation != "1" {
		return nil, fmt.Errorf("no object %s of generation %s", object, generation)
	}
	return data, nil
}

func (capturedObjects) ListObjects(context.Context, string) ([]ObjectInfo, error) { return nil, nil }

// capturedOutputOf is the finalized process_output the head capture's manifest of the process in
// dir gives (its exit.json), each stream's file an object of objects. The capture's spool writes a
// stream's file whole once it reaches EOF, so a stream at EOF is flushed.
func capturedOutputOf(t *testing.T, dir string, objects capturedObjects) ProcessOutput {
	t.Helper()
	var exit struct {
		ExitedAt   time.Time `json:"exited_at"`
		WaitStatus int       `json:"wait_status"`
		Streams    map[string]struct {
			Path  string `json:"path"`
			Parts []struct {
				Index  int    `json:"index"`
				Offset int64  `json:"offset"`
				Length int64  `json:"length"`
				SHA256 string `json:"sha256"`
			} `json:"parts"`
			Bytes int64 `json:"bytes"`
			EOF   bool  `json:"eof"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(capturedFixture(t, dir+"/exit.json"), &exit); err != nil {
		t.Fatal(err)
	}
	out := ProcessOutput{Program: programListener, InstanceID: dir[strings.LastIndex(dir, "/")+1:], WaitResult: &WaitResult{At: exit.ExitedAt, ExitCode: new(exit.WaitStatus)}}
	for _, name := range []string{"stdout", "stderr"} {
		s := exit.Streams[name]
		object := headCapture + "/" + s.Path
		objects[object] = capturedFixture(t, object)
		st := OutputStream{Stream: name, Bytes: s.Bytes, EOF: s.EOF, Flushed: s.EOF, Errors: []StreamError{}}
		for _, p := range s.Parts {
			st.Parts = append(st.Parts, OutputPart{Index: p.Index, Offset: p.Offset, Length: p.Length, Object: object, ObjectGeneration: "1", SHA256: p.SHA256})
		}
		out.Streams = append(out.Streams, st)
	}
	return out
}

// capturedJSON decodes into v the JSON body of a captured `curl -sS -i` answer.
func capturedJSON(t *testing.T, rel string, v any) {
	t.Helper()
	if err := json.Unmarshal(readCapturedAnswer(t, rel).body, v); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

// capturedPlantEvidence is the armed plant of the head capture, finalized after the drain: m3a,
// the old holder, and m5a, the third earlier replica, each armed and relaying an ordinary session;
// m3b, the unarmed replacement; the old holder's report before its SIGTERM; and the restart's
// four moves, cap-ref-3's and the three planted ids'.
func capturedPlantEvidence(t *testing.T) (NeverRelayedEvidence, capturedObjects) {
	t.Helper()
	var plant struct {
		Planted []string `json:"planted"`
	}
	if err := json.Unmarshal(capturedFixture(t, plantCapture+"/u1-planted.json"), &plant); err != nil {
		t.Fatal(err)
	}
	objects := capturedObjects{}
	ev := NeverRelayedEvidence{Stage: AdmissionPostDrain, Planted: plant.Planted, OldHolder: "m3a", Replacement: "m3b", Reader: objects, RestartMoves: 4,
		Listeners: []ListenerGeneration{{Instance: "m3a", RelayLog: true, LiveAtArm: true}, {Instance: "m5a", RelayLog: true, LiveAtArm: true}, {Instance: "m3b", RelayLog: true}}}
	for _, instance := range []string{"m3a", "m5a", "m3b"} {
		ev.Outputs = append(ev.Outputs, capturedOutputOf(t, plantCapture+"/processes/"+instance, objects))
	}
	for _, instance := range []string{"m3a", "m5a"} {
		var ack listenertest.StartHoldAck
		capturedJSON(t, plantCapture+"/u2-arm-"+instance+".http", &ack)
		ev.Arms = append(ev.Arms, ArmAcknowledgement{Ack: ack, At: time.Date(2026, 12, 12, 8, 39, 18, 0, time.UTC)})
	}
	var report listenertest.StartHoldReport
	capturedJSON(t, plantCapture+"/u7-report-m3a.http", &report)
	ev.Engaged = &report
	return ev, objects
}

// rewrite is a copy of the stream of output named stream holding data in place of its bytes, as
// one part whose manifest names data's length and SHA-256, stored in objects.
func rewrite(output ProcessOutput, stream string, data []byte, objects capturedObjects) ProcessOutput {
	output.Streams = slices.Clone(output.Streams)
	i := slices.IndexFunc(output.Streams, func(s OutputStream) bool { return s.Stream == stream })
	object := "rewritten/" + output.InstanceID + "/" + stream
	objects[object] = data
	sum := sha256.Sum256(data)
	output.Streams[i].Parts = []OutputPart{{Index: 0, Offset: 0, Length: int64(len(data)), Object: object, ObjectGeneration: "1", SHA256: hex.EncodeToString(sum[:])}}
	output.Streams[i].Bytes = int64(len(data))
	return output
}

// The population of the head capture's armed plant is admitted after the final drain from the
// real manifests and streams of m3a, the old holder, m5a, the third earlier replica, and m3b, the
// unarmed replacement: three never-relayed sessions against the restart's four moves. Each copy of
// that evidence with one missing part, an offset gap, a hash mismatch, a missing stream or
// process output, an absent EOF, Wait or flush, the relay log off, or no positive witness leaves
// the population incomplete, never read as an absence of records; a missing arm or engaged
// report, admission at the setup stage, a generation outside the inventory, or any earlier relay
// record of a planted id fails it, even with the remaining ids above the floor. No copy admits a
// count.
func TestUnrelayedPopulationRequiresCompleteR7Evidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("the captured plant's population is admitted after the final drain", func(t *testing.T) {
		t.Parallel()
		ev, _ := capturedPlantEvidence(t)
		nr := AdmitNeverRelayed(ctx, ev)
		if nr.Verdict != RowPass || nr.Count == nil || *nr.Count != 3 || len(nr.Spool) != 2 || len(nr.Arm) != 2 || len(nr.Engaged) != 3 || len(nr.EarlierRecords) != 0 {
			t.Fatalf("the captured plant admits %+v, want three never-relayed sessions from m3a's and m5a's complete outputs", nr)
		}
		if err := comparisonSchemaError(t, "#/$defs/never_relayed", nr); err != nil {
			t.Errorf("the admitted population violates comparison-v1: %v", err)
		}
		if v := neverRelayedVerdict(t, nr); v.Status != ClausePass {
			t.Errorf("events.unrelayed-population reads %s (%s), want pass", v.Status, v.Detail)
		}
	})
	output := func(ev NeverRelayedEvidence, instance string) int {
		return slices.IndexFunc(ev.Outputs, func(o ProcessOutput) bool { return o.InstanceID == instance })
	}
	stream := func(ev *NeverRelayedEvidence, instance, name string) *OutputStream {
		o := &ev.Outputs[output(*ev, instance)]
		o.Streams = slices.Clone(o.Streams)
		return &o.Streams[slices.IndexFunc(o.Streams, func(s OutputStream) bool { return s.Stream == name })]
	}
	for _, row := range []struct {
		name   string
		change func(t *testing.T, ev *NeverRelayedEvidence, objects capturedObjects)
		want   ClauseStatus
		detail string
	}{
		{"a missing part", func(_ *testing.T, ev *NeverRelayedEvidence, objects capturedObjects) {
			delete(objects, plantCapture+"/processes/m5a/stderr")
		}, ClauseIncomplete, "does not read"},
		{"an offset gap", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			s := stream(ev, "m3a", "stderr")
			s.Parts = slices.Clone(s.Parts)
			s.Parts[0].Offset = 1
		}, ClauseIncomplete, "at byte 1"},
		{"a hash mismatch", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			s := stream(ev, "m3a", "stderr")
			s.Parts = slices.Clone(s.Parts)
			s.Parts[0].SHA256 = strings.Repeat("0", 64)
		}, ClauseIncomplete, "SHA-256"},
		{"a missing stream", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			o := &ev.Outputs[output(*ev, "m5a")]
			o.Streams = slices.DeleteFunc(slices.Clone(o.Streams), func(s OutputStream) bool { return s.Stream == "stdout" })
		}, ClauseIncomplete, "not captured"},
		{"a missing process output", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			ev.Outputs = slices.Delete(slices.Clone(ev.Outputs), output(*ev, "m5a"), output(*ev, "m5a")+1)
		}, ClauseIncomplete, "no process output"},
		{"an absent EOF", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			stream(ev, "m3a", "stderr").EOF = false
		}, ClauseIncomplete, "EOF"},
		{"an absent flush", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			stream(ev, "m5a", "stderr").Flushed = false
		}, ClauseIncomplete, "flushed"},
		{"an absent Wait", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			ev.Outputs[output(*ev, "m5a")].WaitResult = nil
		}, ClauseIncomplete, "Wait"},
		{"the relay log off", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			ev.Listeners = slices.Clone(ev.Listeners)
			ev.Listeners[1].RelayLog = false
		}, ClauseIncomplete, "setting off"},
		{"no positive witness", func(t *testing.T, ev *NeverRelayedEvidence, objects capturedObjects) {
			var kept []byte
			for line := range strings.Lines(string(capturedFixture(t, plantCapture+"/processes/m5a/stderr"))) {
				if !strings.Contains(line, relayRecordMessage) {
					kept = append(kept, line...)
				}
			}
			ev.Outputs[output(*ev, "m5a")] = rewrite(ev.Outputs[output(*ev, "m5a")], "stderr", kept, objects)
		}, ClauseIncomplete, "demonstrates no record stream"},
		{"a missing arm acknowledgement", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) { ev.Arms = ev.Arms[:1] }, ClauseFail, "no arm acknowledgement"},
		{"a missing engaged report", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) { ev.Engaged = nil }, ClauseFail, "engaged report"},
		{"admission at the setup stage", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) { ev.Stage = AdmissionSetup }, ClauseFail, "final drain"},
		{"a generation outside the inventory", func(_ *testing.T, ev *NeverRelayedEvidence, _ capturedObjects) {
			extra := ev.Outputs[output(*ev, "m5a")]
			extra.InstanceID = "m5z"
			ev.Outputs = append(slices.Clone(ev.Outputs), extra)
		}, ClauseFail, "inventory"},
		{"an earlier relay record of one planted id, the other two above the floor", func(t *testing.T, ev *NeverRelayedEvidence, objects capturedObjects) {
			m3b := capturedFixture(t, plantCapture+"/processes/m3b/stderr")
			planted := capturedLine(t, m3b, `"event":"relay_start"`, `"session_id":"`+ev.Planted[0]+`"`)
			var line map[string]any
			if err := json.Unmarshal([]byte(planted), &line); err != nil {
				t.Fatal(err)
			}
			m5a := capturedListenerLog(t, plantCapture+"/processes/m5a")
			line["machine_id"], line["instance"], line["process_id"], line["cause"], line["move_kind"] = m5a.MachineID, "m5a", m5a.ProcessID, "cache", "none"
			for _, field := range []string{"bind_id", "consumer_created", "consumer_delivered", "move_counted"} {
				delete(line, field)
			}
			added, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			data := append(slices.Clone(capturedFixture(t, plantCapture+"/processes/m5a/stderr")), append(added, '\n')...)
			ev.Outputs[output(*ev, "m5a")] = rewrite(ev.Outputs[output(*ev, "m5a")], "stderr", data, objects)
			ev.RestartMoves = 2
		}, ClauseFail, "relay_start record of the planted id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ev, objects := capturedPlantEvidence(t)
			ev.Outputs = slices.Clone(ev.Outputs)
			row.change(t, &ev, objects)
			nr := AdmitNeverRelayed(ctx, ev)
			if nr.Count != nil {
				t.Errorf("the copy admits %d never-relayed sessions, want none", *nr.Count)
			}
			if v := neverRelayedVerdict(t, nr); v.Status != row.want || !strings.Contains(v.Detail, row.detail) {
				t.Errorf("events.unrelayed-population reads %s (%s), want %s naming %q", v.Status, v.Detail, row.want, row.detail)
			}
		})
	}
}

// The head capture's unarmed regression: with no gate armed, the old holder m4a takes the fresh
// sessions' registrations and writes a relay start of cause cache for each, with nothing ever
// delivered, before the replacement m4b binds and relays them. Those earlier records fail the
// population: none of the three qualifies, none is trimmed away, and no count is admitted.
func TestAnOldHoldersEmptyRelayDoesNotQualifyAsNeverRelayed(t *testing.T) {
	t.Parallel()
	const dir = plantCapture + "/unarmed"
	var fresh struct {
		Fresh []string `json:"fresh"`
	}
	if err := json.Unmarshal(capturedFixture(t, dir+"/fresh.json"), &fresh); err != nil {
		t.Fatal(err)
	}
	objects := capturedObjects{}
	m4a := capturedListenerLog(t, dir+"/processes/m4a")
	ev := NeverRelayedEvidence{Stage: AdmissionPostDrain, Planted: fresh.Fresh, OldHolder: "m4a", Replacement: "m4b", Reader: objects, RestartMoves: 4,
		Listeners: []ListenerGeneration{{Instance: "m4a", RelayLog: true, LiveAtArm: true}, {Instance: "m4b", RelayLog: true}},
		Arms:      []ArmAcknowledgement{{Ack: listenertest.StartHoldAck{Gate: listenertest.GateRelayBeforeFirstStart, Instance: "m4a", ProcessID: m4a.ProcessID, SessionIDs: slices.Sorted(slices.Values(fresh.Fresh)), Count: 3}, At: time.Date(2026, 12, 12, 8, 39, 23, 0, time.UTC)}},
		Engaged:   &listenertest.StartHoldReport{Gate: listenertest.GateRelayBeforeFirstStart, Instance: "m4a", ProcessID: m4a.ProcessID}}
	for _, id := range fresh.Fresh {
		ev.Engaged.Holds = append(ev.Engaged.Holds, listenertest.StartHold{SessionID: id, Engaged: true, FirstAttempt: new(time.Date(2026, 12, 12, 8, 39, 24, 0, time.UTC)), Attempts: 1})
	}
	for _, instance := range []string{"m4a", "m4b"} {
		ev.Outputs = append(ev.Outputs, capturedOutputOf(t, dir+"/processes/"+instance, objects))
	}
	nr := AdmitNeverRelayed(context.Background(), ev)
	var starts []string
	for _, r := range nr.EarlierRecords {
		if r.InstanceID == "m4a" && r.Event == relayEventStart {
			starts = append(starts, r.SessionID)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(starts)), slices.Sorted(slices.Values(fresh.Fresh))) || nr.Count != nil || nr.Verdict != RowFail {
		t.Errorf("the unarmed plant gives the earlier relay starts %v, count %v and verdict %s; want each fresh id's start at m4a, no count and a fail", starts, nr.Count, nr.Verdict)
	}
	if v := neverRelayedVerdict(t, nr); v.Status != ClauseFail || !strings.Contains(v.Detail, "m4a wrote a relay_start record") {
		t.Errorf("events.unrelayed-population reads %s (%s), want a fail naming m4a's relay starts", v.Status, v.Detail)
	}
}
