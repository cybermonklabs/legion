package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSharedRunClockEvidenceBoundsEveryRelevantClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*judgeInput)
		want   bool
	}{
		{name: "complete", want: true},
		{name: "missing PG start", change: func(in *judgeInput) { in.PGClock.Start = nil }},
		{name: "missing PG end", change: func(in *judgeInput) { in.PGClock.End = nil }},
		{name: "nonfinite offset", change: func(in *judgeInput) { in.PGClock.Start.OffsetMs = new(math.NaN()) }},
		{name: "negative RTT", change: func(in *judgeInput) { in.PGClock.Start.RTTMsMin = new(-1.0) }},
		{name: "missing runner binding", change: func(in *judgeInput) { in.OutboxSampler.RunnerStart = nil }},
		{name: "sampler restarted", change: func(in *judgeInput) { in.OutboxSampler.RunnerEnd.ProcessStart = "different" }},
		{name: "runner restarted", change: func(in *judgeInput) { in.OutboxSampler.RunnerEnd.ContainerID = "different" }},
		{name: "product clock absent", change: func(in *judgeInput) { in.OutboxSampler.ProductProcesses[0].Clock = nil }},
		{name: "product clock backwards", change: func(in *judgeInput) { in.OutboxSampler.ProductProcesses[0].Clock.After = winStart.Add(-time.Hour) }},
		{name: "product clock starts after window", change: func(in *judgeInput) { in.OutboxSampler.ProductProcesses[0].Clock.At = winStart }},
		{name: "product clock ends before window", change: func(in *judgeInput) { in.OutboxSampler.EndProcesses[0].Clock.At = winStart }},
		{name: "shaper restarted", change: func(in *judgeInput) { in.OutboxSampler.EndProcesses[0].ShaperContainerID = "different" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := boundaryClockFixture()
			if tc.change != nil {
				tc.change(&in)
			}
			_, _, _, why := outboxClockUncertainty(in)
			if (why == "") != tc.want {
				t.Fatalf("clock evidence: %q; want known=%t", why, tc.want)
			}
		})
	}
}

func boundaryClockFixture() judgeInput {
	r := samplerProofFixture()
	clock := func(at time.Time) *outboxClockRead {
		return &outboxClockRead{Before: at, At: at, After: at, BootID: "boot", ProcessStart: "100"}
	}
	for _, ps := range [][]outboxProductProcess{r.ProductProcesses, r.EndProcesses} {
		ps[0].Node, ps[0].BootID, ps[0].ProcessStart = "node", "boot", "100"
		ps[0].ShaperContainerID, ps[0].ShaperProcessStart = "containerd://shaper", "90"
		ps[0].Clock = clock(winStart.Add(-time.Minute))
		ps[0].StartedAt = winStart.Add(-2 * time.Minute)
	}
	r.EndProcesses[0].Clock = clock(winStart.Add(3 * time.Minute))
	r.RunnerStart = &outboxRunnerClock{Pod: "runner", UID: "runner-uid", Node: "node", ContainerID: "runner-container", PID: 42, ProcessStart: "101", Clock: *clock(winStart.Add(-time.Minute))}
	r.RunnerEnd = &outboxRunnerClock{Pod: "runner", UID: "runner-uid", Node: "node", ContainerID: "runner-container", PID: 42, ProcessStart: "101", Clock: *clock(winStart.Add(3 * time.Minute))}
	r.RunnerStart.Clock.ProcessStart, r.RunnerEnd.Clock.ProcessStart = "101", "101"
	reading := func() *pgClockReading {
		return &pgClockReading{Reads: 10, OffsetMs: new(0.0), RTTMsMin: new(0.0), RTTMsP50: new(0.0)}
	}
	return judgeInput{Measured: reportWindow{From: winStart, To: winStart.Add(time.Minute)}, PGClock: &pgClocks{Start: reading(), End: reading()}, OutboxSampler: &r}
}

