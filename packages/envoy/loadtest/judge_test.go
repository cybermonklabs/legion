package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// leStr is a bucket bound as its le label, +Inf for the top bucket.
func leStr(le float64) string {
	if math.IsInf(le, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(le, 'g', -1, 64)
}

// histObs adds each latency (seconds) as one observation of metric's histogram under labels, as
// the cumulative _bucket, _count and _sum series the exposition carries.
func histObs(delta map[string]float64, metric string, labels map[string]string, latencies ...float64) {
	withLE := func(le string) map[string]string {
		m := map[string]string{"le": le}
		for k, v := range labels {
			m[k] = v
		}
		return m
	}
	// The series keys do not depend on the latency, so build them once, not per observation.
	bucketKeys := make([]string, len(metrics.LimitBuckets))
	for i, b := range metrics.LimitBuckets {
		bucketKeys[i] = metricKey(metric+"_bucket", withLE(leStr(b)))
	}
	infKey := metricKey(metric+"_bucket", withLE("+Inf"))
	countKey := metricKey(metric+"_count", labels)
	sumKey := metricKey(metric+"_sum", labels)
	for _, lat := range latencies {
		for i, b := range metrics.LimitBuckets {
			if lat <= b {
				delta[bucketKeys[i]]++
			}
		}
		delta[infKey]++
		delta[countKey]++
		delta[sumKey] += lat
	}
}

// httpObs adds HTTP request observations of one (method, route, code).
func httpObs(delta map[string]float64, method, route, code string, latencies ...float64) {
	histObs(delta, httpDurationMetric, map[string]string{"method": method, "route": route, "code": code}, latencies...)
}

// subMaps is a minus b over every key.
func subMaps(a, b map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for k, v := range a {
		out[k] = v - b[k]
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			out[k] = -v
		}
	}
	return out
}

var winStart = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// Two processes, each pre-existing at the window's start, sum per bucket: the window's delta is the
// sum over the two of each process's last scrape minus its first.
func TestTwoUnequalProcessesSumPerBucket(t *testing.T) {
	labelsA := func(d map[string]float64, count int, lat float64) {
		httpObs(d, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{lat}, count)...)
	}
	labelsB := func(d map[string]float64, count int, lat float64) {
		httpObs(d, "GET", "/api/v1/search", "2xx", slices.Repeat([]float64{lat}, count)...)
	}
	aFirst := map[string]float64{}
	labelsA(aFirst, 10, 0.1)
	aLast := map[string]float64{}
	labelsA(aLast, 25, 0.1)
	labelsA(aLast, 15, 0.5)
	bFirst := map[string]float64{}
	labelsB(bFirst, 5, 0.2)
	bLast := map[string]float64{}
	labelsB(bLast, 12, 0.2)
	labelsB(bLast, 7, 2.0)

	procs := []dispatchProcess{
		{Address: "10.0.0.1:8080", Scrapes: []processScrape{{At: winStart, Series: aFirst}, {At: winStart.Add(judgeScrapeInterval), Series: aLast}}},
		{Address: "10.0.0.2:8080", Scrapes: []processScrape{{At: winStart, Series: bFirst}, {At: winStart.Add(judgeScrapeInterval), Series: bLast}}},
	}
	got := sampleWindow(winStart, procs, judgeScrapeInterval)
	if got.Unmeasured {
		t.Fatalf("two whole processes are measured: %s", got.Reason)
	}
	want := map[string]float64{}
	for k, v := range subMaps(aLast, aFirst) {
		want[k] += v
	}
	for k, v := range subMaps(bLast, bFirst) {
		want[k] += v
	}
	for k, v := range want {
		if got.Delta[k] != v {
			t.Errorf("delta[%s] = %g, want %g", k, got.Delta[k], v)
		}
	}
	for k, v := range got.Delta {
		if want[k] != v {
			t.Errorf("delta[%s] = %g, want 0 (not in the sum)", k, v)
		}
	}
}

// A scrape whose counter is below the previous one's at the same address comes from a fresh
// process: groupByProcess splits the address's scrapes there.
func TestACounterResetStartsANewProcess(t *testing.T) {
	scrape := func(count int) processScrape {
		d := map[string]float64{}
		httpObs(d, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, count)...)
		return processScrape{Series: d}
	}
	procs := groupByProcess("10.0.0.1:8080", []processScrape{scrape(10), scrape(20), scrape(5), scrape(8)})
	if len(procs) != 2 {
		t.Fatalf("a counter that dropped gave %d processes, want 2", len(procs))
	}
	if len(procs[0].Scrapes) != 2 || len(procs[1].Scrapes) != 2 {
		t.Errorf("the split is %d and %d scrapes, want 2 and 2", len(procs[0].Scrapes), len(procs[1].Scrapes))
	}
}

// A scrape lost for more than two intervals marks the window unmeasured, not zero: the delta is
// still computed, but the measures it feeds are unmeasured.
func TestALostScrapeIsUnmeasuredNotZero(t *testing.T) {
	first := map[string]float64{}
	httpObs(first, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 10)...)
	last := map[string]float64{}
	httpObs(last, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 30)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080",
		Scrapes: []processScrape{
			{At: winStart, Series: first},
			// 3 intervals later: a scrape was lost.
			{At: winStart.Add(3 * judgeScrapeInterval), Series: last},
		},
	}}
	got := sampleWindow(winStart, procs, judgeScrapeInterval)
	if !got.Unmeasured {
		t.Fatal("a lost scrape must mark the window unmeasured")
	}
	if len(got.Delta) == 0 {
		t.Error("the delta is still computed, not zeroed")
	}
}

