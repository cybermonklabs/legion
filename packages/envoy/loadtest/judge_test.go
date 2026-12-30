package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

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

// Two processes, each pre-existing at the window's start, sum per bucket: the window's delta is the
// sum over the two of each process's last scrape minus its first.
func TestTwoUnequalProcessesSumPerBucket(t *testing.T) {
	t.Parallel()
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
		{Address: "10.0.0.1:8080", Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: aFirst}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: aLast}}},
		{Address: "10.0.0.2:8080", Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: bFirst}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: bLast}}},
	}
	got := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), procs, judgeScrapeInterval)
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
	t.Parallel()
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
	t.Parallel()
	first := map[string]float64{}
	httpObs(first, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 10)...)
	last := map[string]float64{}
	httpObs(last, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 30)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080",
		Scrapes: []processScrape{
			{At: winStart, CompletedAt: winStart, Series: first},
			{At: winStart.Add(3 * judgeScrapeInterval), CompletedAt: winStart.Add(3 * judgeScrapeInterval), Series: last},
		},
	}}
	got := sampleWindow(winStart, winStart.Add(3*judgeScrapeInterval), procs, judgeScrapeInterval)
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
	t.Parallel()
	outFirst := map[string]float64{}
	httpObs(outFirst, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	outFinal := map[string]float64{}
	httpObs(outFinal, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 150)...)
	inLast := map[string]float64{}
	httpObs(inLast, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 40)...)

	procs := []dispatchProcess{
		{Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: outFinal, Complete: true},
			Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: outFirst}}},
		{Address: "10.0.0.2:8080", StartTime: winStart.Add(2 * judgeScrapeInterval),
			Scrapes: []processScrape{{At: winStart.Add(3 * judgeScrapeInterval), CompletedAt: winStart.Add(3 * judgeScrapeInterval), Series: inLast}}},
	}
	got := sampleWindow(winStart, winStart.Add(3*judgeScrapeInterval), procs, judgeScrapeInterval)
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
	t.Parallel()
	outFirst := map[string]float64{}
	httpObs(outFirst, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true,
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: outFirst}},
	}}
	got := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), procs, judgeScrapeInterval)
	if !got.Unmeasured {
		t.Fatal("an outgoing process with no final line must be unmeasured")
	}
}

// A process up before the window with a complete final metrics log but no good scrape must mark the
// window unmeasured, not panic indexing good[0].
func TestAPreexistingProcessWithNoScrapeIsUnmeasured(t *testing.T) {
	t.Parallel()
	outFinal := map[string]float64{}
	httpObs(outFinal, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 50)...)
	procs := []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: outFinal, Complete: true},
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart}},
	}}
	got := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), procs, judgeScrapeInterval)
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
	t.Parallel()
	socket := map[string]string{"path": string(events.DeliveredSocket)}
	first := map[string]float64{}
	afterDrain := map[string]float64{}
	histObs(afterDrain, liveDeliveryMetric, socket, slices.Repeat([]float64{0.1}, 1000)...)
	histObs(afterDrain, liveDeliveryMetric, socket, slices.Repeat([]float64{unstampedSecondsTest}, 60)...)
	atEnd := map[string]float64{}
	histObs(atEnd, liveDeliveryMetric, socket, slices.Repeat([]float64{0.1}, 1000)...)

	drained := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), []dispatchProcess{{
		Address: "10.0.0.1:8080", Unstamped: 60,
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: afterDrain}},
	}}, judgeScrapeInterval)
	noDrain := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), []dispatchProcess{{
		Address: "10.0.0.1:8080",
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: atEnd}},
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

var unstampedSecondsTest = math.Nextafter(60, math.Inf(1))

// Every percentile limit the judge holds a request to is a bound of metrics.LimitBuckets, so a
// verdict counts the observations at or below it exactly.
func TestEveryLimitIsABucketBound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	readClass := routeClass{Family: familyIssueRead, Kind: kindRead}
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
	t.Parallel()
	delta := map[string]float64{}
	for _, route := range []struct{ method, route string }{
		{"GET", "/api/v1/issues/{key}"},
		{"GET", "/api/v1/issues/{key}/comments"},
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
	t.Parallel()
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

// The judge exits 1 naming each failed gated measure, and 2 naming each unmeasured when none fails.
func TestJudgeExitsOneNamingEachFailAndTwoWhenUnmeasured(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	leaks := 1.0
	limit := 0.0
	probe := measure{ID: "probe.events.leaks", Value: &leaks, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureFail}
	measures := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Probe: []measure{probe}})
	code, named := reportExit(measures)
	if code != exitFailed || !slices.Contains(named, "probe.events.leaks") {
		t.Errorf("a run with one leak exits %d naming %v, want 1 naming probe.events.leaks", code, named)
	}
}

