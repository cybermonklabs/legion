package main

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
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

// TestJudgePrioritiesForms judges only offered forms, each from its own series and at its limits.
func TestJudgePrioritiesForms(t *testing.T) {
	const (
		v1Summary = "GET /api/v1/priorities?summary=true"
		v1Full    = "GET /api/v1/priorities"
		v2Summary = "GET /api/v2/priorities?limit=0"
		v2Full    = "GET /api/v2/priorities?limit=200&include=fault_issues"
	)
	forms := [][2]string{{"v1", "summary"}, {"v1", "full"}, {"v2", "summary"}, {"v2", "full"}}
	for _, row := range []struct {
		name, entry, api, form             string
		fast, withinSecond, slow, failures int
		p95, p99, errorRate                measureState
		notOffered                         bool
		windowReason                       string
	}{
		{name: "v1-summary-at-limits", entry: v1Summary, api: "v1", form: "summary",
			fast: 95, withinSecond: 4, slow: 1, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "v1-summary-over-limits", entry: v1Summary, api: "v1", form: "summary",
			fast: 94, withinSecond: 4, slow: 2, p95: measureFail, p99: measureFail, errorRate: measurePass},
		{name: "one-5xx-in-1000", entry: v1Summary, api: "v1", form: "summary",
			fast: 1000, failures: 1, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "two-5xx-in-1000", entry: v1Summary, api: "v1", form: "summary",
			fast: 1000, failures: 2, p95: measurePass, p99: measurePass, errorRate: measureFail},
		{name: "v1-full", entry: v1Full, api: "v1", form: "full",
			fast: 4, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "v2-full", entry: v2Full, api: "v2", form: "full",
			fast: 5, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "v2-summary", entry: v2Summary, api: "v2", form: "summary",
			fast: 6, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "v2-zero-limit-with-fault-issues", entry: "GET /api/v2/priorities?limit=0&include=fault%5Fissues", api: "v2", form: "full",
			fast: 6, p95: measurePass, p99: measurePass, errorRate: measurePass},
		{name: "not-offered", entry: v2Summary, api: "v2", form: "summary", fast: 10, notOffered: true},
		{name: "offered-without-observations", entry: v2Summary, api: "v2", form: "summary",
			p95: measureUnmeasured, p99: measureUnmeasured, errorRate: measureUnmeasured},
		{name: "unmeasured-window", entry: v2Summary, api: "v2", form: "summary", fast: 10,
			p95: measureUnmeasured, p99: measureUnmeasured, errorRate: measureUnmeasured, windowReason: "a scrape was lost"},
	} {
		t.Run(row.name, func(t *testing.T) {
			delta := map[string]float64{}
			observe := func(api, form, code string, n int, latency float64) {
				histObs(delta, accesslog.PrioritiesRequestDurationMetric,
					map[string]string{"api": api, "form": form, "code": code}, slices.Repeat([]float64{latency}, n)...)
			}
			for _, labels := range forms {
				if labels != [2]string{row.api, row.form} {
					observe(labels[0], labels[1], "5xx", 1, 2)
				}
			}
			observe(row.api, row.form, "2xx", row.fast-row.failures, 0.3)
			observe(row.api, row.form, "5xx", row.failures, 0.3)
			observe(row.api, row.form, "2xx", row.withinSecond, 1)
			observe(row.api, row.form, "2xx", row.slow, 2)

			total := int64(row.fast + row.withinSecond + row.slow)
			entry := replayEntryCounts{Entry: row.entry, Offered: max(total, 1)}
			if row.notOffered {
				entry.Offered = 0
			}
			ms := runJudgeMeasures(judgeInput{
				Window:  windowSeries{Delta: delta, Unmeasured: row.windowReason != "", Reason: row.windowReason},
				Entries: []replayEntryCounts{entry},
			})
			for _, stat := range []struct {
				name, unit string
				limit      float64
				state      measureState
				count      int
			}{
				{"p95", unitSeconds, 0.3, row.p95, row.fast},
				{"p99", unitSeconds, 1, row.p99, row.fast + row.withinSecond},
				{"5xx_rate", unitRatio, 0.001, row.errorRate, row.failures},
			} {
				for _, labels := range forms {
					id := "priorities." + labels[0] + "." + labels[1] + "." + stat.name
					if row.notOffered || labels != [2]string{row.api, row.form} {
						if hasMeasure(ms, id) {
							t.Errorf("unoffered form has measure %s", id)
						}
						continue
					}
					m := measureByID(t, ms, id)
					if !m.Gated || m.Unit != stat.unit || m.Limit == nil || *m.Limit != stat.limit || m.State != stat.state {
						t.Errorf("%s = %+v, want gated %s with limit %g %s", id, m, stat.state, stat.limit, stat.unit)
					}
					if stat.state == measureUnmeasured {
						reason := row.windowReason
						if reason == "" {
							reason = "no request in the window"
						}
						if m.Reason != reason || m.Value != nil {
							t.Errorf("%s = %+v, want no value and reason %q", id, m, reason)
						}
					} else if want := (measureBasis{AtOrBelow: int64(stat.count), Total: total}); m.Basis == nil || *m.Basis != want {
						t.Errorf("%s basis = %+v, want %+v", id, m.Basis, want)
					}
				}
			}
		})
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
