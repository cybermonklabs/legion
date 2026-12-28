package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type faultStages struct{ arm, act, finalize, disarm error }

func runPlantedFault(t *testing.T, e *EventContext, event ScheduledEvent, load func(), cut func() faultCut) (EventRecord, faultStages) {
	t.Helper()
	ctx := context.Background()
	fault, err := startPlantedFault(e, event)
	if err != nil {
		t.Fatal(err)
	}
	var stages faultStages
	stages.arm = fault.arm(ctx)
	if stages.arm == nil {
		if load != nil {
			load()
		}
		start := e.now()
		for _, act := range fault.acts(0) {
			if err := e.sleep(ctx, start.Add(act.At).Sub(e.now())); err != nil {
				t.Fatal(err)
			}
			if stages.act = act.Run(ctx); stages.act != nil {
				break
			}
		}
	}
	stages.finalize = fault.finalize(ctx, cut())
	stages.disarm = fault.disarm()
	record := fault.record()
	if err := e.sleep(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := fault.disarm(); err != nil {
		t.Errorf("a second disarm: %v", err)
	}
	again := fault.record()
	first, _ := json.Marshal(record.Fields["boundaries"])
	second, _ := json.Marshal(again.Fields["boundaries"])
	if !bytes.Equal(first, second) || len(again.Evidence) != len(record.Evidence) {
		t.Errorf("a second disarm changed the record: boundaries %s then %s, %d then %d evidence entries", first, second, len(record.Evidence), len(again.Evidence))
	}
	return record, stages
}

func faultTestCut(e *EventContext, frames []FrameTranscript, counts StorageToReceiptSummary) faultCut {
	now := e.now()
	return faultCut{Frames: frames, Counts: counts, Away: sessionAbsences{}, MeasuredFrom: now.Add(-3 * time.Second),
		WorkloadStoppedAt: now.Add(-2 * time.Second), SettledAt: now.Add(-time.Second), ComparisonCutAt: now}
}

func faultTestMetrics(n int64) []byte {
	return []byte("# TYPE " + deliveredMetric + " counter\n" + deliveredSeries + " " + strconv.FormatInt(n, 10) + "\n")
}

func faultTestRef(name string, body []byte) ObjectRef {
	return ObjectRef{Object: "reads/" + name, Bytes: uint64(len(body)), SHA256: sha256Hex(body), ObjectGeneration: "1"}
}

func faultEvidence(record EventRecord, kind string) (string, bool) {
	for _, evidence := range record.Evidence {
		if evidence.Kind == kind {
			return evidence.Detail, true
		}
	}
	return "", false
}

func requireFaultRecordSchema(t *testing.T, def string, record EventRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/"+def).Validate(value); err != nil {
		t.Errorf("the record violates $defs.%s:\n%v\n%s", def, err, data)
	}
}

func TestEachPlantedFaultIsMadeAndCompared(t *testing.T) {
	t.Parallel()
	for _, fault := range plantedFaults {
		name := fault.name
		for _, observed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/observed=%t", name, observed), func(t *testing.T) {
				t.Parallel()
				e, s, _ := newEventTestContext(t, 2)
				sessions := s
				var injectCalls, metricReads int
				faults := &FaultContext{
					DropBuild:    func(int) (any, error) { return map[string]any{"tags": []string{dropBuildTag}}, nil },
					DropStreamID: func(context.Context) (string, error) { return "stream-a", nil },
					ReadListenerDiscards: func(context.Context) ([]StoredDiscard, error) {
						if !observed {
							return nil, nil
						}
						now := e.now()
						return []StoredDiscard{
							{InstanceID: "r1", MachineID: "m1", ProcessID: "41", SessionID: dropTestSession, StreamID: "stream-a", StreamSeq: 1, Subject: "notifications.agent." + dropTestSession, StoredAt: now.Add(-3 * time.Second), At: now, Delivered: 1, AckSent: true},
							{InstanceID: "r1", MachineID: "m1", ProcessID: "41", SessionID: dropTestSession, StreamID: "stream-a", StreamSeq: 1, Subject: "notifications.agent." + dropTestSession, StoredAt: now.Add(-3 * time.Second), At: now, Delivered: 2, AckSent: true},
							{InstanceID: "r1", MachineID: "m1", ProcessID: "41", SessionID: dropTestSession, StreamID: "stream-a", StreamSeq: 3, Subject: "notifications.agent." + dropTestSession, StoredAt: now.Add(-3 * time.Second), At: now, Delivered: 1, AckSent: true},
						}, nil
					},
					CountAtSendBuild: func() (any, error) {
						injectCalls++
						return map[string]any{"program": programListener, "tags": []string{faultBuildTag}}, nil
					},
					ReadListenerMetrics: func(_ context.Context, when string) ([]ListenerMetricsRead, error) {
						metricReads++
						count := int64(10)
						if when == "after" {
							count = 12
							if observed {
								count = 14
							}
						}
						body := faultTestMetrics(count)
						return []ListenerMetricsRead{{InstanceID: "r1", AskedAt: e.now(), At: e.now(), Body: body, Object: faultTestRef("r1-"+when, body)}}, nil
					},
				}
				outcome := "accepted"
				if name == "lost_publish_answer" && observed {
					outcome = "unknown"
				}
				fake := &storeFaultFake{e: e, name: name, outcomes: []string{outcome}, shown: observed,
					stored:    []FaultMessage{{Send: new(0), StreamSeq: 1, Subject: "notifications.agent.s0", EventID: "effect-1"}},
					committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 1, Found: true, EventID: "effect-1"}}}}
				e.Faults = withStoreFault(faults, fake)
				if maker, found := LookupEventMaker(name); !found || RegisteredEventMakers()[name] != "fault" {
					t.Fatalf("fault %s has no registered maker", name)
				} else if refused, err := maker(context.Background(), e, ScheduledEvent{Name: name}); err == nil || refused.Outcome != "refused" || !strings.Contains(err.Error(), "planted fault") {
					t.Fatalf("the maker planted %s as an event: %+v %v", name, refused, err)
				}

				load := func() {
					for i := range 4 {
						id := fmt.Sprintf("s%d", i%2)
						spec := s.specs[id]
						if spec.Policy.Absent {
							continue
						}
						for delivered := 1; delivered <= 2; delivered++ {
							if name != "drop_after_storage" || !observed || i%2 != 0 {
								sessions.frames = append(sessions.frames, FrameTranscript{SessionID: id, ListenerInstance: spec.Listener, StreamID: "stream-a", StreamSeq: uint64(i + 1), EventID: fmt.Sprintf("effect-%d", i+1),
									Delivered: delivered, ReceivedAt: e.now(), AnsweredAt: e.now(), AnswerWord: bus.RelayReplyReceived})
							}
						}
					}
				}
				cut := func() faultCut {
					counts := StorageToReceiptSummary{Stored: 4, Eligible: 4, Delivered: 4}
					if observed {
						counts.Delivered, counts.Lost = 2, 2
					}
					c := faultTestCut(e, s.Transcripts(), counts)
					c.Registrations = []RegistrationTranscript{faultTestGap("s0", c.ComparisonCutAt, observed)}
					if name == "drop_after_storage" {
						c.StreamID = "stream-a"
						for i := range c.Frames {
							c.Frames[i].SessionID = strings.Replace(c.Frames[i].SessionID, "s", harnessdrop.SessionPrefix+"0000000", 1)
						}
						for i := range 4 {
							id := scheduleSessionID(i % 2)
							d := LostDelivery{SessionID: id, StreamSeq: uint64(i + 1), Subject: "notifications.agent." + id, StoredAt: c.MeasuredFrom}
							c.Eligible = append(c.Eligible, d)
							c.Stored = append(c.Stored, StoredMessage{StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt})
							if observed && i%2 == 0 {
								c.Lost = append(c.Lost, d)
							}
						}
					}
					if name == "count_at_send" {
						c.AfterMetrics, c.AfterMetricsErr = faults.ReadListenerMetrics(context.Background(), "after")
					}
					return c
				}
				record, stages := runPlantedFault(t, e, ScheduledEvent{Name: name, Params: map[string]any{"every": 2, "absent_share": 0.5}}, load, cut)
				if stages.arm != nil || stages.act != nil || stages.disarm != nil {
					t.Fatalf("a stage failed: %+v", stages)
				}
				if observed != (stages.finalize == nil) {
					t.Fatalf("fault observed=%t, finalize error=%v, record=%+v", observed, stages.finalize, record)
				}
				if record.Fields["fault_seen"] != observed || len(record.Evidence) == 0 || record.EndedAt == nil {
					t.Fatalf("missing fault comparison evidence: %+v", record)
				}
				if observed && record.Outcome != "made" || !observed && record.Outcome != "failed" {
					t.Fatalf("fault outcome: %s", record.Outcome)
				}
				boundaries, _ := record.Fields["boundaries"].(faultBoundaries)
				if boundaries.ArmedAt == nil || boundaries.ComparisonCutAt == nil || boundaries.RemovedAt == nil || *record.EndedAt != *boundaries.RemovedAt {
					t.Fatalf("the record's boundaries are %+v and it ended at %v, want it armed, cut and removed, ending at its removal", boundaries, record.EndedAt)
				}
				switch name {
				case "drop_after_storage":
					if observed && (record.Fields["dropped"] != 2 || record.Fields["lost"] != 2 || record.Fields["discarded_attempts"] != 3) {
						t.Fatalf("drop comparison: %+v", record.Fields)
					}
					requireFaultRecordSchema(t, "drop_after_storage_fault", record)
				case "count_at_send":
					if injectCalls != 1 || metricReads != 3 || record.Fields["distinct_receipts"] != int64(2) {
						t.Fatalf("counter comparison: %+v build checks=%d reads=%d", record.Fields, injectCalls, metricReads)
					}
					if !s.specs["s0"].Policy.Absent || s.specs["s1"].Policy.Absent {
						t.Fatalf("the fault made the sessions %+v absent; want s0 alone", s.specs)
					}
					if removal, ok := faultEvidence(record, "fault_removal"); !ok || !strings.Contains(removal, faultBuildTag) {
						t.Fatalf("the record does not say the build carries the fault: %+v", record.Evidence)
					}
					requireFaultRecordSchema(t, "count_at_send_fault", record)
				default:
					if fake.steps == 0 {
						t.Fatal("fault was compared without being made")
					}
					for _, field := range []string{"sender_status", "recipient_transcript", "committed_effect", "agree", "detected"} {
						if _, ok := record.Fields[field]; !ok {
							t.Fatalf("missing observation %s", field)
						}
					}
					if record.Fields["agree"] != true {
						t.Fatalf("matching outside effects disagree: %+v", record.Fields)
					}
					requireFaultRecordSchema(t, "store_fault", record)
				}
			})
		}
	}
}