// The judge reports the R3 diagnostics beside its gated verdicts, each ungated: the count, p50 and
// 5xx count of a family and of a qualifying route, the pool-acquire p99 by pool, the outbox's
// oldest-unsent maximum, the lock waits, the disk operations, the window's top statements, and the
// replay's offered/sent/answered/dropped/5xx per entry.
func TestJudgeReportsTheR3DiagnosticsUngated(t *testing.T) {
	t.Parallel()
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
		Entries:               []replayEntryCounts{{Entry: "issue-read", Offered: 100, Sent: 98, Answered: 97, Dropped: 2, FiveXX: 1}},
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
		{"replay.issue-read.5xx", 1},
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

// The family and all-families error lines count, beside the server's 5xx, the replay's
// client-side failures: its sends that got no answer and its answered 5xx, those beyond the
// server's 5xx on each route. With no 5xx in the server's series, 2 of 1,000 sends unanswered fail
// both lines and 1,000 answered pass both; a 5xx the server logged counts once, whether the replay
// saw it or got no answer; with no replay entry on the routes, the server's 5xx alone count, as
// the reason says.
func TestTheErrorSharesCountTheReplaysClientSideFailures(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/issues/{key}"
	const familyLine = "family.issue-read.read.5xx_rate"
	window := func(fives int) windowSeries {
		delta := map[string]float64{}
		httpObs(delta, "GET", route, "2xx", slices.Repeat([]float64{0.1}, 1000-fives)...)
		httpObs(delta, "GET", route, "5xx", slices.Repeat([]float64{0.1}, fives)...)
		return windowSeries{Delta: delta}
	}
	sent := func(answered, fives int64) []replayEntryCounts {
		return []replayEntryCounts{{Entry: "GET " + route, Method: "GET", Route: route, Offered: 1000, Sent: 1000, Answered: answered, FiveXX: fives}}
	}
	for _, c := range []struct {
		name        string
		serverFives int
		entries     []replayEntryCounts
		family, all measureState
		basis       measureBasis
		reason      string
	}{
		{"2 of 1,000 sends unanswered", 0, sent(998, 0), measureFail, measureFail, measureBasis{AtOrBelow: 2, Total: 1002},
			"server 5xx: 0 of 1000 requests; replay: 2 of 1000 sent unanswered, 0 answered 5xx; client-side failures counted: 2"},
		{"1,000 sends answered", 0, sent(1000, 0), measurePass, measurePass, measureBasis{AtOrBelow: 0, Total: 1000},
			"server 5xx: 0 of 1000 requests; replay: 0 of 1000 sent unanswered, 0 answered 5xx; client-side failures counted: 0"},
		{"2 answered 5xx the server never logged", 0, sent(1000, 2), measureFail, measureFail, measureBasis{AtOrBelow: 2, Total: 1002},
			"replay: 0 of 1000 sent unanswered, 2 answered 5xx; client-side failures counted: 2"},
		{"a 5xx the server logged and the replay saw", 1, sent(1000, 1), measurePass, measureFail, measureBasis{AtOrBelow: 1, Total: 1000},
			"server 5xx: 1 of 1000 requests; replay: 0 of 1000 sent unanswered, 1 answered 5xx; client-side failures counted: 0"},
		{"a 5xx the server logged to a send the replay got no answer to", 1, sent(999, 0), measurePass, measureFail, measureBasis{AtOrBelow: 1, Total: 1000},
			"replay: 1 of 1000 sent unanswered, 0 answered 5xx; client-side failures counted: 0"},
		{"no replay entry on the routes", 0, nil, measurePass, measurePass, measureBasis{AtOrBelow: 0, Total: 1000},
			"no mix replay entry sent these routes: the server's 5xx alone are counted"},
	} {
		ms := runJudgeMeasures(judgeInput{Window: window(c.serverFives), Families: []routeClass{{familyIssueRead, kindRead}}, Entries: c.entries})
		for _, line := range []struct {
			id   string
			want measureState
		}{{familyLine, c.family}, {measureErrorsAll5xx, c.all}} {
			m := measureByID(t, ms, line.id)
			if m.State != line.want || !m.Gated || !strings.Contains(m.Reason, c.reason) {
				t.Errorf("%s: %s is %s (gated %t, reason %q), want a gated %s saying %q", c.name, line.id, m.State, m.Gated, m.Reason, line.want, c.reason)
			}
			if m.Basis == nil || *m.Basis != c.basis {
				t.Errorf("%s: %s counts %+v, want %+v", c.name, line.id, m.Basis, c.basis)
			}
		}
	}
}

// The answers 503 RUM_DISABLED of the RUM route fail no line, since the load test's server has no
// RUM settings, and a line of the report names their number. Another 5xx of that route, a send of it
// that got no answer and a 5xx of another route count as they do without them.
func TestTheAnswersOfAServerWithoutRUMSettingsFailNoLine(t *testing.T) {
	t.Parallel()
	const rum, read = "/api/v2/rum/forward", "/api/v1/issues/{key}"
	class := classifyRoute("POST", rum)
	for _, c := range []struct {
		name               string
		rumFives           int
		readFives          int
		answered, disabled int64
		fives              int64
		family, route, all measureState
	}{
		{"every answer of the route", 1000, 0, 1000, 1000, 0, measurePass, measurePass, measurePass},
		{"2 other 5xx of the route", 1000, 0, 1000, 998, 2, measureFail, measureFail, measureFail},
		{"2 sends of the route unanswered", 998, 0, 998, 998, 0, measureFail, measurePass, measureFail},
		{"2 answers of another route", 1000, 2, 1000, 1000, 0, measurePass, measurePass, measureFail},
	} {
		delta := map[string]float64{}
		httpObs(delta, "POST", rum, "5xx", slices.Repeat([]float64{0.01}, c.rumFives)...)
		httpObs(delta, "GET", read, "2xx", slices.Repeat([]float64{0.1}, 1000-c.readFives)...)
		httpObs(delta, "GET", read, "5xx", slices.Repeat([]float64{0.1}, c.readFives)...)
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, Families: []routeClass{class}, RouteDaily: map[string]int64{"POST " + rum: 5000},
			Entries: []replayEntryCounts{{Entry: "POST " + rum, Method: "POST", Route: rum, Offered: 1000, Sent: 1000, Answered: c.answered, FiveXX: c.fives, RUMDisabled: c.disabled}}})
		for id, want := range map[string]measureState{
			fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, "5xx_rate"): c.family,
			fmt.Sprintf(measureRouteIDFormat, "POST", rum, "5xx_rate"):               c.route,
			measureErrorsAll5xx: c.all,
		} {
			if m := measureByID(t, ms, id); m.State != want || !m.Gated || !strings.Contains(m.Reason, "RUM_DISABLED") {
				t.Errorf("%s: %s is %+v, want a gated %s that names RUM_DISABLED", c.name, id, m, want)
			}
		}
		if m := measureByID(t, ms, "replay.POST "+rum+".rum_disabled"); m.Gated || m.Value == nil || *m.Value != float64(c.disabled) || !strings.Contains(m.Reason, "no RUM settings") {
			t.Errorf("%s: the report's line of these answers is %+v, want %d, with the reason and not gated", c.name, m, c.disabled)
		}
	}
}

