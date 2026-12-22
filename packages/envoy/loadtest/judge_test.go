package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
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
// the cumulative _bucket, _count and _sum series the exposition carries, at the bounds of the
// server's request, pool and live delivery histograms (metrics.LimitBuckets).
func histObs(delta map[string]float64, metric string, labels map[string]string, latencies ...float64) {
	histObsAt(delta, metric, labels, metrics.LimitBuckets, latencies...)
}

// histObsAt is histObs at the bounds of another histogram.
func histObsAt(delta map[string]float64, metric string, labels map[string]string, bounds []float64, latencies ...float64) {
	withLE := func(le string) map[string]string {
		m := map[string]string{"le": le}
		for k, v := range labels {
			m[k] = v
		}
		return m
	}
	// The series keys do not depend on the latency, so build them once, not per observation.
	bucketKeys := make([]string, len(bounds))
	for i, b := range bounds {
		bucketKeys[i] = metricKey(metric+"_bucket", withLE(leStr(b)))
	}
	infKey := metricKey(metric+"_bucket", withLE("+Inf"))
	countKey := metricKey(metric+"_count", labels)
	sumKey := metricKey(metric+"_sum", labels)
	for _, lat := range latencies {
		for i, b := range bounds {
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
	if s := measureStateOf(t, drainedMeasures, liveP99ID(events.DeliveredSocket)); s != measureFail {
		t.Errorf("with the drain live.socket.p99 is %s, want a fail", s)
	}
	if s := measureStateOf(t, noDrainMeasures, liveP99ID(events.DeliveredSocket)); s != measurePass {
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
	if s := measureStateOf(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Restarts: &podRestarts{}}), measurePodsRestarts); s != measurePass {
		t.Errorf("0 restarts: %s", s)
	}
	if s := measureStateOf(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Restarts: &podRestarts{Restarts: 1}}), measurePodsRestarts); s != measureFail {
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
	if s := measureStateOf(t, measures, "family.issue-read.read.5xx_rate"); s != measurePass {
		t.Errorf("the issue-read 5xx share is under 1 in 1,000: %s", s)
	}
	if s := measureStateOf(t, measures, "family.comments.read.5xx_rate"); s != measurePass {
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
		Restarts:           &podRestarts{Restarts: 1},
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
		LockWaits:             new(4),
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

// readingsInput is a window whose readings each line of the database's reads is made from:
// pg_stat_io's reads with track_io_timing on, two statements, one of which read no block, a hot
// set one listed relation of which is gone, and the Cloud SQL instance's reads, memory and data
// cache.
func readingsInput() judgeInput {
	return judgeInput{
		Window: windowSeries{Delta: map[string]float64{}},
		Statements: []rankedStatement{
			{QueryID: 7, TotalExecTimeIncrease: 900, SharedBlksReadIncrease: 50, SharedBlkReadTimeIncrease: 30},
			{QueryID: 8, TotalExecTimeIncrease: 100},
		},
		IO: &pgIOWindow{TrackIOTiming: true, ReadBytesSource: pgIOReadBytes,
			Totals:        pgIOTotals{Reads: 3210, ReadTimeMs: 1605},
			ClientBackend: pgIOTotals{Reads: 3200, ReadTimeMs: 1600}},
		HotSet: &pgHotSet{TotalBytes: 1400 << 20, Missing: []string{"gone_table"}, Relations: []pgRelationSize{
			{Name: "public.embeddings", Bytes: 100 << 20, TotalBytes: 1000 << 20},
			{Name: "embeddings_cosine_issue", Bytes: 400 << 20, TotalBytes: 400 << 20},
		}},
		CloudSQLIO: &cloudsqlIOFile{
			ReadOps:   cloudsqlRate{Samples: 3, PerSMean: new(350.0 / 3), PerSMax1m: new(200.0)},
			ReadBytes: cloudsqlRate{Samples: 3, PerSMean: new(210e6 / 180)},
			Memory:    cloudsqlIOMemory{TotalUsageMaxBytes: 24 << 30, QuotaBytes: new(float64(60 << 30))},
			DataCache: cloudsqlDataCache{BytesUsedSamples: 3, BytesUsedMax: new(float64(300 << 30)), QuotaBytes: new(float64(1500 << 30)),
				Hits: new(1700.0), Misses: new(300.0), HitRatio: new(0.85)},
		},
	}
}

// The judge reports the database's reads beside its other diagnostics, each ungated: pg_stat_io's
// reads, their time and its mean, each statement's time a block read beside its line, the hot set's
// bytes beside the instance's memory quota, and the instance's reads a second, its memory and its
// data cache.
func TestJudgeReportsTheDatabasesReadsUngated(t *testing.T) {
	ms := runJudgeMeasures(readingsInput())
	for _, c := range []struct {
		id    string
		value float64
	}{
		{"db.io.reads", 3210},
		{"db.io.read_time_ms", 1605},
		{"db.io.read_ms_mean", 0.5},
		{"db.statement.7.read_ms_per_block", 0.6},
		{"db.disk.read_iops.mean", 350.0 / 3},
		{"db.disk.read_iops.max_1m", 200},
		{"db.disk.read_bytes_per_s.mean", 210e6 / 180},
		{"db.memory.total_usage_max", 24 << 30},
		{"db.memory.quota", 60 << 30},
		{"db.hot_set.bytes", 1400 << 20},
		{"db.data_cache.bytes_used_max", 300 << 30},
		{"db.data_cache.quota", 1500 << 30},
		{"db.data_cache.hit_ratio", 0.85},
	} {
		m := measureByID(t, ms, c.id)
		if m.Gated || m.State != measurePass {
			t.Errorf("%s is %+v, want an ungated diagnostic", c.id, m)
		}
		if m.Value == nil || math.Abs(*m.Value-c.value) > 1e-9 {
			t.Errorf("%s = %v, want %g", c.id, shown(m.Value), c.value)
		}
	}
	if m := measureByID(t, ms, "db.io.reads"); !strings.Contains(m.Reason, "3200") {
		t.Errorf("db.io.reads gives %q, want the client backends' 3200 reads beside every backend's", m.Reason)
	}
	if m := measureByID(t, ms, "db.hot_set.bytes"); !strings.Contains(m.Reason, "gone_table") {
		t.Errorf("db.hot_set.bytes gives %q, want the listed relation the database does not hold named", m.Reason)
	}
	at := func(id string) int {
		return slices.IndexFunc(ms, func(m measure) bool { return m.ID == id })
	}
	if at("db.statement.7.read_ms_per_block") != at("db.statement.7.total_exec_time_increase")+1 {
		t.Error("a statement's read_ms_per_block is not beside its total_exec_time_increase")
	}
	if at("db.hot_set.bytes") != at("db.memory.quota")+1 {
		t.Error("db.hot_set.bytes is not beside db.memory.quota")
	}
}

// A reading the run did not take is unmeasured with its reason, never 0, and decides no verdict:
// read times with track_io_timing off, a mean over no read, a statement that read no block, an
// instance with no data cache, a memory quota nobody reported, a minute with no disk read sample,
// and a hot set none of whose relations exists.
func TestJudgeGivesEachReadingItHasNotUnmeasured(t *testing.T) {
	type want struct{ id, reason string }
	for _, c := range []struct {
		what   string
		change func(*judgeInput)
		want   []want
	}{
		{"track_io_timing off", func(in *judgeInput) { in.IO.TrackIOTiming = false }, []want{
			{"db.io.read_time_ms", "track_io_timing"}, {"db.io.read_ms_mean", "track_io_timing"},
			{"db.statement.7.read_ms_per_block", "track_io_timing"}, {"db.statement.8.read_ms_per_block", "track_io_timing"},
		}},
		{"no read in the window", func(in *judgeInput) { in.IO.Totals = pgIOTotals{} }, []want{
			{"db.io.read_ms_mean", "no read"},
		}},
		{"a statement that read no block", func(*judgeInput) {}, []want{
			{"db.statement.8.read_ms_per_block", "no block"},
		}},
		{"no data cache", func(in *judgeInput) {
			in.CloudSQLIO.DataCache = cloudsqlDataCache{Absent: "the instance has no data cache: Enterprise Plus's"}
		}, []want{
			{"db.data_cache.bytes_used_max", "no data cache"}, {"db.data_cache.quota", "no data cache"},
			{"db.data_cache.hit_ratio", "no data cache"},
		}},
		{"a data cache no read reached", func(in *judgeInput) {
			in.CloudSQLIO.DataCache.HitRatio, in.CloudSQLIO.DataCache.Hits, in.CloudSQLIO.DataCache.Misses = nil, new(0.0), new(0.0)
		}, []want{
			{"db.data_cache.hit_ratio", "no read"},
		}},
		{"no memory quota", func(in *judgeInput) { in.CloudSQLIO.Memory.QuotaBytes = nil }, []want{
			{"db.memory.quota", "no point"},
		}},
		{"no disk read sample", func(in *judgeInput) { in.CloudSQLIO.ReadOps, in.CloudSQLIO.ReadBytes = cloudsqlRate{}, cloudsqlRate{} }, []want{
			{"db.disk.read_iops.mean", "no point"}, {"db.disk.read_iops.max_1m", "no point"}, {"db.disk.read_bytes_per_s.mean", "no point"},
		}},
		{"no listed relation", func(in *judgeInput) {
			in.HotSet = &pgHotSet{Relations: []pgRelationSize{}, Missing: []string{"gone_table"}}
		}, []want{
			{"db.hot_set.bytes", "gone_table"},
		}},
	} {
		in := readingsInput()
		c.change(&in)
		ms := runJudgeMeasures(in)
		for _, w := range c.want {
			m := measureByID(t, ms, w.id)
			if m.State != measureUnmeasured || m.Value != nil || m.Gated || !strings.Contains(m.Reason, w.reason) {
				t.Errorf("%s: %s is %+v, want ungated unmeasured, no value, its reason naming %q", c.what, w.id, m, w.reason)
			}
		}
		var readings []measure
		for _, m := range ms {
			if strings.HasPrefix(m.ID, "db.io.") || strings.HasPrefix(m.ID, "db.data_cache.") || strings.HasPrefix(m.ID, "db.memory.") ||
				strings.HasPrefix(m.ID, "db.disk.read_") || strings.HasPrefix(m.ID, "db.hot_set.") || strings.HasSuffix(m.ID, ".read_ms_per_block") {
				readings = append(readings, m)
			}
		}
		if code, named := reportExit(readings); code != exitAllPass {
			t.Errorf("%s: the reads' lines exit %d naming %v, want no verdict of theirs", c.what, code, named)
		}
	}
}

// voidInput is a run whose stub embedder drew drawn µs at each quantile, against production's
// 10,000 µs, and whose one Dispatch pod's p95 minute is share of its 2-core limit.
func voidInput(drawn int64, share float64) *voidReadings {
	return &voidReadings{
		EmbedQuery: embedQueryReading{
			Production: &delayQuantiles{Count: 1000, P50Us: 10000, P95Us: 10000, P99Us: 10000},
			Drawn:      &delayQuantiles{Count: 500, P50Us: drawn, P95Us: drawn, P99Us: drawn},
		},
		DispatchCPU: []podCPUReading{{Pod: "dispatch-a", Minutes: 60, CoresP95: new(2 * share), LimitCores: new(2.0)}},
	}
}

// The void lines are ungated, each with its value and limit: the stub embedder's query answer
// times pass within 10% of production's at each quantile and fail beyond it, either way, and a
// Dispatch pod passes below 90% of its CPU limit and fails at it; a reading the run did not take is
// unmeasured with its reason, and a run with none of them has every line unmeasured.
func TestJudgeWritesTheVoidLines(t *testing.T) {
	stateOf := func(ms []measure, id string) measure {
		t.Helper()
		m := measureByID(t, ms, id)
		if m.Gated || m.Limit == nil {
			t.Errorf("%s is %+v, want an ungated line with its limit", id, m)
		}
		return m
	}
	for _, c := range []struct {
		what  string
		drawn int64
		share float64
		embed measureState
		pod   measureState
	}{
		{"9% over and 89%", 10900, 0.89, measurePass, measurePass},
		{"9% under", 9100, 0.5, measurePass, measurePass},
		{"11% over and 90%", 11100, 0.90, measureFail, measureFail},
		{"11% under and 95%", 8900, 0.95, measureFail, measureFail},
	} {
		ms := voidMeasures(voidInput(c.drawn, c.share))
		for _, q := range []string{"p50", "p95", "p99"} {
			m := stateOf(ms, "void.embed.query."+q)
			want := math.Abs(float64(c.drawn)/10000 - 1)
			if m.State != c.embed || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 {
				t.Errorf("%s: void.embed.query.%s is %+v (value %v), want %s at %g", c.what, q, m, shown(m.Value), c.embed, want)
			}
		}
		if m := stateOf(ms, "void.dispatch.dispatch-a.cpu_p95"); m.State != c.pod || m.Value == nil || math.Abs(*m.Value-c.share) > 1e-9 {
			t.Errorf("%s: the pod's line is %+v (value %v), want %s at %g", c.what, m, shown(m.Value), c.pod, c.share)
		}
	}

	gone := voidInput(10000, 0.5)
	gone.EmbedQuery = embedQueryReading{Unmeasured: "the step holds no stub-embed.log"}
	gone.DispatchCPU = []podCPUReading{{Pod: "dispatch-b", Unmeasured: "no sample of its envoy-dispatch container states a CPU limit (cpu.max)"}}
	ms := voidMeasures(gone)
	for _, id := range []string{"void.embed.query.p50", "void.embed.query.p95", "void.embed.query.p99", "void.dispatch.dispatch-b.cpu_p95"} {
		if m := stateOf(ms, id); m.State != measureUnmeasured || m.Value != nil || m.Reason == "" {
			t.Errorf("%s is %+v, want unmeasured with its reason", id, m)
		}
	}
	if m := measureByID(t, ms, "void.dispatch.dispatch-b.cpu_p95"); !strings.Contains(m.Reason, "dispatch-b") {
		t.Errorf("the unmeasured pod's line gives %q, want it named", m.Reason)
	}
	gone.DispatchCPU = nil
	if m := stateOf(voidMeasures(gone), "void.dispatch.cpu_p95"); m.State != measureUnmeasured {
		t.Errorf("a run that names no Dispatch pod has %+v, want void.dispatch.cpu_p95 unmeasured", m)
	}
	for _, m := range voidMeasures(nil) {
		if m.State != measureUnmeasured || !strings.HasPrefix(m.ID, "void.") {
			t.Errorf("a judge input with no void block has %+v, want every void line unmeasured", m)
		}
	}
	if ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Void: voidInput(20000, 0.99)}); !hasMeasure(ms, "void.embed.query.p95") ||
		!hasMeasure(ms, "void.dispatch.dispatch-a.cpu_p95") {
		t.Error("the report holds no void line")
	}
}

