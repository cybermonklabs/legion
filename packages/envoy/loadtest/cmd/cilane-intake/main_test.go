package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

func auditFixture() ([]streamMsg, map[string]string, map[string]map[string]bool, []parkedRow, []int64) {
	msgs := []streamMsg{
		{seq: 1, kind: "check_run", id: "d1", checkRunID: 10},
		{seq: 2, kind: "check_run", id: "d2", checkRunID: 10},
		{seq: 3, kind: "workflow_job", id: "d3"},
		{seq: 4, kind: "workflow_run", id: "d4"},
		{seq: 5, kind: "check_suite", id: "d5"},
	}
	effects := map[string]string{"check_run": "ci_check_run", "workflow_job": "ci_job_ack"}
	claims := map[string]map[string]bool{"ci_check_run": {"d1": true, "d2": true}, "ci_job_ack": {"d3": true}}
	parked := []parkedRow{{epoch: 7, seq: 4, kind: "workflow_run", delivery: "d4", reason: "no_handler"}, {epoch: 7, seq: 5, kind: "check_suite", delivery: "d5", reason: "no_handler"}}
	return msgs, effects, claims, parked, []int64{10}
}

// Every message applied or parked once passes, each kind by name.
func TestTheAuditPassesWhenEveryMessageIsAppliedOrParkedOnce(t *testing.T) {
	msgs, effects, claims, parked, runs := auditFixture()
	r := judge(7, msgs, effects, claims, parked, runs)
	if r.Verdict != "PASS" || r.ByKind["check_run"].Applied != 2 || r.ByKind["workflow_run"].Parked["no_handler"] != 1 || r.ByKind["workflow_job"].Applied != 1 {
		t.Fatalf("judge = %+v, faults %q; want PASS with 2 check runs and 1 job applied and the run parked", r, r.Faults)
	}
}

// The control: each fault the audit exists to find is found, and only it.
func TestTheAuditFailsOnEachFaultItLooksFor(t *testing.T) {
	for name, row := range map[string]struct {
		change func(msgs *[]streamMsg, claims map[string]map[string]bool, parked *[]parkedRow, runs *[]int64)
		want   string
	}{
		"a claim missing": {func(_ *[]streamMsg, c map[string]map[string]bool, _ *[]parkedRow, _ *[]int64) {
			delete(c["ci_check_run"], "d2")
		}, "neither applied nor parked"},
		"a parked row missing": {func(_ *[]streamMsg, _ map[string]map[string]bool, p *[]parkedRow, _ *[]int64) { *p = (*p)[1:] }, "neither applied nor parked"},
		"applied and parked": {func(_ *[]streamMsg, _ map[string]map[string]bool, p *[]parkedRow, _ *[]int64) {
			*p = append(*p, parkedRow{epoch: 7, seq: 3, kind: "workflow_job", delivery: "d3", reason: "poison"})
		}, "applied (ci_job_ack) and parked"},
		"a parked row of another epoch": {func(_ *[]streamMsg, _ map[string]map[string]bool, p *[]parkedRow, _ *[]int64) { (*p)[0].epoch = 6 }, "not a message of the stream"},
		"a stray claim": {func(_ *[]streamMsg, c map[string]map[string]bool, _ *[]parkedRow, _ *[]int64) {
			c["ci_job_ack"]["elsewhere"] = true
		}, "names no delivery on the stream"},
		"a check run with no row":   {func(_ *[]streamMsg, _ map[string]map[string]bool, _ *[]parkedRow, r *[]int64) { *r = nil }, "has no ci_check_runs row"},
		"one delivery stored twice": {func(m *[]streamMsg, _ map[string]map[string]bool, _ *[]parkedRow, _ *[]int64) { (*m)[1].id = "d1" }, "on the stream 2 times"},
	} {
		t.Run(name, func(t *testing.T) {
			msgs, effects, claims, parked, runs := auditFixture()
			row.change(&msgs, claims, &parked, &runs)
			r := judge(7, msgs, effects, claims, parked, runs)
			if r.Verdict != "FAIL" || !strings.Contains(strings.Join(r.Faults, "\n"), row.want) {
				t.Fatalf("judge = %s, faults %q; want FAIL naming %q", r.Verdict, r.Faults, row.want)
			}
		})
	}
}

// An audit that read nothing has not passed.
func TestAnAuditOfNoMessageIsUnknown(t *testing.T) {
	if r := judge(7, nil, map[string]string{}, map[string]map[string]bool{}, nil, nil); r.Verdict != "UNKNOWN" {
		t.Fatalf("judge of nothing = %s, want UNKNOWN", r.Verdict)
	}
}