// REPORT.md writes a reported line's state with "(reported)", so its lines whose state is "fail"
// are the gated lines that failed, the ones the judge's exit names: here the issue-read family's
// error line and the all-families line, which the replay's unanswered sends fail, and the pod
// restarts, beside unmeasured CPU lines and load lines that fail reported without -floors.
func TestTheReportsFailedLinesAreTheOnesTheExitNames(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	load := *in.Load
	load.Offered, load.Sent, load.RateMultiple = load.Offered/12, load.Sent/12, 1
	in.Load, in.Floors = &load, ""
	httpObs(in.Window.Delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 1000)...)
	in.Families = []routeClass{{familyIssueRead, kindRead}}
	in.Entries = []replayEntryCounts{{Entry: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}", Offered: 1000, Sent: 1000, Answered: 998}}
	in.Restarts = &podRestarts{Restarts: 1}
	ms := runJudgeMeasures(in)
	code, named := reportExit(ms)
	if code != exitFailed {
		t.Fatalf("the run exits %d naming %v, want 1", code, named)
	}
	var failed, reportedFails, unmeasured []string
	inTable := false
	for line := range strings.Lines(renderReportMarkdown(judgeReport(in, reportRun{}, ms))) {
		if strings.HasPrefix(line, "| measure | state |") {
			inTable = true
			continue
		}
		if !inTable || strings.HasPrefix(line, "| --- |") {
			continue
		}
		if !strings.HasPrefix(line, "| ") {
			break
		}
		cells := strings.SplitN(strings.TrimPrefix(line, "| "), " | ", 3)
		switch cells[1] {
		case string(measureFail):
			failed = append(failed, cells[0])
		case string(measureFail) + " (reported)":
			reportedFails = append(reportedFails, cells[0])
		case string(measureUnmeasured):
			unmeasured = append(unmeasured, cells[0])
		}
	}
	if !slices.Equal(failed, named) {
		t.Errorf("REPORT.md's failed lines are %v, want the %v the exit names", failed, named)
	}
	for _, id := range []string{"family.issue-read.read.5xx_rate", measureErrorsAll5xx, measurePodsRestarts} {
		if !slices.Contains(named, id) {
			t.Errorf("the exit names %v, want %s among them", named, id)
		}
	}
	if !slices.Contains(reportedFails, measureLoadRateMultiple) || !slices.Contains(unmeasured, measureDBCPUP95) {
		t.Errorf("REPORT.md's reported fails are %v and its unmeasured lines %v, want %s and %s among them", reportedFails, unmeasured, measureLoadRateMultiple, measureDBCPUP95)
	}
}

// series.agreement gives the series' p95 beside the exact p95 of the copy's own request lines of
// the window for the family, read from the Dispatch pods' request lines (slog text).
func TestSeriesAgreementReadsTheCopysRequestLines(t *testing.T) {
	t.Parallel()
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

const (
	resultsV1 = "/api/v1/issues/{key}/results"
	resultsV2 = "/api/v2/issues/{key}/checks"
)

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

func moveObs(delta map[string]float64, method, route, code string, from float64, toCode string, to float64) {
	gone := map[string]float64{}
	httpObs(gone, method, route, code, from)
	for k, v := range gone {
		delta[k] -= v
	}
	httpObs(delta, method, route, toCode, to)
}

func TestTheResultsFamilyMeasuresJudgeTheirLimits(t *testing.T) {
	t.Parallel()
	at := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: resultsWindow()}, ResultsMix: true})
	atCode, atNamed := reportExit(at)
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		m := measureByID(t, at, id)
		if m.State != measurePass || m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a reported pass", id, m.State, m.Gated)
		}
		if slices.Contains(atNamed, id) {
			t.Errorf("%s at its limit appears in exit %d naming %v", id, atCode, atNamed)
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
		_, named := reportExit(ms)
		for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
			want := measurePass
			if id == c.over {
				want = measureFail
			}
			if s := measureStateOf(t, ms, id); s != want {
				t.Errorf("one observation over %s's limit: %s is %s, want %s", c.over, id, s, want)
			}
			if slices.Contains(named, id) {
				t.Errorf("one observation over %s's limit: the exit names %v, among them the reported %s", c.over, named, id)
			}
		}
	}
}

// Under 1,000 results reads in the window one 5xx answer already passes 1 in 1,000, so each of
// the three is unmeasured, naming the count; 1,000 reads are judged.
func TestTheResultsFamilyUnderOneThousandRequestsIsUnmeasured(t *testing.T) {
	t.Parallel()
	delta := map[string]float64{}
	httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 600)...)
	httpObs(delta, "GET", resultsV2, "2xx", slices.Repeat([]float64{0.1}, 399)...)
	under := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		m := measureByID(t, under, id)
		if m.State != measureUnmeasured || m.Gated || !strings.Contains(m.Reason, "999") {
			t.Errorf("999 reads: %s is %s (gated %t, reason %q), want reported unmeasured naming 999", id, m.State, m.Gated, m.Reason)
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
// whose mix holds a results route and that served none has the three measures reported and
// unmeasured, and its exit names none of them; a run whose mix holds neither route has none of
// them, whatever it served.
func TestTheResultsFamilyFollowsTheRunsMix(t *testing.T) {
	t.Parallel()
	none := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, ResultsMix: true})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		if m := measureByID(t, none, id); m.State != measureUnmeasured || m.Gated {
			t.Errorf("a mix with the results routes and no request served: %s is %s (gated %t), want reported unmeasured", id, m.State, m.Gated)
		}
	}
	if code, named := reportExit(none); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, "results.") }) {
		t.Errorf("a run that meant to drive the results routes and served none exits %d naming %v, a reported results line among them", code, named)
	}
	notInMix := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: resultsWindow()}})
	for _, id := range []string{"results.p95", "results.p99", "results.5xx_rate"} {
		if hasMeasure(notInMix, id) {
			t.Errorf("a mix that holds neither results route has a %s line", id)
		}
	}
}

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
	t.Parallel()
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
	if m.State != measurePass || m.Gated || m.Value == nil || *m.Value != 0 || m.Limit == nil || *m.Limit != 0 {
		t.Errorf("a counter with no results series over 1,000 reads: %+v, want a reported pass of 0 at the limit 0", m)
	}
	zeroResults := reads()
	githubRequests(zeroResults, "api", 400)
	githubRequests(zeroResults, "results", 0)
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: zeroResults}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measurePass || m.Gated || m.Value == nil || *m.Value != 0 || m.Limit == nil || *m.Limit != 0 {
		t.Errorf("a results series with no request in the window over 1,000 reads: %+v, want a reported pass of 0 at the limit 0", m)
	}
	three := reads()
	githubRequests(three, "api", 400)
	githubRequests(three, "results", 3000)
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: three}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measureFail || m.Value == nil || *m.Value != 3 {
		t.Errorf("3,000 requests over 1,000 reads: %+v, want a fail of 3", m)
	}
	m = measureByID(t, runJudgeMeasures(judgeInput{Window: windowSeries{Delta: reads()}, GitHubFake: named}), "results.github_requests_per_read")
	if m.State != measureUnmeasured || m.Gated || m.Reason != "the server serves no GitHub call counter" || m.Value != nil {
		t.Errorf("a window with no call counter: %+v, want reported unmeasured with the reason \"the server serves no GitHub call counter\"", m)
	}
	if hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: three}}), "results.github_requests_per_read") {
		t.Error("a run that names no GitHub fake holds a per-read line")
	}
}

