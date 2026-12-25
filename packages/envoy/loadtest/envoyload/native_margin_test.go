package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The margin ladder's added sources, over a draw of every source of a 10-minute step of the
// synthetic profile at ten times on 2 partitions, each reaching partition 0's contexts alone, keep
// the profile's family mix and recipient-count histogram: each routed family's share of the
// sources is its stored rate times its share of draws with recipients, over every such family's,
// within 0.02, and each family's share of each recipient count is the profile's among its draws
// with recipients, within 0.03, each source's recipients counted by the contexts the ledger gives
// it from the plan's registrations.
func TestTheMarginLaddersAddedSourcesKeepTheProfilesFamilyMixAndRecipientCounts(t *testing.T) {
	t.Parallel()
	const partitions, contextCap = 2, 4
	data, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ResolveProfile(pf, "synthetic-native", "10", nil)
	if err != nil {
		t.Fatal(err)
	}
	built, err := BuildSchedule(profile, 20903, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	plan, _, err := planNativeStep(built, profile, partitions)
	if err != nil {
		t.Fatal(err)
	}
	_, _, repositories := nativeMaxima([]EffectivePhase{{Profiles: []ResolvedProfile{profile}, Margin: &marginSpec{}}}, contextCap)
	ledger := newNativeLedger(map[string][]string{workloadProject: repositories})
	for sid, contexts := range plan.contexts {
		for k, c := range contexts {
			ledger.Registered(sid, fmt.Sprint(k), c.Projects, c.Follows, NativeRegistration{})
		}
	}
	l := newMarginLadder(marginLadderConfig{sources: sourceMaker{reach: nativeReach(ledger, partitions), subjects: plan.marginSubjects()}, partitions: partitions})
	routes := l.routes()
	if len(routes) < 1000 {
		t.Fatalf("the ladder draws from %d sources, want at least 1000 for the shares to hold", len(routes))
	}
	families, counts := map[string]float64{}, map[string]map[int]float64{}
	for _, route := range routes {
		recipients := map[string]bool{}
		for p := range route.reach {
			if p != marginRaised {
				t.Fatalf("the source on %s reaches partition %d", route.subject, p)
			}
		}
		for _, r := range ledger.EligibleRecipients(StoredMessage{Subject: route.subject, StreamSeq: math.MaxUint64, StoredAt: time.Now()}).Recipients {
			sid, _ := recipientSession(r)
			recipients[sid] = true
		}
		family := bus.SubjectFamily(route.subject)
		families[family]++
		if counts[family] == nil {
			counts[family] = map[int]float64{}
		}
		counts[family][len(recipients)]++
	}
	weights, total := map[string]float64{}, 0.0
	for family, rate := range profile.Axes.StoredPerSByFamily.Value {
		if !nativeRoutedFamily(family) {
			continue
		}
		for _, b := range profile.Axes.RecipientsPerMessageByFamily.Value[family] {
			if b.Recipients > 0 {
				weights[family] += rate * b.Share
			}
		}
		total += weights[family]
	}
	for family, weight := range weights {
		if got, want := families[family]/float64(len(routes)), weight/total; math.Abs(got-want) > 0.02 {
			t.Errorf("%s is %.3f of the added sources, want the profile's %.3f", family, got, want)
		}
		for _, b := range profile.Axes.RecipientsPerMessageByFamily.Value[family] {
			if b.Recipients == 0 {
				continue
			}
			got, want := counts[family][int(b.Recipients)]/families[family], b.Share*profile.Axes.StoredPerSByFamily.Value[family]/weight
			if math.Abs(got-want) > 0.03 {
				t.Errorf("%s's sources reach %g contexts in %.3f of its draws, want the profile's %.3f: %v", family, b.Recipients, got, want, counts[family])
			}
		}
	}
}

// marginTestLedger gives a source on a subject of partition p's sessions, by the subject's name,
// one context of that session: a fake publication log's eligibility.
type marginTestLedger map[string]string

func (l marginTestLedger) EligibleRecipients(msg StoredMessage) EligibleResult {
	result := EligibleResult{ByKind: map[string]int{RecipientSession: 0}}
	if sid, ok := l[msg.Subject]; ok {
		result.add(RecipientSession, sid+"/ctx")
	}
	return result
}

// A ladder over two partitions whose window offers 40 copies a second over both, 10 of them to
// partition 0, each copy 500 bytes: rung 0 sets o to 20 copies and 10,000 bytes a second, and rung
// k intends 20 × 1.25^k. A rung that stores partition 0 under 90% of what it offered stops the
// ladder behind; one that offers under marginLimitedShare of its intended rate while its open loop
// was at its bound in the window, and keeps up, stops it driver-limited, and one as short that never
// reached its bound climbs on; one past neither stops at the ceiling. A ladder whose deliveries,
// counted once after its drain, hold any lost, owed or twice-delivered one has failed. Each record
// it writes is a margin record of results-v1.schema.json.
func TestTheMarginLadderSetsOAtRungZeroAndStopsAtItsFirstFailingRung(t *testing.T) {
	t.Parallel()
	sids := map[uint32]string{}
	for i := 0; len(sids) < 2; i++ {
		sid := fmt.Sprintf("ses_margin_%d", i)
		if p := native.FanoutPartition(sid, 2); sids[p] == "" {
			sids[p] = sid
		}
	}
	ledger := marginTestLedger{"zero": sids[0], "one": sids[1]}
	type rung struct {
		offered, stored uint64
		atBound         bool
	}
	for _, row := range []struct {
		name  string
		rungs []rung
		stop  string
		owed  int
	}{
		{"behind at rung 2", []rung{{20, 20, false}, {50, 50, false}, {62, 50, false}}, marginStopBehind, 3},
		{"driver-limited at rung 1", []rung{{20, 20, false}, {40, 40, true}}, marginStopDriverLimited, 0},
		{"short of its rate at rung 1 but never at its bound, at its ceiling", []rung{{20, 20, false}, {40, 40, false}, {62, 61, false}}, marginStopCeiling, 0},
		{"at its ceiling of rung 2", []rung{{20, 20, false}, {50, 50, false}, {62, 61, false}}, marginStopCeiling, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			k := 0
			start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
			window := func(k int) (time.Time, time.Time) {
				from := start.Add(time.Duration(k)*3*time.Second + time.Second)
				return from, from.Add(2 * time.Second)
			}
			l := newMarginLadder(marginLadderConfig{
				log: func(_ context.Context, from, _ time.Time) ([]StoredMessage, error) {
					var messages []StoredMessage
					for i := range row.rungs[k].offered + 60 {
						subject := "zero"
						if i >= row.rungs[k].offered {
							subject = "one"
						}
						messages = append(messages, StoredMessage{StreamSeq: uint64(k)*1000 + i + 1, Subject: subject, StoredAt: from})
					}
					return messages, nil
				},
				eligible: ledger,
				copies: func(_ context.Context, from time.Time) ([]storedCopy, error) {
					var copies []storedCopy
					for i := range row.rungs[k].stored + 60 {
						p := uint32(0)
						if i >= row.rungs[k].stored {
							p = 1
						}
						copies = append(copies, storedCopy{partition: p, source: uint64(k)*1000 + i + 1, at: from.Add(time.Second), bytes: 500})
					}
					return copies, nil
				},
				last: func(context.Context, string) (time.Time, error) {
					_, to := window(k)
					return to, nil
				},
				conn:       func(string) *nats.Conn { return nil },
				partitions: 2, rung: 3 * time.Second, window: 2 * time.Second, ceiling: 2, drainBound: time.Minute,
			})
			l.record.Phase = "margin"
			for ; k < len(row.rungs); k++ {
				if k > 0 {
					l.raise(k)
				}
				from, to := window(k)
				if row.rungs[k].atBound {
					l.offered.atBound = append(l.offered.atBound, BoundWait{From: from, S: 0.5})
				}
				more, err := l.end(context.Background(), k, from, to)
				if err != nil {
					t.Fatal(err)
				}
				if more != (k < len(row.rungs)-1) {
					t.Fatalf("rung %d answers climb on %t: %s", k, more, workloadRaw(l.record))
				}
			}
			if l.record.OCopiesPerS == nil || *l.record.OCopiesPerS != 20 || *l.record.OBytesPerS != 10000 {
				t.Errorf("o is %v copies and %v bytes a second, want 20 and 10000", l.record.OCopiesPerS, l.record.OBytesPerS)
			}
			if l.record.Stop == nil || *l.record.Stop != row.stop {
				t.Errorf("the ladder stopped %v, want %s", l.record.Stop, row.stop)
			}
			if got := l.record.Rungs[1].IntendedCopiesPerS; got != 25 {
				t.Errorf("rung 1 intends %g copies a second, want 25", got)
			}
			l.judge(StorageToReceiptSummary{Owed: &row.owed})
			if c := l.record.Correctness; c == nil || c.Owed != row.owed || c.Failed != (row.owed > 0) {
				t.Errorf("the ladder's correctness is %+v after %d owed, want it failed only with some owed", c, row.owed)
			}
			schema := resultsSchema(t, "#/$defs/margin_record")
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(l.record)))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Errorf("the ladder's record is no margin record: %v\n%s", err, workloadRaw(l.record))
			}
		})
	}
}