// The marks a search's request line carries when its answer was degraded, by reason and cause.
const (
	markMeaningTimeout = " search_degraded=meaning_timeout"
	markGraphCold      = " search_degraded=meaning_partial search_meaning_partial=graph_cold"
	markGraphMissing   = " search_degraded=meaning_partial search_meaning_partial=graph_missing"
	markReachFailed    = " search_degraded=meaning_partial search_meaning_partial=reach_failed"
)

// searchAnswers are n request lines of the search family a second apart from at, each carrying
// marks ("" for none), every other one the related-issues search.
func searchAnswers(at time.Time, n int, marks string) []string {
	var out []string
	for i := range n {
		method, route := "GET", "/api/v1/search"
		if i%2 == 1 {
			method, route = "POST", "/api/v1/projects/{key}/related"
		}
		out = append(out, requestLineAt(at.Add(time.Duration(i)*time.Second), method, route, 200, 40)+marks)
	}
	return out
}

// searchLinesRun is what the judge reads of judgeInputFixture's step, whose measured window is 30
// minutes from winStart, with a second Dispatch pod log holding each group of lines (none for
// no group): judge-input assembles it as the run's Job does, and the judge reads judge-input.json.
func searchLinesRun(t *testing.T, groups ...[]string) judgeInput {
	t.Helper()
	dir := judgeInputFixture(t)
	if lines := slices.Concat(groups...); len(lines) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "final-metrics-search.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// The judge gives the share of the measured window's search answers marked degraded, by reason
// and, for meaning_partial, by cause, each an ungated line with its count over the answers: a line
// before the window or at its end, or of another family, counts for none. A window with no search
// answer has its share unmeasured, never 0, and no reason's line.
func TestJudgeGivesTheShareOfSearchAnswersMarkedDegradedByReason(t *testing.T) {
	in := searchLinesRun(t,
		searchAnswers(winStart.Add(time.Minute), 15, ""),
		searchAnswers(winStart.Add(2*time.Minute), 3, markMeaningTimeout),
		searchAnswers(winStart.Add(3*time.Minute), 1, markGraphCold),
		searchAnswers(winStart.Add(4*time.Minute), 1, markReachFailed),
		searchAnswers(winStart.Add(-time.Minute), 4, markGraphMissing),
		searchAnswers(winStart.Add(30*time.Minute), 2, markMeaningTimeout),
		[]string{requestLineAt(winStart.Add(5*time.Minute), "GET", "/api/v1/issues/{key}", 200, 10) + markMeaningTimeout},
	)
	ms := runJudgeMeasures(in)
	for _, w := range []struct {
		id    string
		count int64
	}{
		{"search.degraded", 5},
		{"search.degraded.meaning_timeout", 3},
		{"search.degraded.meaning_partial", 2},
		{"search.degraded.meaning_partial.graph_cold", 1},
		{"search.degraded.meaning_partial.reach_failed", 1},
	} {
		m := measureByID(t, ms, w.id)
		want := float64(w.count) / 20
		if m.Gated || m.Limit != nil || m.State != measurePass || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 || m.Unit != unitRatio {
			t.Errorf("%s is %+v (value %v), want an ungated share of %g with no limit", w.id, m, shown(m.Value), want)
		}
		if m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: w.count, Total: 20}) {
			t.Errorf("%s has basis %+v, want %d of the window's 20 search answers", w.id, m.Basis, w.count)
		}
	}
	for _, m := range ms {
		if strings.HasPrefix(m.ID, "search.degraded.") && !slices.Contains([]string{"search.degraded.meaning_timeout", "search.degraded.meaning_partial",
			"search.degraded.meaning_partial.graph_cold", "search.degraded.meaning_partial.reach_failed"}, m.ID) {
			t.Errorf("the report holds %s (%s), a reason or cause no answer of the window carried", m.ID, m.State)
		}
	}

	none := runJudgeMeasures(searchLinesRun(t, searchAnswers(winStart.Add(-time.Minute), 4, markMeaningTimeout)))
	if m := measureByID(t, none, "search.degraded"); m.State != measureUnmeasured || m.Value != nil || m.Gated || m.Reason == "" {
		t.Errorf("a window with no search answer has %+v, want the share ungated and unmeasured with its reason", m)
	}
	for _, m := range none {
		if strings.HasPrefix(m.ID, "search.degraded.") {
			t.Errorf("a window with no search answer has %s (%s, value %v)", m.ID, m.State, shown(m.Value))
		}
	}
}