func budgetCounts(core1, graphql1, core2, graphql2, appJWT, unhandled int) *githubfake.Counts {
	counts := &githubfake.Counts{
		Started:       winStart.Add(-time.Hour),
		Requests:      map[string]map[string]int{"POST /app/installations/{installation}/access_tokens": {"app_jwt": appJWT}},
		Unhandled:     unhandled,
		Installations: map[string]githubfake.InstallationCounts{},
	}
	return withInstallation(withInstallation(counts, "inst-1", core1, graphql1), "inst-2", core2, graphql2)
}

func withInstallation(counts *githubfake.Counts, label string, core, graphql int) *githubfake.Counts {
	counts.Installations[label] = githubfake.InstallationCounts{
		Core:    githubfake.Budget{Limit: 15000, Charged: core},
		GraphQL: githubfake.Budget{Limit: 12500, Charged: graphql},
	}
	return counts
}

func TestTheGitHubBudgetMeasuresJudgeHalfOfEachLimitAndEightyInTheBusiestHour(t *testing.T) {
	t.Parallel()
	hour := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Measured: hour, GitHubFake: &githubFakeWindow{
		From: withInstallation(withInstallation(withInstallation(withInstallation(withInstallation(budgetCounts(1000, 100, 0, 0, 10, 0),
			"inst-3", 0, 0), "inst-4", 0, 0), "inst-5", 0, 0), "inst-6", 0, 0), "inst-7", 0, 0),
		To: withInstallation(withInstallation(withInstallation(withInstallation(withInstallation(budgetCounts(1000+7500, 100+6251, 12001, 6250, 70, 0),
			"inst-3", 5999, 10001), "inst-4", 12000, 4999), "inst-5", 6000, 10000), "inst-6", 6001, 5001), "inst-7", 7501, 5000),
	}}
	in.GitHubFake.From = withSyntheticGraphQLPricing(t, in.GitHubFake.From, `{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.query":11},"unpriced":{}}`)
	in.GitHubFake.To = withSyntheticGraphQLPricing(t, in.GitHubFake.To, `{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.query":12},"unpriced":{}}`)
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		id    string
		value float64
		state measureState
	}{
		{"github.inst-1.core.calls_per_hour", 7500, measurePass},
		{"github.inst-1.core.busiest_hour", 7500, measurePass},
		{"github.inst-1.core.f349", 7500, measureFail},
		{"github.inst-1.graphql.calls_per_hour", 6251, measureFail},
		{"github.inst-1.graphql.busiest_hour", 6251, measurePass},
		{"github.inst-1.graphql.f349", 6251, measureFail},
		{"github.inst-2.core.calls_per_hour", 12001, measureFail},
		{"github.inst-2.core.busiest_hour", 12001, measureFail},
		{"github.inst-2.core.f349", 12001, measureFail},
		{"github.inst-2.graphql.calls_per_hour", 6250, measurePass},
		{"github.inst-2.graphql.busiest_hour", 6250, measurePass},
		{"github.inst-2.graphql.f349", 6250, measureFail},
		{"github.inst-3.core.calls_per_hour", 5999, measurePass},
		{"github.inst-3.core.busiest_hour", 5999, measurePass},
		{"github.inst-3.core.f349", 5999, measurePass},
		{"github.inst-3.graphql.calls_per_hour", 10001, measureFail},
		{"github.inst-3.graphql.busiest_hour", 10001, measureFail},
		{"github.inst-3.graphql.f349", 10001, measureFail},
		{"github.inst-4.core.calls_per_hour", 12000, measureFail},
		{"github.inst-4.core.busiest_hour", 12000, measurePass},
		{"github.inst-4.core.f349", 12000, measureFail},
		{"github.inst-4.graphql.calls_per_hour", 4999, measurePass},
		{"github.inst-4.graphql.busiest_hour", 4999, measurePass},
		{"github.inst-4.graphql.f349", 4999, measurePass},
		{"github.inst-5.core.calls_per_hour", 6000, measurePass},
		{"github.inst-5.core.busiest_hour", 6000, measurePass},
		{"github.inst-5.core.f349", 6000, measurePass},
		{"github.inst-5.graphql.calls_per_hour", 10000, measureFail},
		{"github.inst-5.graphql.busiest_hour", 10000, measurePass},
		{"github.inst-5.graphql.f349", 10000, measureFail},
		{"github.inst-6.core.calls_per_hour", 6001, measurePass},
		{"github.inst-6.core.busiest_hour", 6001, measurePass},
		{"github.inst-6.core.f349", 6001, measureFail},
		{"github.inst-6.graphql.calls_per_hour", 5001, measurePass},
		{"github.inst-6.graphql.busiest_hour", 5001, measurePass},
		{"github.inst-6.graphql.f349", 5001, measureFail},
		{"github.inst-7.core.calls_per_hour", 7501, measureFail},
		{"github.inst-7.core.busiest_hour", 7501, measurePass},
		{"github.inst-7.core.f349", 7501, measureFail},
		{"github.inst-7.graphql.calls_per_hour", 5000, measurePass},
		{"github.inst-7.graphql.busiest_hour", 5000, measurePass},
		{"github.inst-7.graphql.f349", 5000, measurePass},
		{"github.fake.unhandled", 0, measurePass},
	} {
		m := measureByID(t, ms, c.id)
		if m.Value == nil || *m.Value != c.value || m.State != c.state || m.Gated {
			t.Errorf("%s = %s %s against the limit %s (gated %t), want %g %s, reported", c.id, fmtFloatPtr(m.Value), m.State, fmtFloatPtr(m.Limit), m.Gated, c.value, c.state)
		}
	}
	if _, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return strings.HasPrefix(id, "github.") }) {
		t.Errorf("the exit names %v, a reported GitHub line among them", named)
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

	for _, c := range []struct {
		span                                time.Duration
		atCore, atGraphQL                   int
		overCore, overGraphQL               int
		overCorePerHour, overGraphQLPerHour float64
	}{
		{30 * time.Minute, 6000, 5000, 6001, 5001, 12002, 10002},
		{time.Hour, 12000, 10000, 12001, 10001, 12001, 10001},
	} {
		t.Run(c.span.String(), func(t *testing.T) {
			window := in
			window.Measured = reportWindow{From: winStart, To: winStart.Add(c.span)}
			window.GitHubFake = &githubFakeWindow{
				From: withSyntheticGraphQLPricing(t, budgetCounts(0, 0, 0, 0, 0, 0), `{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.query":11},"unpriced":{}}`),
				To:   withSyntheticGraphQLPricing(t, budgetCounts(c.atCore, c.atGraphQL, c.overCore, c.overGraphQL, 0, 0), `{"table_sha256":"`+syntheticPricingHash+`","priced":{"synthetic.query":12},"unpriced":{}}`),
			}
			ms := runJudgeMeasures(window)
			_, named := reportExit(ms)
			for _, line := range []struct {
				id           string
				value, limit float64
				state        measureState
			}{
				{"github.inst-1.core.busiest_hour", 12000, 12000, measurePass},
				{"github.inst-1.graphql.busiest_hour", 10000, 10000, measurePass},
				{"github.inst-2.core.busiest_hour", c.overCorePerHour, 12000, measureFail},
				{"github.inst-2.graphql.busiest_hour", c.overGraphQLPerHour, 10000, measureFail},
			} {
				m := measureByID(t, ms, line.id)
				if m.Value == nil || *m.Value != line.value || m.Limit == nil || *m.Limit != line.limit || m.State != line.state || m.Gated {
					t.Errorf("%s = %+v, want %g against %g, %s, reported", line.id, m, line.value, line.limit, line.state)
				}
				if c.span != time.Hour && m.Reason == "" {
					t.Errorf("%s of a %s window has no reason", line.id, c.span)
				}
				if slices.Contains(named, line.id) {
					t.Errorf("the exit names %v, among them the reported %s", named, line.id)
				}
			}
		})
	}

	unread := in
	unread.GitHubFake = &githubFakeWindow{Error: "GET http://github-fake:9022/_githubfake/counts: connection refused"}
	if m := measureByID(t, runJudgeMeasures(unread), "github.fake.unhandled"); m.State != measureUnmeasured || m.Gated || m.Reason == "" {
		t.Errorf("counts the run could not read: %+v, want reported unmeasured with the reason", m)
	}
}