// count_at_send compares each listener's delivered count in its two raw /metrics bodies with the
// distinct receipts of the frames that listener sent whose answers lie between its two reads, and
// sums both over the listeners: a frame of another listener, or answered before the first read or
// after the second, counts none. Its snapshots are every stored body. A build without the tag, a
// refused /metrics read, a body without the delivered series and a listener with one read are
// refused, each failing the record with what it holds.
func TestTheCountAtSendFaultSumsItsListenersBetweenTheirReads(t *testing.T) {
	t.Parallel()
	type setup struct {
		e       *EventContext
		s       *eventTestSessions
		reads   map[string]int
		advance func() time.Time
	}
	newSetup := func(t *testing.T, counts map[string]map[string]string, build error, refuse map[string]error) (*setup, *FaultContext) {
		e, s, _ := newEventTestContext(t, 4)
		x := &setup{e: e, s: s, reads: map[string]int{}}
		x.advance = func() time.Time {
			_ = e.sleep(context.Background(), time.Second)
			return e.now()
		}
		faults := &FaultContext{
			CountAtSendBuild: func() (any, error) {
				if build != nil {
					return nil, build
				}
				return map[string]any{"program": programListener, "tags": []string{faultBuildTag}, "binary_sha256": strings.Repeat("a", 64)}, nil
			},
			ReadListenerMetrics: func(_ context.Context, when string) ([]ListenerMetricsRead, error) {
				x.reads[when]++
				if err := refuse[when]; err != nil {
					return nil, err
				}
				var reads []ListenerMetricsRead
				for _, instance := range []string{"r0", "r1"} {
					value, ok := counts[when][instance]
					if !ok {
						continue
					}
					body, asked := []byte("# TYPE "+deliveredMetric+" counter\n"+value), e.now()
					reads = append(reads, ListenerMetricsRead{InstanceID: instance, AskedAt: asked, At: x.advance(), Body: body, Object: faultTestRef(instance+"-"+when, body)})
				}
				return reads, nil
			},
		}
		e.Faults = faults
		return x, faults
	}
	series := func(n int) string { return deliveredSeries + " " + strconv.Itoa(n) + "\n" }
	full := map[string]map[string]string{"before": {"r0": series(1), "r1": series(2)}, "start": {"r0": series(10), "r1": series(20)}, "after": {"r0": series(15), "r1": series(24)}}
	run := func(t *testing.T, x *setup, faults *FaultContext) (EventRecord, faultStages) {
		var early time.Time
		return runPlantedFault(t, x.e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.25}}, func() {
			early = x.advance()
			x.advance()
		}, func() faultCut {
			late := x.advance()
			after, afterErr := faults.ReadListenerMetrics(context.Background(), "after")
			past := x.advance()
			frame := func(session, listener string, seq uint64, word string, at time.Time) FrameTranscript {
				return FrameTranscript{SessionID: session, ListenerInstance: listener, StreamSeq: seq, ReceivedAt: at, AnsweredAt: at, AnswerWord: word}
			}
			frames := []FrameTranscript{
				frame("s3", "r0", 1, bus.RelayReplyReceived, early),
				frame("s3", "r0", 2, bus.RelayReplyReceived, late),
				frame("s3", "r0", 3, bus.RelayReplyDone, late),
				frame("s3", "r0", 3, bus.RelayReplyReceived, late),
				frame("s1", "r1", 4, bus.RelayReplyReceived, late),
				frame("s1", "r1", 5, bus.RelayReplyDone, late),
				frame("s1", "r1", 6, bus.RelayReplyReceived, late),
				frame("s1", "r1", 7, bus.RelayReplyReceived, past),
				frame("s2", "r2", 8, bus.RelayReplyReceived, late),
			}
			c := faultTestCut(x.e, frames, StorageToReceiptSummary{})
			c.Away = sessionAbsences{"s0": {{}}}
			c.AfterMetrics, c.AfterMetricsErr = after, afterErr
			return c
		})
	}

	t.Run("two listeners summed between their reads", func(t *testing.T) {
		t.Parallel()
		x, faults := newSetup(t, full, nil, nil)
		record, stages := run(t, x, faults)
		if stages.arm != nil || stages.finalize != nil || stages.disarm != nil {
			t.Fatalf("a stage failed: %+v", stages)
		}
		counter, _ := record.Fields["delivered_counter"].(map[string]int64)
		if record.Fields["distinct_receipts"] != int64(5) || record.Fields["excess"] != int64(4) || counter["before"] != 30 || counter["after"] != 39 || counter["delta"] != 9 || record.Fields["fault_seen"] != true {
			t.Errorf("the comparison holds %+v, want 5 receipts (2 of r0, 3 of r1) against a delta of 9 (30 to 39), an excess of 4", record.Fields)
		}
		snapshots, _ := record.Fields["snapshots"].([]ObjectRef)
		var objects []string
		for _, ref := range snapshots {
			objects = append(objects, ref.Object)
		}
		if want := []string{"reads/r0-before", "reads/r1-before", "reads/r0-start", "reads/r1-start", "reads/r0-after", "reads/r1-after"}; !slices.Equal(objects, want) {
			t.Errorf("the snapshots are %v, want each stored body: %v", objects, want)
		}
		detail, _ := faultEvidence(record, "count_at_send_observations")
		var observations []countAtSendListener
		if err := json.Unmarshal([]byte(detail), &observations); err != nil {
			t.Fatal(err)
		}
		if len(observations) != 2 || observations[0].InstanceID != "r0" || observations[0].Observation.DistinctReceipts != 2 || observations[0].Observation.DeliveredDelta != 5 ||
			observations[1].InstanceID != "r1" || observations[1].Observation.DistinctReceipts != 3 || observations[1].Observation.DeliveredDelta != 4 {
			t.Errorf("the listeners' observations are %+v, want r0's 2 receipts against 5 and r1's 3 against 4", observations)
		}
		if !x.s.specs["s0"].Policy.Absent || x.s.specs["s1"].Policy.Absent || x.reads["before"] != 1 {
			t.Errorf("the sessions are %+v after %d reads before; want s0 alone absent and one read", x.s.specs, x.reads["before"])
		}
		if _, ok := faultEvidence(record, "count_at_send_build"); !ok {
			t.Error("the record does not name the tagged build")
		}
		requireFaultRecordSchema(t, "count_at_send_fault", record)
	})

	for _, row := range []struct {
		name    string
		counts  map[string]map[string]string
		build   error
		refuse  map[string]error
		stage   string
		err     string
		removed bool
		objects int
	}{
		{"a build without the tag", full, errors.New("count_at_send: listener r0 runs the listener build with tags [], without " + faultBuildTag), nil, "arm", faultBuildTag, false, 0},
		{"a refused /metrics read before", full, nil, map[string]error{"before": errors.New("http://r0.example/metrics: 404 not found")}, "arm", "404", true, 2},
		{"a refused /metrics read after", full, nil, map[string]error{"after": errors.New("http://r1.example/metrics: 503 unavailable")}, "finalize", "after the window", true, 4},
		{"a refused /metrics read at the window's start", full, nil, map[string]error{"start": errors.New("http://r1.example/metrics: 503 unavailable")}, "act", "503", true, 4},
		{"an after body without the delivered series", map[string]map[string]string{"before": full["before"], "start": full["start"], "after": {"r0": series(15), "r1": "other_total 1\n"}}, nil, nil, "finalize", "listener r1", true, 6},
		{"a listener with no read after", map[string]map[string]string{"before": full["before"], "start": full["start"], "after": {"r0": series(15)}}, nil, nil, "finalize", "listener r1 has no /metrics read after", true, 5},
		{"a listener with no read at the window's start", map[string]map[string]string{"before": full["before"], "start": {"r0": series(10)}, "after": full["after"]}, nil, nil, "finalize", "listener r1 has no /metrics read at the window's start", true, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x, faults := newSetup(t, row.counts, row.build, row.refuse)
			record, stages := run(t, x, faults)
			failed := map[string]error{"arm": stages.arm, "act": stages.act, "finalize": stages.finalize}[row.stage]
			if failed == nil || !strings.Contains(failed.Error(), row.err) || stages.disarm != nil {
				t.Fatalf("stages %+v, want %s to fail naming %q", stages, row.stage, row.err)
			}
			boundaries, _ := record.Fields["boundaries"].(faultBoundaries)
			snapshots, _ := record.Fields["snapshots"].([]ObjectRef)
			if record.Outcome != "failed" || record.Error == nil || !strings.Contains(*record.Error, row.err) || record.Fields["fault_seen"] == true ||
				(boundaries.RemovedAt != nil) != row.removed || len(snapshots) != row.objects {
				t.Errorf("the record is %+v with boundaries %+v; want it failed with its error, removed %t, and %d snapshots", record, boundaries, row.removed, row.objects)
			}
			if row.build != nil && (x.reads["before"] != 0 || x.s.specs["s0"].Policy.Absent) {
				t.Errorf("a build without the tag read /metrics %d times and made sessions absent: %+v", x.reads["before"], x.s.specs)
			}
		})
	}
}