// void.search.cold_graph counts the measured window's search answers marked meaning_partial for a
// missing or cold meaning graph: ungated, it passes at 0 and fails at 1, whatever other degraded
// answers or answers outside the window the step holds; it is unmeasured only where the step holds
// no request line of the search family, or the judge input holds no such reading.
func TestJudgeVoidsARunWithASearchAnsweredWithoutAWarmMeaningGraph(t *testing.T) {
	others := slices.Concat(searchAnswers(winStart.Add(time.Minute), 5, ""), searchAnswers(winStart.Add(2*time.Minute), 2, markReachFailed),
		searchAnswers(winStart.Add(3*time.Minute), 2, markMeaningTimeout), searchAnswers(winStart.Add(-time.Minute), 3, markGraphCold),
		searchAnswers(winStart.Add(30*time.Minute), 3, markGraphMissing))
	for _, c := range []struct {
		what  string
		lines [][]string
		state measureState
		value float64
	}{
		{"no cold-graph answer in the window", [][]string{others}, measurePass, 0},
		{"one answer of a cold meaning graph", [][]string{others, searchAnswers(winStart.Add(10*time.Minute), 1, markGraphCold)}, measureFail, 1},
		{"one answer of a missing meaning graph", [][]string{others, searchAnswers(winStart.Add(10*time.Minute), 1, markGraphMissing)}, measureFail, 1},
		{"search answers outside the window alone", [][]string{searchAnswers(winStart.Add(-time.Minute), 3, markGraphCold)}, measurePass, 0},
	} {
		m := measureByID(t, runJudgeMeasures(searchLinesRun(t, c.lines...)), "void.search.cold_graph")
		if m.Gated || m.Limit == nil || *m.Limit != 0 || m.Comparison != compareAtMost || m.State != c.state || m.Value == nil || *m.Value != c.value {
			t.Errorf("%s: void.search.cold_graph is %+v (value %v), want ungated %s at %g, at most 0", c.what, m, shown(m.Value), c.state, c.value)
		}
	}

	ms := runJudgeMeasures(searchLinesRun(t))
	if m := measureByID(t, ms, "void.search.cold_graph"); m.State != measureUnmeasured || m.Value != nil || m.Gated || m.Reason == "" {
		t.Errorf("a step with no search line has %+v, want the line unmeasured with its reason", m)
	}
	if m := searchColdGraphMeasure(voidInput(10000, 0.5)); m.State != measureUnmeasured || m.Value != nil || m.Reason == "" {
		t.Errorf("a void block with no search reading has %+v, want the line unmeasured with its reason", m)
	}
}

// graphsAt is one edge's meaning graphs reading: whether every large graph was walkable, and graphs.
func graphsAt(allLargeWalkable bool, graphs ...judgeMeaningGraph) *judgeMeaningGraphsReading {
	return &judgeMeaningGraphsReading{AllLargeWalkable: allLargeWalkable, Bound: 10000, Graphs: graphs}
}