// A fully observed rollout gives a verdict: an outgoing process counted to its final line and an
// incoming one scraped from its start sum to a measured window whose counts equal what was sent.
func TestAFullyObservedRolloutGivesAVerdict(t *testing.T) {
	outFirst := map[string]float64{}
	httpObs(outFirst, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	outFinal := map[string]float64{}
	httpObs(outFinal, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 150)...) // 50 more in the window
	inLast := map[string]float64{}
	httpObs(inLast, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 40)...) // 40 from its start

	procs := []dispatchProcess{
		{Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: outFinal, Complete: true},
			Scrapes: []processScrape{{At: winStart, Series: outFirst}}},
		{Address: "10.0.0.2:8080", StartTime: winStart.Add(2 * judgeScrapeInterval),
			Scrapes: []processScrape{{At: winStart.Add(3 * judgeScrapeInterval), Series: inLast}}},
	}
	got := sampleWindow(winStart, procs, judgeScrapeInterval)
	if got.Unmeasured {
		t.Fatalf("a fully observed rollout is measured: %s", got.Reason)
	}
	h := aggregateHistogram(got.Delta, httpDurationMetric, keepRoute("GET", "/api/v1/issues/{key}"))
	if h.Count != 90 {
		t.Fatalf("the window counts %g requests, want 50 + 40 = 90 (the harness sent)", h.Count)
	}
	m := percentileMeasure("family.issue-read.read.p95", h, 0.95, 0.3)
	if m.State == measureUnmeasured {
		t.Errorf("the summed series gives a verdict, not unmeasured")
	}
}

// A rollout whose outgoing process has no complete final line loses its last interval, so its
// request measures are unmeasured.
func TestARolloutWithAMissingIntervalIsUnmeasured(t *testing.T) {
	outFirst := map[string]float64{}
	httpObs(outFirst, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, // ended with no Final
		Scrapes: []processScrape{{At: winStart, Series: outFirst}},
	}}
	got := sampleWindow(winStart, procs, judgeScrapeInterval)
	if !got.Unmeasured {
		t.Fatal("an outgoing process with no final line must be unmeasured")
	}
}

// A process up before the window with a complete final metrics log but no good scrape must mark the
// window unmeasured, not panic indexing good[0].
func TestAPreexistingProcessWithNoScrapeIsUnmeasured(t *testing.T) {
	outFinal := map[string]float64{}
	httpObs(outFinal, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 50)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: outFinal, Complete: true},
		// up before the window (StartTime zero), and every scrape failed (nil Series).
		Scrapes: []processScrape{{At: winStart}},
	}}
	got := sampleWindow(winStart, procs, judgeScrapeInterval)
	if !got.Unmeasured {
		t.Fatal("a pre-existing process with no good scrape must be unmeasured")
	}
	if got.Reason != "a process at 10.0.0.1:8080 had no scrape" {
		t.Errorf("reason = %q, want the had-no-scrape reason", got.Reason)
	}
}

// With the drain, a socket frame whose stamp was lost at the window's end is in the last scrape at
// +Inf, so live.socket.p99 turns from pass to fail and live.unstamped counts it; with the last
// scrape at the window's end (no drain) it would stay a pass.
func TestFramesWithLostStampsAtTheWindowsEndFailTheLine(t *testing.T) {
	socket := map[string]string{"path": string(events.DeliveredSocket)}
	first := map[string]float64{} // the warm-up baseline, subtracted out
	// After the drain the last scrape holds the window's last frames observed at +Inf (lost
	// stamps): 60 of them, so more than 1% are above 1 s.
	afterDrain := map[string]float64{}
	histObs(afterDrain, liveDeliveryMetric, socket, slices.Repeat([]float64{0.1}, 1000)...)
	histObs(afterDrain, liveDeliveryMetric, socket, slices.Repeat([]float64{unstampedSecondsTest}, 60)...)
	// At the window's end, without the drain, those frames are not yet observed.
	atEnd := map[string]float64{}
	histObs(atEnd, liveDeliveryMetric, socket, slices.Repeat([]float64{0.1}, 1000)...)

	drained := sampleWindow(winStart, []dispatchProcess{{
		Address: "10.0.0.1:8080", Unstamped: 60,
		Scrapes: []processScrape{{At: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), Series: afterDrain}},
	}}, judgeScrapeInterval)
	noDrain := sampleWindow(winStart, []dispatchProcess{{
		Address: "10.0.0.1:8080",
		Scrapes: []processScrape{{At: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), Series: atEnd}},
	}}, judgeScrapeInterval)

	drainedMeasures := runJudgeMeasures(judgeInput{Window: drained})
	noDrainMeasures := runJudgeMeasures(judgeInput{Window: noDrain})
	if s := measureStateOf(t, drainedMeasures, measureLiveSocketP99); s != measureFail {
		t.Errorf("with the drain live.socket.p99 is %s, want a fail", s)
	}
	if s := measureStateOf(t, noDrainMeasures, measureLiveSocketP99); s != measurePass {
		t.Errorf("with the last scrape at the window's end live.socket.p99 is %s, want a pass", s)
	}
	if v := measureValueOf(t, drainedMeasures, measureLiveUnstamped); v != 60 {
		t.Errorf("live.unstamped is %g, want 60 (the lost stamps)", v)
	}
}