// The count_at_send fault compares the listener's delivered count with the successful receipts of
// the frames the listener sent in its window alone, as the listener counts them
// (cmd/listener/delivery_identity.go, replyCountedLocked): each delivery with a received or a done
// that went out counts once, however many of its frames do. A frame answered before the measured
// window counts none, and nor does what the listener counted in the ramp, and so do a progress, a nak, a silent session's frame
// and an answer that did not go out.
func TestTheCountAtSendFaultCountsEachOfItsDeliveriesSuccessfulReceiptOnce(t *testing.T) {
	t.Parallel()
	type frameAnswer struct{ word, err string }
	received, done, nak := frameAnswer{word: bus.RelayReplyReceived}, frameAnswer{word: bus.RelayReplyDone}, frameAnswer{word: bus.RelayReplyNak}
	s1 := [][]frameAnswer{
		2: {received},
		3: {received, done},
		4: {done},
		5: {nak, received},
		6: {{word: bus.RelayReplyProgress}},
		7: {nak},
		8: {{}},
		9: {{word: bus.RelayReplyReceived, err: "nats: connection closed"}},
	}
	for _, row := range []struct {
		name     string
		ramp     int64
		delta    int64
		excess   int64
		observed bool
	}{
		{"a listener that counts each receipt", 3, 4, 0, false},
		{"a listener that counts each frame it sends", 3, 11, 7, true},
		{"a listener that counts wrongly in the ramp alone", 20, 4, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 2)
			readAt := func() time.Time {
				_ = e.sleep(context.Background(), time.Second)
				return e.now()
			}
			e.Faults = &FaultContext{
				CountAtSendBuild: func() (any, error) { return map[string]any{"tags": []string{faultBuildTag}}, nil },
				ReadListenerMetrics: func(_ context.Context, when string) ([]ListenerMetricsRead, error) {
					count := map[string]int64{"before": 10, "start": 10 + row.ramp, "after": 10 + row.ramp + row.delta}[when]
					body, asked := faultTestMetrics(count), readAt()
					return []ListenerMetricsRead{{InstanceID: "r1", AskedAt: asked, At: readAt(), Body: body, Object: faultTestRef("r1-"+when, body)}}, nil
				},
			}
			load := func() {
				at := e.now()
				for i, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone, bus.RelayReplyReceived} {
					s.frames = append(s.frames, FrameTranscript{SessionID: "s1", ListenerInstance: "r1", StreamSeq: uint64(100 + i), ReceivedAt: at, AnsweredAt: at, AnswerWord: word})
				}
			}
			measured := func() {
				at := readAt()
				for seq, answers := range s1 {
					for _, a := range answers {
						frame := FrameTranscript{SessionID: "s1", ListenerInstance: "r1", StreamSeq: uint64(seq), ReceivedAt: at, AnswerWord: a.word, AnswerErr: a.err}
						if a.word != "" {
							frame.AnsweredAt = at
						}
						s.frames = append(s.frames, frame)
					}
				}
			}
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.5}}, load, func() faultCut {
				measured()
				after, err := e.Faults.ReadListenerMetrics(context.Background(), "after")
				c := faultTestCut(e, s.Transcripts(), StorageToReceiptSummary{})
				c.AfterMetrics, c.AfterMetricsErr = after, err
				return c
			})
			if stages.arm != nil || row.observed != (stages.finalize == nil) {
				t.Fatalf("observed=%t, stages %+v, fields=%v", row.observed, stages, record.Fields)
			}
			if !s.specs["s0"].Policy.Absent || s.specs["s1"].Policy.Absent {
				t.Fatalf("the fault made the sessions %+v absent; want s0 alone", s.specs)
			}
			if record.Fields["distinct_receipts"] != int64(4) || record.Fields["excess"] != row.excess || record.Fields["fault_seen"] != row.observed {
				t.Errorf("the comparison reads %v distinct receipts, an excess of %v and fault_seen %v; want 4, %v and %t",
					record.Fields["distinct_receipts"], record.Fields["excess"], record.Fields["fault_seen"], row.excess, row.observed)
			}
		})
	}
}

type storeFaultFake struct {
	e                      *EventContext
	name                   string
	outcomes               []string
	stored                 []FaultMessage
	shown                  bool
	committed              StoreFaultCommitted
	readErr                error
	stepErr                error
	hop                    func(*HopAnswer)
	loweredAt              time.Time
	steps, reads, restores int
	sentAt, readAt         time.Time
}