// void.search.graph_not_walkable holds the meaning graphs read at the window's two edges: ungated,
// it passes where both edges read every large graph walkable, fails where either read one not
// walkable, naming each such large graph and its edge, and is unmeasured, naming why, where either
// edge is missing or unmeasured and none read a graph not walkable.
func TestJudgeVoidsARunWhoseLargeMeaningGraphsWereNotWalkable(t *testing.T) {
	cold := []judgeMeaningGraph{
		{Graph: "public.meaning_vectors_p_infra_hnsw", Large: true, Walkable: false},
		{Graph: "public.meaning_vectors_p_small_hnsw", Large: false, Walkable: false},
		{Graph: "public.meaning_vectors_p_legion_hnsw", Large: true, Walkable: true},
	}
	warm := []judgeMeaningGraph{{Graph: "public.meaning_vectors_p_infra_hnsw", Large: true, Walkable: true}, {Graph: "public.meaning_vectors_p_legion_hnsw", Large: true, Walkable: true}}
	noTables := &judgeMeaningGraphsReading{Unmeasured: "the database holds no residency tables", Bound: 10000}
	for _, c := range []struct {
		what   string
		graphs *judgeMeaningGraphs
		state  measureState
		names  []string
	}{
		{"every large graph walkable at both edges", &judgeMeaningGraphs{Start: graphsAt(true, warm...), End: graphsAt(true, warm...)}, measurePass, nil},
		{"a large graph not walkable at the end", &judgeMeaningGraphs{Start: graphsAt(true, warm...), End: graphsAt(false, cold...)}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "end"}},
		{"a large graph not walkable at the start", &judgeMeaningGraphs{Start: graphsAt(false, cold...), End: graphsAt(true, warm...)}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "start"}},
		{"not walkable at the start, the end unmeasured", &judgeMeaningGraphs{Start: graphsAt(false, cold...), End: noTables}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "start"}},
		{"no start edge", &judgeMeaningGraphs{End: graphsAt(true, warm...)}, measureUnmeasured, []string{"start"}},
		{"the end edge unmeasured", &judgeMeaningGraphs{Start: graphsAt(true, warm...), End: noTables}, measureUnmeasured,
			[]string{"end", "the database holds no residency tables"}},
		{"no meaning graphs reading", nil, measureUnmeasured, []string{"meaning_graphs"}},
	} {
		m := measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, MeaningGraphs: c.graphs}), "void.search.graph_not_walkable")
		if m.Gated || m.Limit == nil || *m.Limit != 0 || m.Comparison != compareAtMost || m.State != c.state || (m.State == measureUnmeasured) != (m.Value == nil) {
			t.Errorf("%s: void.search.graph_not_walkable is %+v (value %v), want ungated %s, at most 0", c.what, m, shown(m.Value), c.state)
		}
		for _, name := range c.names {
			if !strings.Contains(m.Reason, name) {
				t.Errorf("%s: the line's reason %q does not name %q", c.what, m.Reason, name)
			}
		}
		for _, walkable := range []string{"public.meaning_vectors_p_small_hnsw", "public.meaning_vectors_p_legion_hnsw"} {
			if strings.Contains(m.Reason, walkable) {
				t.Errorf("%s: the line's reason %q names %s, which is small or walkable", c.what, m.Reason, walkable)
			}
		}
	}
}