const syntheticPricingHash = "1111111111111111111111111111111111111111111111111111111111111111"

func withSyntheticGraphQLPricing(t *testing.T, counts *githubfake.Counts, raw string) *githubfake.Counts {
	t.Helper()
	if raw == "" {
		return counts
	}
	b, err := json.Marshal(struct {
		*githubfake.Counts
		Pricing json.RawMessage `json:"graphql_pricing"`
	}{counts, json.RawMessage(raw)})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, counts); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestGraphQLBudgetRequiresWindowPricing(t *testing.T) {
	t.Parallel()
	const priced = `{"table_sha256":"` + syntheticPricingHash + `","priced":{"synthetic.query":11},"unpriced":{}}`
	const first = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const last = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	const old = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		name            string
		from, to        string
		backwardsBudget bool
		want            []string
	}{
		{name: "old snapshots", want: []string{"pricing metadata", "start", "end"}},
		{name: "missing start metadata", to: priced, want: []string{"pricing metadata", "start"}},
		{name: "missing end metadata", from: priced, want: []string{"pricing metadata", "end"}},
		{name: "no table", from: `{"table_sha256":""}`, to: `{"table_sha256":""}`, want: []string{"table hash", "start", "end"}},
		{name: "missing start hash", from: `{"table_sha256":""}`, to: priced, want: []string{"table hash", "start"}},
		{name: "missing end hash", from: priced, to: `{"table_sha256":""}`, want: []string{"table hash", "end"}},
		{name: "changed table", from: priced, to: `{"table_sha256":"2222222222222222222222222222222222222222222222222222222222222222"}`, want: []string{"table hash", "changed", syntheticPricingHash, strings.Repeat("2", 64)}},
		{name: "unpriced in window",
			from: `{"table_sha256":"` + syntheticPricingHash + `","unpriced":{"` + last + `":3,"` + first + `":7,"` + old + `":9}}`,
			to:   `{"table_sha256":"` + syntheticPricingHash + `","unpriced":{"` + last + `":4,"` + first + `":9,"` + old + `":9}}`,
			want: []string{"unpriced", first + ": 2", last + ": 1"}},
		{name: "priced count decreased", from: priced,
			to:   `{"table_sha256":"` + syntheticPricingHash + `","priced":{"synthetic.query":10}}`,
			want: []string{"priced", "decreased", "synthetic.query"}},
		{name: "priced kind disappeared", from: priced,
			to:   `{"table_sha256":"` + syntheticPricingHash + `","priced":{}}`,
			want: []string{"priced", "decreased", "synthetic.query"}},
		{name: "unpriced fingerprint disappeared",
			from: `{"table_sha256":"` + syntheticPricingHash + `","unpriced":{"` + first + `":2}}`,
			to:   `{"table_sha256":"` + syntheticPricingHash + `","unpriced":{}}`,
			want: []string{"unpriced", "decreased", first}},
		{name: "charged points decreased", from: priced, to: priced, backwardsBudget: true, want: []string{"charged", "decreased", "inst-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &githubFakeWindow{
				From: withSyntheticGraphQLPricing(t, budgetCounts(1000, 100, 0, 0, 10, 0), tc.from),
				To:   withSyntheticGraphQLPricing(t, budgetCounts(8500, 6350, 12001, 10000, 70, 1), tc.to),
			}
			if tc.backwardsBudget {
				installation := fake.To.Installations["inst-1"]
				installation.GraphQL.Charged = 99
				fake.To.Installations["inst-1"] = installation
			}
			for _, span := range []time.Duration{time.Hour, 30 * time.Minute} {
				ms := githubBudgetMeasures(fake, reportWindow{From: winStart, To: winStart.Add(span)})
				for _, installation := range []string{"inst-1", "inst-2"} {
					for _, line := range []struct {
						name  string
						limit float64
					}{{"calls_per_hour", 6250}, {"busiest_hour", 10000}, {"f349", 5000}} {
						m := measureByID(t, ms, "github."+installation+".graphql."+line.name)
						if m.State != measureUnmeasured || m.Value != nil || m.Limit == nil || *m.Limit != line.limit || m.Gated || m.Comparison != compareAtMost || m.Unit != unitCallsPerHour {
							t.Errorf("%s over %s = %+v, want unmeasured with its existing limit, reported", m.ID, span, m)
						}
						for _, want := range tc.want {
							if !strings.Contains(m.Reason, want) {
								t.Errorf("%s reason %q lacks %q", m.ID, m.Reason, want)
							}
						}
						if tc.name == "unpriced in window" && (strings.Index(m.Reason, first) >= strings.Index(m.Reason, last) || strings.Contains(m.Reason, old)) {
							t.Errorf("%s reason %q does not list only window fingerprints in sorted order", m.ID, m.Reason)
						}
					}
				}
				for _, installation := range []string{"inst-1", "inst-2"} {
					charged := 7500
					if installation == "inst-2" {
						charged = 12001
					}
					value := float64(charged) * float64(time.Hour) / float64(span)
					for _, line := range []struct {
						name  string
						limit float64
					}{{"calls_per_hour", 7500}, {"busiest_hour", 12000}, {"f349", 6000}} {
						m := measureByID(t, ms, "github."+installation+".core."+line.name)
						wantState := measurePass
						if value > line.limit {
							wantState = measureFail
						}
						if m.State != wantState || m.Value == nil || *m.Value != value || m.Limit == nil || *m.Limit != line.limit || m.Gated {
							t.Errorf("pricing changed REST line %s: %+v", m.ID, m)
						}
					}
				}
				app := measureByID(t, ms, measureGitHubApp)
				if app.State != measurePass || app.Value == nil || *app.Value != 60*float64(time.Hour)/float64(span) || app.Gated || app.Limit != nil {
					t.Errorf("pricing changed App reporting: %+v", app)
				}
				if m := measureByID(t, ms, measureFakeUnhandled); m.State != measureFail || m.Value == nil || *m.Value != 1 || m.Gated {
					t.Errorf("pricing changed unhandled requests: %+v", m)
				}
			}
		})
	}
}