func (f *storeFaultFake) injector() StoreFaultInjector {
	ctx := context.Background()
	in := StoreFaultInjector{Steps: []StoreFaultStep{{Run: func(_ context.Context, act *StoreFaultAct) error {
		f.steps++
		if f.stepErr != nil {
			return f.stepErr
		}
		act.Target, act.Role, act.Marker = "s0", "load-role-0", "fault "+f.name
		if f.name == "expired_or_restored_stream" {
			act.Resume = &FaultResume{StreamID: "stream-a", Seq: faultTestResume}
		}
		for i, outcome := range f.outcomes {
			_ = f.e.sleep(ctx, time.Second)
			f.sentAt = f.e.now()
			act.Sends = append(act.Sends, FaultSend{N: i, Session: "s2", To: "s0", Outcome: outcome, At: f.sentAt})
		}
		act.Stored = slices.Clone(f.stored)
		switch f.name {
		case "lost_publish_answer":
			act.ListenerStatus = &HopAnswer{Method: http.MethodPost, Path: "/v1/messages/publish", ForwardedAt: act.ActedAt, Status: http.StatusOK, AnsweredAt: new(f.sentAt), CutAt: f.sentAt}
			if f.hop != nil {
				f.hop(act.ListenerStatus)
			}
		case "paused_former_holder", "role_transfer_unread_mail":
			act.HoldersBefore = &RoleClaimRead{Role: act.Role, Key: act.Role, Found: true, Holder: "s0", Revision: 1, At: act.ActedAt}
			act.HoldersAfter = &RoleClaimRead{Role: act.Role, Key: act.Role, Found: true, Holder: "s1", Revision: 2, At: f.sentAt}
			act.Claim = &FaultClaim{Session: "s1", Role: act.Role, At: f.sentAt, FormerHolderDisconnected: f.shown && f.name == "paused_former_holder"}
			if f.name == "role_transfer_unread_mail" {
				act.Unread = &SessionConsumerRead{Session: "s0", Consumer: "s-s0", At: f.sentAt}
				if f.shown {
					act.Unread.Unread = len(f.stored)
				}
			}
		}
		return nil
	}}}}
	if f.name == "expired_or_restored_stream" {
		in.Steps = append(in.Steps, StoreFaultStep{After: faultExpiryWait, Run: func(_ context.Context, act *StoreFaultAct) error {
			f.steps++
			read := &StreamExpiryRead{FirstSeqBefore: 1, FirstSeqAfter: 1, MaxAgeSet: faultExpiryAge, DuplicatesSet: faultExpiryAge,
				LoweredAt: f.e.now(), ReadAt: f.e.now(), Gone: []uint64{}, Remaining: []uint64{}}
			for _, m := range act.Stored {
				if f.shown {
					read.Gone, read.FirstSeqAfter = append(read.Gone, m.StreamSeq), max(read.FirstSeqAfter, m.StreamSeq+1)
				} else {
					read.Remaining = append(read.Remaining, m.StreamSeq)
				}
			}
			act.Expiry, f.loweredAt = read, read.LoweredAt
			return nil
		}})
	}
	in.Committed = func(context.Context, StoreFaultAct) (StoreFaultCommitted, error) {
		f.reads++
		_ = f.e.sleep(ctx, time.Second)
		f.readAt = f.e.now()
		read := f.committed
		read.Messages, read.Copies, read.At = nonNilSlice(read.Messages), nonNilSlice(read.Copies), f.readAt
		if f.name == "expired_or_restored_stream" {
			read.MaxAge = &MaxAgeRestoreRead{Restored: true, Reads: 1, At: f.readAt}
		}
		return read, f.readErr
	}
	in.Restore = func(context.Context, StoreFaultAct) error {
		f.restores++
		return nil
	}
	return in
}

func withStoreFault(faults *FaultContext, fake *storeFaultFake) *FaultContext {
	switch fake.name {
	case "lost_publish_answer":
		faults.LosePublishAnswer = fake.injector()
	case "paused_former_holder":
		faults.PauseFormerHolder = fake.injector()
	case "role_transfer_unread_mail":
		faults.TransferUnreadMail = fake.injector()
	case "expired_or_restored_stream":
		faults.ExpireStream = fake.injector()
	}
	return faults
}

const faultTestResume = 5

func faultTestGap(session string, at time.Time, told bool) RegistrationTranscript {
	return RegistrationTranscript{SessionID: session, At: at, GapAnswer: told, Status: http.StatusOK, ResumePresent: true, ResumeStreamID: "stream-a", ResumeSeq: faultTestResume}
}

func storeFaultFrame(session string, seq uint64, delivered int, at time.Time) FrameTranscript {
	return FrameTranscript{SessionID: session, StreamID: "stream-a", StreamSeq: seq, EventID: fmt.Sprintf("e%d", seq), Delivered: delivered, ReceivedAt: at, AnsweredAt: at, AnswerWord: bus.RelayReplyReceived}
}

// Each store fault records its three observations, each with its own source and its own time: the
// sender's status when its last send returned, the recipients' effects at the transcripts' cut,
// joined to the act's stored messages by stream sequence, with the event each frame carried (s1's two
// frames of message 7 one receipt, a frame of another message none), and the committed effects when the read after the
// settle ended. Its own reads stand beside them, and the record keeps the results schema.
func TestEachStoreFaultComparesThreeSidesEachFromItsOwnSourceAndTime(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			outcome := "accepted"
			if name == "lost_publish_answer" {
				outcome = "unknown"
			}
			fake := &storeFaultFake{e: e, name: name, outcomes: []string{outcome, outcome}, shown: true,
				stored: []FaultMessage{{Send: new(0), StreamSeq: 7, Subject: "notifications.agent.s1", EventID: "e7"},
					{Send: new(1), StreamSeq: 9, Subject: "notifications.agent.s1", EventID: "e9"}},
				committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7, Found: true, EventID: "e7"}, {StreamSeq: 9, Found: true, EventID: "e9"}}}}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			var cutAt time.Time
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: name}, nil, func() faultCut {
				if err := e.sleep(context.Background(), time.Second); err != nil {
					t.Fatal(err)
				}
				at := e.now()
				c := faultTestCut(e, []FrameTranscript{storeFaultFrame("s1", 7, 1, at), storeFaultFrame("s1", 7, 2, at), storeFaultFrame("s2", 8, 1, at), storeFaultFrame("s1", 9, 1, at)}, StorageToReceiptSummary{})
				c.Registrations = []RegistrationTranscript{faultTestGap("s0", at, true)}
				cutAt = c.ComparisonCutAt
				return c
			})
			if stages.arm != nil || stages.act != nil || stages.finalize != nil || stages.disarm != nil || record.Outcome != "made" {
				t.Fatalf("stages %+v, record %+v; want the fault made", stages, record)
			}
			sender, _ := record.Fields["sender_status"].(FaultComparisonSide)
			recipient, _ := record.Fields["recipient_transcript"].(FaultComparisonSide)
			committed, _ := record.Fields["committed_effect"].(FaultComparisonSide)
			sources := []string{sender.Source, recipient.Source, committed.Source}
			if slices.Contains(sources, "") || len(slices.Compact(slices.Sorted(slices.Values(sources)))) != 3 {
				t.Errorf("the sides' sources are %q, want three of their own", sources)
			}
			if sender.At == nil || !sender.At.Equal(fake.sentAt) || recipient.At == nil || !recipient.At.Equal(cutAt) || committed.At == nil || !committed.At.Equal(fake.readAt) ||
				!fake.sentAt.Before(cutAt) || !cutAt.Before(fake.readAt) {
				t.Errorf("the sides were read at %v, %v and %v; want the last send %v, the cut %v and the committed read %v, each its own", sender.At, recipient.At, committed.At, fake.sentAt, cutAt, fake.readAt)
			}
			received, _ := recipient.Value.([]string)
			effects, _ := committed.Value.([]string)
			if sender.Value != outcome || !slices.Equal(received, []string{"e7", "e9"}) || !slices.Equal(effects, []string{"e7", "e9"}) {
				t.Errorf("the sides hold %v, %v and %v; want %s, one receipt of e7 and one of e9, and both committed", sender.Value, recipient.Value, committed.Value, outcome)
			}
			if record.Fields["agree"] != true || record.Fields["detected"] != true {
				t.Errorf("agree %v and detected %v, want both true", record.Fields["agree"], record.Fields["detected"])
			}
			switch name {
			case "lost_publish_answer":
				if status, _ := record.Fields["listener_status"].(*HopAnswer); status == nil || status.Status != http.StatusOK {
					t.Errorf("the listener's status is %+v, want the 200 the hop read", record.Fields["listener_status"])
				}
			case "paused_former_holder":
				if record.Fields["former_holder"] != "s0" || record.Fields["current_holder"] != "s1" || record.Fields["former_holder_paused"] != true || record.Fields["pause"] == "" {
					t.Errorf("the pause records %+v", record.Fields)
				}
			case "role_transfer_unread_mail":
				if record.Fields["former_holder"] != "s0" || record.Fields["current_holder"] != "s1" || record.Fields["unread_before"] != 2 {
					t.Errorf("the transfer records %+v", record.Fields)
				}
			case "expired_or_restored_stream":
				restored, _ := record.Fields["max_age_restored"].(MaxAgeRestoreRead)
				if record.Fields["removal_observed"] != true || record.Fields["gap_observed"] != true || record.Fields["gap_notices"] != 1 || !restored.Restored {
					t.Errorf("the expiry records %+v", record.Fields)
				}
				if fake.steps != 2 {
					t.Errorf("the expiry ran %d steps, want its two", fake.steps)
				}
			}
			for _, kind := range []string{"fault_act", "committed_read", "fault_receipts"} {
				if _, ok := faultEvidence(record, kind); !ok {
					t.Errorf("the record has no %s evidence: %+v", kind, record.Evidence)
				}
			}
			requireFaultRecordSchema(t, "store_fault", record)
		})
	}
}