// A rung's count waits for its window to close on each stream it reads: for ENVOY_NOTIFICATIONS' and
// ENVOY_MAILBOXES' leaders each to show a message stored after the window's end. A publication or a
// copy stored 10 ms before the end that its stream shows only after the count's first read of its
// last stored time counts in that window; streams that show no message after the end within the
// next rung's first part close the window quiet, the count read at that bound, and the rung names
// them. Control: margin-window-read-at-end, a count read as the window ends, fails it.
func TestARungCountsWhatItsStreamsShowOnlyAfterItsWindowsEnd(t *testing.T) {
	t.Parallel()
	sid := ""
	for i := 0; sid == ""; i++ {
		if s := fmt.Sprintf("ses_margin_%d", i); native.FanoutPartition(s, 2) == marginRaised {
			sid = s
		}
	}
	ledger := marginTestLedger{"zero": sid}
	for _, row := range []struct {
		name string
		// late is the stream that shows a message stored 10 ms before the end, and one stored after
		// it, only from its second read of its last stored time on, "" for none; quiet streams show
		// none after the end.
		late            string
		offered, stored int
		quiet           []string
	}{
		{"a publication stored before the end and shown after it", bus.Stream, 11, 10, []string{}},
		{"a copy stored before the end and shown after it", native.MailboxStream, 10, 11, []string{}},
		{"quiet streams", "", 10, 10, []string{bus.Stream, native.MailboxStream}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const bound = 300 * time.Millisecond
			to := time.Now()
			from := to.Add(-time.Second)
			var mu sync.Mutex
			reads := map[string]int{}
			shown := func(stream string) bool { return row.late == stream && reads[stream] > 1 }
			l := newMarginLadder(marginLadderConfig{
				log: func(context.Context, time.Time, time.Time) ([]StoredMessage, error) {
					mu.Lock()
					defer mu.Unlock()
					var messages []StoredMessage
					for i := range 10 {
						messages = append(messages, StoredMessage{StreamSeq: uint64(i + 1), Subject: "zero", StoredAt: from.Add(time.Duration(i) * 50 * time.Millisecond)})
					}
					if shown(bus.Stream) {
						messages = append(messages, StoredMessage{StreamSeq: 11, Subject: "zero", StoredAt: to.Add(-10 * time.Millisecond)})
					}
					return messages, nil
				},
				eligible: ledger,
				last: func(_ context.Context, stream string) (time.Time, error) {
					mu.Lock()
					defer mu.Unlock()
					reads[stream]++
					if len(row.quiet) > 0 || (row.late == stream && !shown(stream)) {
						return to.Add(-10 * time.Millisecond), nil
					}
					return to.Add(5 * time.Millisecond), nil
				},
				copies: func(context.Context, time.Time) ([]storedCopy, error) {
					mu.Lock()
					defer mu.Unlock()
					var copies []storedCopy
					for i := range 10 {
						copies = append(copies, storedCopy{partition: marginRaised, source: uint64(i + 1), at: from.Add(time.Duration(i)*50*time.Millisecond + 10*time.Millisecond), bytes: 500})
					}
					if shown(native.MailboxStream) {
						copies = append(copies, storedCopy{partition: marginRaised, source: 11, at: to.Add(-10 * time.Millisecond), bytes: 500})
					}
					return copies, nil
				},
				conn:       func(string) *nats.Conn { return nil },
				partitions: 2, rung: time.Second + bound, window: time.Second, drainBound: time.Second,
			})
			if _, err := l.end(t.Context(), 0, from, to); err != nil {
				t.Fatal(err)
			}
			closed := time.Now()
			r := l.record.Rungs[0]
			secs := to.Sub(from).Seconds()
			offered, stored := math.Round(r.OfferedCopiesPerS*secs), math.Round(r.StoredCopiesPerS*secs)
			if offered != float64(row.offered) || stored != float64(row.stored) || !slices.Equal(r.ClosedQuiet, row.quiet) {
				t.Errorf("the rung counts %g copies of partition 0 offered and %g stored, its window closed quiet on %q; want %d, %d and %q", offered, stored, r.ClosedQuiet, row.offered, row.stored, row.quiet)
			}
			if len(row.quiet) > 0 && closed.Before(to.Add(bound)) {
				t.Errorf("the quiet window closed at %s, before its bound %s", closed, to.Add(bound))
			}
		})
	}
}