// A base build's run, judge-input -base-build, holds no search void line and no degraded share,
// since its build has no meaning-vector reach, prewarm or degraded mark, and holds run.base_build
// in their place; every other void line stays. The same step judged without the flag has them.
func TestJudgeHoldsABaseBuildToNoSearchVoidRule(t *testing.T) {
	judge := func(flags ...string) []measure {
		t.Helper()
		dir := judgeInputFixture(t)
		lines := slices.Concat(searchAnswers(winStart.Add(time.Minute), 5, ""), searchAnswers(winStart.Add(2*time.Minute), 1, markGraphCold))
		if err := os.WriteFile(filepath.Join(dir, "final-metrics-search.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runJudgeInput(append([]string{"-step", dir}, flags...)); err != nil {
			t.Fatalf("judge-input %v: %v", flags, err)
		}
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		return runJudgeMeasures(in)
	}
	searchRule := func(id string) bool {
		return strings.HasPrefix(id, "void.search.") || id == "search.degraded" || strings.HasPrefix(id, "search.degraded.")
	}

	base := judge("-base-build")
	for _, m := range base {
		if searchRule(m.ID) {
			t.Errorf("a base build's report holds %s (%s)", m.ID, m.State)
		}
	}
	if m := measureByID(t, base, "run.base_build"); m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 1 || m.Reason == "" {
		t.Errorf("run.base_build is %+v (value %v), want an ungated pass of 1 saying why", m, shown(m.Value))
	}
	if !hasMeasure(base, "void.embed.query.p95") {
		t.Error("a base build's report lost the stub embedder's void lines")
	}

	full := judge()
	for _, id := range []string{"void.search.cold_graph", "void.search.graph_not_walkable", "search.degraded", "search.degraded.meaning_partial", "void.embed.query.p95"} {
		if !hasMeasure(full, id) {
			t.Errorf("the report of a build with meaning-vector reach holds no %s", id)
		}
	}
	if hasMeasure(full, "run.base_build") {
		t.Error("the report of a build with meaning-vector reach holds run.base_build")
	}
}

// series.agreement gives the series' p95 beside the exact p95 of the copy's own request lines of
// the window for the family, read from the Dispatch pods' request lines (slog text).
func TestSeriesAgreementReadsTheCopysRequestLines(t *testing.T) {
	// Two request lines of the issue read, at 100 ms and 300 ms: the nearest-rank p95 of the two
	// is the 300 ms line, 0.3 s.
	log := `time=2026-12-01T12:00:00Z level=INFO msg="dispatch: request" method=GET route="/api/v1/issues/{key}" status=200 elapsed_ms=100` + "\n" +
		`time=2026-12-01T12:00:01Z level=INFO msg="dispatch: request" method=GET route="/api/v1/issues/{key}" status=200 elapsed_ms=300` + "\n"
	byFamily, err := requestLineP95ByFamily(strings.NewReader(log))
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
// a window whose metrics hold the family with no results series, or a results series that rose by
// none in the window, counts 0, a pass at the limit 0; 3 a read fails; and a server with no call
// counter at all is unmeasured, never a 0. A run that names no GitHub fake has a server with no App
// and holds no such line.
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
	zeroResults := reads()
	githubRequests(zeroResults, "api", 400)
	githubRequests(zeroResults, "results", 0)
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: zeroResults}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measurePass || !m.Gated || m.Value == nil || *m.Value != 0 || m.Limit == nil || *m.Limit != 0 {
		t.Errorf("a results series with no request in the window over 1,000 reads: %+v, want a gated pass of 0 at the limit 0", m)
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
	counts := &githubfake.Counts{
		Requests:      map[string]map[string]int{"POST /app/installations/{installation}/access_tokens": {"app_jwt": appJWT}},
		Unhandled:     unhandled,
		Installations: map[string]githubfake.InstallationCounts{},
	}
	return withInstallation(withInstallation(counts, "inst-1", core1, graphql1), "inst-2", core2, graphql2)
}

// withInstallation adds to counts the installation label, its core and graphql counters charged as
// given at production's limits.
func withInstallation(counts *githubfake.Counts, label string, core, graphql int) *githubfake.Counts {
	counts.Installations[label] = githubfake.InstallationCounts{
		Core:    githubfake.Budget{Limit: 15000, Charged: core},
		GraphQL: githubfake.Budget{Limit: 12500, Charged: graphql},
	}
	return counts
}

// Each installation's two budgets are their calls in the window scaled to an hour, from the
// fake's counts at From and To. Each line of each counter is shown passing at it and failing one
// call over it: half the limit, gated; 80% in the busiest hour, gated for a window of one hour
// and reported for a shorter one; 40%, reported ungated both ways. The App's own calls are
// reported with no limit, and a path the fake has no route for fails the run.
func TestTheGitHubBudgetMeasuresJudgeHalfOfEachLimitAndEightyInTheBusiestHour(t *testing.T) {
	hour := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Measured: hour, GitHubFake: &githubFakeWindow{
		From: withInstallation(withInstallation(withInstallation(withInstallation(withInstallation(budgetCounts(1000, 100, 0, 0, 10, 0),
			"inst-3", 0, 0), "inst-4", 0, 0), "inst-5", 0, 0), "inst-6", 0, 0), "inst-7", 0, 0),
		To: withInstallation(withInstallation(withInstallation(withInstallation(withInstallation(budgetCounts(1000+7500, 100+6251, 12001, 6250, 70, 0),
			"inst-3", 5999, 10001), "inst-4", 12000, 4999), "inst-5", 6000, 10000), "inst-6", 6001, 5001), "inst-7", 7501, 5000),
	}}
	ms := runJudgeMeasures(in)
	// The limits: core 7,500 (half), 12,000 (busiest hour) and 6,000 (40%); graphql 6,250, 10,000
	// and 5,000.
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
		{"github.inst-1.graphql.busiest_hour", 6251, measurePass, true},
		{"github.inst-1.graphql.f349", 6251, measureFail, false},
		{"github.inst-2.core.calls_per_hour", 12001, measureFail, true},
		{"github.inst-2.core.busiest_hour", 12001, measureFail, true},
		{"github.inst-2.core.f349", 12001, measureFail, false},
		{"github.inst-2.graphql.calls_per_hour", 6250, measurePass, true},
		{"github.inst-2.graphql.busiest_hour", 6250, measurePass, true},
		{"github.inst-2.graphql.f349", 6250, measureFail, false},
		{"github.inst-3.core.calls_per_hour", 5999, measurePass, true},
		{"github.inst-3.core.busiest_hour", 5999, measurePass, true},
		{"github.inst-3.core.f349", 5999, measurePass, false},
		{"github.inst-3.graphql.calls_per_hour", 10001, measureFail, true},
		{"github.inst-3.graphql.busiest_hour", 10001, measureFail, true},
		{"github.inst-3.graphql.f349", 10001, measureFail, false},
		{"github.inst-4.core.calls_per_hour", 12000, measureFail, true},
		{"github.inst-4.core.busiest_hour", 12000, measurePass, true},
		{"github.inst-4.core.f349", 12000, measureFail, false},
		{"github.inst-4.graphql.calls_per_hour", 4999, measurePass, true},
		{"github.inst-4.graphql.busiest_hour", 4999, measurePass, true},
		{"github.inst-4.graphql.f349", 4999, measurePass, false},
		{"github.inst-5.core.calls_per_hour", 6000, measurePass, true},
		{"github.inst-5.core.busiest_hour", 6000, measurePass, true},
		{"github.inst-5.core.f349", 6000, measurePass, false},
		{"github.inst-5.graphql.calls_per_hour", 10000, measureFail, true},
		{"github.inst-5.graphql.busiest_hour", 10000, measurePass, true},
		{"github.inst-5.graphql.f349", 10000, measureFail, false},
		{"github.inst-6.core.calls_per_hour", 6001, measurePass, true},
		{"github.inst-6.core.busiest_hour", 6001, measurePass, true},
		{"github.inst-6.core.f349", 6001, measureFail, false},
		{"github.inst-6.graphql.calls_per_hour", 5001, measurePass, true},
		{"github.inst-6.graphql.busiest_hour", 5001, measurePass, true},
		{"github.inst-6.graphql.f349", 5001, measureFail, false},
		{"github.inst-7.core.calls_per_hour", 7501, measureFail, true},
		{"github.inst-7.core.busiest_hour", 7501, measurePass, true},
		{"github.inst-7.core.f349", 7501, measureFail, false},
		{"github.inst-7.graphql.calls_per_hour", 5000, measurePass, true},
		{"github.inst-7.graphql.busiest_hour", 5000, measurePass, true},
		{"github.inst-7.graphql.f349", 5000, measurePass, false},
		{"github.fake.unhandled", 0, measurePass, true},
	} {
		m := measureByID(t, ms, c.id)
		if m.Value == nil || *m.Value != c.value || m.State != c.state || m.Gated != c.gated {
			t.Errorf("%s = %s %s against the limit %s (gated %t), want %g %s (gated %t)", c.id, fmtFloatPtr(m.Value), m.State, fmtFloatPtr(m.Limit), m.Gated, c.value, c.state, c.gated)
		}
	}
	for id, limit := range map[string]float64{
		"github.inst-1.core.calls_per_hour": 7500, "github.inst-1.core.busiest_hour": 12000, "github.inst-1.core.f349": 6000,
		"github.inst-1.graphql.calls_per_hour": 6250, "github.inst-1.graphql.busiest_hour": 10000, "github.inst-1.graphql.f349": 5000,
	} {
		if m := measureByID(t, ms, id); m.Limit == nil || *m.Limit != limit {
			t.Errorf("%s's limit is %s, want %g", id, fmtFloatPtr(m.Limit), limit)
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
	if m := measureByID(t, hs, "github.inst-1.core.busiest_hour"); m.Gated || m.Reason == "" || m.Value == nil || *m.Value != 7500 || m.State != measurePass {
		t.Errorf("the busiest hour of a 30-minute window: %+v, want 7,500 an hour reported as a pass, ungated with its reason", m)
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

// A process that ends with its final metrics log keeps, beside the series the log holds, every
// other series at its last scrape after the drain, so a log without the server's GitHub call
// counter still counts it in the window.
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

// deployWindow is 100 deploy writes, 50 on each route: 95 at 0.5 s (the p95 limit), 4 at 2 s (the
// p99 limit) and 1 at 2.5 s; and 100 slow answers of GET /api/v1/deploys, a read the family does
// not hold.
func deployWindow() map[string]float64 {
	delta := map[string]float64{}
	httpObs(delta, "POST", "/api/v1/deploys", "2xx", slices.Repeat([]float64{0.5}, 48)...)
	httpObs(delta, "POST", "/api/v2/deploys", "2xx", slices.Repeat([]float64{0.5}, 47)...)
	httpObs(delta, "POST", "/api/v1/deploys", "2xx", 2, 2)
	httpObs(delta, "POST", "/api/v2/deploys", "2xx", 2, 2, 2.5)
	httpObs(delta, "GET", "/api/v1/deploys", "2xx", slices.Repeat([]float64{5}, 100)...)
	return delta
}

// The deploy write's p95 and p99 hold both write routes together: each passes at its limit (0.5 s,
// 2 s) and fails one observation over it, naming its id; under 100 writes both are unmeasured,
// naming the count; and a run whose mix holds no deploy write has no deploy line.
func TestTheDeployWriteMeasuresJudgeTheWriteLimits(t *testing.T) {
	at := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: deployWindow()}, DeployMix: true})
	for _, id := range []string{measureDeployP95, measureDeployP99} {
		if m := measureByID(t, at, id); m.State != measurePass || !m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a gated pass", id, m.State, m.Gated)
		}
	}
	for _, c := range []struct {
		over   string
		change func(map[string]float64)
	}{
		{measureDeployP95, func(d map[string]float64) { moveObs(d, "POST", "/api/v2/deploys", "2xx", 0.5, "2xx", 0.75) }},
		{measureDeployP99, func(d map[string]float64) { moveObs(d, "POST", "/api/v1/deploys", "2xx", 2, "2xx", 2.5) }},
	} {
		delta := deployWindow()
		c.change(delta)
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, DeployMix: true})
		for _, id := range []string{measureDeployP95, measureDeployP99} {
			want := measurePass
			if id == c.over {
				want = measureFail
			}
			if s := measureStateOf(t, ms, id); s != want {
				t.Errorf("one write over %s's limit: %s is %s, want %s", c.over, id, s, want)
			}
		}
		if code, named := reportExit(ms); code != exitFailed || !slices.Contains(named, c.over) {
			t.Errorf("one write over %s's limit exits %d naming %v, want 1 naming it", c.over, code, named)
		}
	}
	few := map[string]float64{}
	httpObs(few, "POST", "/api/v2/deploys", "2xx", slices.Repeat([]float64{0.1}, 99)...)
	under := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: few}, DeployMix: true})
	for _, id := range []string{measureDeployP95, measureDeployP99} {
		if m := measureByID(t, under, id); m.State != measureUnmeasured || !m.Gated || !strings.Contains(m.Reason, "99") {
			t.Errorf("99 writes: %s is %s (gated %t, reason %q), want gated unmeasured naming 99", id, m.State, m.Gated, m.Reason)
		}
	}
	for _, id := range []string{measureDeployP95, measureDeployP99, measureDeployOpenChecks, measureDeployLockWait} {
		if hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: deployWindow()}}), id) {
			t.Errorf("a mix that holds no deploy write has a %s line", id)
		}
	}
}

