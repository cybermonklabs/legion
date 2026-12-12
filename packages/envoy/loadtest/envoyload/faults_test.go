package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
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
		s.rejected = append(s.rejected, RejectedFrame{FrameIdentity: identity, At: s.now()})
		return
	}
	s.frames = append(s.frames, frame)
}

// faultStages is the error of each stage of one planted fault's lifecycle.
type faultStages struct{ arm, act, finalize, disarm error }

// runPlantedFault takes event's planted fault through its lifecycle as runStep does: arm; then,
// once armed, load, which stands for the step's load, and a store fault's act; finalize at the cut
// cut makes; and disarm. It then disarms again a second later and requires that second disarm to
// change nothing. It answers the record after the first disarm, and each stage's error.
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
		if isStoreFault(event.Name) {
			stages.act = fault.act(ctx)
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
				var commands []string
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
					Stream: "LOAD_MESSAGES", BackupDir: "/work/load-backup",
					Command: func(_ context.Context, command string, args ...string) (string, error) {
						commands = append(commands, command+" "+strings.Join(args, " "))
						return "command completed", nil
					},
				}
				observe := func(context.Context) (StoreFaultObservations, error) {
					injectCalls++
					o := StoreFaultObservations{SenderStatus: "accepted", RecipientEffects: []string{"effect-1"}, CommittedEffects: []string{"effect-1"}, At: e.now(), FormerHolder: "s0", CurrentHolder: "s1"}
					if observed {
						switch name {
						case "lost_publish_answer":
							o.SenderStatus = "unknown"
						case "paused_former_holder":
							o.FormerHolderPaused = true
						case "role_transfer_unread_mail":
							o.UnreadBefore = 1
						case "expired_or_restored_stream":
							o.StreamRestored = true
							o.GapObserved = true
						}
					}
					return o, nil
				}
				faults.LosePublishAnswer, faults.PauseFormerHolder, faults.TransferUnreadMail, faults.ExpireOrRestore = observe, observe, observe, observe
				faults.ObserveStoreFault = func(ctx context.Context, _ string) (StoreFaultObservations, error) { return observe(ctx) }
				e.Faults = faults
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
					if injectCalls == 0 {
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
				if name == "expired_or_restored_stream" {
					want := []string{"nats stream backup LOAD_MESSAGES /work/load-backup", "nats stream restore /work/load-backup"}
					if !slices.Equal(commands, want) {
						t.Fatalf("backup/restore commands=%v", commands)
					}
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

// A store fault records whether its three observations agree as an observation: one that shows
// its fault succeeds whether they agree or not, false and duplicate effects included. One whose
// injector fails, whose observations show no fault or carry no read time, that the step never
// planted, or that has no injector, fails with what its record holds; each is removed at most once.
func TestAStoreFaultReportsAgreementAndFailsOnlyWhenItsFaultIsNotShown(t *testing.T) {
	t.Parallel()
	refused := errors.New("the injector could not plant the fault")
	for _, row := range []struct {
		name     string
		fault    string
		observed StoreFaultObservations
		injector error
		noInject bool
		skipAct  bool
		stage    string
		err      string
		agree    any
		evidence string
	}{
		{name: "observations that disagree", fault: "lost_publish_answer", observed: StoreFaultObservations{SenderStatus: "unknown", CommittedEffects: []string{"stored-not-received"}}, agree: false},
		{name: "duplicate effects", fault: "lost_publish_answer", observed: StoreFaultObservations{SenderStatus: "unknown", RecipientEffects: []string{"e1", "e1"}, CommittedEffects: []string{"e1", "e1"}}, agree: false},
		{name: "an injector that fails", fault: "expired_or_restored_stream", injector: refused, stage: "act", err: refused.Error(), evidence: "nats_stream_backup"},
		{name: "a fault not shown", fault: "paused_former_holder", observed: StoreFaultObservations{SenderStatus: "accepted", RecipientEffects: []string{"e1"}, CommittedEffects: []string{"e1"}, FormerHolder: "s0", CurrentHolder: "s1"}, stage: "finalize", err: "was not observed", agree: true, evidence: "fault_observations"},
		{name: "observations with no read time", fault: "role_transfer_unread_mail", observed: StoreFaultObservations{SenderStatus: "accepted"}, stage: "finalize", err: "no read time", evidence: "fault_observations"},
		{name: "a fault the step never planted", fault: "lost_publish_answer", skipAct: true, stage: "finalize", err: "was not planted"},
		{name: "no injector", fault: "role_transfer_unread_mail", noInject: true, stage: "arm", err: "no injector"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e, _, _ := newEventTestContext(t, 1)
			var commands []string
			inject := func(context.Context) (StoreFaultObservations, error) {
				if row.injector != nil {
					return StoreFaultObservations{}, row.injector
				}
				o := row.observed
				if row.err != "no read time" {
					o.At = e.now()
				}
				return o, nil
			}
			faults := &FaultContext{Stream: "LOAD_MESSAGES", BackupDir: "/work/load-backup",
				Command: func(_ context.Context, command string, args ...string) (string, error) {
					commands = append(commands, command+" "+strings.Join(args, " "))
					return "command completed", nil
				},
				ObserveStoreFault: func(ctx context.Context, _ string) (StoreFaultObservations, error) { return inject(ctx) },
			}
			if !row.noInject {
				faults.LosePublishAnswer, faults.PauseFormerHolder, faults.TransferUnreadMail, faults.ExpireOrRestore = inject, inject, inject, inject
			}
			e.Faults = faults
			ctx := context.Background()
			fault, err := startPlantedFault(e, ScheduledEvent{Name: row.fault})
			if err != nil {
				t.Fatal(err)
			}
			stages := map[string]error{"arm": fault.arm(ctx)}
			if stages["arm"] == nil && !row.skipAct {
				stages["act"] = fault.act(ctx)
			}
			stages["finalize"] = fault.finalize(ctx, faultTestCut(e, nil, StorageToReceiptSummary{}))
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
			if row.stage == "" {
				if record.Outcome != "made" || record.Error != nil || record.Fields["fault_seen"] != true || record.Fields["agree"] != row.agree {
					t.Errorf("the record is %+v, want it made with fault_seen true and agree %v", record, row.agree)
				}
				requireFaultRecordSchema(t, "store_fault", record)
				return
			}
			if record.Outcome != "failed" || record.Error == nil || !strings.Contains(*record.Error, row.err) || record.Fields["fault_seen"] == true {
				t.Errorf("the record is %+v, want it failed naming %q", record, row.err)
			}
			if row.agree != nil && record.Fields["agree"] != row.agree {
				t.Errorf("agree is %v, want %v", record.Fields["agree"], row.agree)
			}
			if _, ok := faultEvidence(record, row.evidence); row.evidence != "" && !ok {
				t.Errorf("the failed record lost its %s evidence: %+v", row.evidence, record.Evidence)
			}
			boundaries, _ := record.Fields["boundaries"].(faultBoundaries)
			if (boundaries.RemovedAt != nil) != (row.stage != "arm") {
				t.Errorf("the record's removal is %v; want one exactly where the fault was armed", boundaries.RemovedAt)
			}
			if row.fault == "expired_or_restored_stream" && !slices.Equal(commands, []string{"nats stream backup LOAD_MESSAGES /work/load-backup"}) {
				t.Errorf("a failed injector ran %v, want the backup alone", commands)
			}
		})
	}
}