func TestARoleFaultNamesWhereEachMessageOfAMovedRoleWent(t *testing.T) {
	t.Parallel()
	const former, next, kept = "notifications.agent.s0", "notifications.agent.s1", "notifications.envoy.kept.role.load-role-0"
	message := func(seq uint64, subject, event string) FaultMessage {
		return FaultMessage{Send: new(strings.Index("ab", event)), StreamSeq: seq, Subject: subject, EventID: event}
	}
	handedOver := []FaultMessage{message(3, former, "a"), message(4, former, "b"), message(5, kept, "a"), message(6, kept, "b"), message(7, next, "a"), message(8, next, "b")}
	for _, row := range []struct {
		name   string
		stored []FaultMessage
		frames map[uint64]string
		want   []string
		agree  bool
	}{
		{"the next holder receives each forward", handedOver, map[uint64]string{7: "s1", 8: "s1"}, []string{"a 3 5 7 s1", "b 4 6 8 s1"}, true},
		{"the former holder had taken one", slices.Concat(handedOver[:3:3], handedOver[4:5]), map[uint64]string{4: "s0", 7: "s1"}, []string{"a 3 5 7 s1", "b 4 - - s0"}, true},
		{"no forward follows the kept copies", handedOver[:4], nil, []string{"a 3 5 - -", "b 4 6 - -"}, false},
		{"a forward that nobody receives", handedOver, map[uint64]string{7: "s1"}, []string{"a 3 5 7 s1", "b 4 6 8 -"}, false},
		{"both holders receive one", handedOver, map[uint64]string{3: "s0", 7: "s1", 8: "s1"}, []string{"a 3 5 7 s0", "b 4 6 8 s1"}, false},
		{"one message stored twice", []FaultMessage{message(3, former, "a"), message(4, former, "a")}, map[uint64]string{3: "s0"}, []string{"a 3 - - s0"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			fake := &storeFaultFake{e: e, name: "role_transfer_unread_mail", outcomes: make([]string, len(row.want)), shown: true, stored: row.stored}
			for i := range fake.outcomes {
				fake.outcomes[i] = "accepted"
			}
			events := map[uint64]string{}
			for _, m := range row.stored {
				events[m.StreamSeq] = m.EventID
				fake.committed.Messages = append(fake.committed.Messages, FaultCommittedRead{StreamSeq: m.StreamSeq, Found: true, EventID: m.EventID})
			}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: fake.name}, nil, func() faultCut {
				var frames []FrameTranscript
				for seq := uint64(1); seq < 10; seq++ {
					if session := row.frames[seq]; session != "" {
						frame := storeFaultFrame(session, seq, 1, e.now().Add(time.Duration(seq)*time.Millisecond))
						frame.EventID = events[seq]
						frames = append(frames, frame)
					}
				}
				return faultTestCut(e, frames, StorageToReceiptSummary{})
			})
			if stages.finalize != nil || record.Outcome != "made" {
				t.Fatalf("the fault ended %s: %+v", record.Outcome, stages)
			}
			handovers, _ := record.Fields["handovers"].([]FaultHandover)
			var got []string
			for _, m := range handovers {
				text := fmt.Sprintf("%s %d", m.EventID, m.StreamSeq)
				for _, seq := range []*uint64{m.KeptCopy, m.Forward} {
					if seq == nil {
						text += " -"
					} else {
						text += fmt.Sprintf(" %d", *seq)
					}
				}
				if m.ReceivedBy == nil {
					text += " -"
				} else {
					text += " " + *m.ReceivedBy
				}
				got = append(got, text)
			}
			if !slices.Equal(got, row.want) || record.Fields["agree"] != row.agree {
				t.Errorf("the record names %q and agree %v, want %q and %v", got, record.Fields["agree"], row.want, row.agree)
			}
			requireFaultRecordSchema(t, "store_fault", record)
		})
	}
}

// A store fault's agreement is an observation and a missing observation is no evidence: a
// committed read that finds its message gone is an empty observation and the fault still records;
// a committed read that fails fails the fault with the sides read before it; duplicate receipts
// and a disagreement are recorded, and a fault they show succeeds; a fault its observations do not
// show fails with agree kept; a step that fails, a fault the step never planted and a fault with no
// injector fail with what the record holds. Each is removed at most once, and a fault that acted is
// restored at its removal.
func TestAStoreFaultRecordsWhatItReadAndFailsOnMissingEvidenceOrAFaultNotShown(t *testing.T) {
	t.Parallel()
	refused := errors.New("the fault's step could not plant it")
	unread := errors.New("stream read: nats: timeout")
	stored := []FaultMessage{{Send: new(0), StreamSeq: 7, Subject: "notifications.agent.s1", EventID: "e7"}}
	found := StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7, Found: true, EventID: "e7"}}}
	for _, row := range []struct {
		name      string
		fault     string
		outcomes  []string
		shown     bool
		committed StoreFaultCommitted
		readErr   error
		stepErr   error
		noInject  bool
		skipActs  bool
		frames    []string
		stage     string
		err       string
		agree     any
		recipient []string
		effects   []string
	}{
		{name: "a committed read that finds its message gone", fault: "expired_or_restored_stream", outcomes: []string{"accepted"}, shown: true,
			committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7}}}, agree: false, recipient: []string{}, effects: []string{}},
		{name: "a committed read that fails", fault: "lost_publish_answer", outcomes: []string{"unknown"}, shown: true, committed: found, readErr: unread,
			frames: []string{"s1"}, stage: "finalize", err: "committed read", recipient: []string{"e7"}},
		{name: "duplicates and a disagreement", fault: "paused_former_holder", outcomes: []string{"accepted", "unknown"}, shown: true, committed: found,
			frames: []string{"s0", "s1"}, agree: false, recipient: []string{"e7", "e7"}, effects: []string{"e7"}},
		{name: "a fault not shown", fault: "role_transfer_unread_mail", outcomes: []string{"accepted"}, committed: found,
			frames: []string{"s1"}, stage: "finalize", err: "was not observed", agree: true, recipient: []string{"e7"}, effects: []string{"e7"}},
		{name: "a step that fails", fault: "expired_or_restored_stream", stepErr: refused, stage: "act", err: refused.Error()},
		{name: "a fault the step never planted", fault: "lost_publish_answer", skipActs: true, stage: "finalize", err: "was not planted"},
		{name: "no injector", fault: "role_transfer_unread_mail", noInject: true, stage: "arm", err: "no injector"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			fake := &storeFaultFake{e: e, name: row.fault, outcomes: row.outcomes, shown: row.shown, stored: stored, committed: row.committed, readErr: row.readErr, stepErr: row.stepErr}
			e.Faults = &FaultContext{}
			if !row.noInject {
				e.Faults = withStoreFault(e.Faults, fake)
			}
			ctx := context.Background()
			fault, err := startPlantedFault(e, ScheduledEvent{Name: row.fault})
			if err != nil {
				t.Fatal(err)
			}
			stages := map[string]error{"arm": fault.arm(ctx)}
			if stages["arm"] == nil && !row.skipActs {
				start := e.now()
				for _, act := range fault.acts(0) {
					if err := e.sleep(ctx, start.Add(act.At).Sub(e.now())); err != nil {
						t.Fatal(err)
					}
					if stages["act"] = act.Run(ctx); stages["act"] != nil {
						break
					}
				}
			}
			at := e.now()
			var frames []FrameTranscript
			for _, session := range row.frames {
				frames = append(frames, storeFaultFrame(session, 7, 1, at))
			}
			cut := faultTestCut(e, frames, StorageToReceiptSummary{})
			cut.Registrations = []RegistrationTranscript{faultTestGap("s0", at, row.shown)}
			stages["finalize"] = fault.finalize(ctx, cut)
			if err := errors.Join(fault.disarm(), fault.disarm()); err != nil {
				t.Fatal(err)
			}
			record := fault.record()
			for stage, err := range stages {
				if stage == row.stage {
					if err == nil || !strings.Contains(err.Error(), row.err) {
						t.Errorf("%s answered %v, want an error naming %q", stage, err, row.err)
					}
				} else if err != nil {
					t.Errorf("%s failed: %v", stage, err)
				}
			}
			if row.agree != nil && record.Fields["agree"] != row.agree {
				t.Errorf("agree is %v, want %v", record.Fields["agree"], row.agree)
			}
			if row.recipient != nil {
				side, _ := record.Fields["recipient_transcript"].(FaultComparisonSide)
				if got, _ := side.Value.([]string); !slices.Equal(got, row.recipient) || got == nil || side.At == nil {
					t.Errorf("the recipients' side is %+v, want %v with its time", side, row.recipient)
				}
			}
			side, recorded := record.Fields["committed_effect"].(FaultComparisonSide)
			if row.effects != nil {
				if got, _ := side.Value.([]string); !recorded || got == nil || !slices.Equal(got, row.effects) || side.At == nil {
					t.Errorf("the committed side is %+v, want %v with its time", side, row.effects)
				}
			} else if recorded {
				t.Errorf("a fault with no committed observation records %+v", side)
			}
			boundaries, _ := record.Fields["boundaries"].(faultBoundaries)
			if (boundaries.RemovedAt != nil) != (row.stage != "arm") {
				t.Errorf("the record's removal is %v; want one exactly where the fault was armed", boundaries.RemovedAt)
			}
			restores := 0
			if row.stage != "arm" && !row.skipActs {
				restores = 1
			}
			if fake.restores != restores {
				t.Errorf("the fault was restored %d times, want %d: once exactly where it acted", fake.restores, restores)
			}
			if row.stage == "" {
				if record.Outcome != "made" || record.Error != nil || record.Fields["fault_seen"] != true {
					t.Errorf("the record is %+v, want it made with fault_seen true", record)
				}
				requireFaultRecordSchema(t, "store_fault", record)
				return
			}
			if record.Outcome != "failed" || record.Error == nil || !strings.Contains(*record.Error, row.err) || record.Fields["fault_seen"] == true {
				t.Errorf("the record is %+v, want it failed naming %q", record, row.err)
			}
			if row.readErr != nil {
				if _, ok := record.Fields["sender_status"]; !ok {
					t.Errorf("the failed record lost its sender's status: %+v", record.Fields)
				}
				if _, ok := faultEvidence(record, "committed_read"); !ok {
					t.Errorf("the failed record lost its committed read: %+v", record.Evidence)
				}
			}
		})
	}
}