// openChecks is copy facts at multiple with the source's and the copy's open checks.
func openChecks(multiple int, source, copied int64) *copyFacts {
	return &copyFacts{Multiple: multiple, SourceOpenChecks: &source, CopyOpenChecks: &copied}
}

// The copy's open issues with a live production or graph result over the source's are held at
// least to the copy's multiple: ten times the source's at multiple 10 passes, one fewer fails the
// run naming deploy.open_checks.ratio, and a copy whose open checks are the source's (a copy at
// multiple 1 that names 10) fails. A copy.json with no open checks, or a source with none, is
// unmeasured. The judge reads the counts from copy.json's multiple_rule in C2's shape.
func TestTheDeployOpenChecksBelowTheMultipleFailTheRun(t *testing.T) {
	in := judgeInput{Window: windowSeries{Delta: deployWindow()}, DeployMix: true,
		DeployLock: &deployLockReading{Samples: 3600, LongestS: 1}}
	pass := in
	pass.Copy = openChecks(10, 120, 1200)
	m := measureByID(t, runJudgeMeasures(pass), measureDeployOpenChecks)
	if m.State != measurePass || !m.Gated || m.Value == nil || *m.Value != 10 || m.Limit == nil || *m.Limit != 10 || m.Comparison != compareAtLeast {
		t.Errorf("1,200 open checks over 120 at multiple 10: %+v, want a gated pass of 10 at the limit >= 10", m)
	}
	for _, c := range []struct {
		what string
		copy *copyFacts
	}{
		{"1,199 open checks over 120 at multiple 10", openChecks(10, 120, 1199)},
		{"a copy whose open checks are the source's, at multiple 10", openChecks(10, 120, 120)},
	} {
		fail := in
		fail.Copy = c.copy
		ms := runJudgeMeasures(fail)
		if s := measureStateOf(t, ms, measureDeployOpenChecks); s != measureFail {
			t.Errorf("%s: %s is %s, want a fail", c.what, measureDeployOpenChecks, s)
		}
		if code, named := reportExit(ms); code != exitFailed || !slices.Equal(named, []string{measureDeployOpenChecks}) {
			t.Errorf("%s exits %d naming %v, want 1 naming %s alone", c.what, code, named, measureDeployOpenChecks)
		}
	}
	for _, c := range []struct {
		what string
		copy *copyFacts
	}{
		{"no copy.json", nil},
		{"no open checks in copy.json", &copyFacts{Multiple: 10}},
		{"a source with no open check", openChecks(10, 0, 0)},
	} {
		none := in
		none.Copy = c.copy
		if m := measureByID(t, runJudgeMeasures(none), measureDeployOpenChecks); m.State != measureUnmeasured || !m.Gated || m.Reason == "" {
			t.Errorf("%s: %+v, want gated unmeasured with its reason", c.what, m)
		}
	}

	step := t.TempDir()
	record := `{"schema": 1, "multiple": 10,
		"source": {"kind": "dump", "snapshot_time": "2026-12-19T03:00:00.123456Z", "dump_prefix": "dumps/2026-12-19T03:00:00Z/"},
		"multiple_rule": {"rule": "smallest whole multiple at which every kind reaches its floor",
			"source_counts": {"issues": 26499, "open_checks": 120}, "copy_counts": {"issues": 264990, "open_checks": 1200}}}`
	if err := os.WriteFile(filepath.Join(step, copyRecordFile), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	facts, err := readStepCopyFacts(step)
	if err != nil {
		t.Fatal(err)
	}
	if facts == nil || facts.Multiple != 10 || facts.SourceOpenChecks == nil || *facts.SourceOpenChecks != 120 ||
		facts.CopyOpenChecks == nil || *facts.CopyOpenChecks != 1200 || facts.SourceKind != "dump" ||
		facts.SnapshotTime == nil || !facts.SnapshotTime.Equal(time.Date(2026, 12, 19, 3, 0, 0, 123456000, time.UTC)) {
		t.Errorf("copy.json read as %+v, want multiple 10, open checks 120 and 1,200, a dump snapshot at 03:00:00.123456Z", facts)
	}
}

// The hub's histograms at the server's own bounds.
func dirtyAges(delta map[string]float64, seconds ...float64) {
	histObsAt(delta, hubDirtyAgeMetric, nil, dispatchapi.DeliveryViewDirtyAgeBuckets, seconds...)
}

func recomputeTimes(delta map[string]float64, seconds ...float64) {
	histObsAt(delta, hubRecomputeMetric, nil, dispatchapi.DeliveryViewRecomputeBuckets, seconds...)
}

// The hub's measures: the dirty age's p99 passes at 3 s and fails above it, a series with a p99
// of 4 s and a mean of 0.4 s among them; the recompute's p95 and p99 pass at 0.3 s and 1 s and fail
// one observation above them; each is unmeasured under 100 observations, naming the count;
// hub.merges.unacked fails at 1; the GitHub requests of each changed head are reported ungated;
// and a run that published no merge has no hub line.
func TestTheHubMeasuresJudgeTheirLimitsAndAreUnmeasuredUnderOneHundredObservations(t *testing.T) {
	merges := &mergesRecord{Merges: 60, Envelopes: 120, Acked: 120, Views: 200, ViewsAnswered: 200}
	window := func(dirty, recompute []float64) judgeInput {
		delta := map[string]float64{}
		dirtyAges(delta, dirty...)
		recomputeTimes(delta, recompute...)
		return judgeInput{Window: windowSeries{Delta: delta}, Merges: merges}
	}
	atDirty := append(slices.Repeat([]float64{0.25}, 98), 3, 3)
	atRecompute := append(append(slices.Repeat([]float64{0.3}, 95), 1, 1, 1, 1), 2.5)
	at := runJudgeMeasures(window(atDirty, atRecompute))
	for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99, measureHubMergesUnacked} {
		if m := measureByID(t, at, id); m.State != measurePass || !m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a gated pass", id, m.State, m.Gated)
		}
	}
	for _, c := range []struct {
		what             string
		dirty, recompute []float64
		over             string
	}{
		{"two dirty ages of 5 s", append(slices.Repeat([]float64{0.25}, 98), 5, 5), atRecompute, measureHubDirtyAgeP99},
		{"a dirty age whose p99 is 4 s and whose mean is 0.4 s", append(slices.Repeat([]float64{0.3265}, 98), 4, 4), atRecompute, measureHubDirtyAgeP99},
		{"one recompute of 0.5 s past 95 at 0.3 s", atDirty, append(append(append(slices.Repeat([]float64{0.3}, 94), 0.5), 1, 1, 1, 1), 2.5), measureHubRecomputeP95},
		{"one more recompute of 2.5 s", atDirty, append(append(slices.Repeat([]float64{0.3}, 95), 1, 1, 1), 2.5, 2.5), measureHubRecomputeP99},
	} {
		ms := runJudgeMeasures(window(c.dirty, c.recompute))
		for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99} {
			want := measurePass
			if id == c.over {
				want = measureFail
			}
			if s := measureStateOf(t, ms, id); s != want {
				t.Errorf("%s: %s is %s, want %s", c.what, id, s, want)
			}
		}
	}
	under := runJudgeMeasures(window(slices.Repeat([]float64{0.1}, 99), slices.Repeat([]float64{0.01}, 99)))
	for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99} {
		if m := measureByID(t, under, id); m.State != measureUnmeasured || !m.Gated || !strings.Contains(m.Reason, "99") {
			t.Errorf("99 recomputes: %s is %s (gated %t, reason %q), want gated unmeasured naming 99", id, m.State, m.Gated, m.Reason)
		}
	}

	lost := window(atDirty, atRecompute)
	lost.Merges = &mergesRecord{Merges: 60, Envelopes: 120, Acked: 119, Unacked: 1, Views: 200}
	ms := runJudgeMeasures(lost)
	if m := measureByID(t, ms, measureHubMergesUnacked); m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("one envelope the stream did not acknowledge: %+v, want a fail of 1", m)
	}
	if code, named := reportExit(ms); code != exitFailed || !slices.Contains(named, measureHubMergesUnacked) {
		t.Errorf("one unacknowledged envelope exits %d naming %v, want 1 naming %s", code, named, measureHubMergesUnacked)
	}

	jobs := "GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs"
	withFake := window(atDirty, atRecompute)
	withFake.GitHubFake = &githubFakeWindow{
		From: &githubfake.Counts{Requests: map[string]map[string]int{jobs: {"installation": 10}}},
		To:   &githubfake.Counts{Requests: map[string]map[string]int{jobs: {"installation": 40}}},
	}
	if m := measureByID(t, runJudgeMeasures(withFake), measureHubGitHubPerHead); m.Gated || m.Value == nil || *m.Value != 0.5 {
		t.Errorf("30 requests of the fake over 60 merges: %+v, want 0.5 reported and not gated", m)
	}
	if m := measureByID(t, at, measureHubViews); m.Gated || m.Value == nil || *m.Value != 200 {
		t.Errorf("hub.views is %+v, want the run's 200 views reported", m)
	}
	noMerges := window(atDirty, atRecompute)
	noMerges.Merges = nil
	for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99, measureHubMergesUnacked} {
		if hasMeasure(runJudgeMeasures(noMerges), id) {
			t.Errorf("a run that published no merge has a %s line", id)
		}
	}
}