// unstampedSecondsTest is a latency just past the top bound, as a frame whose commit time never
// came is observed (events.unstampedSeconds), so it lands in +Inf.
var unstampedSecondsTest = math.Nextafter(60, math.Inf(1))

// Every percentile limit the judge holds a request to is a bound of metrics.LimitBuckets, so a
// verdict counts the observations at or below it exactly.
func TestEveryLimitIsABucketBound(t *testing.T) {
	for _, family := range []routeFamily{familyIssueRead, familyComments, familySearch} {
		for _, kind := range []routeKind{kindRead, kindWrite} {
			p95, p99 := percentileLimitsFor(family, kind)
			for _, limit := range []float64{p95, p99} {
				if !slices.Contains(metrics.LimitBuckets, limit) {
					t.Errorf("family %s %s limit %g is not a bucket bound", family, kind, limit)
				}
			}
		}
	}
	for _, limit := range []float64{liveDeliveryLimit} {
		if !slices.Contains(metrics.LimitBuckets, limit) {
			t.Errorf("live delivery limit %g is not a bucket bound", limit)
		}
	}
}

// measureStateOf and measureValueOf find a measure in a report by its id.
func measureStateOf(t *testing.T, measures []measure, id string) measureState {
	t.Helper()
	for _, m := range measures {
		if m.ID == id {
			return m.State
		}
	}
	t.Fatalf("no measure %s", id)
	return ""
}

func measureValueOf(t *testing.T, measures []measure, id string) float64 {
	t.Helper()
	for _, m := range measures {
		if m.ID == id {
			if m.Value == nil {
				t.Fatalf("measure %s has no value", id)
			}
			return *m.Value
		}
	}
	t.Fatalf("no measure %s", id)
	return 0
}

// One row per gated measure: a pass at the limit, a fail one bucket over, and the unmeasured case.
func TestJudgeVerdictTable(t *testing.T) {
	readClass := routeClass{Family: familyIssueRead, Kind: kindRead}
	// A read family's p95 at its 0.3 s limit: 95 of 100 at 0.1 s pass; 94 of 100 with 6 at 0.4 s
	// (one bucket over 0.3) fail; an empty window is unmeasured.
	passDelta := map[string]float64{}
	httpObs(passDelta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 95)...)
	httpObs(passDelta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.5}, 5)...)
	failDelta := map[string]float64{}
	httpObs(failDelta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 94)...)
	httpObs(failDelta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.4}, 6)...)

	id95 := "family.issue-read.read.p95"
	pass := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: passDelta}, Families: []routeClass{readClass}})
	if s := measureStateOf(t, pass, id95); s != measurePass {
		t.Errorf("95%% at or below 0.3 s: %s is %s, want a pass", id95, s)
	}
	fail := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: failDelta}, Families: []routeClass{readClass}})
	if s := measureStateOf(t, fail, id95); s != measureFail {
		t.Errorf("only 94%% at or below 0.3 s: %s is %s, want a fail", id95, s)
	}
	none := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Families: []routeClass{readClass}})
	if s := measureStateOf(t, none, id95); s != measureUnmeasured {
		t.Errorf("no request: %s is %s, want unmeasured", id95, s)
	}

	// db.cpu.p95_1m at its 0.65 limit; the highest minute at 0.85.
	passCPU := &cloudsqlCPUFile{UtilizationP95: 0.65, UtilizationMax: 0.85, Samples: 60}
	failCPU := &cloudsqlCPUFile{UtilizationP95: 0.66, UtilizationMax: 0.85, Samples: 60}
	cpuPass := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, CPU: passCPU, CPUMinutesExpected: 60})
	if s := measureStateOf(t, cpuPass, measureDBCPUP95); s != measurePass {
		t.Errorf("CPU p95 at 0.65: %s", s)
	}
	cpuFail := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, CPU: failCPU, CPUMinutesExpected: 60})
	if s := measureStateOf(t, cpuFail, measureDBCPUP95); s != measureFail {
		t.Errorf("CPU p95 at 0.66: %s, want a fail", s)
	}
	cpuShort := &cloudsqlCPUFile{UtilizationP95: 0.4, UtilizationMax: 0.5, Samples: 40}
	cpuUnm := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, CPU: cpuShort, CPUMinutesExpected: 60})
	if s := measureStateOf(t, cpuUnm, measureDBCPUP95); s != measureUnmeasured {
		t.Errorf("CPU of 40 of 60 minutes: %s, want unmeasured", s)
	}

	// pods.restarts 0 passes, 1 fails.
	if s := measureStateOf(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, PodRestarts: 0}), measurePodsRestarts); s != measurePass {
		t.Errorf("0 restarts: %s", s)
	}
	if s := measureStateOf(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, PodRestarts: 1}), measurePodsRestarts); s != measureFail {
		t.Errorf("1 restart: %s, want a fail", s)
	}
}