// The comparison sets each send beside its own message and each receipt's own event and session
// beside the stored message's, so what one side lacks the others cannot stand in for.
func TestAStoreFaultAgreesOnlyWhereEachSendAndEachReceiptMatchesItsOwnMessage(t *testing.T) {
	t.Parallel()
	stored := func(seq uint64, send int) FaultMessage {
		return FaultMessage{Send: new(send), StreamSeq: seq, Subject: "notifications.agent.s0", EventID: fmt.Sprintf("e%d", seq)}
	}
	other := storeFaultFrame("s0", 7, 1, time.Time{})
	other.EventID = "another event"
	for _, row := range []struct {
		name     string
		outcomes []string
		stored   []FaultMessage
		frames   []FrameTranscript
		agree    bool
		sends    []bool
		wrong    int
	}{
		{"each accepted send has its message", []string{"accepted", "accepted"}, []FaultMessage{stored(7, 0), stored(9, 1)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{}), storeFaultFrame("s0", 9, 1, time.Time{})}, true, []bool{true, true}, 0},
		{"one accepted send has no message", []string{"accepted", "accepted"}, []FaultMessage{stored(7, 0)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{})}, false, []bool{true, false}, 0},
		{"one accepted send has two messages and the other none", []string{"accepted", "accepted"}, []FaultMessage{stored(7, 0), stored(9, 0)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{}), storeFaultFrame("s0", 9, 1, time.Time{})}, false, []bool{false, false}, 0},
		{"a refused send has a message", []string{"accepted", "refused"}, []FaultMessage{stored(7, 0), stored(9, 1)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{}), storeFaultFrame("s0", 9, 1, time.Time{})}, false, []bool{true, false}, 0},
		{"a refused send has none", []string{"accepted", "refused"}, []FaultMessage{stored(7, 0)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{})}, true, []bool{true, true}, 0},
		{"a stored message that no send made", []string{"accepted"}, []FaultMessage{stored(7, 0), stored(9, 4)},
			[]FrameTranscript{storeFaultFrame("s0", 7, 1, time.Time{}), storeFaultFrame("s0", 9, 1, time.Time{})}, false, []bool{true}, 0},
		{"a frame that carries another event", []string{"accepted"}, []FaultMessage{stored(7, 0)}, []FrameTranscript{other}, false, []bool{true}, 1},
		{"the message at another session", []string{"accepted"}, []FaultMessage{stored(7, 0)},
			[]FrameTranscript{storeFaultFrame("s2", 7, 1, time.Time{})}, false, []bool{true}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			fake := &storeFaultFake{e: e, name: "paused_former_holder", outcomes: row.outcomes, shown: true, stored: row.stored}
			for _, m := range row.stored {
				fake.committed.Messages = append(fake.committed.Messages, FaultCommittedRead{StreamSeq: m.StreamSeq, Found: true, EventID: m.EventID})
			}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: fake.name}, nil, func() faultCut {
				return faultTestCut(e, row.frames, StorageToReceiptSummary{})
			})
			if stages.finalize != nil {
				t.Fatal(stages.finalize)
			}
			var agreed []bool
			sends, _ := record.Fields["sends"].([]FaultSendEffect)
			for _, send := range sends {
				agreed = append(agreed, send.Agrees)
			}
			wrong, _ := record.Fields["misreceived"].([]FaultReceipt)
			if record.Fields["agree"] != row.agree || !slices.Equal(agreed, row.sends) || len(wrong) != row.wrong {
				t.Errorf("agree %v, sends %+v and misreceived %+v, want agree %t, the sends' own agreement %v and %d misreceived",
					record.Fields["agree"], sends, wrong, row.agree, row.sends, row.wrong)
			}
			requireFaultRecordSchema(t, "store_fault", record)
		})
	}
}

func TestALostPublishAnswerIsSeenOnlyWhereTheHopHadItWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hop  func(*HopAnswer)
		seen bool
	}{
		{"the whole answer came before the cut", nil, true},
		{"the answer came after the cut", func(a *HopAnswer) { a.CutAt = a.AnsweredAt.Add(-time.Millisecond) }, false},
		{"the sender returned before the cut", func(a *HopAnswer) { a.CutAt = a.CutAt.Add(time.Millisecond) }, false},
		{"the answer never came", func(a *HopAnswer) { a.Status, a.AnsweredAt = 0, nil }, false},
		{"the answer broke off", func(a *HopAnswer) { a.Error = "unexpected EOF" }, false},
		{"another route answered", func(a *HopAnswer) { a.Path = "/v1/messages/send" }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			fake := &storeFaultFake{e: e, name: "lost_publish_answer", outcomes: []string{"unknown"}, hop: row.hop,
				stored:    []FaultMessage{{Send: new(0), StreamSeq: 7, Subject: "notifications.team.load-fault.s0", EventID: "e7"}},
				committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7, Found: true, EventID: "e7"}}}}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: fake.name}, nil, func() faultCut {
				return faultTestCut(e, []FrameTranscript{storeFaultFrame("s0", 7, 1, e.now())}, StorageToReceiptSummary{})
			})
			if (stages.finalize == nil) != row.seen || record.Fields["fault_seen"] != row.seen || record.Fields["agree"] != true {
				t.Errorf("the fault ended with %v, fault_seen %v and agree %v, want it seen: %t", stages.finalize, record.Fields["fault_seen"], record.Fields["agree"], row.seen)
			}
			if !row.seen && (stages.finalize == nil || !strings.Contains(stages.finalize.Error(), "no whole answer to /v1/messages/publish")) {
				t.Errorf("the fault failed with %v, want the hop's missing answer named", stages.finalize)
			}
		})
	}
}