// A margin step's publishes, of its phase and step, answered at 10 ms and refused at 30 ms in rung
// 0's window, at 50 ms in the first part of rung 1 that its window leaves out, and at 20, 40 and
// 60 ms in rung 1's window, beside a direct send and another step's publish there. Each rung's
// publish summary, its sender latency, holds its own window's publishes alone, as the step's holds
// its steady window's.
func TestEachRungsPublishHoldsTheSenderAnswersOfItsOwnWindow(t *testing.T) {
	t.Parallel()
	w, _ := timingTestWorkload(t)
	start := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	l := newMarginLadder(marginLadderConfig{partitions: 2, rung: 7 * time.Second, window: 5 * time.Second, ceiling: 1, drainBound: time.Second})
	l.record.Rungs = []MarginRung{{Rung: 0, From: start.Add(2 * time.Second), To: start.Add(7 * time.Second)}, {Rung: 1, From: start.Add(9 * time.Second), To: start.Add(14 * time.Second)}}
	answer := func(at time.Duration, ms float64, kind, status string, step int) {
		a := workloadAnswer{Kind: kind, Status: status, Phase: new("margin"), Step: new(step)}
		a.answered(start.Add(at-time.Duration(ms*float64(time.Millisecond))), start.Add(at))
		w.recordAnswer(a)
	}
	answer(3*time.Second, 10, "publish", answerPubAck, 3)
	answer(6*time.Second, 30, "publish", answerPublishError, 3)
	answer(8*time.Second, 50, "publish", answerPubAck, 3)
	answer(10*time.Second, 20, "publish", answerPubAck, 3)
	answer(11*time.Second, 40, "publish", answerPubAck, 3)
	answer(13*time.Second, 60, "publish", answerPubAck, 3)
	answer(12*time.Second, 70, "send_direct", "202", 3)
	answer(12*time.Second, 80, "publish", answerPubAck, 4)
	if _, _, err := w.writeAnswers(context.Background(), &answerWindow{answerScope{"margin", 3}, start, start, start.Add(20 * time.Second)}, l.publishSpans()...); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		rung          int
		count         int
		p50, p99, max float64
		byStatus      map[string]int
	}{
		{0, 2, 10, 30, 30, map[string]int{answerPubAck: 1, answerPublishError: 1}},
		{1, 3, 40, 60, 60, map[string]int{answerPubAck: 3}},
	} {
		got := l.record.Rungs[row.rung].Publish
		if got == nil || got.Count != row.count || got.P50MS == nil || *got.P50MS != row.p50 || got.P99MS == nil || *got.P99MS != row.p99 ||
			got.MaxMS == nil || *got.MaxMS != row.max || !maps.Equal(got.ByStatus, row.byStatus) {
			t.Errorf("rung %d's publish is %s, want %d answers, p50 %g, p99 %g and max %g ms by status %v", row.rung, workloadRaw(got), row.count, row.p50, row.p99, row.max, row.byStatus)
		}
	}
}