func TestSharedRunOldestClockBoundDoesNotHideALateOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		rawAge, uncertainty, duration float64
		want                         measureState
		value                        float64
	}{
		{name: "true late with lagging sampler", rawAge: 1.6, uncertainty: 1.9, duration: 0.1, want: measureFail, value: 3.5},
		{name: "exact bound", rawAge: 1.5, uncertainty: 0.5, duration: 0.1, want: measurePass, value: 2},
		{name: "over bound", rawAge: 1.500001, uncertainty: 0.5, duration: 0.1, want: measureFail, value: 2.000001},
		{name: "future during read", rawAge: -0.2, uncertainty: 0.1, duration: 0.2, want: measurePass, value: 0.1},
		{name: "future beyond read", rawAge: -0.4, uncertainty: 0.1, duration: 0.2, want: measureUnmeasured},
		{name: "no read duration", rawAge: 0.1, uncertainty: 0.1, want: measureUnmeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads []outboxOldestRead
			for i := range 12 {
				at := winStart.Add(time.Duration(i*5) * time.Second)
				reads = append(reads, outboxOldestRead{ObservedAt: at, State: "owed", Since: new(at.Add(-time.Duration(tc.rawAge * float64(time.Second)))), EventID: new(int64(1)), Owner: new("private-owner"), Destinations: []outboxOldestDestination{{Kind: "owner_topic"}}, ReadDurationSeconds: &outboxOldestDurations{Total: new(tc.duration)}})
			}
			m := outboxOldestWindowMeasure(reads, winStart, winStart.Add(time.Minute), "", "owner", "minute", tc.uncertainty)
			if m.State != tc.want || (tc.want == measureUnmeasured && m.Value != nil) || (tc.want != measureUnmeasured && (m.Value == nil || math.Abs(*m.Value-tc.value) > 1e-8)) {
				t.Fatalf("clock-bounded oldest = %+v; want %s, %g", m, tc.want, tc.value)
			}
		})
	}
}