func TestGraphQLBudgetIgnoresUnpricedRequestsBeforeWindow(t *testing.T) {
	t.Parallel()
	const raw = `{"table_sha256":"` + syntheticPricingHash + `","unpriced":{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":7}}`
	fake := &githubFakeWindow{
		From: withSyntheticGraphQLPricing(t, budgetCounts(0, 100, 0, 200, 0, 0), raw),
		To:   withSyntheticGraphQLPricing(t, budgetCounts(0, 5100, 0, 5200, 0, 0), raw),
	}
	ms := githubBudgetMeasures(fake, reportWindow{From: winStart, To: winStart.Add(time.Hour)})
	for _, installation := range []string{"inst-1", "inst-2"} {
		for _, line := range []string{"calls_per_hour", "busiest_hour", "f349"} {
			m := measureByID(t, ms, "github."+installation+".graphql."+line)
			if m.State != measurePass || m.Value == nil || *m.Value != 5000 {
				t.Errorf("%s = %+v, want a pass at 5,000 points with no unpriced request in the window", m.ID, m)
			}
		}
	}
}

// A process that ends with its final metrics log keeps, beside the series the log holds, every
// other series at its last scrape after the drain, so a log without the server's GitHub call
// counter still counts it in the window.
func TestAProcessWithAFinalLogKeepsTheSeriesItsLogLeavesOut(t *testing.T) {
	t.Parallel()
	first := map[string]float64{}
	httpObs(first, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 100)...)
	githubRequests(first, "results", 2)
	last := map[string]float64{}
	httpObs(last, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 150)...)
	githubRequests(last, "results", 5)
	final := map[string]float64{}
	httpObs(final, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, 160)...)
	got := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: final, Complete: true},
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: last}},
	}}, judgeScrapeInterval)
	key := metricKey(githubRequestsMetric, map[string]string{"installation": "101", "resource": "core", "caller": "results", "status_class": "2xx"})
	if v, ok := got.Delta[key]; !ok || v != 3 {
		t.Errorf("the GitHub counter's delta is %g (held %t), want 3, from the last scrape", v, ok)
	}
	if h := aggregateHistogram(got.Delta, httpDurationMetric, keepRoute("GET", resultsV1)); h.Count != 60 {
		t.Errorf("the request count is %g, want 60, from the final log", h.Count)
	}
	githubRequests(final, "results", 9)
	replaced := sampleWindow(winStart, winStart.Add(judgeScrapeInterval), []dispatchProcess{{
		Address: "10.0.0.1:8080", Ended: true, Final: &finalMetrics{Series: final, Complete: true},
		Scrapes: []processScrape{{At: winStart, CompletedAt: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: last}},
	}}, judgeScrapeInterval)
	if replaced.Delta[key] != 7 {
		t.Errorf("the final GitHub counter's delta is %g, want 7 from its final value instead of its last scrape", replaced.Delta[key])
	}
}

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
// 2 s) and fails one observation over it, reported, so the exit never names it; under 100 writes
// both are unmeasured, naming the count; and a run whose mix holds no deploy write has no deploy
// line. The lock wait is reported beside them, and the copy's open checks stay gated.
func TestTheDeployWriteMeasuresJudgeTheWriteLimits(t *testing.T) {
	t.Parallel()
	at := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: deployWindow()}, DeployMix: true})
	for _, id := range []string{measureDeployP95, measureDeployP99} {
		if m := measureByID(t, at, id); m.State != measurePass || m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a reported pass", id, m.State, m.Gated)
		}
	}
	if m := measureByID(t, at, measureDeployLockWait); m.Gated {
		t.Errorf("%s is %+v, want it reported", m.ID, m)
	}
	if m := measureByID(t, at, measureDeployOpenChecks); !m.Gated {
		t.Errorf("%s is %+v, want it gated", m.ID, m)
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
		if _, named := reportExit(ms); slices.Contains(named, c.over) {
			t.Errorf("one write over %s's limit: the exit names %v, the reported %s among them", c.over, named, c.over)
		}
	}
	few := map[string]float64{}
	httpObs(few, "POST", "/api/v2/deploys", "2xx", slices.Repeat([]float64{0.1}, 99)...)
	under := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: few}, DeployMix: true})
	for _, id := range []string{measureDeployP95, measureDeployP99} {
		if m := measureByID(t, under, id); m.State != measureUnmeasured || m.Gated || !strings.Contains(m.Reason, "99") {
			t.Errorf("99 writes: %s is %s (gated %t, reason %q), want reported unmeasured naming 99", id, m.State, m.Gated, m.Reason)
		}
	}
	for _, id := range []string{measureDeployP95, measureDeployP99, measureDeployOpenChecks, measureDeployLockWait} {
		if hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: deployWindow()}}), id) {
			t.Errorf("a mix that holds no deploy write has a %s line", id)
		}
	}
}

func openChecks(multiple int, source, copied int64) *copyFacts {
	return &copyFacts{Multiple: multiple, SourceOpenChecks: &source, CopyOpenChecks: &copied}
}