// Every limit the judge holds the hub to is a bound of the server's own histogram, so a verdict
// counts the observations at or below it exactly.
func TestEveryHubLimitIsABoundOfItsSeries(t *testing.T) {
	if !slices.Contains(dispatchapi.DeliveryViewDirtyAgeBuckets, hubDirtyAgeLimit) {
		t.Errorf("the dirty age limit %g is not a bound of %s", hubDirtyAgeLimit, hubDirtyAgeMetric)
	}
	for _, limit := range []float64{hubRecomputeP95Limit, hubRecomputeP99Limit} {
		if !slices.Contains(dispatchapi.DeliveryViewRecomputeBuckets, limit) {
			t.Errorf("the recompute limit %g is not a bound of %s", limit, hubRecomputeMetric)
		}
	}
}

// The judge reads the hub's two series by the names the server registers them under, so a
// renamed series fails here rather than leaving the hub's measures unmeasured on every run.
func TestTheHubSeriesAreTheServers(t *testing.T) {
	for _, series := range []struct{ judged, server string }{
		{hubDirtyAgeMetric, dispatchapi.DeliveryViewDirtyAgeMetric},
		{hubRecomputeMetric, dispatchapi.DeliveryViewRecomputeMetric},
	} {
		if series.judged != series.server {
			t.Errorf("the judge reads the series %q, and the server registers %q", series.judged, series.server)
		}
	}
}

// The per-read judge reads the server's count of its GitHub calls, and the caller kind its results
// read tags them with, by the names the server gives them, so a renamed counter or kind fails here
// rather than leaving results.github_requests_per_read unmeasured, or at 0, on every run.
func TestThePerReadCounterAndCallerAreTheServers(t *testing.T) {
	for _, name := range []struct{ judged, server string }{
		{githubRequestsMetric, dispatchapi.GitHubRequestsMetric},
		{githubResultsCaller, dispatchapi.GitHubResultsCaller},
	} {
		if name.judged != name.server {
			t.Errorf("the judge reads %q, and the server names it %q", name.judged, name.server)
		}
	}
}