// Each family's 5xx share is under 1 in 1,000 while every family together is over 1 in 2,000: only
// the global error measure fails.
func TestOnlyTheGlobalErrorLimitFails(t *testing.T) {
	delta := map[string]float64{}
	// Two families, each with 9 of 10,000 responses 5xx (0.0009 < 0.001, and 0.0009 > 0.0005).
	for _, route := range []struct{ method, route string }{
		{"GET", "/api/v1/issues/{key}"},          // issue-read
		{"GET", "/api/v1/issues/{key}/comments"}, // comments
	} {
		httpObs(delta, route.method, route.route, "2xx", slices.Repeat([]float64{0.1}, 9991)...)
		httpObs(delta, route.method, route.route, "5xx", slices.Repeat([]float64{0.1}, 9)...)
	}
	measures := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, Families: []routeClass{
		{familyIssueRead, kindRead}, {familyComments, kindRead},
	}})
	if s := measureStateOf(t, measures, "family.issue-read.5xx_rate"); s != measurePass {
		t.Errorf("the issue-read 5xx share is under 1 in 1,000: %s", s)
	}
	if s := measureStateOf(t, measures, "family.comments.5xx_rate"); s != measurePass {
		t.Errorf("the comments 5xx share is under 1 in 1,000: %s", s)
	}
	if s := measureStateOf(t, measures, measureErrorsAll5xx); s != measureFail {
		t.Errorf("every family together is over 1 in 2,000: %s, want a fail", s)
	}
}

// A route of exactly 1,000 a day is not judged on its own; one of 1,001 is.
func TestARouteOf1000ADayIsNotJudgedAloneAndOf1001Is(t *testing.T) {
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	just1000 := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, RouteDaily: map[string]int64{"GET /api/v1/issues/{key}": 1000}})
	if hasMeasure(just1000, "route.GET /api/v1/issues/{key}.p95") {
		t.Error("a route of 1,000 a day is not judged on its own")
	}
	over := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, RouteDaily: map[string]int64{"GET /api/v1/issues/{key}": 1001}})
	if !hasMeasure(over, "route.GET /api/v1/issues/{key}.p95") {
		t.Error("a route of 1,001 a day is judged on its own")
	}
}

func hasMeasure(measures []measure, id string) bool {
	for _, m := range measures {
		if m.ID == id {
			return true
		}
	}
	return false
}

// The judge exits 1 naming each failed gated measure, and 2 naming each unmeasured when none fails.
func TestJudgeExitsOneNamingEachFailAndTwoWhenUnmeasured(t *testing.T) {
	// A window with a failing CPU and a failing restart: exit 1 naming both.
	failing := runJudgeMeasures(judgeInput{
		Window:             windowSeries{Delta: map[string]float64{}},
		CPU:                &cloudsqlCPUFile{UtilizationP95: 0.9, UtilizationMax: 0.9, Samples: 60},
		CPUMinutesExpected: 60,
		PodRestarts:        1,
	})
	code, named := reportExit(failing)
	if code != exitFailed || !slices.Contains(named, measureDBCPUP95) || !slices.Contains(named, measurePodsRestarts) {
		t.Errorf("a run with fails exits %d naming %v, want 1 naming the CPU and restarts", code, named)
	}
	// A window whose series is unmeasured and nothing fails: exit 2 naming the unmeasured.
	unmeasured := runJudgeMeasures(judgeInput{
		Window:   windowSeries{Delta: map[string]float64{}, Unmeasured: true, Reason: "a scrape was lost"},
		Families: []routeClass{{familyIssueRead, kindRead}},
		CPU:      &cloudsqlCPUFile{UtilizationP95: 0.3, UtilizationMax: 0.4, Samples: 60}, CPUMinutesExpected: 60,
	})
	code, named = reportExit(unmeasured)
	if code != exitUnmeasured || !slices.Contains(named, "family.issue-read.read.p95") {
		t.Errorf("an unmeasured run with no fail exits %d naming %v, want 2 naming the unmeasured measure", code, named)
	}
}

// The judge fails a run whose probe found one leak (Part E's probe line is a gated measure).
func TestJudgeFailsARunWithOneLeak(t *testing.T) {
	leaks := 1.0
	limit := 0.0
	probe := measure{ID: "probe.events.leaks", Value: &leaks, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureFail}
	measures := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Probe: []measure{probe}})
	code, named := reportExit(measures)
	if code != exitFailed || !slices.Contains(named, "probe.events.leaks") {
		t.Errorf("a run with one leak exits %d naming %v, want 1 naming probe.events.leaks", code, named)
	}
}