// The schema types a rung's sender latency and stream reads: a rung with its window's publish
// summary and each stream fan-out writes as its leader answered STREAM.INFO at the window's end
// validates, and one whose publish has no by_status, whose reads leave ENVOY_MAILBOXES out, or
// whose read has no read_at, is refused.
func TestTheSchemaTypesEachRungsSenderLatencyAndStreamReads(t *testing.T) {
	t.Parallel()
	schema := resultsSchema(t, "#/$defs/margin_rung")
	at := time.Date(2026, 12, 23, 0, 0, 7, 0, time.UTC)
	read := FanoutStreamRead{Bytes: new(uint64(2048)), Messages: new(uint64(4)), MaxBytes: new(int64(1 << 20)), ReadAt: at}
	rung := MarginRung{Rung: 1, From: at.Add(-5 * time.Second), To: at,
		Publish:       &AnswerSummary{LatencySummary: latencySummary([]float64{10, 30}), ByStatus: map[string]int{answerPubAck: 2}},
		FanoutStreams: map[string]FanoutStreamRead{topology.ControlStream: read, native.MailboxStream: read, bus.Stream: read}}
	for _, row := range []struct {
		name  string
		edit  func(r map[string]any)
		valid bool
	}{
		{"a rung with its publish and stream reads", func(map[string]any) {}, true},
		{"a publish with no by_status", func(r map[string]any) { delete(r["publish"].(map[string]any), "by_status") }, false},
		{"stream reads that leave ENVOY_MAILBOXES out", func(r map[string]any) { delete(r["fanout_streams"].(map[string]any), native.MailboxStream) }, false},
		{"a stream read with no read_at", func(r map[string]any) {
			delete(r["fanout_streams"].(map[string]any)[topology.ControlStream].(map[string]any), "read_at")
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var value map[string]any
			if err := json.Unmarshal(workloadRaw(rung), &value); err != nil {
				t.Fatal(err)
			}
			row.edit(value)
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(value)))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(doc); (err == nil) != row.valid {
				t.Errorf("the schema's verdict on %s is %v, want valid %t", workloadRaw(value), err, row.valid)
			}
		})
	}
}