// The copy's open issues with a live production or graph result over the source's are held at
// least to the copy's multiple: ten times the source's at multiple 10 passes, one fewer fails the
// run naming deploy.open_checks.ratio, and a copy whose open checks are the source's (a copy at
// multiple 1 that names 10) fails. A copy.json with no open checks, or a source with none, is
// unmeasured. The judge reads the counts from copy.json's multiple_rule in C2's shape.
func TestTheDeployOpenChecksBelowTheMultipleFailTheRun(t *testing.T) {
	t.Parallel()
	in := judgeInput{Window: windowSeries{Delta: deployWindow()}, DeployMix: true,
		DeployLock: &deployLockReading{Samples: 3600, LongestS: 1, IntervalS: 1}}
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

func dirtyAges(delta map[string]float64, seconds ...float64) {
	histObsAt(delta, hubDirtyAgeMetric, nil, dispatchapi.DeliveryViewDirtyAgeBuckets, seconds...)
}

func recomputeTimes(delta map[string]float64, seconds ...float64) {
	histObsAt(delta, hubRecomputeMetric, nil, dispatchapi.DeliveryViewRecomputeBuckets, seconds...)
}

// The hub's measures are reported against their limits and decide no exit: the dirty age's p99
// passes at 3 s and fails above it, a series with a p99 of 4 s and a mean of 0.4 s among them; the
// recompute's p95 and p99 pass at 0.3 s and 1 s and fail one observation above them; each is
// unmeasured under 100 observations, naming the count; hub.merges.unacked fails at 1, and is
// unmeasured for a record of no merge, whose stream was asked to acknowledge nothing; the exit names
// none of them; the GitHub requests of each changed head are reported ungated; hub.views says so
// where the load test gave the copy its delivery settings, which are not production's; and a run
// that published no merge has no hub line.
func TestTheHubMeasuresJudgeTheirLimitsAndAreUnmeasuredUnderOneHundredObservations(t *testing.T) {
	t.Parallel()
	hubLines := []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99, measureHubMergesUnacked}
	exitNamesNone := func(what string, ms []measure) {
		t.Helper()
		if code, named := reportExit(ms); slices.ContainsFunc(named, func(id string) bool { return slices.Contains(hubLines, id) }) {
			t.Errorf("%s exits %d naming %v, want no hub line named", what, code, named)
		}
	}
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
	for _, id := range hubLines {
		if m := measureByID(t, at, id); m.State != measurePass || m.Gated {
			t.Errorf("%s at its limit is %s (gated %t), want a reported pass", id, m.State, m.Gated)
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
		exitNamesNone(c.what, ms)
		for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99} {
			want := measurePass
			if id == c.over {
				want = measureFail
			}
			if m := measureByID(t, ms, id); m.State != want || m.Gated {
				t.Errorf("%s: %s is %s (gated %t), want a reported %s", c.what, id, m.State, m.Gated, want)
			}
		}
	}
	under := runJudgeMeasures(window(slices.Repeat([]float64{0.1}, 99), slices.Repeat([]float64{0.01}, 99)))
	for _, id := range []string{measureHubDirtyAgeP99, measureHubRecomputeP95, measureHubRecomputeP99} {
		if m := measureByID(t, under, id); m.State != measureUnmeasured || m.Gated || !strings.Contains(m.Reason, "99") {
			t.Errorf("99 recomputes: %s is %s (gated %t, reason %q), want reported unmeasured naming 99", id, m.State, m.Gated, m.Reason)
		}
	}
	exitNamesNone("99 recomputes", under)

	lost := window(atDirty, atRecompute)
	lost.Merges = &mergesRecord{Merges: 60, Envelopes: 120, Acked: 119, Unacked: 1, Views: 200}
	ms := runJudgeMeasures(lost)
	if m := measureByID(t, ms, measureHubMergesUnacked); m.State != measureFail || m.Gated || m.Value == nil || *m.Value != 1 {
		t.Errorf("one envelope the stream did not acknowledge: %+v, want a reported fail of 1", m)
	}
	exitNamesNone("one unacknowledged envelope", ms)
	none := window(atDirty, atRecompute)
	none.Merges = &mergesRecord{Views: 200}
	if m := measureByID(t, runJudgeMeasures(none), measureHubMergesUnacked); m.State != measureUnmeasured || m.Gated || m.Value != nil {
		t.Errorf("a merges record of no merge: %+v, want a reported unmeasured line with no value", m)
	}

	jobs := "GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs"
	withFake := window(atDirty, atRecompute)
	withFake.GitHubFake = &githubFakeWindow{
		From: &githubfake.Counts{Started: winStart.Add(-time.Hour), Requests: map[string]map[string]int{jobs: {"installation": 10}}},
		To:   &githubfake.Counts{Started: winStart.Add(-time.Hour), Requests: map[string]map[string]int{jobs: {"installation": 40}}},
	}
	if m := measureByID(t, runJudgeMeasures(withFake), measureHubGitHubPerHead); m.Gated || m.Value == nil || *m.Value != 0.5 {
		t.Errorf("30 requests of the fake over 60 merges: %+v, want 0.5 reported and not gated", m)
	}
	if m := measureByID(t, at, measureHubViews); m.Gated || m.Value == nil || *m.Value != 200 || strings.Contains(m.Reason, "delivery settings") {
		t.Errorf("hub.views is %+v, want the run's 200 views reported, naming no delivery settings of the copy's own", m)
	}
	given := window(atDirty, atRecompute)
	given.Merges = &mergesRecord{Merges: 60, Envelopes: 120, Acked: 120, Views: 200, ViewsAnswered: 200, SettingsGiven: true}
	if m := measureByID(t, runJudgeMeasures(given), measureHubViews); !strings.Contains(m.Reason, "delivery settings") || !strings.Contains(m.Reason, "not production's") {
		t.Errorf("hub.views of a run on settings the load test gave is %+v, want it to say the copy was given delivery settings that are not production's", m)
	}
	noMerges := window(atDirty, atRecompute)
	noMerges.Merges = nil
	for _, id := range hubLines {
		if hasMeasure(runJudgeMeasures(noMerges), id) {
			t.Errorf("a run that published no merge has a %s line", id)
		}
	}
}