// measureByID finds a measure, failing when it is absent.
func measureByID(t *testing.T, measures []measure, id string) measure {
	t.Helper()
	for _, m := range measures {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("no measure %s", id)
	return measure{}
}

// The judge reports the R3 diagnostics beside its gated verdicts, each ungated: the count, p50 and
// 5xx count of a family and of a qualifying route, the pool-acquire p99 by pool, the outbox's
// oldest-unsent maximum, the lock waits, the disk operations, the window's top statements, and the
// replay's offered/sent/answered/dropped per entry.
func TestJudgeReportsTheR3DiagnosticsUngated(t *testing.T) {
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 998)...)
	httpObs(delta, "GET", "/api/v1/issues/{key}", "5xx", slices.Repeat([]float64{0.1}, 2)...)
	histObs(delta, poolAcquireMetric, map[string]string{"pool": "requests"}, slices.Repeat([]float64{0.01}, 50)...)
	outbox := 3.5
	readOps, writeOps := 1200.0, 800.0
	in := judgeInput{
		Window:                windowSeries{Delta: delta},
		Families:              []routeClass{{familyIssueRead, kindRead}},
		RouteDaily:            map[string]int64{"GET /api/v1/issues/{key}": 5000},
		Statements:            []rankedStatement{{QueryID: 1003, TotalExecTimeIncrease: 89950}},
		StatementsPartial:     true,
		OutboxOldestUnsentMax: &outbox,
		LockWaits:             4,
		DiskReadOps:           &readOps,
		DiskWriteOps:          &writeOps,
		Entries:               []replayEntryCounts{{Entry: "issue-read", Offered: 100, Sent: 98, Answered: 97, Dropped: 2}},
	}
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		id    string
		value float64
	}{
		{"family.issue-read.read.count", 1000},
		{"family.issue-read.read.5xx_count", 2},
		{"route.GET /api/v1/issues/{key}.count", 1000},
		{"outbox.oldest_unsent.max", 3.5},
		{"db.lock_waits", 4},
		{"db.disk.read_ops", 1200},
		{"db.disk.write_ops", 800},
		{"db.statement.1003.total_exec_time_increase", 89950},
		{"replay.issue-read.offered", 100},
		{"replay.issue-read.dropped", 2},
	} {
		m := measureByID(t, ms, c.id)
		if m.Gated {
			t.Errorf("%s is gated, want a diagnostic", c.id)
		}
		if m.Value == nil || *m.Value != c.value {
			t.Errorf("%s = %v, want %g", c.id, m.Value, c.value)
		}
	}
	if !hasMeasure(ms, "family.issue-read.read.p50") {
		t.Error("the family's p50 is a diagnostic")
	}
	if m := measureByID(t, ms, "db.pool.requests.acquire_p99"); m.Gated || m.Value == nil || *m.Value <= 0 {
		t.Errorf("db.pool.requests.acquire_p99 is an ungated positive diagnostic: %+v", m)
	}
	if m := measureByID(t, ms, "db.statement.1003.total_exec_time_increase"); m.Reason == "" {
		t.Error("a dealloc rise marks the statement diagnostic partial in its reason")
	}
}

// series.agreement gives the series' p95 beside the exact p95 of the copy's own request lines of
// the window for the family, read from the Dispatch pods' request lines (slog text).
func TestSeriesAgreementReadsTheCopysRequestLines(t *testing.T) {
	// Two request lines of the issue read, at 100 ms and 300 ms: the nearest-rank p95 of the two
	// is the 300 ms line, 0.3 s.
	log := `time=2026-12-01T12:00:00Z level=INFO msg="dispatch: request" method=GET route="/api/v1/issues/{key}" status=200 elapsed_ms=100` + "\n" +
		`time=2026-12-01T12:00:01Z level=INFO msg="dispatch: request" method=GET route="/api/v1/issues/{key}" status=200 elapsed_ms=300` + "\n"
	byFamily, _, err := requestLineP95ByFamily(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if got := byFamily[familyIssueRead]; got != 0.3 {
		t.Fatalf("the request-line p95 of issue-read is %g s, want 0.3 (the 300 ms line)", got)
	}
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, RequestLineP95: byFamily})
	m := measureByID(t, ms, "series.agreement.issue-read.p95")
	if m.Gated || m.Value == nil {
		t.Fatalf("series.agreement is an ungated measure with the series p95 as its value: %+v", m)
	}
	if !strings.Contains(m.Reason, "request-line p95") {
		t.Errorf("series.agreement names the request lines' p95 beside the series': %q", m.Reason)
	}
}