// The listener reads the stream's first sequence once a minute, so it can rightly answer the
// target's first registrations after an expiry with no gap and tell it up to 150 seconds later.
func TestAnExpiryIsSeenOnlyByTheGapOfTheResumePointBeforeIt(t *testing.T) {
	t.Parallel()
	at := func(after time.Duration, told bool) func(time.Time) RegistrationTranscript {
		return func(lowered time.Time) RegistrationTranscript { return faultTestGap("s0", lowered.Add(after), told) }
	}
	changed := func(after time.Duration, change func(*RegistrationTranscript)) func(time.Time) RegistrationTranscript {
		return func(lowered time.Time) RegistrationTranscript {
			r := faultTestGap("s0", lowered.Add(after), true)
			change(&r)
			return r
		}
	}
	frame := func(after time.Duration, gap bool) func(time.Time) FrameTranscript {
		return func(lowered time.Time) FrameTranscript {
			f := storeFaultFrame("s0", 40, 1, lowered.Add(after))
			f.GapHeader = gap
			return f
		}
	}
	const late = "later than 2m30s"
	const none = "told no gap for the resume point it held before the removed messages"
	for _, row := range []struct {
		name          string
		registrations []func(time.Time) RegistrationTranscript
		frames        []func(time.Time) FrameTranscript
		after         float64
		by            string
		want          string
	}{
		{"the first registration tells it", []func(time.Time) RegistrationTranscript{at(time.Second, true)}, nil, 1000, gapByRegistration, ""},
		{"a later registration tells it", []func(time.Time) RegistrationTranscript{at(6*time.Millisecond, false), at(106*time.Second, true)}, nil, 106000, gapByRegistration, ""},
		{"the first frame tells it", nil, []func(time.Time) FrameTranscript{frame(2*time.Second, true)}, 2000, gapByFrame, ""},
		{"a registration tells it too late", []func(time.Time) RegistrationTranscript{at(time.Second, false), at(151*time.Second, true)}, nil, 151000, gapByRegistration, late},
		{"no registration tells it", []func(time.Time) RegistrationTranscript{at(time.Second, false)}, nil, 0, "", none},
		{"a gap of another resume point", []func(time.Time) RegistrationTranscript{changed(time.Second, func(r *RegistrationTranscript) { r.ResumeSeq++ })}, nil, 0, "", none},
		{"a gap of another stream", []func(time.Time) RegistrationTranscript{changed(time.Second, func(r *RegistrationTranscript) { r.ResumeStreamID = "stream-b" })}, nil, 0, "", none},
		{"a gap of another session", []func(time.Time) RegistrationTranscript{changed(time.Second, func(r *RegistrationTranscript) { r.SessionID = "s1" })}, nil, 0, "", none},
		{"a gap told before the expiry", []func(time.Time) RegistrationTranscript{at(-time.Millisecond, true)}, nil, 0, "", none},
		{"a gap of a frame after the first", nil, []func(time.Time) FrameTranscript{frame(2*time.Second, false), frame(3*time.Second, true)}, 0, "", none},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 3)
			fake := &storeFaultFake{e: e, name: "expired_or_restored_stream", outcomes: []string{"accepted"}, shown: true,
				stored:    []FaultMessage{{Send: new(0), StreamSeq: 7, Subject: "notifications.agent.s0", EventID: "e7"}},
				committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7}}}}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: fake.name}, nil, func() faultCut {
				var frames []FrameTranscript
				for _, f := range row.frames {
					frames = append(frames, f(fake.loweredAt))
				}
				cut := faultTestCut(e, frames, StorageToReceiptSummary{})
				for _, r := range row.registrations {
					cut.Registrations = append(cut.Registrations, r(fake.loweredAt))
				}
				return cut
			})
			told, _ := record.Fields["gap_told"].(*GapTold)
			if row.by == "" != (told == nil) || told != nil && (told.By != row.by || told.AfterMS != row.after || told.ResumeSeq != faultTestResume) {
				t.Errorf("the target was told %+v, want by %q after %v ms of the resume point %d", told, row.by, row.after, faultTestResume)
			}
			if row.want == "" && stages.finalize != nil || row.want != "" && (stages.finalize == nil || !strings.Contains(stages.finalize.Error(), row.want)) {
				t.Errorf("the fault ended with %v, want %q", stages.finalize, row.want)
			}
			if record.Fields["gap_observed"] != (row.want == "") {
				t.Errorf("gap_observed is %v, want %t", record.Fields["gap_observed"], row.want == "")
			}
			requireFaultRecordSchema(t, "store_fault", record)
		})
	}
}

func faultTestListener(t *testing.T, rig *workloadTestRig) string {
	t.Helper()
	stub := rig.listener(t).Config.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/messages/send":
			var body listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := faultTestSend(rig, body); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "/v1/interests/subscribe":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			forwarded := req.Clone(req.Context())
			forwarded.Body = io.NopCloser(bytes.NewReader(body))
			answer := httptest.NewRecorder()
			stub.ServeHTTP(answer, forwarded)
			out := answer.Body.Bytes()
			var registration listenerwire.SubscribeRequest
			var decoded listenerwire.SubscribeResponse
			if answer.Code == http.StatusOK && json.Unmarshal(body, &registration) == nil && faultTestResumeGone(rig, registration) &&
				json.Unmarshal(out, &decoded) == nil && decoded.Delivery != nil {
				decoded.Delivery.Gap = new(true)
				if out, err = json.Marshal(decoded); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			maps.Copy(w.Header(), answer.Header())
			w.WriteHeader(answer.Code)
			_, _ = w.Write(out)
		default:
			stub.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

func faultTestSend(rig *workloadTestRig, body listenerwire.SendRequest) error {
	id := fmt.Sprintf("fault-test-%d", rig.sequence.Add(1))
	subject := "notifications.agent." + body.TargetSession
	envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id, Topic: subject, SourceSession: body.SourceSession,
		DedupeKey: cmp.Or(body.DedupeKey, id), IssuedAt: time.Now().UnixMilli(), PayloadSummary: body.Message}
	ack, err := rig.js.Publish(subject, workloadRaw(envelope))
	if err != nil {
		return err
	}
	stored, err := rig.js.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		return err
	}
	frame := nats.NewMsg(bus.DeliverSubject(body.TargetSession))
	frame.Reply = nats.NewInbox() + "." + body.TargetSession + ".answer"
	frame.Data = workloadRaw(envelope)
	frame.Header.Set(listenerclient.HeaderSubject, subject)
	frame.Header.Set(listenerclient.HeaderStreamSeq, strconv.FormatUint(ack.Sequence, 10))
	frame.Header.Set(listenerclient.HeaderStreamID, "load-test-stream")
	frame.Header.Set(listenerclient.HeaderStoredAt, stored.Time.Format(time.RFC3339Nano))
	frame.Header.Set(listenerclient.HeaderDelivered, "1")
	if err := rig.conn.PublishMsg(frame); err != nil {
		return err
	}
	return rig.conn.Flush()
}

func faultTestResumeGone(rig *workloadTestRig, registration listenerwire.SubscribeRequest) bool {
	if registration.Delivery == nil || registration.Delivery.Resume == nil || registration.Delivery.Resume.Seq == nil {
		return false
	}
	info, err := rig.js.StreamInfo(bus.Stream)
	return err == nil && *registration.Delivery.Resume.Seq+1 < info.State.FirstSeq
}

func faultTestKeeper(ctx context.Context, js nats.JetStreamContext) {
	var kept *nats.StreamConfig
	for {
		if info, err := js.StreamInfo(bus.Stream); err == nil {
			switch {
			case kept == nil:
				config := info.Config
				kept = &config
			case info.Config.MaxAge != kept.MaxAge || info.Config.Duplicates != kept.Duplicates:
				if workloadSleep(ctx, time.Second) != nil {
					return
				}
				config := info.Config
				config.MaxAge, config.Duplicates = kept.MaxAge, kept.Duplicates
				_, _ = js.UpdateStream(&config)
			}
		}
		if workloadSleep(ctx, 200*time.Millisecond) != nil {
			return
		}
	}
}

type faultTestRecord struct {
	Outcome             string             `json:"outcome"`
	Error               *string            `json:"error"`
	SenderStatus        faultTestSide      `json:"sender_status"`
	RecipientTranscript faultTestSide      `json:"recipient_transcript"`
	CommittedEffect     faultTestSide      `json:"committed_effect"`
	ListenerStatus      *HopAnswer         `json:"listener_status"`
	RemovalObserved     bool               `json:"removal_observed"`
	GapObserved         bool               `json:"gap_observed"`
	GapTold             *GapTold           `json:"gap_told"`
	MaxAgeRestored      *MaxAgeRestoreRead `json:"max_age_restored"`
	Evidence            []EventEvidence    `json:"evidence"`
	Boundaries          faultBoundaries    `json:"boundaries"`
}