// Every limit the judge holds the hub to is a bound of the server's own histogram, so a verdict
// counts the observations at or below it exactly.
func TestEveryHubLimitIsABoundOfItsSeries(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	for _, name := range []struct{ judged, server string }{
		{githubRequestsMetric, dispatchapi.GitHubRequestsMetric},
		{githubResultsCaller, dispatchapi.ResultsCaller},
	} {
		if name.judged != name.server {
			t.Errorf("the judge reads %q, and the server names it %q", name.judged, name.server)
		}
	}
}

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
	t.Parallel()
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
	t.Parallel()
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

func tenfoldLoad() judgeInput {
	ready := winStart.Add(-24 * time.Hour)
	built := ready.Add(-6 * time.Hour)
	snapshot := built.Add(-24 * time.Hour)
	return withPlan(judgeInput{
		Window: windowSeries{Delta: map[string]float64{}},
		Copy:   &copyFacts{Multiple: 10, SourceKind: "dump", SnapshotTime: &snapshot, BuildStartedAt: &built, ReadyAt: &ready},
		Load: &loadFacts{RunStart: winStart, Offered: 12_000_000, Sent: 11_520_000, WindowSeconds: 3600,
			BusiestHour: 22, SessionsHeld: new(int64(22_890)), SessionsScheduled: 23_000},
		Floors: floorsTenfold,
	})
}

var loadLines = []string{measureCopySnapshotToBuild, measureRunReadyToStart, measureLoadPlan, measureLoadRateMultiple, measureLoadShare, measureLoadPeakHour, busyLine, liveLine, docLine, measureLoadSentOverOffered, measureLoadLiveSessions, measureLoadSessionsScheduled}

// -floors tenfold holds the load lines to the root's ten-times load: a run at it passes each; the
// same run at about a twelfth of the rates and sessions fails the floors; 94% sent fails the sent
// share. Without the floors each line is reported and not gated, a fail among them.
func TestTheTenfoldFloorsGateTheLoadLines(t *testing.T) {
	t.Parallel()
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
	twelfth = withSent(twelfth, busyRoute, 360_000/12)
	code, named := reportExit(runJudgeMeasures(twelfth))
	for _, id := range []string{measureLoadRateMultiple, busyLine, measureLoadLiveSessions} {
		if code != exitFailed || !slices.Contains(named, id) {
			t.Errorf("a run at a twelfth of the load exits %d naming %v, want 1 naming %s", code, named, id)
		}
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

// -floors tenfold holds the copy's build to 24 hours after its source's snapshot and the run's
// start to 24 hours after its copy was ready, each read from copy.json in C2's shape: at 24 hours
// each passes, though the run starts 54 hours after the snapshot; a build 25 hours after the
// snapshot fails its line, and so does a run 25 hours after the copy was ready. A copy.json that
// names no build start or no ready time leaves that line gated and unmeasured, and so does a copy
// of a seed, which no dump of production is under, though its times are in the bounds.
func TestTheTenfoldFloorsHoldTheBuildAndTheRunTo24HoursEach(t *testing.T) {
	t.Parallel()
	judgedAs := func(kind, snapshot, built, ready string) []measure {
		t.Helper()
		step := t.TempDir()
		record := fmt.Sprintf(`{"schema": 1, "multiple": 10, "source": {"kind": %q, "snapshot_time": %q%s}%s}`, kind, snapshot, built, ready)
		if err := os.WriteFile(filepath.Join(step, copyRecordFile), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := readStepCopyFacts(step)
		if err != nil {
			t.Fatal(err)
		}
		in := tenfoldLoad()
		in.Copy = facts
		return runJudgeMeasures(in)
	}
	judged := func(snapshot, built, ready string) []measure {
		t.Helper()
		return judgedAs(copySourceDump, snapshot, built, ready)
	}
	at := func(hours int) string { return winStart.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339Nano) }
	builtAt := func(hours int) string { return fmt.Sprintf(`, "build_started_at": %q`, at(hours)) }
	readyAt := func(hours int) string { return fmt.Sprintf(`, "ready_at": %q`, at(hours)) }
	want := func(ms []measure, id string, state measureState, hours float64) {
		t.Helper()
		if m := measureByID(t, ms, id); m.State != state || !m.Gated || m.Value == nil || *m.Value != hours || m.Limit == nil || *m.Limit != 24 {
			t.Errorf("%s is %+v, want a gated %s of %g h at the limit of 24 h", id, m, state, hours)
		}
	}

	inTime := judged(at(-54), builtAt(-30), readyAt(-24))
	want(inTime, measureCopySnapshotToBuild, measurePass, 24)
	want(inTime, measureRunReadyToStart, measurePass, 24)

	lateBuild := judged(at(-55), builtAt(-30), readyAt(-24))
	want(lateBuild, measureCopySnapshotToBuild, measureFail, 25)
	want(lateBuild, measureRunReadyToStart, measurePass, 24)
	if code, named := reportExit(lateBuild); code != exitFailed || !slices.Contains(named, measureCopySnapshotToBuild) {
		t.Errorf("a build 25 hours after the snapshot exits %d naming %v, want 1 naming %s", code, named, measureCopySnapshotToBuild)
	}

	lateRun := judged(at(-55), builtAt(-31), readyAt(-25))
	want(lateRun, measureCopySnapshotToBuild, measurePass, 24)
	want(lateRun, measureRunReadyToStart, measureFail, 25)
	if code, named := reportExit(lateRun); code != exitFailed || !slices.Contains(named, measureRunReadyToStart) {
		t.Errorf("a run 25 hours after its copy was ready exits %d naming %v, want 1 naming %s", code, named, measureRunReadyToStart)
	}

	unknown := judged(at(-54), "", "")
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, unknown, id); m.State != measureUnmeasured || !m.Gated || m.Value != nil || m.Reason == "" {
			t.Errorf("a copy.json with no build start or ready time: %s is %+v, want gated unmeasured with its reason", id, m)
		}
	}
	seed := judgedAs(copySourceSeed, at(-2), builtAt(-2), readyAt(-1))
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, seed, id); m.State != measureUnmeasured || !m.Gated || m.Value != nil || m.Reason != seedHoldsNoDump {
			t.Errorf("a copy of a seed: %s is %+v, want gated unmeasured because a seed holds no dump", id, m)
		}
	}
}

// GET /api/v1/projects/{key}/artifacts is judged only with its family: a route of 5,000 a day gets
// no gated line of its own, and its p95, p99 and largest answer, which the request lines give, are
// reported on one line of REPORT.md that judges nothing.
func TestTheArtifactsRouteIsReportedAndNotJudgedAlone(t *testing.T) {
	t.Parallel()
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