// TestJudgeReadsJSONRequestLines: a pod log holding text request lines, JSON request lines and the
// previous-token warning gives the same count and p95 per family as the text-only log of the same
// requests; a line of neither form, a JSON line cut short and a request line that lacks its status
// are counted unread, and judge-input carries that count into the report.
func TestJudgeReadsJSONRequestLines(t *testing.T) {
	textLine := func(i int, route string, ms int) string {
		return fmt.Sprintf(`time=2026-12-01T12:00:%02dZ level=INFO msg="dispatch: request" method=GET route=%s path=/x caller_kind=shared-token caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent=x status=200 elapsed_ms=%d bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`, i, route, ms)
	}
	jsonLine := func(i int, route string, ms int) string {
		return fmt.Sprintf(`{"time":"2026-12-01T12:00:%02dZ","severity":"INFO","message":"dispatch: request","method":"GET","route":%q,"path":"/x","caller_kind":"shared-token","caller":"","host":"h:8766","address":"192.0.2.1","peer":"192.0.2.1","user_agent":"x","status":200,"elapsed_ms":%d,"bytes":10,"db_ms":1,"db_calls":1,"db_wait_ms":0,"roster_wait_ms":0}`, i, route, ms)
	}
	requests := []struct {
		route string
		ms    int
	}{
		{"/api/v1/issues/{key}", 100}, {"/api/v1/issues/{key}", 200}, {"/api/v1/issues/{key}", 300},
		{"/api/v1/issues/{key}", 400}, {"/api/v1/search", 1500}, {"/api/v1/search", 900},
	}
	var textLog, mixedLog strings.Builder
	mixedLog.WriteString(`time=2026-12-01T11:59:59Z level=INFO msg="dispatch: listening" addr=127.0.0.1:8080` + "\n")
	for i, r := range requests {
		textLog.WriteString(textLine(i, r.route, r.ms) + "\n")
		if i%2 == 1 {
			mixedLog.WriteString(jsonLine(i, r.route, r.ms) + "\n")
		} else {
			mixedLog.WriteString(textLine(i, r.route, r.ms) + "\n")
		}
	}
	mixedLog.WriteString(`time=2026-12-01T12:00:09Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2 address=192.0.2.1 user_agent=x path=/api/v1/whoami` + "\n")
	read := func(log string) (map[routeFamily][]int64, int) {
		t.Helper()
		byFamily := map[routeFamily][]int64{}
		unread, err := requestLinesByFamily(strings.NewReader(log), byFamily)
		if err != nil {
			t.Fatal(err)
		}
		for _, ms := range byFamily {
			slices.Sort(ms)
		}
		return byFamily, unread
	}
	text, textUnread := read(textLog.String())
	mixed, mixedUnread := read(mixedLog.String())
	for _, family := range []routeFamily{familyIssueRead, familySearch} {
		if !slices.Equal(mixed[family], text[family]) || len(mixed[family]) == 0 {
			t.Errorf("%s: the mixed log read %v ms, the text log %v", family, mixed[family], text[family])
		}
	}
	if got, want := requestLineP95OfFamilies(mixed), requestLineP95OfFamilies(text); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the mixed log's p95 %v, the text log's %v", got, want)
	}
	if textUnread != 0 || mixedUnread != 0 {
		t.Errorf("unread lines: %d of the text log, %d of the mixed log, want none", textUnread, mixedUnread)
	}

	cut := jsonLine(10, "/api/v1/issues/{key}", 5)
	broken := cut[:len(cut)/2] + "\n" +
		`time=2026-12-01T12:00:11Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} elapsed_ms=5` + "\n" +
		"panic: runtime error: index out of range\n"
	if byFamily, unread := read(broken); unread != 3 || len(byFamily) != 0 {
		t.Errorf("the broken lines read %v, %d unread; want none read and 3 unread", byFamily, unread)
	}
	dir := judgeInputFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod-b.log"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if j.RequestLinesUnread != 3 {
		t.Errorf("judge-input.json's request_lines_unread is %d, want 3", j.RequestLinesUnread)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), measureRequestLinesUnread); m.Gated || m.Value == nil || *m.Value != 3 {
		t.Errorf("the report's %s is %+v, want an ungated 3", measureRequestLinesUnread, m)
	}
}

// The two results routes and a write beside them that the family leaves out.
const (
	resultsV1 = "/api/v1/issues/{key}/results"
	resultsV2 = "/api/v2/issues/{key}/checks"
)

// resultsWindow is 1,000 results reads, 500 on each route: 950 at 0.3 s (the p95 limit), 40 at
// 1 s (the p99 limit) and 10 at 2.5 s, of which one is a 5xx answer (1 in 1,000, the limit); and
// 100 slow 5xx answers of POST /api/v1/issues/{key}/results, a write the family does not hold.
func resultsWindow() map[string]float64 {
	delta := map[string]float64{}
	for _, route := range []string{resultsV1, resultsV2} {
		httpObs(delta, "GET", route, "2xx", slices.Repeat([]float64{0.3}, 475)...)
		httpObs(delta, "GET", route, "2xx", slices.Repeat([]float64{1}, 20)...)
	}
	httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{2.5}, 5)...)
	httpObs(delta, "GET", resultsV2, "2xx", slices.Repeat([]float64{2.5}, 4)...)
	httpObs(delta, "GET", resultsV2, "5xx", 2.5)
	httpObs(delta, "POST", resultsV1, "5xx", slices.Repeat([]float64{5}, 100)...)
	return delta
}

// moveObs moves one observation of (method, route) from code at latency from to toCode at to.
func moveObs(delta map[string]float64, method, route, code string, from float64, toCode string, to float64) {
	gone := map[string]float64{}
	httpObs(gone, method, route, code, from)
	for k, v := range gone {
		delta[k] -= v
	}
	httpObs(delta, method, route, toCode, to)
}

// The results family's three gated measures hold both routes together: each passes at its limit
// and fails one observation over it, and a 5xx answer of the write beside them counts for none.
// Each route has its p95 and p99 reported beside them, ungated.
func TestTheResultsFamilyMeasuresJudgeTheirLimits(t *testing.T) {
	at := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: resultsWindow()}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		m := measureByID(t, at, id)
		if m.State != measurePass || !m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a gated pass", id, m.State, m.Gated)
		}
	}
	if m := measureByID(t, at, "results.5xx_rate"); m.Basis == nil || m.Basis.AtOrBelow != 1 || m.Basis.Total != 1000 {
		t.Errorf("results.5xx_rate counts %+v, want 1 of the 1,000 reads", m.Basis)
	}
	for _, route := range []string{resultsV1, resultsV2} {
		for _, stat := range []string{"p95", "p99"} {
			id := "results.route.GET " + route + "." + stat
			if m := measureByID(t, at, id); m.Gated || m.Value == nil {
				t.Errorf("%s is %+v, want an ungated line with a value", id, m)
			}
		}
	}

	for _, c := range []struct {
		over   string
		change func(map[string]float64)
	}{
		{"results.p95", func(d map[string]float64) { moveObs(d, "GET", resultsV2, "2xx", 0.3, "2xx", 0.5) }},
		{"results.p99", func(d map[string]float64) { moveObs(d, "GET", resultsV1, "2xx", 1, "2xx", 2.5) }},
		{"results.5xx_rate", func(d map[string]float64) { moveObs(d, "GET", resultsV1, "2xx", 2.5, "5xx", 2.5) }},
	} {
		delta := resultsWindow()
		c.change(delta)
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true})
		for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
			want := measurePass
			if id == c.over {
				want = measureFail
			}
			if s := measureStateOf(t, ms, id); s != want {
				t.Errorf("one observation over %s's limit: %s is %s, want %s", c.over, id, s, want)
			}
		}
	}
}