// writeJudgeStep writes a step that holds judge-input.json of a one-hour window and each CPU file
// given, by its name.
func writeJudgeStep(t *testing.T, cpu map[string]cloudsqlCPUFile) string {
	t.Helper()
	step := t.TempDir()
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(step, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(judgeInputFile, judgeInputJSON{Run: reportRun{Window: reportWindow{From: winStart, To: winStart.Add(time.Hour)}}, CPUMinutesExpected: 60})
	for name, file := range cpu {
		write(name, file)
	}
	return step
}

// The judge reads the database's CPU from the Postgres pod's db-cpu.json where the step holds it,
// and from cloudsql-cpu.json where it does not; each CPU line names its source, and the report says
// that the pod's lines judge Dispatch on a database of its own at production's tier.
func TestTheDatabaseCPUComesFromThePodWhenTheStepHoldsIt(t *testing.T) {
	pod := cloudsqlCPUFile{Source: podCPUSource, Instance: "postgres-0", Metric: "pod/postgres-0/postgres cpu usage over cpu limit",
		Samples: 60, UtilizationP95: 0.5, UtilizationMax: 0.6}
	cloudSQL := cloudsqlCPUFile{Source: cloudsqlCPUSource, Instance: "scratch-copy", Metric: cloudsqlCPUMetric,
		Samples: 60, UtilizationP95: 0.9, UtilizationMax: 0.95}
	in, run, err := readJudgeInput(writeJudgeStep(t, map[string]cloudsqlCPUFile{podCPUFileName: pod, cloudsqlCPUFileName: cloudSQL}))
	if err != nil {
		t.Fatal(err)
	}
	if in.CPUFile != podCPUFileName || in.CPU == nil || in.CPU.Source != podCPUSource {
		t.Fatalf("the judge read %s (%+v), want the pod's %s", in.CPUFile, in.CPU, podCPUFileName)
	}
	ms := runJudgeMeasures(in)
	for _, id := range []string{measureDBCPUP95, measureDBCPUMax} {
		m := measureByID(t, ms, id)
		if m.State != measurePass || !strings.Contains(m.Reason, "source pod") || !strings.Contains(m.Reason, podCPUFileName) {
			t.Errorf("%s is %+v, want the pod's pass naming its source and file", id, m)
		}
	}
	rep := report{Run: run, Measures: ms, CPU: reportCPUOf(in.CPU, in.CPUFile)}
	if rep.CPU == nil || rep.CPU.Judges != cpuJudgesPod || !strings.Contains(renderReportMarkdown(rep), cpuJudgesPod) {
		t.Errorf("the report's CPU section is %+v, want the pod's statement on REPORT.md", rep.CPU)
	}

	in, _, err = readJudgeInput(writeJudgeStep(t, map[string]cloudsqlCPUFile{cloudsqlCPUFileName: cloudSQL}))
	if err != nil {
		t.Fatal(err)
	}
	if in.CPUFile != cloudsqlCPUFileName || in.CPU == nil || in.CPU.Source != cloudsqlCPUSource {
		t.Fatalf("with no %s the judge read %s (%+v), want %s", podCPUFileName, in.CPUFile, in.CPU, cloudsqlCPUFileName)
	}
	if m := measureByID(t, runJudgeMeasures(in), measureDBCPUP95); m.State != measureFail || !strings.Contains(m.Reason, "source cloudsql") {
		t.Errorf("Cloud SQL's p95 of 0.9 is %+v, want a fail naming the cloudsql source", m)
	}
}

// A CPU file that holds no sample, or none at all, gives both CPU lines unmeasured and the run exit
// 2, never a pass; a p95 of 66% and a highest minute of 86% fail both lines and the run exits 1
// naming both.
func TestTheDatabaseCPULinesAreUnmeasuredWithNoSampleAndFailAboveTheirLimits(t *testing.T) {
	for _, c := range []struct {
		what string
		cpu  *cloudsqlCPUFile
	}{
		{"a CPU file with no sample", &cloudsqlCPUFile{Source: podCPUSource, Samples: 0}},
		{"no CPU file", nil},
	} {
		ms := cpuMeasures(c.cpu, podCPUFileName, 0)
		for _, m := range ms {
			if m.State != measureUnmeasured || !m.Gated || m.Value != nil {
				t.Errorf("%s: %s is %+v, want gated unmeasured with no value", c.what, m.ID, m)
			}
		}
		if code, named := reportExit(ms); code != exitUnmeasured || len(named) != 2 {
			t.Errorf("%s exits %d naming %v, want 2 naming both CPU lines", c.what, code, named)
		}
	}
	ms := cpuMeasures(&cloudsqlCPUFile{Source: podCPUSource, Samples: 60, UtilizationP95: 0.66, UtilizationMax: 0.86}, podCPUFileName, 60)
	if code, named := reportExit(ms); code != exitFailed || !slices.Equal(named, []string{measureDBCPUP95, measureDBCPUMax}) {
		t.Errorf("a p95 of 66%% and a highest minute of 86%% exit %d naming %v, want 1 naming both CPU lines", code, named)
	}
}

// tenfoldLoad is a run at the root's ten-times load: its dump 23 hours old at its start, 3,340
// requests a second offered over the hour and 96% of them sent, the kept mix's 13,550,000 a day
// at the rate multiple 11.6, R2's of the kept mix, and 22,890 sessions held of 23,000 scheduled.
func tenfoldLoad() judgeInput {
	snapshot := winStart.Add(-23 * time.Hour)
	return judgeInput{
		Window: windowSeries{Delta: map[string]float64{}},
		Copy:   &copyFacts{Multiple: 10, SourceKind: "dump", SnapshotTime: &snapshot},
		Load: &loadFacts{RunStart: winStart, Offered: 3340 * 3600, Sent: 3340 * 3600 * 96 / 100, WindowSeconds: 3600,
			MixDailyTotal: 13_550_000, RateMultiple: 11.6, TenfoldRateMultiple: 11.6, BusiestHour: 22, BusiestHourRPS: 288,
			SessionsHeld: new(int64(22_890)), SessionsScheduled: 23_000},
		Floors: floorsTenfold,
	}
}

var loadLines = []string{measureRunDumpAge, measureLoadRateMultiple, measureLoadPeakOffered, measureLoadSentOverOffered, measureLoadDayRPS, measureLoadLiveSessions, measureLoadSessionsScheduled}

// -floors tenfold holds the load lines to the root's ten-times load: a run at it passes each; the
// same run at about a twelfth of the rates and sessions fails the floors; a dump 25 hours old fails
// the freshness rule; 94% sent fails the sent share. Without the floors each line is reported and
// not gated, a fail among them.
func TestTheTenfoldFloorsGateTheLoadLines(t *testing.T) {
	ms := runJudgeMeasures(tenfoldLoad())
	for _, id := range loadLines {
		if m := measureByID(t, ms, id); m.State != measurePass || !m.Gated {
			t.Errorf("a run at ten times: %s is %+v, want a gated pass", id, m)
		}
	}
	twelfth := tenfoldLoad()
	load := *twelfth.Load
	load.Offered, load.Sent, load.RateMultiple, load.SessionsHeld, load.SessionsScheduled =
		load.Offered/12, load.Sent/12, 1, new(*load.SessionsHeld/12), load.SessionsScheduled/12
	twelfth.Load = &load
	code, named := reportExit(runJudgeMeasures(twelfth))
	for _, id := range []string{measureLoadRateMultiple, measureLoadPeakOffered, measureLoadDayRPS, measureLoadLiveSessions} {
		if code != exitFailed || !slices.Contains(named, id) {
			t.Errorf("a run at a twelfth of the load exits %d naming %v, want 1 naming %s", code, named, id)
		}
	}
	stale := tenfoldLoad()
	older := winStart.Add(-25 * time.Hour)
	stale.Copy = &copyFacts{Multiple: 10, SourceKind: "dump", SnapshotTime: &older}
	if m := measureByID(t, runJudgeMeasures(stale), measureRunDumpAge); m.State != measureFail || m.Value == nil || *m.Value != 25 {
		t.Errorf("a dump 25 hours old: %+v, want a fail of 25 h", m)
	}
	short := tenfoldLoad()
	sent := *short.Load
	sent.Sent = sent.Offered * 94 / 100
	short.Load = &sent
	if s := measureStateOf(t, runJudgeMeasures(short), measureLoadSentOverOffered); s != measureFail {
		t.Errorf("94%% sent: %s is %s, want a fail", measureLoadSentOverOffered, s)
	}
	reported := twelfth
	reported.Floors = ""
	rs := runJudgeMeasures(reported)
	for _, id := range loadLines {
		if m := measureByID(t, rs, id); m.Gated || !strings.Contains(m.Reason, "-floors tenfold") {
			t.Errorf("without -floors: %s is %+v, want reported and not gated, naming -floors tenfold", id, m)
		}
	}
	if code, named := reportExit(rs); slices.ContainsFunc(named, func(id string) bool { return slices.Contains(loadLines, id) }) {
		t.Errorf("without -floors the run exits %d naming %v, want no load line named", code, named)
	}
}

// GET /api/v1/projects/{key}/artifacts is judged only with its family: a route of 5,000 a day gets
// no gated line of its own, and its p95, p99 and largest answer, which the request lines give, are
// reported on one line of REPORT.md that judges nothing.
func TestTheArtifactsRouteIsReportedAndNotJudgedAlone(t *testing.T) {
	lines := `time=2026-12-01T12:00:00Z level=INFO msg="dispatch: request" method=GET route=/api/v1/projects/{key}/artifacts path=/api/v1/projects/BET/artifacts status=200 elapsed_ms=900 bytes=478261` + "\n" +
		`time=2026-12-01T12:00:01Z level=INFO msg="dispatch: request" method=GET route=/api/v1/projects/{key}/artifacts path=/api/v1/projects/ACME/artifacts status=200 elapsed_ms=90 bytes=1200` + "\n"
	rl := requestLines{byFamily: map[routeFamily][]int64{}}
	if err := rl.read(strings.NewReader(lines)); err != nil {
		t.Fatal(err)
	}
	if rl.artifactsLargest == nil || *rl.artifactsLargest != 478261 {
		t.Fatalf("the largest answer of the artifacts listing is %v, want 478,261 bytes", rl.artifactsLargest)
	}
	delta := map[string]float64{}
	httpObs(delta, artifactsRouteMethod, artifactsRoutePattern, "2xx", slices.Repeat([]float64{3}, 100)...)
	in := judgeInput{Window: windowSeries{Delta: delta}, RouteDaily: map[string]int64{artifactsRouteMethod + " " + artifactsRoutePattern: 5000},
		ArtifactsLargestBytes: rl.artifactsLargest}
	ms := runJudgeMeasures(in)
	base := "route." + artifactsRouteMethod + " " + artifactsRoutePattern
	for _, id := range []string{base + ".p95", base + ".p99", base + ".largest_answer_bytes"} {
		if m := measureByID(t, ms, id); m.Gated || m.Value == nil {
			t.Errorf("%s is %+v, want a value reported and not gated", id, m)
		}
	}
	if code, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, base) }) {
		t.Errorf("3 s answers of the artifacts listing exit %d naming %v, want no line of the route judged alone", code, named)
	}
	md := renderReportMarkdown(report{Measures: ms})
	if !strings.Contains(md, artifactsRouteMethod+" "+artifactsRoutePattern+", judged only with its family: p95 ") || !strings.Contains(md, "largest answer bytes 478261 bytes") {
		t.Errorf("REPORT.md holds no line of the artifacts listing's p95, p99 and largest answer:\n%s", md)
	}
}