// A run file's raise_partition is refused, naming why: on a run on the listener, with a window
// longer than its rung, a ceiling past rung 29, at a time other than the phase's start, beside a
// duration, and beside another event or a planted fault in its phase. The committed margin file
// renders.
func TestARaisePartitionEventIsRefusedOutsideItsPhaseAndBounds(t *testing.T) {
	t.Parallel()
	const margin = "runs/native/scan/margin-p4-s20903.yaml"
	const event = "        drain_bound: 10m\n"
	for _, row := range []struct {
		name, from, to, refusal string
		listener                bool
	}{
		{"on the listener", "    duration: 10m\n", "    duration: 10m\n    events:\n      - event: raise_partition\n        at: 0s\n        rung: 3m\n        window: 2m\n        drain_bound: 10m\n",
			"raise_partition is a native run's event", true},
		{"a window longer than its rung", "window: 2m", "window: 4m", "window 4m0s is longer than its rung 3m0s", false},
		{"a ceiling past rung 29", "ceiling: 29", "ceiling: 30", "ceiling 30 is past rung 29", false},
		{"at 1m", "at: 0s", "at: 1m", "at 1m0s is not 0s", false},
		{"beside a duration", "    ramp: 2m\n", "    ramp: 2m\n    duration: 90m\n", "duration are refused beside raise_partition", false},
		{"beside another event", event, event + "      - event: reconnect_all\n        at: 5m\n", "raise_partition is the one event of its phase", false},
		{"beside a fault", event, event + "    fault:\n      fault: paused_former_holder\n", "raise_partition is the one event of its phase", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, margin)
			if row.listener {
				opts = jobTestOptions(jobTestLoadRun)
			}
			if _, err := RenderJobManifest(opts); err != nil {
				t.Fatalf("the run file renders unchanged with %v", err)
			}
			changed := strings.Replace(string(opts.RunFileData), row.from, row.to, 1)
			if changed == string(opts.RunFileData) {
				t.Fatalf("the run file holds no %q", row.from)
			}
			opts.RunFileData = []byte(changed)
			if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the run file renders: %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}