// Under 1,000 results reads in the window one 5xx answer already passes 1 in 1,000, so each of
// the three is unmeasured, naming the count; 1,000 reads are judged.
func TestTheResultsFamilyUnderOneThousandRequestsIsUnmeasured(t *testing.T) {
	delta := map[string]float64{}
	httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 600)...)
	httpObs(delta, "GET", resultsV2, "2xx", slices.Repeat([]float64{0.1}, 399)...)
	under := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		m := measureByID(t, under, id)
		if m.State != measureUnmeasured || !m.Gated || !strings.Contains(m.Reason, "999") {
			t.Errorf("999 reads: %s is %s (gated %t, reason %q), want gated unmeasured naming 999", id, m.State, m.Gated, m.Reason)
		}
	}
	httpObs(delta, "GET", resultsV2, "2xx", 0.1)
	judged := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		if s := measureStateOf(t, judged, id); s != measurePass {
			t.Errorf("1,000 fast reads: %s is %s, want a pass", id, s)
		}
	}
}

// The run's mix decides whether the results family is judged, not the requests it served: a run
// whose mix holds a results route and that served none ends with status 2, the three measures
// gated and unmeasured; a run whose mix holds neither route has none of them, whatever it served.
func TestTheResultsFamilyFollowsTheRunsMix(t *testing.T) {
	none := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		if m := measureByID(t, none, id); m.State != measureUnmeasured || !m.Gated {
			t.Errorf("a mix with the results routes and no request served: %s is %s (gated %t), want gated unmeasured", id, m.State, m.Gated)
		}
	}
	if code, named := reportExit(none); code != exitUnmeasured || !slices.Contains(named, "results.p95") {
		t.Errorf("a run that meant to drive the results routes and served none exits %d naming %v, want 2 naming results.p95", code, named)
	}
	notInMix := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: resultsWindow()}})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		if hasMeasure(notInMix, id) {
			t.Errorf("a mix that holds neither results route has a %s line", id)
		}
	}
}

// githubRequests adds n calls the server counted under caller, for installation 101's core
// budget, answered 2xx.
func githubRequests(delta map[string]float64, caller string, n float64) {
	delta[metricKey(githubRequestsMetric, map[string]string{
		"installation": "101", "resource": "core", "caller": caller, "status_class": "2xx",
	})] += n
}

// The GitHub requests of each results read are the server's count under the caller kind results
// over the family's reads. The counter's family and the caller kind results came in one change, so
// a window whose metrics hold the family with no results series counts 0, a pass at the limit 0;
// 3 a read fails; and a server with no call counter at all is unmeasured, never a 0. A run that
// names no GitHub fake has a server with no App and holds no such line.
func TestTheGitHubRequestsForEachReadAreUnmeasuredWithoutTheResultsCallerKind(t *testing.T) {
	named := &githubFakeWindow{URL: "http://github-fake:9022"}
	reads := func() map[string]float64 {
		delta := map[string]float64{}
		httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 500)...)
		httpObs(delta, "GET", resultsV2, "2xx", slices.Repeat([]float64{0.1}, 500)...)
		return delta
	}
	kindAPIAlone := reads()
	githubRequests(kindAPIAlone, "api", 400)
	m := measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: kindAPIAlone}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measurePass || !m.Gated || m.Value == nil || *m.Value != 0 || m.Limit == nil || *m.Limit != 0 {
		t.Errorf("a counter with no results series over 1,000 reads: %+v, want a gated pass of 0 at the limit 0", m)
	}
	three := reads()
	githubRequests(three, "api", 400)
	githubRequests(three, "results", 3000)
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: three}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measureFail || m.Value == nil || *m.Value != 3 {
		t.Errorf("3,000 requests over 1,000 reads: %+v, want a fail of 3", m)
	}
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: reads()}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measureUnmeasured || !m.Gated || m.Reason != "the server serves no GitHub call counter" || m.Value != nil {
		t.Errorf("a window with no call counter: %+v, want gated unmeasured with the reason \"the server serves no GitHub call counter\"", m)
	}
	if hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: three}}), "results.github_requests_per_read") {
		t.Error("a run that names no GitHub fake holds a per-read line")
	}
}

// budgetCounts is the fake's counts with inst-1 and inst-2 charged as given, and appJWT calls of
// the token mint.
func budgetCounts(core1, graphql1, core2, graphql2, appJWT, unhandled int) *githubfake.Counts {
	budget := func(limit, charged int) githubfake.Budget { return githubfake.Budget{Limit: limit, Charged: charged} }
	return &githubfake.Counts{
		Requests:  map[string]map[string]int{"POST /app/installations/{installation}/access_tokens": {"app_jwt": appJWT}},
		Unhandled: unhandled,
		Installations: map[string]githubfake.InstallationCounts{
			"inst-1": {Core: budget(15000, core1), GraphQL: budget(12500, graphql1)},
			"inst-2": {Core: budget(15000, core2), GraphQL: budget(12500, graphql2)},
		},
	}
}

