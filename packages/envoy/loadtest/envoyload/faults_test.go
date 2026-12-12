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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// admittingTestSessions is the event tests' fake sessions driver with the driver's admission
// filter: deliver passes a frame through the filter set, as ListenerSessions does, keeping a frame
// the filter rejects apart from the transcripts.
type admittingTestSessions struct {
	*eventTestSessions
	admit    func(FrameIdentity) bool
	rejected []RejectedFrame
	// clears is how many times the filter was cleared.
	clears int
}

func (s *admittingTestSessions) SetFrameAdmission(admit func(FrameIdentity) bool) {
	if admit == nil {
		s.clears++
	} else {
		s.rejected = nil
	}
	s.admit = admit
}

func (s *admittingTestSessions) RejectedFrames() []RejectedFrame { return slices.Clone(s.rejected) }

func (s *admittingTestSessions) deliver(frame FrameTranscript) {
	identity := FrameIdentity{SessionID: frame.SessionID, StreamID: frame.StreamID, StreamSeq: frame.StreamSeq, Delivered: frame.Delivered, Reply: frame.ReplySubject}
	if s.admit != nil && !s.admit(identity) {
		s.rejected = append(s.rejected, RejectedFrame{FrameIdentity: identity, Subject: frame.Subject, StoredAt: frame.StoredAt, At: s.now()})
		return
	}
	s.frames = append(s.frames, frame)
}

// faultStages is the error of each stage of one planted fault's lifecycle.
type faultStages struct{ arm, act, finalize, disarm error }

// runPlantedFault takes event's planted fault through its lifecycle as runStep does: arm; then,
// once armed, load, which stands for the step's load, and the fault's acts, each at its offset on
// the clock, the first error ending them as it ends the schedule; finalize at the cut cut makes;
// and disarm. It then disarms again a second later and requires that second disarm to change
// nothing. It answers the record after the first disarm, and each stage's error.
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

// faultTestCut is a cut at the clock's time, the window's boundaries the three seconds before it.
func faultTestCut(e *EventContext, frames []FrameTranscript, counts StorageToReceiptSummary) faultCut {
	now := e.now()
	return faultCut{Frames: frames, Counts: counts, Absent: map[string]bool{}, MeasuredFrom: now.Add(-3 * time.Second),
		WorkloadStoppedAt: now.Add(-2 * time.Second), SettledAt: now.Add(-time.Second), ComparisonCutAt: now}
}

// faultTestMetrics is a raw /metrics body whose delivered count is n.
func faultTestMetrics(n int64) []byte {
	return []byte("# TYPE " + deliveredMetric + " counter\n" + deliveredSeries + " " + strconv.FormatInt(n, 10) + "\n")
}

// faultTestRef is the stored object of body under name.
func faultTestRef(name string, body []byte) ObjectRef {
	return ObjectRef{Object: "reads/" + name, Bytes: uint64(len(body)), SHA256: sha256Hex(body), ObjectGeneration: "1"}
}

// faultEvidence is the detail of record's first evidence entry of kind.
func faultEvidence(record EventRecord, kind string) (string, bool) {
	for _, evidence := range record.Evidence {
		if evidence.Kind == kind {
			return evidence.Detail, true
		}
	}
	return "", false
}

// requireFaultRecordSchema holds record's JSON to results-v1.schema.json's $defs.def.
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