func TestSharedRunACKPopulationUsesRealLogsAndProcessIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		lines                  []string
		base, final            float64
		prefix, continuous     bool
		wantReconciled         bool
		wantMembership         bool
		uncertainBucket        bool
		noFastBucket           bool
		finalAfterStartup      bool
		startupBeforeContainer bool
	}{
		{name: "all unstamped", lines: []string{"sent=1 published=1 first_id=1 last_id=1 commit_to_ack_unstamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true},
		{name: "failed then retried", lines: []string{"sent=1 published=0 first_id=1 last_id=1", "sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true, wantMembership: true},
		{name: "nonzero base and delayed carryin", lines: []string{"sent=1 published=1 first_id=1 last_id=1 commit_to_ack_unstamped=1", "sent=1 published=1 first_id=2 last_id=2 max_commit_to_ack_ms=10 max_commit_to_ack_id=2 commit_to_ack_sent_stamped=1"}, base: 1, final: 2, prefix: true, continuous: true, wantReconciled: true},
		{name: "duplicate line", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1", "sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true, wantMembership: true},
		{name: "removed postbase line", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 2, prefix: true, continuous: true},
		{name: "closed without required ACK", lines: []string{"sent=1 published=1 first_id=1 last_id=1"}, prefix: true, continuous: true, wantReconciled: true},
		{name: "sparse membership", lines: []string{"sent=1 published=1 first_id=1 last_id=2 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true},
		{name: "missing startup", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, continuous: true},
		{name: "rotation gap", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true},
		{name: "uncertain bucket charged slow", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=800 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true, wantMembership: true, uncertainBucket: true},
		{name: "no bucket below shifted threshold", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, wantReconciled: true, wantMembership: true, noFastBucket: true},
		{name: "startup after first batch", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, continuous: true, finalAfterStartup: true},
		{name: "startup before container identity", lines: []string{"sent=1 published=1 first_id=1 last_id=1 max_commit_to_ack_ms=10 max_commit_to_ack_id=1 commit_to_ack_sent_stamped=1"}, final: 1, prefix: true, continuous: true, startupBeforeContainer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			if err := os.Remove(filepath.Join(dir, "final-metrics-pod.log")); err != nil {
				t.Fatal(err)
			}
			clocks := boundaryClockFixture().PGClock
			clocks.Start.OffsetMs, clocks.End.OffsetMs = new(400.0), new(400.0)
			writeJudgeStepJSON(t, dir, "meta.json", metaFile{WindowStart: winStart, WindowEnd: winStart.Add(time.Minute), PGClock: clocks})
			start := winStart.Add(-2 * time.Minute)
			var log strings.Builder
			if tc.prefix {
				marker := start
				if tc.startupBeforeContainer {
					marker = start.Add(-time.Second)
				}
				fmt.Fprintf(&log, "time=%s level=INFO msg=%q\n", marker.Format(time.RFC3339Nano), "dispatch: loaded github app")
			}
			for i, fields := range tc.lines {
				at := winStart.Add(time.Duration(i+1) * time.Second)
				if tc.name == "duplicate line" {
					at = winStart.Add(time.Second)
				}
				if tc.name == "nonzero base and delayed carryin" && i == 0 {
					at = winStart.Add(-time.Second)
				}
				fmt.Fprintf(&log, "time=%s level=INFO msg=%q instance=publisher %s started=%s\n", at.Format(time.RFC3339Nano), outboxSentBatchMessage, fields, at.Add(-time.Millisecond).Format(time.RFC3339Nano))
			}
			if tc.finalAfterStartup {
				fmt.Fprintf(&log, "time=%s level=INFO msg=%q\n", winStart.Add(2*time.Second).Format(time.RFC3339Nano), "dispatch: loaded github app")
			}
			series := func(n float64) map[string]float64 {
				fast := n
				if tc.uncertainBucket {
					fast = 0
				}
				values := map[string]float64{
					metricKey(liveDeliveryMetric+"_count", map[string]string{"path": "bus"}):                n,
					metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "0.5"}):  fast,
					metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "1"}):    n,
					metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "+Inf"}): n,
				}
				if tc.noFastBucket {
					delete(values, metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "0.5"}))
				}
				return values
			}
			for _, metric := range []struct {
				suffix, labels string
				value          float64
			}{
				{"_count", `path="bus"`, tc.final},
				{"_bucket", `path="bus",le="0.5"`, series(tc.final)[metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "0.5"})]},
				{"_bucket", `path="bus",le="1"`, tc.final},
				{"_bucket", `path="bus",le="+Inf"`, tc.final},
			} {
				if tc.noFastBucket && metric.labels == `path="bus",le="0.5"` {
					continue
				}
				fmt.Fprintf(&log, "time=%s level=INFO msg=%q\n", winStart.Add(2*time.Minute).Format(time.RFC3339Nano), finalMetricsLinePrefix+liveDeliveryMetric+metric.suffix+"{"+metric.labels+"} "+fmt.Sprint(metric.value))
			}
			metricLines := 4
			if tc.noFastBucket {
				metricLines = 3
			}
			fmt.Fprintf(&log, "time=%s level=INFO msg=%q lines=%d complete=true\n", winStart.Add(2*time.Minute).Format(time.RFC3339Nano), finalMetricsEndMessage, metricLines)
			if err := os.WriteFile(filepath.Join(dir, "final-metrics-dispatch-1.log"), []byte(log.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			rec := judgeProcessRecord{Address: "10.0.0.1:8080", Pod: "dispatch-1", StartTime: start, FinalLog: "final-metrics-dispatch-1.log"}
			for seconds := -5; seconds <= 90; seconds += 5 {
				n := tc.base
				if seconds >= 5 {
					n = tc.final
				}
				at := winStart.Add(time.Duration(seconds) * time.Second)
				rec.Scrapes = append(rec.Scrapes, processScrape{At: at, CompletedAt: at, Series: series(n)})
			}
			encoded, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(encoded, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			r := *boundaryClockFixture().OutboxSampler
			r.ProductProcesses[0].StartedAt, r.EndProcesses[0].StartedAt = start, start
			r.LogCoverage = []outboxLogCoverage{{Pod: "dispatch-1", UID: r.ProductProcesses[0].UID, ContainerID: r.ProductProcesses[0].ContainerID, Complete: tc.continuous}}
			writeJudgeStepJSON(t, dir, outboxSamplerFile, r)
			got := readAssembledInput(t, dir).OutboxACKs
			if got == nil || (got.Reason == "") != tc.wantReconciled || (tc.wantReconciled && (got.MembershipReason == "") != tc.wantMembership) {
				t.Fatalf("assembled producer logs: %+v; want reconciliation=%t membership=%t", got, tc.wantReconciled, tc.wantMembership)
			}
			in, _, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			in.OutboxPopulation = &outboxPopulationRead{Window: in.Measured, At: in.Measured.To}
			m := outboxPopulationMeasure(in)
			if tc.wantReconciled && tc.wantMembership {
				want := measurePass
				if tc.uncertainBucket || tc.noFastBucket {
					want = measureFail
				}
				if m.State != want || m.Value == nil {
					t.Fatalf("clock-bounded ACK population = %+v; want %s", m, want)
				}
			} else if m.State != measureUnmeasured || m.Value != nil {
				t.Fatalf("ambiguous or incomplete ACK population qualified: %+v", m)
			}
		})
	}
}