// Each installation's two budgets are their calls in the window scaled to an hour, from the
// fake's counts at From and To: half the limit passes, one call more fails; 80% in the busiest
// hour is gated for a window of one hour alone; 40% is reported ungated; the App's own calls are
// reported with no limit; and a path the fake has no route for fails the run.
func TestTheGitHubBudgetMeasuresJudgeHalfOfEachLimitAndEightyInTheBusiestHour(t *testing.T) {
	hour := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Measured: hour, GitHubFake: &githubFakeWindow{
		From: budgetCounts(1000, 100, 0, 0, 10, 0),
		To:   budgetCounts(1000+7500, 100+6251, 12001, 0, 70, 0),
	}}
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		id    string
		value float64
		state measureState
		gated bool
	}{
		{"github.inst-1.core.calls_per_hour", 7500, measurePass, true},
		{"github.inst-1.core.busiest_hour", 7500, measurePass, true},
		{"github.inst-1.core.f349", 7500, measureFail, false},
		{"github.inst-1.graphql.calls_per_hour", 6251, measureFail, true},
		{"github.inst-1.graphql.f349", 6251, measureFail, false},
		{"github.inst-2.core.calls_per_hour", 12001, measureFail, true},
		{"github.inst-2.core.busiest_hour", 12001, measureFail, true},
		{"github.inst-2.graphql.calls_per_hour", 0, measurePass, true},
		{"github.inst-2.graphql.f349", 0, measurePass, false},
		{"github.fake.unhandled", 0, measurePass, true},
	} {
		m := measureByID(t, ms, c.id)
		if m.Value == nil || *m.Value != c.value || m.State != c.state || m.Gated != c.gated {
			t.Errorf("%s = %v %s (gated %t), want %g %s (gated %t)", c.id, m.Value, m.State, m.Gated, c.value, c.state, c.gated)
		}
	}
	for id, limit := range map[string]float64{
		"github.inst-1.core.calls_per_hour": 7500, "github.inst-1.core.busiest_hour": 12000, "github.inst-1.core.f349": 6000,
		"github.inst-1.graphql.calls_per_hour": 6250, "github.inst-1.graphql.busiest_hour": 10000, "github.inst-1.graphql.f349": 5000,
	} {
		if m := measureByID(t, ms, id); m.Limit == nil || *m.Limit != limit {
			t.Errorf("%s's limit is %v, want %g", id, m.Limit, limit)
		}
	}
	if m := measureByID(t, ms, "github.app.calls_per_hour"); m.Gated || m.Limit != nil || m.Value == nil || *m.Value != 60 {
		t.Errorf("github.app.calls_per_hour = %+v, want 60 an hour, reported with no limit", m)
	}

	half := in
	half.Measured = reportWindow{From: winStart, To: winStart.Add(30 * time.Minute)}
	half.GitHubFake = &githubFakeWindow{From: budgetCounts(0, 0, 0, 0, 0, 0), To: budgetCounts(3750, 0, 0, 0, 0, 1)}
	hs := runJudgeMeasures(half)
	if m := measureByID(t, hs, "github.inst-1.core.calls_per_hour"); m.Value == nil || *m.Value != 7500 || m.State != measurePass {
		t.Errorf("3,750 calls in 30 minutes: %+v, want 7,500 an hour, a pass", m)
	}
	if m := measureByID(t, hs, "github.inst-1.core.busiest_hour"); m.Gated || m.Reason == "" {
		t.Errorf("the busiest hour of a 30-minute window: %+v, want ungated with its reason", m)
	}
	if s := measureStateOf(t, hs, "github.fake.unhandled"); s != measureFail {
		t.Errorf("one path the fake has no route for: github.fake.unhandled is %s, want a fail", s)
	}

	unread := in
	unread.GitHubFake = &githubFakeWindow{Error: "GET http://github-fake:9022/_githubfake/counts: connection refused"}
	if m := measureByID(t, runJudgeMeasures(unread), "github.fake.unhandled"); m.State != measureUnmeasured || !m.Gated || m.Reason == "" {
		t.Errorf("counts the run could not read: %+v, want gated unmeasured with the reason", m)
	}
}

// A process that ends with its final metrics log keeps, beside the four series the log holds,
// every other series at its last scrape after the drain, so the server's GitHub call counter
// still counts in the window.
func TestAProcessWithAFinalLogKeepsTheSeriesItsLogLeavesOut(t *testing.T) {
	first := map[string]float64{}
	httpObs(first, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 100)...)
	githubRequests(first, "results", 2)
	last := map[string]float64{}
	httpObs(last, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 150)...)
	githubRequests(last, "results", 5)
	final := map[string]float64{}
	httpObs(final, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 160)...)
	got := sampleWindow(winStart, []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: final, Complete: true},
		Scrapes: []processScrape{{At: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), Series: last}},
	}}, judgeScrapeInterval)
	key := metricKey(githubRequestsMetric, map[string]string{"installation": "101", "resource": "core", "caller": "results", "status_class": "2xx"})
	if v, ok := got.Delta[key]; !ok || v != 3 {
		t.Errorf("the GitHub counter's delta is %g (held %t), want 3, from the last scrape", v, ok)
	}
	if h := aggregateHistogram(got.Delta, httpDurationMetric, keepRoute("GET", resultsV1)); h.Count != 60 {
		t.Errorf("the request count is %g, want 60, from the final log", h.Count)
	}
}