func TestQuantileInterpolatesInsideTheBucketAndSaysWhenItIsPastTheLast(t *testing.T) {
	before := map[float64]float64{0.1: 0, 0.5: 0, math.Inf(1): 0}
	after := map[float64]float64{0.1: 50, 0.5: 100, math.Inf(1): 100}
	if got := quantile(0.5, before, after); math.Abs(got-0.1) > 1e-9 {
		t.Errorf("p50 = %v, want 0.1", got)
	}
	if got := quantile(0.99, before, after); math.Abs(got-(0.1+0.4*(99-50)/50.0)) > 1e-9 {
		t.Errorf("p99 = %v, want inside (0.1, 0.5]", got)
	}
	after[math.Inf(1)] = 200
	if got := quantile(0.99, before, after); !math.IsInf(got, 1) {
		t.Errorf("p99 with half past the last bound = %v, want +Inf", got)
	}
	if got := quantile(0.99, after, after); !math.IsNaN(got) {
		t.Errorf("p99 of no observation = %v, want NaN", got)
	}
}

func TestParseMetricsKeepsTheIntakesSeriesWithTheirLabels(t *testing.T) {
	text := "# HELP x\nenvoy_dispatch_ci_intake_lag_messages 12\n" +
		`envoy_dispatch_ci_intake_apply_seconds_bucket{size="100",le="+Inf"} 3` + "\n" +
		"go_gc_duration_seconds 1\nprocess_cpu_seconds_total 4.5\n"
	got, err := parseMetrics(strings.NewReader(text), keptSeries)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["envoy_dispatch_ci_intake_lag_messages"] != 12 || got["process_cpu_seconds_total"] != 4.5 {
		t.Fatalf("parseMetrics = %v", got)
	}
	if b := bucketCounts(got, applyFamily); b[math.Inf(1)] != 3 {
		t.Fatalf("bucketCounts = %v, want +Inf 3", b)
	}
}

func TestBodyOrderSpreadsTheWeightedActionsEvenly(t *testing.T) {
	next, err := bodyOrder([]laneBody{{name: "a", action: "completed"}, {name: "b", action: "requested"}}, "completed=3:requested=1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 8 {
		got = append(got, next().action)
	}
	if strings.Join(got, ",") != "completed,completed,requested,completed,completed,completed,requested,completed" {
		t.Fatalf("order = %v", got)
	}
	if _, err := bodyOrder([]laneBody{{action: "completed"}}, "queued=1"); err == nil {
		t.Fatal("a weight naming an action no body has was accepted")
	}
}

func sampleAt(ms int64, lag float64, pending uint64, floor, last uint64) sampleLine {
	return sampleLine{T: ms, Metrics: map[string]float64{lagFamily: lag},
		Consumer: &consumerState{NumPending: pending, AckFloorStreamSeq: floor, DeliveredStreamSeq: floor}, Stream: &laneState{LastSeq: last}}
}

// The 10x rule reads the first sample after the peak's end where both lag readings are 0, and a run
// with no sample there is UNKNOWN.
func TestTheCatchUpIsTheFirstSampleAfterThePeakWithNoLag(t *testing.T) {
	phases := []phaseSpan{{Name: "10x", Start: 0, End: 60_000}, {Name: "1x-after", Start: 60_000, End: 900_000}}
	samples := []sampleLine{sampleAt(0, 0, 0, 0, 0), sampleAt(60_000, 5000, 5000, 10_000, 15_000), sampleAt(300_000, 0, 3, 20_000, 20_010), sampleAt(420_000, 0, 0, 25_000, 25_000)}
	r := buildReport(samples, phases, "10x", 0, 10*time.Minute, time.Hour)
	if r.PeakVerdict != "PASS" || r.CatchUpSeconds != 360 {
		t.Fatalf("report = %s after %v s, want PASS after 360 s", r.PeakVerdict, r.CatchUpSeconds)
	}
	if r := buildReport(samples, phases, "10x", 0, 5*time.Minute, time.Hour); r.PeakVerdict != "FAIL" {
		t.Fatalf("a catch-up past the bound = %s, want FAIL", r.PeakVerdict)
	}
	if r := buildReport(samples[:1], phases, "10x", 0, 10*time.Minute, time.Hour); r.PeakVerdict != "UNKNOWN" {
		t.Fatalf("no sample at the peak's end = %s, want UNKNOWN", r.PeakVerdict)
	}
}

func TestTheBacklogIsParkedWhenTheFloorPassesItsLastSequence(t *testing.T) {
	phases := []phaseSpan{{Name: "1x", Start: 0, End: 4_000_000}}
	samples := []sampleLine{sampleAt(0, 0, 0, 0, 1000), sampleAt(10_000, 900, 900, 100, 1100), sampleAt(610_000, 0, 0, 1000, 1500), sampleAt(615_000, 0, 0, 1500, 1500)}
	samples[1].OldestLiveUnackedMS = 5_000
	samples[2].OldestLiveUnackedMS = 600_000
	r := buildReport(samples, phases, "", 1000, 10*time.Minute, time.Hour)
	if r.ParkVerdict != "PASS" || r.ParkSeconds != 600 || r.LiveLagVerdict != "PASS" || r.MaxLiveLag != 10 {
		t.Fatalf("report = park %s %v s, live %s %v s; want PASS 600 s and PASS 10 s", r.ParkVerdict, r.ParkSeconds, r.LiveLagVerdict, r.MaxLiveLag)
	}
}