type faultTestSide struct {
	Source string          `json:"source"`
	Value  json.RawMessage `json:"value"`
	At     *time.Time      `json:"at"`
}

const (
	expiryTestAge  = 500 * time.Millisecond
	expiryTestWait = 2500 * time.Millisecond
)

func lostAnswerAndExpiryRun(t *testing.T, fault string, duration time.Duration) (faultTestRecord, StoreFaultAct, memoryStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Minute)
	defer cancel()
	run := newWorkloadTestRun(ctx, t, nil)
	for i := range run.effective.Run.Programs {
		run.effective.Run.Programs[i].Generations[0].Address = faultTestListener(t, run.rig)
	}
	run.effective.Phases[0].Ramp = 300 * time.Millisecond
	run.effective.Phases[0].Fault = &ScheduledEvent{Name: fault, Phase: "steady"}
	run.options.ExpiryAge, run.options.ExpiryWait = expiryTestAge, expiryTestWait
	schedule := run.options.Schedule
	run.options.Schedule = func(profile ResolvedProfile, seed int64, d time.Duration) (Schedule, error) {
		s, err := schedule(profile, seed, d)
		s.Duration = duration
		return s, err
	}
	start := run.options.StartCluster
	run.options.StartCluster = func(ctx context.Context, auth AuthClusterSpec, configs []string) error {
		if err := start(ctx, auth, configs); err != nil {
			return err
		}
		keeperCtx, stop := context.WithCancel(context.Background())
		var keeper sync.WaitGroup
		js := run.rig.js
		keeper.Go(func() { faultTestKeeper(keeperCtx, js) })
		t.Cleanup(func() {
			stop()
			keeper.Wait()
		})
		return nil
	}
	end := run.run(ctx, t, "fault-"+fault)
	if end.Status != StatusComplete || len(end.Failures) != 0 {
		t.Fatalf("status %s, failures %s; want a complete fault run", end.Status, workloadRaw(end.Failures))
	}
	var faults map[string][]faultTestRecord
	if err := json.Unmarshal(end.LoadSections.Faults, &faults); err != nil {
		t.Fatalf("the faults section %s: %v", end.LoadSections.Faults, err)
	}
	if len(faults[fault]) != 1 {
		t.Fatalf("the run recorded %s as %s, want one record; failures %s", fault, end.LoadSections.Faults, workloadRaw(end.Failures))
	}
	record := faults[fault][0]
	var act StoreFaultAct
	for _, evidence := range record.Evidence {
		if evidence.Kind == "fault_act" {
			if err := json.Unmarshal([]byte(evidence.Detail), &act); err != nil {
				t.Fatal(err)
			}
		}
	}
	if record.Outcome != "made" {
		t.Fatalf("%s is %s with error %v, want it made; record %+v, act %+v, failures %s", fault, record.Outcome, record.Error, record, act, workloadRaw(end.Failures))
	}
	return record, act, run.store
}

func faultTestStrings(t *testing.T, side faultTestSide) []string {
	t.Helper()
	var values []string
	if err := json.Unmarshal(side.Value, &values); err != nil {
		t.Fatalf("the side %s holds no list: %v", side.Value, err)
	}
	return values
}

// lost_publish_answer and expired_or_restored_stream are planted through the step on the
// workload's in-process rig, each read from three independent sides. The answer hop really cuts
// the sender: its outcome is unknown with a transport error, while the listener took the whole publish
// and answered 200, the stream's read finds the marked message stored and the target received it.
// The expiry lowers the stream's MaxAge to the run's ExpiryAge once its ExpiryWait has passed since
// its sends (faultExpiryAge and faultExpiryWait in a run that sets neither): the marked messages are
// gone and the first sequence moved, its target reads a gap when it registers again, the committed
// read finds nothing, and MaxAge is read back. The rig's stub stores no message
// text, tells no gap and runs no keeper: faultTestListener and faultTestKeeper stand in for those.
// The run's results keep the schema.
func TestALostAnswerAndAnExpiredStreamArePlantedThroughTheStep(t *testing.T) {
	t.Parallel()
	t.Run("lost_publish_answer", func(t *testing.T) {
		t.Parallel()
		record, act, store := lostAnswerAndExpiryRun(t, "lost_publish_answer", 2*time.Second)
		var sender string
		if err := json.Unmarshal(record.SenderStatus.Value, &sender); err != nil || sender != "unknown" || len(act.Sends) != 1 || act.Sends[0].Error == "" || act.Sends[0].Status != 0 {
			t.Errorf("the sender read %s with sends %+v, want one send with no answer, unknown", record.SenderStatus.Value, act.Sends)
		}
		if status := record.ListenerStatus; status == nil || status.Status != http.StatusOK || status.AnsweredAt == nil || status.Method != http.MethodPost || status.Path != "/v1/messages/publish" || status.CutAt.Before(*status.AnsweredAt) {
			t.Errorf("the hop recorded the listener's answer %+v, want its whole 200 to the publish before the cut", status)
		}
		if len(act.Stored) != 1 || act.Sends[0].To != act.Stored[0].Subject || !strings.HasPrefix(act.Stored[0].Subject, "notifications.team.") {
			t.Fatalf("the act read the stored messages %+v for the publish %+v, want the one marked publish on its topic", act.Stored, act.Sends)
		}
		id := act.Stored[0].EventID
		if committed := faultTestStrings(t, record.CommittedEffect); !slices.Equal(committed, []string{id}) {
			t.Errorf("the committed read found %v, want the stored %s", committed, id)
		}
		if received := faultTestStrings(t, record.RecipientTranscript); !slices.Equal(received, []string{id}) {
			t.Errorf("the transcripts hold %v, want the target's receipt of %s", received, id)
		}
		requireStoredRecordSchema(t, store, resultsObject)
	})
	t.Run("expired_or_restored_stream", func(t *testing.T) {
		t.Parallel()
		if after := (&loadWorkload{}).expireStream(&workloadSessions{}, nil).Steps[1].After; after != faultExpiryWait {
			t.Errorf("a run that sets no ExpiryWait lowers MaxAge after %v, want %v", after, faultExpiryWait)
		}
		record, act, store := lostAnswerAndExpiryRun(t, "expired_or_restored_stream", expiryTestWait+time.Second)
		expiry := act.Expiry
		if expiry == nil || expiry.MaxAgeSet != expiryTestAge || expiry.DuplicatesSet > expiryTestAge || expiry.FirstSeqAfter <= expiry.FirstSeqBefore || len(expiry.Remaining) != 0 {
			t.Fatalf("the expiry read %+v, want MaxAge lowered to %v and the first sequence moved", expiry, expiryTestAge)
		}
		var stored []uint64
		for _, m := range act.Stored {
			stored = append(stored, m.StreamSeq)
		}
		measuredFrom := record.Boundaries.MeasuredFrom
		if len(stored) != faultMessages || !slices.Equal(expiry.Gone, stored) || measuredFrom == nil || expiry.LoweredAt.Sub(*measuredFrom) < expiryTestWait {
			t.Errorf("the act stored %v and read %v gone, lowered at %v after the measured window began at %v; want each of its %d messages gone, %v later", stored, expiry.Gone, expiry.LoweredAt, measuredFrom, faultMessages, expiryTestWait)
		}
		if !record.RemovalObserved || !record.GapObserved {
			t.Errorf("removal_observed %t and gap_observed %t, want both", record.RemovalObserved, record.GapObserved)
		}
		if told := record.GapTold; told == nil || act.Resume == nil || told.By != gapByRegistration || told.ResumeSeq != act.Resume.Seq || act.Resume.Seq >= stored[0] || told.At.Before(expiry.LoweredAt) {
			t.Errorf("the target was told %+v holding the resume point %+v, want a registration's gap for the point it held before message %d", told, act.Resume, stored[0])
		}
		if committed := faultTestStrings(t, record.CommittedEffect); len(committed) != 0 {
			t.Errorf("the committed read found %v after the expiry, want none", committed)
		}
		if restored := record.MaxAgeRestored; restored == nil || !restored.Restored || restored.BeforeS != expiry.MaxAgeBefore.Seconds() {
			t.Errorf("the MaxAge read after the settle is %+v, want it back at %v", restored, expiry.MaxAgeBefore)
		}
		requireStoredRecordSchema(t, store, resultsObject)
	})
}