// Each planted fault runs over its lifecycle and compares what it planted: armed before the
// clock, a store fault planted at the window's start, finalized at the comparison cut and removed
// once after it. A fault its observations show is made; one they do not show fails, with its
// comparison and evidence kept. Its record keeps the results schema's fields and boundaries. The
// registered maker refuses to plant a fault as an event at an offset.
func TestEachPlantedFaultIsMadeAndCompared(t *testing.T) {
	t.Parallel()
	for _, name := range plantedFaultNames {
		for _, observed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/observed=%t", name, observed), func(t *testing.T) {
				t.Parallel()
				e, s, _ := newEventTestContext(t, 2)
				sessions := &admittingTestSessions{eventTestSessions: s}
				e.Sessions = sessions
				var injectCalls, metricReads int
				faults := &FaultContext{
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
						return []ListenerMetricsRead{{InstanceID: "r1", At: e.now(), Body: body, Object: faultTestRef("r1-"+when, body)}}, nil
					},
				}
				// Each store fault's fake stores stream-a's message 1, which the load delivers to
				// s0, and its committed read finds it: the three observations agree.
				outcome := "accepted"
				if name == "lost_publish_answer" && observed {
					outcome = "unknown"
				}
				fake := &storeFaultFake{e: e, name: name, outcomes: []string{outcome}, shown: observed,
					stored:    []FaultMessage{{StreamSeq: 1, Subject: "notifications.agent.s0", EventID: "effect-1"}},
					committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 1, Found: true, EventID: "effect-1"}}}}
				e.Faults = withStoreFault(faults, fake)
				if maker, found := LookupEventMaker(name); !found || RegisteredEventMakers()[name] != "fault" {
					t.Fatalf("fault %s has no registered maker", name)
				} else if refused, err := maker(context.Background(), e, ScheduledEvent{Name: name}); err == nil || refused.Outcome != "refused" || !strings.Contains(err.Error(), "planted fault") {
					t.Fatalf("the maker planted %s as an event: %+v %v", name, refused, err)
				}

				// The load: four stored messages to s0 and s1 in turn, each delivered and delivered
				// again. An absent session reads none of its frames.
				load := func() {
					for i := range 4 {
						id := fmt.Sprintf("s%d", i%2)
						spec := s.specs[id]
						if spec.Policy.Absent {
							continue
						}
						for delivered := 1; delivered <= 2; delivered++ {
							sessions.deliver(FrameTranscript{SessionID: id, ListenerInstance: spec.Listener, StreamID: "stream-a", StreamSeq: uint64(i + 1),
								Delivered: delivered, ReceivedAt: e.now(), AnsweredAt: e.now(), AnswerWord: bus.RelayReplyReceived})
						}
					}
				}
				cut := func() faultCut {
					// The window shows the drop's loss where it is observed, and none where it is not.
					counts := StorageToReceiptSummary{Stored: 4, Eligible: 4, Delivered: 4}
					if observed {
						counts.Delivered, counts.Lost = 2, 2
					}
					c := faultTestCut(e, s.Transcripts(), counts)
					// s0 registers again before the cut, its answer telling a gap where the expiry
					// fault is observed.
					c.Registrations = []RegistrationTranscript{{SessionID: "s0", At: c.ComparisonCutAt, GapAnswer: observed, Status: http.StatusOK}}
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
					if sessions.clears != 1 {
						t.Fatalf("the drop's filter was cleared %d times, want once", sessions.clears)
					}
					if observed && (record.Fields["dropped"] != 2 || record.Fields["lost"] != 2 || record.Fields["rejected_attempts"] != 4) {
						t.Fatalf("drop comparison: %+v", record.Fields)
					}
					requireFaultRecordSchema(t, "drop_after_storage_fault", record)
				case "count_at_send":
					if injectCalls != 1 || metricReads != 2 || record.Fields["distinct_receipts"] != int64(2) {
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

// drop_after_storage takes lost and lost_share from the measured window's counts and dropped from
// the driver's rejected frames up to the comparison cut: each every-th distinct pair, on every
// retry, the same sequence on another stream a pair of its own. A window with no loss fails, its
// comparison kept. A zero period and a driver with no admission filter are refused at arm, and a
// failed arm leaves nothing to remove.
func TestTheDropFaultTakesItsLossFromTheWindowsCountsAndItsDropsFromTheDriver(t *testing.T) {
	t.Parallel()
	type delivery struct {
		session, stream string
		seq             uint64
		delivered       int
	}
	// Each third pair is dropped: (s0, a, 3) and (s1, a, 6). (s0, b, 3) is a pair of its own.
	deliveries := []delivery{{"s0", "a", 1, 1}, {"s1", "a", 2, 1}, {"s0", "a", 3, 1}, {"s1", "a", 4, 1}, {"s0", "b", 3, 1}, {"s1", "a", 6, 1}, {"s0", "a", 3, 2}}
	rows := []struct {
		name   string
		counts StorageToReceiptSummary
		err    string
	}{
		{"a window that shows loss", StorageToReceiptSummary{Delivered: 9, Lost: 3}, ""},
		{"a window with no loss", StorageToReceiptSummary{Delivered: 12}, "not observed"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 2)
			sessions := &admittingTestSessions{eventTestSessions: s}
			e.Sessions = sessions
			var cutAt time.Time
			load := func() {
				for _, d := range deliveries {
					sessions.deliver(FrameTranscript{SessionID: d.session, StreamID: d.stream, StreamSeq: d.seq, Delivered: d.delivered,
						ReplySubject: fmt.Sprintf("inbox.relay.%s-%d-%d", d.stream, d.seq, d.delivered), ReceivedAt: e.now()})
				}
			}
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: "drop_after_storage", Params: map[string]any{"every": 3}}, load, func() faultCut {
				c := faultTestCut(e, s.Transcripts(), row.counts)
				cutAt = c.ComparisonCutAt
				// A retry rejected after the cut is no part of the window's comparison.
				_ = e.sleep(context.Background(), time.Second)
				sessions.deliver(FrameTranscript{SessionID: "s1", StreamID: "a", StreamSeq: 6, Delivered: 2, ReceivedAt: e.now()})
				return c
			})
			if stages.arm != nil || stages.disarm != nil {
				t.Fatalf("a stage failed: %+v", stages)
			}
			if row.err == "" && stages.finalize != nil || row.err != "" && (stages.finalize == nil || !strings.Contains(stages.finalize.Error(), row.err)) {
				t.Fatalf("finalize answered %v, want %q", stages.finalize, row.err)
			}
			var share *float64
			if total := row.counts.Delivered + row.counts.Lost; total > 0 {
				share = new(float64(row.counts.Lost) / float64(total))
			}
			gotShare, _ := record.Fields["lost_share"].(*float64)
			if record.Fields["dropped"] != 2 || record.Fields["rejected_attempts"] != 3 || record.Fields["lost"] != row.counts.Lost ||
				(gotShare == nil) != (share == nil) || gotShare != nil && *gotShare != *share || record.Fields["every"] != 3 {
				t.Errorf("the record holds %+v, want 2 dropped in 3 attempts, the window's %d lost and lost share %v", record.Fields, row.counts.Lost, share)
			}
			if record.Fields["fault_seen"] != (row.err == "") || (row.err == "") != (record.Outcome == "made") {
				t.Errorf("fault_seen %v and outcome %s, want the fault seen only where the window shows loss", record.Fields["fault_seen"], record.Outcome)
			}
			detail, _ := faultEvidence(record, "rejected_frames")
			var rejected []RejectedFrame
			if err := json.Unmarshal([]byte(detail), &rejected); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range rejected {
				if r.At.After(cutAt) {
					t.Errorf("a frame rejected after the cut is evidence: %+v", r)
				}
				got = append(got, fmt.Sprintf("%s/%s/%d/%d", r.SessionID, r.StreamID, r.StreamSeq, r.Delivered))
			}
			if want := []string{"s0/a/3/1", "s1/a/6/1", "s0/a/3/2"}; !slices.Equal(got, want) {
				t.Errorf("the rejected frames are %v, want %v", got, want)
			}
			for _, frame := range s.Transcripts() {
				if frame.StreamID == "a" && (frame.StreamSeq == 3 || frame.StreamSeq == 6) {
					t.Errorf("a dropped frame is in the transcripts: %+v", frame)
				}
			}
			if sessions.clears != 1 {
				t.Errorf("the filter was cleared %d times, want once", sessions.clears)
			}
			requireFaultRecordSchema(t, "drop_after_storage_fault", record)
		})
	}
	for _, row := range []struct {
		name   string
		params map[string]any
		plain  bool
		err    string
	}{
		{"a zero period", map[string]any{"every": 0}, false, "every"},
		{"a driver with no admission filter", nil, true, "admission filter"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 2)
			sessions := &admittingTestSessions{eventTestSessions: s}
			e.Sessions = sessions
			if row.plain {
				e.Sessions = s
			}
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: "drop_after_storage", Params: row.params}, nil, func() faultCut {
				return faultTestCut(e, nil, StorageToReceiptSummary{})
			})
			if stages.arm == nil || !strings.Contains(stages.arm.Error(), row.err) || stages.finalize != nil || stages.disarm != nil {
				t.Fatalf("stages %+v, want arm refused naming %q and nothing after it failing again", stages, row.err)
			}
			boundaries, _ := record.Fields["boundaries"].(faultBoundaries)
			if record.Outcome != "failed" || record.Error == nil || boundaries.RemovedAt != nil || sessions.admit != nil || sessions.clears != 0 {
				t.Errorf("the refused fault's record is %+v with boundaries %+v, filter cleared %d times; want it failed with nothing installed or removed", record, boundaries, sessions.clears)
			}
		})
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
	// newSetup is four sessions, s0 and s3 on r0, s1 on r1 and s2 on r2, whose listeners r0 and r1
	// answer /metrics with the delivered counts of counts, by when and listener. Each read is a
	// second after the one before it.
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
					body := []byte("# TYPE " + deliveredMetric + " counter\n" + value)
					reads = append(reads, ListenerMetricsRead{InstanceID: instance, At: x.advance(), Body: body, Object: faultTestRef(instance+"-"+when, body)})
				}
				return reads, nil
			},
		}
		e.Faults = faults
		return x, faults
	}
	series := func(n int) string { return deliveredSeries + " " + strconv.Itoa(n) + "\n" }
	full := map[string]map[string]string{"before": {"r0": series(10), "r1": series(20)}, "after": {"r0": series(15), "r1": series(24)}}
	run := func(t *testing.T, x *setup, faults *FaultContext) (EventRecord, faultStages) {
		var early, late time.Time
		load := func() {
			late = x.advance()
		}
		return runPlantedFault(t, x.e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.25}}, func() {
			early = x.e.now().Add(-time.Hour)
			load()
		}, func() faultCut {
			after, afterErr := faults.ReadListenerMetrics(context.Background(), "after")
			past := x.advance()
			frame := func(session, listener string, seq uint64, word string, at time.Time) FrameTranscript {
				return FrameTranscript{SessionID: session, ListenerInstance: listener, StreamSeq: seq, ReceivedAt: at, AnsweredAt: at, AnswerWord: word}
			}
			frames := []FrameTranscript{
				// r0: one frame answered before its first read, then two receipts, one of them
				// answered twice.
				frame("s3", "r0", 1, bus.RelayReplyReceived, early),
				frame("s3", "r0", 2, bus.RelayReplyReceived, late),
				frame("s3", "r0", 3, bus.RelayReplyDone, late),
				frame("s3", "r0", 3, bus.RelayReplyReceived, late),
				// r1: three receipts, then one answered after its second read.
				frame("s1", "r1", 4, bus.RelayReplyReceived, late),
				frame("s1", "r1", 5, bus.RelayReplyDone, late),
				frame("s1", "r1", 6, bus.RelayReplyReceived, late),
				frame("s1", "r1", 7, bus.RelayReplyReceived, past),
				// r2's frame belongs to no listener read.
				frame("s2", "r2", 8, bus.RelayReplyReceived, late),
			}
			c := faultTestCut(x.e, frames, StorageToReceiptSummary{})
			c.Absent = map[string]bool{"s0": true}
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
		if want := []string{"reads/r0-before", "reads/r1-before", "reads/r0-after", "reads/r1-after"}; !slices.Equal(objects, want) {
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
		// The reads after the window still run, and the record keeps their bodies.
		{"a refused /metrics read before", full, nil, map[string]error{"before": errors.New("http://r0.example/metrics: 404 not found")}, "arm", "404", true, 2},
		{"a refused /metrics read after", full, nil, map[string]error{"after": errors.New("http://r1.example/metrics: 503 unavailable")}, "finalize", "after the window", true, 2},
		{"an after body without the delivered series", map[string]map[string]string{"before": full["before"], "after": {"r0": series(15), "r1": "other_total 1\n"}}, nil, nil, "finalize", "listener r1", true, 4},
		{"a listener with no read after", map[string]map[string]string{"before": full["before"], "after": {"r0": series(15)}}, nil, nil, "finalize", "listener r1 has no /metrics read after", true, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x, faults := newSetup(t, row.counts, row.build, row.refuse)
			record, stages := run(t, x, faults)
			failed := map[string]error{"arm": stages.arm, "finalize": stages.finalize}[row.stage]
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
// that went out counts once, however many of its frames do. A frame answered before the window
// (an earlier event's message) counts none, and so do a progress, a nak, a silent session's frame
// and an answer that did not go out.
func TestTheCountAtSendFaultCountsEachOfItsDeliveriesSuccessfulReceiptOnce(t *testing.T) {
	t.Parallel()
	type frameAnswer struct{ word, err string }
	received, done, nak := frameAnswer{word: bus.RelayReplyReceived}, frameAnswer{word: bus.RelayReplyDone}, frameAnswer{word: bus.RelayReplyNak}
	// The answers of the frames of each of s1's messages, by stream sequence, in order. Four of
	// them hold a receipt: 2, 3, 4 and 5.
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
		name string
		// delta is the listener's delivered count's rise across the window.
		delta    int64
		excess   int64
		observed bool
	}{
		// A listener built without the fault counts the four receipts.
		{"a listener that counts each receipt", 4, 0, false},
		// A listener built with it counts each of the 11 frames its relay sent: absent s0's one
		// and s1's ten.
		{"a listener that counts each frame it sends", 11, 7, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := newEventTestContext(t, 2)
			// s1 is on r1, whose counts are read; frames answered before the first read are an
			// earlier event's.
			for i, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone, bus.RelayReplyReceived} {
				at := e.now()
				s.frames = append(s.frames, FrameTranscript{SessionID: "s1", ListenerInstance: "r1", StreamSeq: uint64(100 + i), ReceivedAt: at, AnsweredAt: at, AnswerWord: word})
			}
			readAt := func() time.Time {
				_ = e.sleep(context.Background(), time.Second)
				return e.now()
			}
			e.Faults = &FaultContext{
				CountAtSendBuild: func() (any, error) { return map[string]any{"tags": []string{faultBuildTag}}, nil },
				ReadListenerMetrics: func(_ context.Context, when string) ([]ListenerMetricsRead, error) {
					count := int64(10)
					if when == "after" {
						count += row.delta
					}
					body := faultTestMetrics(count)
					return []ListenerMetricsRead{{InstanceID: "r1", At: readAt(), Body: body, Object: faultTestRef("r1-"+when, body)}}, nil
				},
			}
			load := func() {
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
			// The absent_recipients share 0.5 makes s0 absent: its delivery gets no frame.
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: "count_at_send", Params: map[string]any{"absent_share": 0.5}}, load, func() faultCut {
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

// storeFaultFake is a store fault's injector on fakes of its reads. Its first step sends once for
// each of outcomes, a second apart on the clock, takes stored as the act's messages, and fills the
// fault's own reads as shown says (the listener's answer the sender lost, the holders before and
// after and the claim, the former holder's unread messages); the expiry fault's second step,
// faultExpiryWait later, reads stored gone where shown, else still there. Its committed read, a
// second later on the clock, answers committed at that time with readErr, and the expiry fault's
// MaxAge back. stepErr fails the first step.
type storeFaultFake struct {
	e         *EventContext
	name      string
	outcomes  []string
	stored    []FaultMessage
	shown     bool
	committed StoreFaultCommitted
	readErr   error
	stepErr   error
	// steps, reads and restores count the steps run, the committed reads and the restores;
	// sentAt and readAt are when the last send returned and when the committed read ended.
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
		for _, outcome := range f.outcomes {
			_ = f.e.sleep(ctx, time.Second)
			f.sentAt = f.e.now()
			act.Sends = append(act.Sends, FaultSend{Session: "s2", To: "s0", Outcome: outcome, At: f.sentAt})
		}
		act.Stored = slices.Clone(f.stored)
		switch f.name {
		case "lost_publish_answer":
			act.ListenerStatus = &HopAnswer{Method: http.MethodPost, Path: "/v1/messages/send", ForwardedAt: act.ActedAt, Status: http.StatusOK, AnsweredAt: new(f.sentAt), CutAt: f.sentAt}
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
			act.Expiry = read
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

// withStoreFault is faults with fake's injector as the one of fake's fault.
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

// storeFaultFrame is session's delivered-th frame of stream sequence seq, at at.
func storeFaultFrame(session string, seq uint64, delivered int, at time.Time) FrameTranscript {
	return FrameTranscript{SessionID: session, StreamID: "stream-a", StreamSeq: seq, Delivered: delivered, ReceivedAt: at, AnsweredAt: at, AnswerWord: bus.RelayReplyReceived}
}

// Each store fault records its three observations, each with its own source and its own time: the
// sender's status when its last send returned, the recipients' effects at the transcripts' cut,
// joined to the act's stored messages by session and stream sequence (s1's two frames of message 7
// one receipt, a frame of another message none), and the committed effects when the read after the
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
				stored:    []FaultMessage{{StreamSeq: 7, Subject: "notifications.agent.s1", EventID: "e7"}},
				committed: StoreFaultCommitted{Messages: []FaultCommittedRead{{StreamSeq: 7, Found: true, EventID: "e7"}}}}
			e.Faults = withStoreFault(&FaultContext{}, fake)
			var cutAt time.Time
			record, stages := runPlantedFault(t, e, ScheduledEvent{Name: name}, nil, func() faultCut {
				// The cut comes a second after the last send, as the step's settle puts time between them.
				if err := e.sleep(context.Background(), time.Second); err != nil {
					t.Fatal(err)
				}
				at := e.now()
				c := faultTestCut(e, []FrameTranscript{storeFaultFrame("s1", 7, 1, at), storeFaultFrame("s1", 7, 2, at), storeFaultFrame("s2", 8, 1, at)}, StorageToReceiptSummary{})
				c.Registrations = []RegistrationTranscript{{SessionID: "s0", At: at, GapAnswer: true, Status: http.StatusOK}}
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
			if sender.Value != outcome || !slices.Equal(received, []string{"e7"}) || !slices.Equal(effects, []string{"e7"}) {
				t.Errorf("the sides hold %v, %v and %v; want %s, one receipt of e7 and e7 committed", sender.Value, recipient.Value, committed.Value, outcome)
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
				if record.Fields["former_holder"] != "s0" || record.Fields["current_holder"] != "s1" || record.Fields["unread_before"] != 1 {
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
	stored := []FaultMessage{{StreamSeq: 7, Subject: "notifications.agent.s1", EventID: "e7"}}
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
			cut.Registrations = []RegistrationTranscript{{SessionID: "s0", At: at, GapAnswer: row.shown, Status: http.StatusOK}}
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

// faultTestListener serves the workload rig's stub listener with the two listener behaviours the
// store faults read that the stub does not model, and answers its address. A send stores an
// envelope whose payload summary is the message, as the listener's does
// (contracts.MessageEnvelope), and relays it to its target session; a registration whose resume
// point lies before the stream's first message is answered with a gap, as the listener answers a
// resume point the stream no longer holds. Every other route is the stub's.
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

// faultTestSend stores body's message as the listener stores a send, its text the envelope's
// payload summary, on its target's agent subject, and relays the stored message to the target as
// the rig's stub relays one.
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

// faultTestResumeGone is whether registration's resume point lies before the stream's first
// message, so the stream no longer holds the message after it.
func faultTestResumeGone(rig *workloadTestRig, registration listenerwire.SubscribeRequest) bool {
	if registration.Delivery == nil || registration.Delivery.Resume == nil || registration.Delivery.Resume.Seq == nil {
		return false
	}
	info, err := rig.js.StreamInfo(bus.Stream)
	return err == nil && *registration.Delivery.Resume.Seq+1 < info.State.FirstSeq
}

// faultTestKeeper stands for the listener's keeper, which the rig does not run: once the stream
// exists it keeps the MaxAge and duplicate window it first reads, and puts them back a second after
// it reads them changed, as the keeper does within its period, until ctx ends.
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

// faultTestRecord is the part of a store fault's record in a run's faults section that the
// workload test reads.
type faultTestRecord struct {
	Outcome             string             `json:"outcome"`
	Error               *string            `json:"error"`
	SenderStatus        faultTestSide      `json:"sender_status"`
	RecipientTranscript faultTestSide      `json:"recipient_transcript"`
	CommittedEffect     faultTestSide      `json:"committed_effect"`
	ListenerStatus      *HopAnswer         `json:"listener_status"`
	RemovalObserved     bool               `json:"removal_observed"`
	GapObserved         bool               `json:"gap_observed"`
	MaxAgeRestored      *MaxAgeRestoreRead `json:"max_age_restored"`
	Evidence            []EventEvidence    `json:"evidence"`
	Boundaries          faultBoundaries    `json:"boundaries"`
}

// faultTestSide is one of a store fault's sides as its record holds it.
type faultTestSide struct {
	Source string          `json:"source"`
	Value  json.RawMessage `json:"value"`
	At     *time.Time      `json:"at"`
}

// lostAnswerAndExpiryRun runs the workload rig with fault planted over its one step, whose schedule
// lasts duration after a 300 ms ramp, on the test's listeners and keeper, and answers the fault's
// record, the act it read, and the run's store.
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

// faultTestStrings is a side's value read as a list of strings.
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
// the sender: its outcome is unknown with a transport error, while the listener took the whole send
// and answered 200, the stream's read finds the marked message stored and the target received it.
// The expiry lowers the stream's MaxAge to faultExpiryAge faultExpiryWait after its sends, the
// marked messages are gone and the first sequence moved, its target reads a gap when it registers
// again, the committed read finds nothing, and MaxAge is read back. The rig's stub stores no message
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
		if status := record.ListenerStatus; status == nil || status.Status != http.StatusOK || status.AnsweredAt == nil || status.Method != http.MethodPost {
			t.Errorf("the hop recorded the listener's answer %+v, want its 200 to the send", status)
		}
		if len(act.Stored) != 1 || !strings.HasPrefix(act.Stored[0].EventID, "fault-test-") || !onAgentSubject(act.Stored[0].Subject, act.Target) {
			t.Fatalf("the act read the stored messages %+v, want the one marked send to %s", act.Stored, act.Target)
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
		record, act, store := lostAnswerAndExpiryRun(t, "expired_or_restored_stream", faultExpiryWait+3*time.Second)
		expiry := act.Expiry
		if expiry == nil || expiry.MaxAgeSet != faultExpiryAge || expiry.DuplicatesSet > faultExpiryAge || expiry.FirstSeqAfter <= expiry.FirstSeqBefore || len(expiry.Remaining) != 0 {
			t.Fatalf("the expiry read %+v, want MaxAge lowered to %v and the first sequence moved", expiry, faultExpiryAge)
		}
		var stored []uint64
		for _, m := range act.Stored {
			stored = append(stored, m.StreamSeq)
		}
		// The schedule runs each step at its offset from the measured window's start, and the first
		// step can start after that, behind the profile's operations at the same offset.
		measuredFrom := record.Boundaries.MeasuredFrom
		if len(stored) != faultMessages || !slices.Equal(expiry.Gone, stored) || measuredFrom == nil || expiry.LoweredAt.Sub(*measuredFrom) < faultExpiryWait {
			t.Errorf("the act stored %v and read %v gone, lowered at %v after the measured window began at %v; want each of its %d messages gone, %v later", stored, expiry.Gone, expiry.LoweredAt, measuredFrom, faultMessages, faultExpiryWait)
		}
		if !record.RemovalObserved || !record.GapObserved {
			t.Errorf("removal_observed %t and gap_observed %t, want both", record.RemovalObserved, record.GapObserved)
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
