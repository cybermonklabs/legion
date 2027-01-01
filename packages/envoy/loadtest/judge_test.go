package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	for highest, want := range map[float64]measureState{0.5: measureUnmeasured, 0.86: measureFail} {
		cpuShort := &cloudsqlCPUFile{UtilizationP95: 0.4, UtilizationMax: highest, Samples: 59}
		ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, CPU: cpuShort, CPUMinutesExpected: 60})
		if p95, top := measureStateOf(t, ms, measureDBCPUP95), measureStateOf(t, ms, measureDBCPUMax); p95 != measureUnmeasured || top != want {
			t.Errorf("CPU of 59 of 60 minutes, the highest %g: p95 is %s and the highest minute %s, want unmeasured and %s", highest, p95, top, want)
		}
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

func voidInput(drawn int64, share float64) *voidReadings {
	return &voidReadings{
		Vectors: copyVectorsReading{Before: &copyVectors{Identities: map[string]int64{"a": 9}}, After: &copyVectors{Identities: map[string]int64{"a": 9}}},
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
	gone.Vectors = copyVectorsReading{Unmeasured: "the step holds no vectors-before.json"}
	gone.DispatchCPU = []podCPUReading{{Pod: "dispatch-b", Unmeasured: "no sample of its envoy-dispatch container states a CPU limit (cpu.max)"}}
	ms := voidMeasures(gone)
	for _, id := range []string{measureVoidVectors, "void.embed.query.p50", "void.embed.query.p95", "void.embed.query.p99", "void.dispatch.dispatch-b.cpu_p95"} {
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

type searchShareWant struct {
	id    string
	count int64
}

func checkSearchShares(t *testing.T, what string, ms []measure, wants []searchShareWant) {
	t.Helper()
	var ids []string
	for _, w := range wants {
		ids = append(ids, w.id)
		m := measureByID(t, ms, w.id)
		want := float64(w.count) / 20
		if m.Gated || m.Limit != nil || m.State != measurePass || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 || m.Unit != unitRatio {
			t.Errorf("%s: %s is %+v (value %v), want an ungated share of %g with no limit", what, w.id, m, shown(m.Value), want)
		}
		if m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: w.count, Total: 20}) {
			t.Errorf("%s: %s has basis %+v, want %d of the window's 20 search answers", what, w.id, m.Basis, w.count)
		}
	}
	for _, m := range ms {
		if strings.HasPrefix(m.ID, "search.degraded.") && !slices.Contains(ids, m.ID) {
			t.Errorf("%s: the report holds %s (%s), a class or cause no answer of the window carried", what, m.ID, m.State)
		}
	}
}

// The judge gives the share of the measured window's search answers that are 2xx answers degraded,
// by each of the four classes, and, for meaning_partial, by cause, each an ungated line with its
// count over the answers of every status, on both line forms. Where a line carries search_degraded
// it decides: a busy search is embedder_unavailable with the keyword-busy shape, an embedder's
// failure the rest of it, and indexes_building and meaning_partial are other; where it carries
// none, the keyword-busy and keyword-degraded shapes and a meaning shape's keyword fallback give
// busy, embedder_unavailable and meaning_timeout, and nothing is other. A 503 with a busy shape is
// no degraded answer, and a line before the window or at its end, or of another family, counts for
// none. A window with no search answer has its share unmeasured, never 0, and no class's line.
func TestJudgeGivesTheShareOfSearchAnswersMarkedDegradedByClass(t *testing.T) {
	outside := slices.Concat(searchAnswers(winStart.Add(-time.Minute), 4, markGraphMissing), searchAnswers(winStart.Add(30*time.Minute), 2, todayBusy),
		[]string{requestLineAt(winStart.Add(5*time.Minute), "GET", "/api/v1/issues/{key}", 200, 10) + markMeaningTimeout})
	busy503 := func(marks string) []string {
		return []string{requestLineAt(winStart.Add(8*time.Minute), "GET", "/api/v1/search", 503, 40) + marks}
	}
	marked := runJudgeMeasures(searchLinesRun(t, outside,
		searchAnswers(winStart.Add(time.Minute), 10, ""),
		searchAnswers(winStart.Add(2*time.Minute), 3, markMeaningTimeout),
		searchAnswers(winStart.Add(3*time.Minute), 1, markGraphCold),
		searchAnswers(winStart.Add(4*time.Minute), 1, markReachFailed),
		searchAnswers(winStart.Add(5*time.Minute), 1, markIndexesBuilding),
		searchAnswers(winStart.Add(6*time.Minute), 1, markBusy),
		searchAnswers(winStart.Add(7*time.Minute), 1, markEmbedderDegraded),
		searchAnswers(winStart.Add(7*time.Minute+30*time.Second), 1, " search_shape=keyword-degraded search_degraded=meaning_timeout"),
		busy503(markBusy),
	))
	checkSearchShares(t, "search_degraded on the lines", marked, []searchShareWant{
		{"search.degraded", 9},
		{"search.degraded.busy", 1},
		{"search.degraded.embedder_unavailable", 1},
		{"search.degraded.meaning_timeout", 4},
		{"search.degraded.other", 3},
		{"search.degraded.meaning_partial.graph_cold", 1},
		{"search.degraded.meaning_partial.reach_failed", 1},
	})

	today := runJudgeMeasures(searchLinesRun(t, outside,
		searchAnswers(winStart.Add(time.Minute), 13, ""),
		searchAnswers(winStart.Add(2*time.Minute), 1, " search_shape=meaning-every"),
		searchAnswers(winStart.Add(3*time.Minute), 2, todayBusy),
		searchAnswers(winStart.Add(4*time.Minute), 1, todayEmbedder),
		searchAnswers(winStart.Add(5*time.Minute), 2, todayTimeout),
		busy503(todayBusy),
	))
	checkSearchShares(t, "no search_degraded on the lines", today, []searchShareWant{
		{"search.degraded", 5},
		{"search.degraded.busy", 2},
		{"search.degraded.embedder_unavailable", 1},
		{"search.degraded.meaning_timeout", 2},
		{"search.degraded.other", 0},
	})
	if m := measureByID(t, today, "search.degraded"); !strings.Contains(m.Reason, "no line carries search_degraded") {
		t.Errorf("a window of lines without search_degraded gives the reason %q, want it to say the classes were read without it", m.Reason)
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

func searchHistogramRun(degraded *searchDegradedReading) judgeInput {
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/search", "2xx", slices.Repeat([]float64{0.04}, 100)...)
	httpObs(delta, "GET", "/api/v2/search-results", "2xx", slices.Repeat([]float64{0.04}, 100)...)
	in := judgeInput{Window: windowSeries{Delta: delta}, Families: []routeClass{classifyRoute("GET", "/api/v1/search")},
		RouteDaily: map[string]int64{"GET /api/v1/search": 5000}, RequestLines: []requestLineCount{}}
	if degraded != nil {
		in.Void = &voidReadings{SearchDegraded: degraded}
	}
	return in
}

// Each search line's p95 and p99 count each 2xx answer marked degraded above every limit, whatever
// its own time: 5 fast degraded answers of a route's 100 fail its p99 and hold its p95 at the limit
// (95 of 100), and with the other route's 1 the family's 6 of 200 fail its p99 too. Beside each line
// the judge posts the degraded counts by class and cause, ungated. A search line with no reading of
// the search answers is unmeasured, saying why, since its degraded answers cannot be counted.
func TestJudgeCountsDegradedSearchAnswersAboveEveryLimit(t *testing.T) {
	reading := &searchDegradedReading{Answers: 200, Marked: 200, Routes: []searchRouteDegraded{
		{Method: "GET", Route: "/api/v1/search", ElapsedMS: []int64{40, 40, 40, 40, 40},
			ByClass: map[string]int{searchClassBusy: 2, searchClassMeaningTimeout: 2, searchClassOther: 1}, ByCause: map[string]int{"reach_failed": 1}},
		{Method: "GET", Route: "/api/v2/search-results", ElapsedMS: []int64{40}, ByClass: map[string]int{searchClassEmbedderUnavailable: 1}},
	}}
	ms := runJudgeMeasures(searchHistogramRun(reading))
	for _, w := range []struct {
		id        string
		state     measureState
		atOrBelow int64
		total     int64
		degraded  string
	}{
		{"family.search.read.p95", measurePass, 194, 200, "6 2xx answers marked degraded"},
		{"family.search.read.p99", measureFail, 194, 200, "6 2xx answers marked degraded"},
		{"route.GET /api/v1/search.p95", measurePass, 95, 100, "5 2xx answers marked degraded"},
		{"route.GET /api/v1/search.p99", measureFail, 95, 100, "5 2xx answers marked degraded"},
	} {
		m := measureByID(t, ms, w.id)
		if !m.Gated || m.State != w.state || m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: w.atOrBelow, Total: w.total}) || !strings.Contains(m.Reason, w.degraded) {
			t.Errorf("%s is %+v (basis %+v), want gated %s at %d of %d, its reason naming %q", w.id, m, m.Basis, w.state, w.atOrBelow, w.total, w.degraded)
		}
	}
	for id, want := range map[string]float64{
		"family.search.read.degraded.busy": 2, "family.search.read.degraded.embedder_unavailable": 1, "family.search.read.degraded.meaning_timeout": 2,
		"family.search.read.degraded.other": 1, "family.search.read.degraded.meaning_partial.reach_failed": 1,
		"route.GET /api/v1/search.degraded.busy": 2, "route.GET /api/v1/search.degraded.embedder_unavailable": 0,
		"route.GET /api/v1/search.degraded.meaning_partial.reach_failed": 1,
	} {
		if m := measureByID(t, ms, id); m.Gated || m.State != measurePass || m.Value == nil || *m.Value != want || m.Unit != unitCount {
			t.Errorf("%s is %+v (value %v), want an ungated count of %g", id, m, shown(m.Value), want)
		}
	}

	clean := runJudgeMeasures(searchHistogramRun(&searchDegradedReading{Answers: 200, Marked: 200}))
	for _, id := range []string{"family.search.read.p99", "route.GET /api/v1/search.p99"} {
		if m := measureByID(t, clean, id); m.State != measurePass || !strings.Contains(m.Reason, "0 2xx answers marked degraded") {
			t.Errorf("with no degraded answer %s is %+v, want a pass saying none was degraded", id, m)
		}
	}

	unread := runJudgeMeasures(searchHistogramRun(nil))
	for _, id := range []string{"family.search.read.p95", "family.search.read.p99", "route.GET /api/v1/search.p99"} {
		if m := measureByID(t, unread, id); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "cannot be counted above every limit") {
			t.Errorf("with no reading of the search answers %s is %+v, want it unmeasured saying why", id, m)
		}
	}
	if m := measureByID(t, unread, "family.search.read.5xx_rate"); m.State != measurePass {
		t.Errorf("with no reading of the search answers the 5xx share is %+v, want it judged as before", m)
	}

	base := searchHistogramRun(reading)
	base.BaseBuild = true
	if m := measureByID(t, runJudgeMeasures(base), "family.search.read.p99"); m.State != measureFail || !strings.Contains(m.Reason, "6 2xx answers marked degraded") {
		t.Errorf("a base build's search p99 is %+v, want its degraded answers above every limit, as any run's", m)
	}
}

func judgedSearchLines(t *testing.T, degraded int) []measure {
	t.Helper()
	dir := judgeInputFixture(t)
	scrape := func(n int) map[string]float64 {
		s := map[string]float64{}
		httpObs(s, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, n)...)
		httpObs(s, "GET", "/api/v1/search", "2xx", slices.Repeat([]float64{0.04}, n)...)
		return s
	}
	rec, err := json.Marshal(judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		{At: winStart, CompletedAt: winStart, Series: scrape(100)},
		{At: winStart.Add(judgeScrapeInterval), CompletedAt: winStart.Add(judgeScrapeInterval), Series: scrape(200)}}})
	if err != nil {
		t.Fatal(err)
	}
	searchPlanned := mixEntryRecord{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, Kind: kindRead,
		PerSecond: 5000.0 / 86400, RequestsPerDay: 5000, Offered: 100, Sent: 100, Answered: 100}
	sum, err := json.Marshal(summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned, searchPlanned}}})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := range 100 {
		marks := ` search_degraded=""`
		if i < degraded {
			marks = markBusy
		}
		lines = append(lines, driverLine(requestLineAt(winStart.Add(time.Minute+time.Duration(i)*time.Second), "GET", "/api/v1/search", 200, 40))+marks)
	}
	for name, b := range map[string][]byte{
		judgeProcessesFile:         append(rec, '\n'),
		"summary.json":             sum,
		"final-metrics-search.log": []byte(strings.Join(lines, "\n") + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readAssembledInput(t, dir)
	_ = judgeCommand(t.Context(), []string{"-step", dir}, cloudsqlTestTokens, loggingPacing{})
	rep := readJudgeReport(t, dir)
	var out []measure
	for _, id := range []string{"family.search.read.p95", "family.search.read.p99", "route.GET /api/v1/search.p95", "route.GET /api/v1/search.p99"} {
		out = append(out, measureByID(t, rep.Measures, id))
	}
	return out
}

// Two shapes' request lines go through judge-input, the judge and shapes-report: the cheaper
// shape's 5 fast degraded answers of 100 would keep its search p99 under 2.5 s at their own
// times, but counted above every limit they fail it, so the cheaper shape is out and the dearer one,
// whose answers carry no degraded mark, is named.
func TestShapesReportNamesTheDearerShapeWhenTheCheapersDegradedAnswersFailItsP99(t *testing.T) {
	lines := func(judged []measure) []measure {
		out := passingLines()
		for _, m := range judged {
			out = withLine(out, m)
		}
		return out
	}
	cheap, dear := judgedSearchLines(t, 5), judgedSearchLines(t, 0)
	if m := measureByID(t, cheap, "family.search.read.p99"); m.State != measureFail {
		t.Errorf("the cheaper shape's search p99 is %+v, want a fail with its 5 degraded answers above every limit", m)
	}
	if m := measureByID(t, dear, "family.search.read.p99"); m.State != measurePass {
		t.Errorf("the dearer shape's search p99 is %+v, want a pass", m)
	}
	sum, err := runShapesReportOn(t,
		shared("cheap-24", 3000, lines(cheap)), shared("cheap-24", 3000, lines(cheap)),
		shared("dear-32", 4060, lines(dear)), shared("dear-32", 4060, lines(dear)))
	if err != nil || sum.Named == nil || *sum.Named != "dear-32" {
		t.Fatalf("named = %v, err %v, want dear-32: cheap-24's degraded answers fail its search p99", sum.Named, err)
	}
	if s := shapeNamed(t, sum, "cheap-24"); !s.Out || s.Eligible {
		t.Errorf("cheap-24: out=%v eligible=%v, want its failing runs to rule it out", s.Out, s.Eligible)
	}
}

// void.search.cold_graph counts the measured window's search answers marked meaning_partial for a
// missing or cold meaning graph: ungated, it passes at 0 and fails at 1, whatever other degraded
// answers or answers outside the window the step holds; it is unmeasured where the window holds no
// search answer, the step no request line of the search family, or the judge input no such reading.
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
	} {
		m := measureByID(t, runJudgeMeasures(searchLinesRun(t, c.lines...)), "void.search.cold_graph")
		if m.Gated || m.Limit == nil || *m.Limit != 0 || m.Comparison != compareAtMost || m.State != c.state || m.Value == nil || *m.Value != c.value {
			t.Errorf("%s: void.search.cold_graph is %+v (value %v), want ungated %s at %g, at most 0", c.what, m, shown(m.Value), c.state, c.value)
		}
	}

	outside := runJudgeMeasures(searchLinesRun(t, searchAnswers(winStart.Add(-time.Minute), 3, markGraphCold)))
	if m := measureByID(t, outside, "void.search.cold_graph"); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "no search answer in the measured window") {
		t.Errorf("search answers outside the window alone give %+v, want the line unmeasured, no answer in the window", m)
	}

	ms := runJudgeMeasures(searchLinesRun(t))
	if m := measureByID(t, ms, "void.search.cold_graph"); m.State != measureUnmeasured || m.Value != nil || m.Gated || m.Reason == "" {
		t.Errorf("a step with no search line has %+v, want the line unmeasured with its reason", m)
	}
	if m := searchColdGraphMeasure(voidInput(10000, 0.5)); m.State != measureUnmeasured || m.Value != nil || m.Reason == "" {
		t.Errorf("a void block with no search reading has %+v, want the line unmeasured with its reason", m)
	}
}

// A window whose search lines carry no search_degraded at all is of a build that writes no degraded
// mark: its void.search.cold_graph is unmeasured, naming the field, never a pass of 0, while
// search.degraded is read from the lines' shapes and says so. The same answers whose lines carry it
// empty, the mark of an answer not degraded, pass at 0.
func TestJudgeHoldsAWindowWithNoDegradedMarkUnmeasured(t *testing.T) {
	unmarked := runJudgeMeasures(searchLinesRun(t, searchAnswers(winStart.Add(time.Minute), 10, "")))
	if m := measureByID(t, unmarked, "void.search.cold_graph"); m.State != measureUnmeasured || m.Value != nil || m.Gated || !strings.Contains(m.Reason, "search_degraded") {
		t.Errorf("a window of unmarked search lines gives void.search.cold_graph %+v, want it unmeasured naming search_degraded", m)
	}
	if m := measureByID(t, unmarked, "search.degraded"); m.State != measurePass || m.Value == nil || *m.Value != 0 || !strings.Contains(m.Reason, "no line carries search_degraded") {
		t.Errorf("a window of unmarked search lines gives search.degraded %+v, want 0 read from the shapes, saying so", m)
	}
	proven := searchLinesRun(t, searchAnswers(winStart.Add(time.Minute), 10, ""))
	proven.Void.MarksProven = true
	if m := measureByID(t, runJudgeMeasures(proven), "void.search.cold_graph"); m.State != measurePass || m.Value == nil || *m.Value != 0 {
		t.Errorf("a window of unmarked search lines of a build known to mark gives void.search.cold_graph %+v, want a pass at 0", m)
	}
	marked := runJudgeMeasures(searchLinesRun(t, searchAnswers(winStart.Add(time.Minute), 10, ` search_degraded=""`)))
	if m := measureByID(t, marked, "void.search.cold_graph"); m.State != measurePass || m.Value == nil || *m.Value != 0 {
		t.Errorf("a window of empty marks gives void.search.cold_graph %+v, want a pass at 0", m)
	}
	if m := measureByID(t, marked, "search.degraded"); m.State != measurePass || m.Value == nil || *m.Value != 0 || m.Basis == nil || m.Basis.Total != 10 {
		t.Errorf("a window of empty marks gives search.degraded %+v, want 0 of 10", m)
	}
}

var judgeTestBounds = map[string]meaningBound{"issue": {Bound: 10000, LargeWhen: ">"}, "comment_block": {Bound: 5100, LargeWhen: ">="}}

func graphsAt(graphs ...judgeMeaningGraph) *judgeMeaningGraphsReading {
	return &judgeMeaningGraphsReading{Bounds: judgeTestBounds, Graphs: graphs}
}

// void.search.graph_not_walkable holds the meaning graphs read at the window's two edges, each
// graph large by its kinds' bounds and comparisons: ungated, it passes where both edges read every
// large graph walkable, fails where either read one not walkable, naming each such large graph and
// its edge, and is unmeasured, naming why, where either edge is missing or unmeasured or holds a
// kind with no bound, and none read a large graph not walkable. 10000 issue copies are not large
// at >10000, and 5100 comment_block copies are at >=5100.
func TestJudgeVoidsARunWhoseLargeMeaningGraphsWereNotWalkable(t *testing.T) {
	infra := judgeMeaningGraph{Graph: "public.meaning_vectors_p_infra_hnsw", Copies: map[string]int64{"issue": 10001}}
	blocks := judgeMeaningGraph{Graph: "public.meaning_vectors_p_blocks_hnsw", Copies: map[string]int64{"comment_block": 5100}}
	small := judgeMeaningGraph{Graph: "public.meaning_vectors_p_small_hnsw", Copies: map[string]int64{"issue": 10000, "comment_block": 5099}}
	legion := judgeMeaningGraph{Graph: "public.meaning_vectors_p_legion_hnsw", Copies: map[string]int64{"issue": 50000}, Walkable: true}
	walkable := func(g judgeMeaningGraph) judgeMeaningGraph { g.Walkable = true; return g }
	cold := []judgeMeaningGraph{infra, blocks, small, legion}
	warm := []judgeMeaningGraph{walkable(infra), walkable(blocks), small, legion}
	noTables := &judgeMeaningGraphsReading{Unmeasured: "the database holds no residency tables", Bounds: judgeTestBounds}
	unbounded := graphsAt(walkable(infra), judgeMeaningGraph{Graph: "public.meaning_vectors_p_asks_hnsw", Copies: map[string]int64{"ask_part": 5}})
	for _, c := range []struct {
		what   string
		graphs *judgeMeaningGraphs
		state  measureState
		names  []string
	}{
		{"every large graph walkable at both edges", &judgeMeaningGraphs{Start: graphsAt(warm...), End: graphsAt(warm...)}, measurePass, nil},
		{"large graphs not walkable at the end", &judgeMeaningGraphs{Start: graphsAt(warm...), End: graphsAt(cold...)}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "public.meaning_vectors_p_blocks_hnsw", "end"}},
		{"large graphs not walkable at the start", &judgeMeaningGraphs{Start: graphsAt(cold...), End: graphsAt(warm...)}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "public.meaning_vectors_p_blocks_hnsw", "start"}},
		{"not walkable at the start, the end unmeasured", &judgeMeaningGraphs{Start: graphsAt(cold...), End: noTables}, measureFail,
			[]string{"public.meaning_vectors_p_infra_hnsw", "start"}},
		{"no start edge", &judgeMeaningGraphs{End: graphsAt(warm...)}, measureUnmeasured, []string{"start"}},
		{"the end edge unmeasured", &judgeMeaningGraphs{Start: graphsAt(warm...), End: noTables}, measureUnmeasured,
			[]string{"end", "the database holds no residency tables"}},
		{"a kind with no bound at the end", &judgeMeaningGraphs{Start: graphsAt(warm...), End: unbounded}, measureUnmeasured,
			[]string{"end", "ask_part", "public.meaning_vectors_p_asks_hnsw"}},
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
		for _, notCold := range []string{small.Graph, legion.Graph} {
			if strings.Contains(m.Reason, notCold) {
				t.Errorf("%s: the line's reason %q names %s, which is small or walkable", c.what, m.Reason, notCold)
			}
		}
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

func TestJudgeJudgesEachPerKindGraphByItsOwnBoundAndUnknownAsUnmeasured(t *testing.T) {
	bounds := map[string]meaningBound{
		"issue":         {Bound: 5100, LargeWhen: ">="},
		"comment_block": {Bound: 10000, LargeWhen: ">"},
	}
	issueBound := bounds["issue"]
	commentBound := bounds["comment_block"]
	issueWarm := judgeMeaningGraph{Partition: "public.meaning_vectors_p_infra", Graph: "public.meaning_vectors_p_infra_issue_hnsw", Kind: "issue", KindKey: "issue", Bound: &issueBound, Copies: map[string]int64{"issue": 6000, "comment_block": 500}, Walkable: true}
	commentSmallCold := judgeMeaningGraph{Partition: "public.meaning_vectors_p_infra", Graph: "public.meaning_vectors_p_infra_comment_hnsw", Kind: "comment_block", KindKey: "comment", Bound: &commentBound, Copies: map[string]int64{"issue": 6000, "comment_block": 500}, Walkable: false}
	commentLargeCold := judgeMeaningGraph{Partition: "public.meaning_vectors_p_infra", Graph: "public.meaning_vectors_p_infra_comment_hnsw", Kind: "comment_block", KindKey: "comment", Bound: &commentBound, Copies: map[string]int64{"issue": 6000, "comment_block": 10001}, Walkable: false}
	unknownGraph := judgeMeaningGraph{Partition: "public.meaning_vectors_p_infra", Graph: "public.extra_hnsw", Kind: "unknown", Unmeasured: "predicate matches no kind", Copies: map[string]int64{"issue": 6000}, Walkable: false}

	read := func(graphs ...judgeMeaningGraph) *judgeMeaningGraphsReading {
		return &judgeMeaningGraphsReading{Bounds: bounds, Graphs: graphs}
	}
	if m := graphNotWalkableMeasure(&judgeMeaningGraphs{Start: read(issueWarm, commentSmallCold), End: read(issueWarm, commentSmallCold)}, ""); m.State != measurePass {
		t.Errorf("cold small comment graph beside large warm issue graph = %+v, want pass", m)
	}
	if m := graphNotWalkableMeasure(&judgeMeaningGraphs{Start: read(issueWarm, commentSmallCold), End: read(issueWarm, commentLargeCold)}, ""); m.State != measureFail || !strings.Contains(m.Reason, "public.meaning_vectors_p_infra_comment_hnsw") {
		t.Errorf("cold large comment graph = %+v, want fail naming comment graph", m)
	}
	if m := graphNotWalkableMeasure(&judgeMeaningGraphs{Start: read(issueWarm), End: read(issueWarm, unknownGraph)}, ""); m.State != measureUnmeasured || !strings.Contains(m.Reason, "public.extra_hnsw") || !strings.Contains(m.Reason, "unknown") {
		t.Errorf("unknown-kind graph = %+v, want unmeasured naming graph and unknown", m)
	}
}

// A base build's run, judge-input -base-build, holds no search void line, since its build has no
// meaning-vector reach or prewarm, and holds run.base_build in their place; every other void line
// stays, and its degraded answers count as any run's. The same step judged without the flag has
// the search void lines.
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
	searchVoid := func(id string) bool {
		return strings.HasPrefix(id, "void.search.")
	}

	base := judge("-base-build")
	for _, m := range base {
		if searchVoid(m.ID) {
			t.Errorf("a base build's report holds %s (%s)", m.ID, m.State)
		}
	}
	if m := measureByID(t, base, "run.base_build"); m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 1 || m.Reason == "" {
		t.Errorf("run.base_build is %+v (value %v), want an ungated pass of 1 saying why", m, shown(m.Value))
	}
	if !hasMeasure(base, "void.embed.query.p95") {
		t.Error("a base build's report lost the stub embedder's void lines")
	}
	if m := measureByID(t, base, "search.degraded.other"); m.State != measurePass || m.Value == nil || *m.Value == 0 {
		t.Errorf("a base build's search.degraded.other is %+v (value %v), want its degraded answer counted like any run's", m, shown(m.Value))
	}

	full := judge()
	for _, id := range []string{"void.search.cold_graph", "void.search.graph_not_walkable", "search.degraded", "search.degraded.other", "void.embed.query.p95"} {
		if !hasMeasure(full, id) {
			t.Errorf("the report of a build with meaning-vector reach holds no %s", id)
		}
	}
	if hasMeasure(full, "run.base_build") {
		t.Error("the report of a build with meaning-vector reach holds run.base_build")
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
	byFamily, err := requestLineP95ByFamily(strings.NewReader(log), reportWindow{From: winStart, To: winStart.Add(time.Hour)})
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

// TestARouteTheReplayedHourHoldsNoneOfVoidsNoRun: a route judged for its daily count whose requests
// all fall outside the hour the run replays is reported unmeasured and not gated, saying so; one
// the replay planned and that got no request stays gated.
func TestARouteTheReplayedHourHoldsNoneOfVoidsNoRun(t *testing.T) {
	t.Parallel()
	rec := &mixRecord{Entries: []mixEntryRecord{
		{Name: "GET /api/v2/issues/{key}", Method: "GET", Route: "/api/v2/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 1522},
		{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, PerSecond: 2, RequestsPerDay: 5000},
	}}
	families, daily := plannedFamiliesAndRouteDaily(rec, mixDocument{})
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Families: families, RouteDaily: daily, PlannedRoutes: plannedRoutes(rec)})
	for _, stat := range []string{"p95", "p99", "5xx_rate"} {
		if m := measureByID(t, ms, "route.GET /api/v2/issues/{key}."+stat); m.Gated || m.State != measureUnmeasured || m.Reason != noPlannedRequest {
			t.Errorf("%s = %+v, want it unmeasured, not gated, saying the hour holds none", m.ID, m)
		}
		for _, planned := range []string{"route.GET /api/v1/issues/{key}.", "family.issue-read.read."} {
			if m := measureByID(t, ms, planned+stat); !m.Gated || m.State != measureUnmeasured {
				t.Errorf("%s = %+v, want it gated and unmeasured", m.ID, m)
			}
		}
	}
}

// TestGraphQLBudgetJudgesRequestsPricedByGitHubsFormula: a window whose requests outside the cost
// table were charged by GitHub's published formula, at both of its ends, is judged on the points
// charged, and its line says how many of its requests the formula priced; charged by it at one end
// alone, it is unmeasured.
func TestGraphQLBudgetJudgesRequestsPricedByGitHubsFormula(t *testing.T) {
	t.Parallel()
	const fingerprint = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	counts := func(charged, priced, unpriced int, formula string) *githubfake.Counts {
		return withSyntheticGraphQLPricing(t, budgetCounts(0, charged, 0, charged, 0, 0),
			fmt.Sprintf(`{"table_sha256":%q,"formula":%q,"priced":{"synthetic.query":%d},"unpriced":{%q:%d}}`, syntheticPricingHash, formula, priced, fingerprint, unpriced))
	}
	hour := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	to := counts(5100, 11, 9, githubfake.GraphQLFormula)
	ms := githubBudgetMeasures(&githubFakeWindow{From: counts(100, 10, 7, githubfake.GraphQLFormula), To: to}, hour)
	if m := measureByID(t, ms, "github.inst-1.graphql.calls_per_hour"); m.State != measurePass || m.Value == nil || *m.Value != 5000 || m.Gated ||
		!strings.Contains(m.Reason, "2 of the window's 3 GraphQL requests") || !strings.Contains(m.Reason, githubfake.GraphQLFormula) {
		t.Errorf("a window priced by the table and the formula is %+v, want a reported pass at 5,000 points that says so", m)
	}
	ms = githubBudgetMeasures(&githubFakeWindow{From: counts(100, 10, 7, ""), To: to}, hour)
	if m := measureByID(t, ms, "github.inst-1.graphql.calls_per_hour"); m.State != measureUnmeasured || !strings.Contains(m.Reason, fingerprint) {
		t.Errorf("a window whose start was charged one point a request is %+v, want it unmeasured, naming the fingerprint", m)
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
	histObsAt(delta, hubDirtyAgeMetric, nil, core.DeliveryViewDirtyAgeBuckets, seconds...)
}

func recomputeTimes(delta map[string]float64, seconds ...float64) {
	histObsAt(delta, hubRecomputeMetric, nil, core.DeliveryViewRecomputeBuckets, seconds...)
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
	if !slices.Contains(core.DeliveryViewDirtyAgeBuckets, hubDirtyAgeLimit) {
		t.Errorf("the dirty age limit %g is not a bound of %s", hubDirtyAgeLimit, hubDirtyAgeMetric)
	}
	for _, limit := range []float64{hubRecomputeP95Limit, hubRecomputeP99Limit} {
		if !slices.Contains(core.DeliveryViewRecomputeBuckets, limit) {
			t.Errorf("the recompute limit %g is not a bound of %s", limit, hubRecomputeMetric)
		}
	}
}

// The judge reads the hub's two series by the names the server registers them under, so a
// renamed series fails here rather than leaving the hub's measures unmeasured on every run.
func TestTheHubSeriesAreTheServers(t *testing.T) {
	t.Parallel()
	for _, series := range []struct{ judged, server string }{
		{hubDirtyAgeMetric, core.DeliveryViewDirtyAgeMetric},
		{hubRecomputeMetric, core.DeliveryViewRecomputeMetric},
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
		{githubResultsCaller, core.ResultsCaller},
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
	for i := 1; i <= 60; i++ {
		cloudSQL.Points = append(cloudSQL.Points, cloudsqlCPUPoint{At: winStart.Add(time.Duration(i) * time.Minute), Utilization: 0.9})
	}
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
		ms := cpuMeasures(c.cpu, podCPUFileName, 0, reportWindow{})
		for _, m := range ms {
			if m.State != measureUnmeasured || !m.Gated || m.Value != nil {
				t.Errorf("%s: %s is %+v, want gated unmeasured with no value", c.what, m.ID, m)
			}
		}
		if code, named := reportExit(ms); code != exitUnmeasured || len(named) != 2 {
			t.Errorf("%s exits %d naming %v, want 2 naming both CPU lines", c.what, code, named)
		}
	}
	ms := cpuMeasures(&cloudsqlCPUFile{Source: podCPUSource, Samples: 60, UtilizationP95: 0.66, UtilizationMax: 0.86}, podCPUFileName, 60, reportWindow{From: winStart, To: winStart.Add(time.Hour)})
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
		Load: &loadFacts{RunStart: winStart, WarmupS: 1800, Offered: 12_000_000, Sent: 11_520_000, WindowSeconds: 3600,
			BusiestHour: 22, SessionsHeld: new(int64(22_890)), SessionsScheduled: 23_000},
		Floors: floorsTenfold,
	})
}

var loadLines = []string{measureCopySnapshotToBuild, measureRunReadyToStart, measureRunWarmup, measureLoadPlan, measureLoadRateMultiple, measureLoadShare, measureLoadPeakHour, busyLine, liveLine, docLine, measureLoadSentOverOffered, measureLoadLiveSessions, measureLoadSessionsScheduled}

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
	cold := tenfoldLoad()
	warmed := *cold.Load
	warmed.WarmupS = 29 * 60
	cold.Load = &warmed
	if s := measureStateOf(t, runJudgeMeasures(cold), measureRunWarmup); s != measureFail {
		t.Errorf("29 minutes of load before the window: %s is %s, want a fail", measureRunWarmup, s)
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
	rl := requestLines{byFamily: map[routeFamily][]int64{}, window: reportWindow{From: winStart, To: winStart.Add(time.Hour)}}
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

// The mean read latency is pg_stat_io's read_time over reads of its relation rows alone, beside
// every row's mean: 1,200 ms over 3,000 relation reads is 0.4 ms where every row's is 0.5 ms. With
// track_io_timing off, or no relation read, it is unmeasured.
func TestJudgeGivesTheRelationsMeanReadLatency(t *testing.T) {
	in := readingsInput()
	in.IO.Relation = pgIOTotals{Reads: 3000, ReadTimeMs: 1200}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.io.relation.reads", 3000)
	ungatedValue(t, ms, "db.io.relation.read_time_ms", 1200)
	ungatedValue(t, ms, "db.io.relation.read_ms_mean", 0.4)
	ungatedValue(t, ms, "db.io.read_ms_mean", 0.5)

	in.IO.TrackIOTiming = false
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.io.relation.read_ms_mean", "track_io_timing")
	in.IO.TrackIOTiming, in.IO.Relation = true, pgIOTotals{}
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.io.relation.read_ms_mean", "no read of a relation")
}

// The search route's statements give their time a block read summed over them, 60 ms over 400
// blocks, and each its own; a watcher given no list of them, or a list no statement matched, leaves
// the line unmeasured, naming why.
func TestJudgeGivesTheSearchRoutesReadTimeABlock(t *testing.T) {
	in := readingsInput()
	in.SearchStatements = &pgSearchStatements{Patterns: []string{"from search_items"}, Statements: []rankedStatement{
		{QueryID: 41, SharedBlksReadIncrease: 100, SharedBlkReadTimeIncrease: 40},
		{QueryID: 42, SharedBlksReadIncrease: 300, SharedBlkReadTimeIncrease: 20},
	}}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.search.read_ms_per_block", 0.15)
	ungatedValue(t, ms, "db.search.statement.41.read_ms_per_block", 0.4)
	ungatedValue(t, ms, "db.search.statement.42.read_ms_per_block", 20.0/300)

	in.SearchStatements = nil
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.search.read_ms_per_block", "-search-statements")
	in.SearchStatements = &pgSearchStatements{Patterns: []string{"from search_items"}, Statements: []rankedStatement{}}
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.search.read_ms_per_block", "no statement")
}

// The hot set stands beside the instance's memory and its shared_buffers as a share of each; with
// no shared_buffers read, that share is unmeasured, naming why.
func TestJudgeHoldsTheHotSetToMemoryAndSharedBuffers(t *testing.T) {
	in := readingsInput()
	in.SharedBuffersBytes = new(int64(14 << 30))
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.shared_buffers.bytes", 14<<30)
	ungatedValue(t, ms, "db.hot_set.share_of_memory", 1400.0/(60*1024))
	ungatedValue(t, ms, "db.hot_set.share_of_shared_buffers", 1400.0/(14*1024))

	in.SharedBuffersBytes = nil
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.hot_set.share_of_shared_buffers", "shared_buffers_bytes")
}

// The memory's components each give their mean and their highest minute in percent of the
// instance's memory; an instance whose components Cloud Monitoring holds no point of has one line,
// unmeasured.
func TestJudgeGivesTheMemorysComponents(t *testing.T) {
	in := readingsInput()
	in.CloudSQLIO.MemoryComponents = cloudsqlMemoryComponents{Metric: cloudsqlMemoryComponentsMetric, Components: []cloudsqlMemoryComponent{
		{Component: "Usage", MeanPct: 50, MaxPct: 60}, {Component: "Cache", MeanPct: 30, MaxPct: 35},
	}}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.memory.components.usage.mean", 50)
	ungatedValue(t, ms, "db.memory.components.usage.max_1m", 60)
	ungatedValue(t, ms, "db.memory.components.cache.max_1m", 35)

	in.CloudSQLIO.MemoryComponents = cloudsqlMemoryComponents{Metric: cloudsqlMemoryComponentsMetric}
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.memory.components", "no point")
}

// Each disk rate gives its mean, the p95 of its minutes, its highest minute and that minute's share
// of the limit its flag gives: twenty minutes of 1 to 20 reads a second are a mean of 10.5, a p95
// of 19 and a highest of 20, half a 40 IOPS limit. With no limit the share is unmeasured, naming the
// flag.
func TestJudgeHoldsTheDiskRatesByMinuteToTheirLimits(t *testing.T) {
	var reads, written []float64
	for i := 1; i <= 20; i++ {
		reads = append(reads, float64(60*i))
		written = append(written, float64(i*60*mibBytes))
	}
	in := readingsInput()
	in.CloudSQLIO.ReadOps = cloudsqlRateOf(cloudsqlDiskReadOpsMetric, minutePoints(reads...))
	in.CloudSQLIO.WriteBytes = cloudsqlRateOf(cloudsqlDiskWriteBytesMetric, minutePoints(written...))
	in.DiskLimits = diskLimits{ReadIOPS: 40, ReadMiBps: 400, WriteIOPS: 1000, WriteMiBps: 80}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.disk.read_iops.mean", 10.5)
	ungatedValue(t, ms, "db.disk.read_iops.p95_1m", 19)
	ungatedValue(t, ms, "db.disk.read_iops.max_1m", 20)
	ungatedValue(t, ms, "db.disk.read_iops.max_1m_of_limit", 0.5)
	ungatedValue(t, ms, "db.disk.write_bytes_per_s.max_1m", 20*mibBytes)
	ungatedValue(t, ms, "db.disk.write_bytes_per_s.max_1m_of_limit", 0.25)

	in.DiskLimits = diskLimits{}
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.disk.read_iops.max_1m_of_limit", "-read-limit-iops")
	ungatedUnmeasured(t, runJudgeMeasures(in), "db.disk.write_bytes_per_s.max_1m_of_limit", "-write-limit-mibps")
}

func TestJudgeVoidsARunWhoseWritesPassTheRegionalLimit(t *testing.T) {
	limits := diskLimits{WriteIOPS: 600, WriteMiBps: 600}
	at := writeLimitVoidMeasure(&cloudsqlIOFile{
		WriteOps:   cloudsqlRateOf(cloudsqlDiskWriteOpsMetric, minutePoints(600*60, 600*60)),
		WriteBytes: cloudsqlRateOf(cloudsqlDiskWriteBytesMetric, minutePoints(600*60*mibBytes, 100*60*mibBytes)),
	}, limits, reportWindow{From: cgWinStart, To: cgWinStart.Add(2 * time.Minute)})
	if at.Gated || at.State != measurePass || at.Value == nil || *at.Value != 0 || at.Limit == nil || *at.Limit != 0 {
		t.Errorf("writes at the regional limit give %+v, want an ungated pass at 0, at most 0", at)
	}
	over := writeLimitVoidMeasure(&cloudsqlIOFile{
		WriteOps:   cloudsqlRateOf(cloudsqlDiskWriteOpsMetric, minutePoints(600*60, 601*60, 100*60)),
		WriteBytes: cloudsqlRateOf(cloudsqlDiskWriteBytesMetric, minutePoints(601*60*mibBytes, 100*60*mibBytes, 100*60*mibBytes)),
	}, limits, reportWindow{From: cgWinStart, To: cgWinStart.Add(3 * time.Minute)})
	if over.Gated || over.State != measureFail || over.Value == nil || *over.Value != 2 || !strings.Contains(over.Reason, "601 writes/s") || !strings.Contains(over.Reason, "601.0 MiB/s") {
		t.Errorf("a minute above each limit gives %+v, want an ungated fail at 2, naming both", over)
	}
	for _, c := range []struct {
		what   string
		f      *cloudsqlIOFile
		limits diskLimits
		why    string
	}{
		{"no write limit", &cloudsqlIOFile{WriteOps: cloudsqlRateOf(cloudsqlDiskWriteOpsMetric, minutePoints(60))}, diskLimits{}, "-write-limit-iops"},
		{"no Cloud SQL reads", nil, limits, cloudsqlIOFileName},
		{"no write point", &cloudsqlIOFile{}, limits, "no point"},
	} {
		if m := writeLimitVoidMeasure(c.f, c.limits, reportWindow{From: cgWinStart, To: cgWinStart.Add(time.Minute)}); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, c.why) {
			t.Errorf("%s gives %+v, want it unmeasured naming %q", c.what, m, c.why)
		}
	}
	if !hasMeasure(runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}}), measureVoidDiskWriteLimit) {
		t.Error("the report holds no void.disk.write_limit")
	}
}

// The disk at ten times holds the larger of the copy's size at the window's start and the
// projection with 30% free, in whole GiB, on the disk type the step's instance.json names; the
// judge takes the projection from -projection-bytes and refuses a write limit given by half.
func TestJudgeGivesTheDiskAtTenTimes(t *testing.T) {
	ms := diskAtTenfoldMeasures(new(int64(700<<30)), 0, "PD_SSD")
	ungatedValue(t, ms, "db.disk.copy_bytes", 700<<30)
	ungatedValue(t, ms, "db.disk.tenfold_gib", 1000)
	if m := measureByID(t, ms, "db.disk.tenfold_gib"); !strings.Contains(m.Reason, "copy") || !strings.Contains(m.Reason, "PD_SSD") || !strings.Contains(m.Reason, "no projection") {
		t.Errorf("the disk's reason %q names neither the copy, its type nor the missing projection", m.Reason)
	}
	ungatedUnmeasured(t, ms, "db.disk.projection_bytes", "-projection-bytes")
	ms = diskAtTenfoldMeasures(new(int64(700<<30)), 1400<<30, "PD_SSD")
	ungatedValue(t, ms, "db.disk.tenfold_gib", 2000)
	ms = diskAtTenfoldMeasures(nil, 0, "")
	ungatedUnmeasured(t, ms, "db.disk.copy_bytes", "database_bytes")
	ungatedUnmeasured(t, ms, "db.disk.tenfold_gib", "neither")

	dir := judgeInputFixture(t)
	readAssembledInput(t, dir)
	if err := os.WriteFile(filepath.Join(dir, shapeInstanceFile), []byte(`{"name":"example-scratch-a","dataDiskType":"HYPERDISK_BALANCED"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = judgeCommand(t.Context(), []string{"-step", dir, "-projection-bytes", strconv.FormatInt(1400<<30, 10)}, cloudsqlTestTokens, loggingPacing{})
	rep := readJudgeReport(t, dir)
	if d := rep.Readings; d == nil || d.DiskAtTenfold == nil || d.DiskAtTenfold.GiB != 2000 || d.DiskAtTenfold.DiskType != "HYPERDISK_BALANCED" || d.DiskAtTenfold.Larger != "projection" {
		t.Errorf("report.json's readings are %+v, want the projection's 2000 GiB on HYPERDISK_BALANCED", d)
	}
	err := judgeCommand(t.Context(), []string{"-step", dir, "-write-limit-iops", "600"}, cloudsqlTestTokens, loggingPacing{})
	var status exitStatusError
	if !errors.As(err, &status) || status.status != exitJudgeUsage || !strings.Contains(err.Error(), "-write-limit-mibps") {
		t.Errorf("-write-limit-iops alone answered %v, want a refusal of its flags naming -write-limit-mibps", err)
	}
}

// The resource that limits the shape is read by minute of the window: the CPU's share, the disk's
// highest share of a given limit, and the active backends by wait-event type, the larger share
// limiting; a point outside the window is left out. The network limits a minute that sends within a
// twentieth of the window's most bytes while more backends wait to send than run on the CPU: neither
// the bytes nor the waits alone tell that. With no disk limit no minute holds both shares,
// and with no activity the backends' line is unmeasured.
func TestJudgeGivesTheResourceThatLimitsTheShapeByMinute(t *testing.T) {
	ws := winStart
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Measured: reportWindow{From: ws, To: ws.Add(3 * time.Minute)},
		CPU: &cloudsqlCPUFile{Points: []cloudsqlCPUPoint{
			{At: ws.Add(time.Minute), Utilization: 0.5}, {At: ws.Add(2 * time.Minute), Utilization: 0.9},
			{At: ws.Add(3 * time.Minute), Utilization: 0.3}, {At: ws.Add(4 * time.Minute), Utilization: 1},
		}},
		CloudSQLIO: &cloudsqlIOFile{WriteOps: cloudsqlRate{Points: []cloudsqlDeltaPoint{
			{At: ws.Add(time.Minute), Delta: 0.8 * 600 * 60}, {At: ws.Add(2 * time.Minute), Delta: 0.5 * 600 * 60}, {At: ws.Add(3 * time.Minute), Delta: 0.6 * 600 * 60},
		}}, SentBytes: cloudsqlRateOf(cloudsqlSentBytesMetric, []cloudsqlPoint{
			{At: ws.Add(time.Minute), Value: 180e9}, {At: ws.Add(2 * time.Minute), Value: 174e9}, {At: ws.Add(3 * time.Minute), Value: 120e9}})},
		DiskLimits: diskLimits{WriteIOPS: 600, WriteMiBps: 600},
		Activity: &pgActivityWindow{IntervalS: 60, Samples: []pgActivitySample{
			{At: ws.Add(10 * time.Second), Active: 9, Waiting: map[string]int{"IO": 6}},
			{At: ws.Add(70 * time.Second), Active: 4, Waiting: map[string]int{"Lock": 2}},
			{At: ws.Add(130 * time.Second), Active: 3, Waiting: map[string]int{}},
		}},
	}
	rows := limitingMinutesOf(in)
	type row struct {
		cpu, disk float64
		of        string
		active    int
		limiting  string
	}
	orMinus := func(p *float64) float64 {
		if p == nil {
			return -1
		}
		return math.Round(*p*100) / 100
	}
	var got []row
	for _, r := range rows {
		active := -1
		if r.Active != nil {
			active = *r.Active
		}
		got = append(got, row{orMinus(r.CPU), orMinus(r.DiskShare), r.DiskShareOf, active, r.Limiting})
	}
	if want := []row{{0.5, 0.8, "write_iops", 9, "disk"}, {0.9, 0.5, "write_iops", 4, "cpu"}, {0.3, 0.6, "write_iops", 3, "disk"}}; !slices.Equal(got, want) {
		t.Errorf("the limiting minutes are %+v, want %+v", got, want)
	}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.limiting.cpu_minutes", 1)
	ungatedValue(t, ms, "db.limiting.disk_minutes", 2)
	ungatedValue(t, ms, "db.backends.active.max_1m", 9)
	ungatedValue(t, ms, "db.backends.waiting.IO.max_1m", 6)
	ungatedValue(t, ms, "db.backends.waiting.Lock.max_1m", 2)
	if r := judgeReport(in, reportRun{}, ms).Readings; r == nil || len(r.Limiting) != 3 || r.Limiting[0].Waiting["IO"] != 6 {
		t.Errorf("report.json's readings are %+v, want the three limiting minutes", r)
	}

	in.Activity.Samples = []pgActivitySample{
		{At: ws.Add(10 * time.Second), Active: 9, Waiting: map[string]int{"Client": 4}, Sending: 4},
		{At: ws.Add(70 * time.Second), Active: 9, Waiting: map[string]int{"Client": 5, "IO": 1}, Sending: 5},
		{At: ws.Add(130 * time.Second), Active: 9, Waiting: map[string]int{"Client": 8}, Sending: 8},
	}
	var limiting []string
	for _, r := range limitingMinutesOf(in) {
		limiting = append(limiting, r.Limiting)
	}
	if want := []string{"disk", "network", "disk"}; !slices.Equal(limiting, want) {
		t.Errorf("the minutes are limited by %q, want %q: in the first more backends run than send, and the last sends far below the most", limiting, want)
	}
	ms = runJudgeMeasures(in)
	ungatedValue(t, ms, "db.limiting.network_minutes", 1)
	ungatedValue(t, ms, "db.network.sent_bytes.max_1m", 3e9)
	ungatedValue(t, ms, "db.backends.sending.max_1m", 8)
	if md := renderReportMarkdown(judgeReport(in, reportRun{}, ms)); !strings.Contains(md, "| 174.0 | 9 | Client 5 IO 1 | 5 | network |") {
		t.Errorf("REPORT.md gives no minute of 174 GB with 5 of 9 active backends sending")
	}

	in.DiskLimits, in.Activity = diskLimits{}, nil
	ms = runJudgeMeasures(in)
	ungatedUnmeasured(t, ms, "db.limiting.network_minutes", "activity")
	ungatedUnmeasured(t, ms, "db.limiting.cpu_minutes", "no minute")
	ungatedUnmeasured(t, ms, "db.backends.active.max_1m", "activity")
}

// The record holds each extension of the database with its version, and how many of the named
// changes the server build carries, naming none of them, since a line names a change only where its
// route is of a change the build lacks; a judge given no -named-changes has that line unmeasured.
func TestJudgeRecordsTheExtensionsAndTheNamedChanges(t *testing.T) {
	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, Extensions: []pgExtension{{Name: "vector", Version: "0.8.1"}}}
	ms := runJudgeMeasures(in)
	if m := measureByID(t, ms, "run.extension.vector"); m.Gated || m.Value == nil || !strings.Contains(m.Reason, "0.8.1") {
		t.Errorf("run.extension.vector is %+v, want an ungated line naming version 0.8.1", m)
	}
	ungatedUnmeasured(t, ms, "run.named_changes", "-named-changes")
	in.NamedChanges = []heldChange{{namedChange: namedChange{Name: "example/repo#1"}, Held: true}, {namedChange: namedChange{Name: "example/repo#2"}}}
	ms = runJudgeMeasures(in)
	ungatedValue(t, ms, "run.named_changes", 1)
	if m := measureByID(t, ms, "run.named_changes"); strings.Contains(m.Reason, "example/repo#1") || strings.Contains(m.Reason, "example/repo#2") {
		t.Errorf("run.named_changes gives %q, want no change named", m.Reason)
	}
}

// search.found_share is the replay's 2xx search answers that list at least one item over those that
// list their items, its basis that count; a run whose replay read no such answer has it unmeasured,
// and a run that drove no saved mix has no line.
func TestJudgeGivesTheShareOfSearchesThatFoundAnItem(t *testing.T) {
	run := func(r *searchFoundReading) []measure {
		return runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, SearchFound: r})
	}
	ms := run(&searchFoundReading{Answers: 10, Found: 7, Unlisted: 2})
	ungatedValue(t, ms, "search.found_share", 0.7)
	if m := measureByID(t, ms, "search.found_share"); m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: 7, Total: 10}) {
		t.Errorf("search.found_share has basis %+v, want 7 of 10", m.Basis)
	}
	ungatedUnmeasured(t, run(&searchFoundReading{Unlisted: 3}), "search.found_share", "no 2xx search answer")
	ungatedUnmeasured(t, run(&searchFoundReading{Unmeasured: "the run's mix holds no entry of the search family"}), "search.found_share", "no entry")
	if hasMeasure(run(nil), "search.found_share") {
		t.Error("a run that drove no saved mix has search.found_share")
	}
}

// report.json carries each reading's 1-minute series: the CPU and memory, each disk rate a second,
// the memory's components, the data cache, the backends by wait-event type and the search answers
// by minute, each with its points.
func TestReportCarriesEachReadingsMinuteSeries(t *testing.T) {
	ws := winStart
	in := readingsInput()
	in.Measured = reportWindow{From: ws, To: ws.Add(2 * time.Minute)}
	in.CPU = &cloudsqlCPUFile{Metric: cloudsqlCPUMetric, MemoryMetric: cloudsqlMemoryMetric,
		Points:       []cloudsqlCPUPoint{{At: ws.Add(time.Minute), Utilization: 0.4}, {At: ws.Add(2 * time.Minute), Utilization: 0.6}},
		MemoryPoints: []cloudsqlMemoryPoint{{At: ws.Add(time.Minute), Bytes: 20 << 30}}}
	in.CloudSQLIO.WriteBytes = cloudsqlRateOf(cloudsqlDiskWriteBytesMetric, []cloudsqlPoint{{At: ws.Add(time.Minute), Value: 120}, {At: ws.Add(2 * time.Minute), Value: 240}})
	in.CloudSQLIO.MemoryComponents = cloudsqlMemoryComponents{Metric: cloudsqlMemoryComponentsMetric, Components: []cloudsqlMemoryComponent{
		{Component: "Usage", MeanPct: 50, MaxPct: 50, Points: []cloudsqlGaugePoint{{At: ws.Add(time.Minute), Value: 50}}}}}
	in.CloudSQLIO.DataCache.HitRatioPoints = []cloudsqlGaugePoint{{At: ws.Add(time.Minute), Value: 0.9}}
	in.Activity = &pgActivityWindow{IntervalS: 60, Samples: []pgActivitySample{{At: ws.Add(5 * time.Second), Active: 3, Waiting: map[string]int{"IO": 2}}}}
	in.SearchMinutes = []searchMinute{{Minute: ws, Answers: 4, P95S: new(0.8), Degraded: 1}}
	b, err := json.Marshal(judgeReport(in, reportRun{}, runJudgeMeasures(in)))
	if err != nil {
		t.Fatal(err)
	}
	var rep report
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Readings == nil {
		t.Fatalf("report.json holds no readings: %s", b)
	}
	series := map[string][]cloudsqlGaugePoint{}
	for _, s := range rep.Readings.Series {
		series[s.ID] = s.Points
	}
	for id, want := range map[string]float64{
		"db.cpu.utilization": 0.4, "db.memory.total_usage": 20 << 30, "db.disk.write_bytes_per_s": 2, "db.memory.components.usage": 50,
		"db.data_cache.hit_ratio": 0.9, "db.backends.active": 3, "db.backends.waiting.IO": 2, "search.p95": 0.8, "search.degraded": 0.25,
	} {
		if points := series[id]; len(points) == 0 || math.Abs(points[0].Value-want) > 1e-9 {
			t.Errorf("readings.series %s is %+v, want its first point at %g", id, points, want)
		}
	}
}

// TestJudgePostsTheQueueCountsStatementBesideTheCPULines: the count's statement, as the window's
// pg_stat_statements read it, is posted right after the CPU lines, its calls and its total time,
// then the statements of the server's two recounts, each recount by itself, all
// ungated and judged as measured: a fixture whose reading holds the statements gives every
// line of the same fixture without them, the CPU lines and every statement line among them, the same
// value, state and reason, and the fixture without them holds their lines unmeasured.
func TestJudgePostsTheQueueCountsStatementBesideTheCPULines(t *testing.T) {
	t.Parallel()
	fixture := func(withStatement bool) judgeInput {
		in := readingsInput()
		in.CPU = &cloudsqlCPUFile{Source: cloudsqlCPUSource, Samples: 60, UtilizationP95: 0.5, UtilizationMax: 0.7}
		in.CPUFile, in.CPUMinutesExpected = cloudsqlCPUFileName, 60
		in.QueueCount = &pgQueueCount{Table: "search_items_queue", IntervalS: 1, Seconds: []queueCountSecond{{At: winStart, Count: 12}}, Missed: []time.Time{}}
		in.QueueCountStatements, in.RecountStatements = []rankedStatement{}, &recountStatements{Coverage: []rankedStatement{}, Upkeep: []rankedStatement{}}
		if withStatement {
			in.RecountStatements.Coverage = []rankedStatement{{QueryID: 10, CallsIncrease: 6, TotalExecTimeIncrease: 900, SharedBlksReadIncrease: 70}}
			in.RecountStatements.Upkeep = []rankedStatement{{QueryID: 11, CallsIncrease: 1, TotalExecTimeIncrease: 60000, SharedBlksReadIncrease: 5000},
				{QueryID: 12, CallsIncrease: 1, TotalExecTimeIncrease: 40, SharedBlksReadIncrease: 2}}
			count := rankedStatement{QueryID: 9, Query: "select count(*) from search_items_queue", CallsIncrease: 3600, TotalExecTimeIncrease: 1800, RowsIncrease: 3600}
			in.QueueCountStatements = []rankedStatement{count}
			in.Statements = append(in.Statements, count)
		}
		return in
	}
	with, without := runJudgeMeasures(fixture(true)), runJudgeMeasures(fixture(false))
	cpu := slices.IndexFunc(with, func(m measure) bool { return m.ID == measureDBCPUMax })
	var next []string
	recounts := map[string]float64{
		"db.search_coverage_recount.calls": 6, "db.search_coverage_recount.total_exec_time": 900, "db.search_coverage_recount.shared_blks_read": 70,
		"db.search_upkeep_recount.calls": 2, "db.search_upkeep_recount.total_exec_time": 60040, "db.search_upkeep_recount.shared_blks_read": 5002,
	}
	for _, m := range with[cpu+1 : min(cpu+9, len(with))] {
		next = append(next, m.ID)
	}
	if want := []string{"db.search_items_queue.count.calls", "db.search_items_queue.count.total_exec_time",
		"db.search_coverage_recount.calls", "db.search_coverage_recount.total_exec_time", "db.search_coverage_recount.shared_blks_read",
		"db.search_upkeep_recount.calls", "db.search_upkeep_recount.total_exec_time", "db.search_upkeep_recount.shared_blks_read"}; cpu < 0 || !slices.Equal(next, want) {
		t.Fatalf("the lines after the CPU lines are %v, want %v", next, want)
	}
	ungatedValue(t, with, "db.search_items_queue.count.calls", 3600)
	ungatedValue(t, with, "db.search_items_queue.count.total_exec_time", 1800)
	if m := measureByID(t, with, "db.search_items_queue.count.total_exec_time"); m.Unit != unitMilliseconds {
		t.Errorf("the count's total time is in %q, want ms", m.Unit)
	}
	ungatedUnmeasured(t, without, "db.search_items_queue.count.calls", "pg_stat_statements holds no call")
	ungatedUnmeasured(t, without, "db.search_items_queue.count.total_exec_time", "pg_stat_statements holds no call")
	for id, want := range recounts {
		ungatedValue(t, with, id, want)
		ungatedUnmeasured(t, without, id, "pg_stat_statements holds no statement of ")
	}
	for _, m := range without {
		if _, recount := recounts[m.ID]; recount || m.ID == "db.search_items_queue.count.calls" || m.ID == "db.search_items_queue.count.total_exec_time" {
			continue
		}
		if got := measureByID(t, with, m.ID); !reflect.DeepEqual(got, m) {
			t.Errorf("%s is %+v with the count's statement, want %+v as without it", m.ID, got, m)
		}
	}
}

// The judge reads the step's related-checks.json and reports, ungated, the cross-project leg's
// p50, p95 and p99 by nearest rank over the rows with a leg time, its dropped share over the rows
// with a dropped flag (a row with none ran no leg), and each drop reason's count. A file without a
// column holds the lines it feeds unmeasured, naming the column, and a step without the file holds
// them unmeasured too.
func TestJudgeReportsTheRelatedChecksCrossProjectLeg(t *testing.T) {
	judge := func(related any) []measure {
		t.Helper()
		dir := judgeInputFixture(t)
		readAssembledInput(t, dir)
		if related != nil {
			writeJudgeStepJSON(t, dir, relatedChecksFile, related)
		}
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		return runJudgeMeasures(in)
	}
	rows := [][]any{}
	for ms := 100; ms <= 800; ms += 100 {
		rows = append(rows, []any{"PROJ-1", ms, false, nil})
	}
	rows = append(rows, []any{"PROJ-2", 900, true, "read_failed"}, []any{"PROJ-3", nil, true, "no_connection"},
		[]any{"PROJ-4", nil, nil, nil}, []any{"PROJ-5", nil, nil, nil})
	ms := judge(map[string]any{"columns": []string{"project_key", "cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"}, "rows": rows})
	for id, want := range map[string]float64{
		"search.related.cross_project_leg.p50": 0.5, "search.related.cross_project_leg.p95": 0.9, "search.related.cross_project_leg.p99": 0.9,
		"search.related.cross_project_leg.dropped_share":           0.2,
		"search.related.cross_project_leg.drop_reason.read_failed": 1, "search.related.cross_project_leg.drop_reason.no_connection": 1,
		"search.related.cross_project_leg.drop_reason.grace_ended": 0, "search.related.cross_project_leg.drop_reason.slot_wait": 0,
	} {
		if m := measureByID(t, ms, id); m.Gated || m.State != measurePass || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 {
			t.Errorf("%s is %+v (value %v), want an ungated %g", id, m, shown(m.Value), want)
		}
	}
	if m := measureByID(t, ms, "search.related.cross_project_leg.dropped_share"); m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: 2, Total: 10}) {
		t.Errorf("the dropped share's basis is %+v, want 2 of the 10 legs", m.Basis)
	}

	base := judge(map[string]any{"columns": []string{"project_key"}, "rows": [][]any{{"PROJ-1"}}})
	for id, column := range map[string]string{
		"search.related.cross_project_leg.p95": "cross_project_ms", "search.related.cross_project_leg.dropped_share": "cross_project_dropped",
		"search.related.cross_project_leg.drop_reason": "cross_project_drop_reason",
	} {
		if m := measureByID(t, base, id); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, column) {
			t.Errorf("a build without %s gives %s %+v, want it unmeasured naming the column", column, id, m)
		}
	}
	if m := measureByID(t, judge(nil), "search.related.cross_project_leg.p50"); m.State != measureUnmeasured || !strings.Contains(m.Reason, relatedChecksFile) {
		t.Errorf("a step without %s gives %+v, want it unmeasured naming the file", relatedChecksFile, m)
	}
}

// TestTheJudgePostsTheLogsBytesAndItsCheckpoints: beside the limits and never gated, since the disk can be
// a shape's limit where the CPU is not; a step without them says so.
func TestTheJudgePostsTheLogsBytesAndItsCheckpoints(t *testing.T) {
	ms := judgeDiagnostics(judgeInput{StatementsWindowS: 3600, Writes: &pgWritesWindow{InstanceWALBytes: 450e9, CheckpointsTimed: 2, CheckpointsRequested: 640}})
	ungatedValue(t, ms, "db.wal.bytes.mean", 125e6)
	ungatedValue(t, ms, "db.checkpoints.requested", 640)
	ungatedValue(t, ms, "db.checkpoints.timed", 2)
	for _, id := range []string{"db.wal.bytes.mean", "db.checkpoints.requested", "db.checkpoints.timed"} {
		ungatedUnmeasured(t, judgeDiagnostics(judgeInput{}), id, "holds no writes of the window")
	}
}

func TestDiskWritesNeedBothReadingsInEveryStoredRunMinute(t *testing.T) {
	var original cloudsqlIOFile
	b, err := os.ReadFile("testdata/run-minutes/io.json")
	if err != nil || json.Unmarshal(b, &original) != nil {
		t.Fatalf("read stored disk minutes: %v", err)
	}
	limits := diskLimits{WriteIOPS: 60000, WriteMiBps: 600}
	for _, part := range []string{"complete", "operations", "bytes", "duplicate", "over with gap"} {
		t.Run(part, func(t *testing.T) {
			f := original
			f.WriteOps.Points = slices.Clone(f.WriteOps.Points)
			f.WriteBytes.Points = slices.Clone(f.WriteBytes.Points)
			missing := f.WriteOps.Points[7].At.Format(time.RFC3339)
			switch part {
			case "operations":
				f.WriteOps.Points = slices.Delete(f.WriteOps.Points, 7, 8)
			case "bytes":
				f.WriteBytes.Points = slices.Delete(f.WriteBytes.Points, 7, 8)
			case "duplicate":
				f.WriteOps.Points[7] = f.WriteOps.Points[6]
			case "over with gap":
				f.WriteOps.Points[0].Delta = 60001 * 60
				f.WriteBytes.Points = slices.Delete(f.WriteBytes.Points, 7, 8)
			}
			m := writeLimitVoidMeasure(&f, limits, reportWindow{From: f.WindowStart, To: f.WindowEnd})
			if part == "complete" {
				if m.State != measurePass {
					t.Fatalf("15 of 15 stored minutes: %+v", m)
				}
			} else if m.State != measureUnmeasured || !strings.Contains(m.Reason, missing) {
				t.Fatalf("missing %s at %s: %+v, want unmeasured naming the minute", part, missing, m)
			}
		})
	}
}

func TestCloudSQLCPUChecksMinuteIdentityNotSampleCount(t *testing.T) {
	start := time.Date(2026, 12, 29, 10, 19, 46, 284880077, time.UTC)
	cpu := cloudsqlCPUFile{Source: cloudsqlCPUSource, WindowStart: start, WindowEnd: start.Add(15 * time.Minute),
		Samples: 15, UtilizationP95: 0.5, UtilizationMax: 0.5}
	for i := 1; i <= 15; i++ {
		cpu.Points = append(cpu.Points, cloudsqlCPUPoint{At: start.Add(time.Duration(i) * time.Minute).Truncate(time.Second), Utilization: 0.5})
	}
	window := reportWindow{From: start, To: start.Add(15 * time.Minute)}
	if m := cpuMeasures(&cpu, cloudsqlCPUFileName, 15, window)[0]; m.State != measurePass {
		t.Fatalf("complete minutes: %+v", m)
	}
	cpu.Points[7] = cpu.Points[6]
	for _, m := range cpuMeasures(&cpu, cloudsqlCPUFileName, 15, window) {
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, "2026-12-29T10:27:46Z") {
			t.Errorf("duplicate replaces a missing minute: %+v", m)
		}
	}
}

func TestCloudSQLCPUWithAGapKeepsAMeasuredLimitFailure(t *testing.T) {
	w := reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)}
	cpu := &cloudsqlCPUFile{Source: cloudsqlCPUSource, Samples: 1, UtilizationP95: 0.99, UtilizationMax: 0.99,
		Points: []cloudsqlCPUPoint{{At: winStart.Add(time.Minute), Utilization: 0.99}}}
	ms := cpuMeasures(cpu, cloudsqlCPUFileName, 2, w)
	if ms[0].State != measureUnmeasured || ms[1].State != measureFail {
		t.Fatalf("a measured high minute and a missing minute: %+v", ms)
	}
	for _, m := range ms {
		if !strings.Contains(m.Reason, stampUTC(w.To)) {
			t.Errorf("the missing minute is not named: %+v", m)
		}
	}
}

func TestSearchRequestLinesNeedNinetyNinePointFivePercentOfDriverSearches(t *testing.T) {
	for _, lines := range []int64{200, 199, 198} {
		in := judgeInput{RequestLines: []requestLineCount{{Method: "GET", Route: "/api/v1/search", Requests: 200, Lines: lines}}}
		m := measureByID(t, runJudgeMeasures(in), "void.search.GET /api/v1/search.request_lines")
		want := measurePass
		if lines == 198 {
			want = measureFail
		}
		if m.State != want || m.Value == nil || *m.Value != float64(lines)/200 || m.Basis == nil || m.Basis.Total != 200 {
			t.Errorf("%d lines: %+v, want %s and its share of the 200 sent searches", lines, m, want)
		}
	}
}

func TestMissingServerMetricsVoidEvenWhenAnotherLimitFails(t *testing.T) {
	start := winStart
	for _, seconds := range []int{10, 15} {
		dir := judgeInputFixture(t)
		rec := judgeProcessRecord{Pod: "dispatch-a", Address: "10.0.0.1", StartTime: start.Add(-time.Hour)}
		for s := -5; s <= 30*60+5; s += 5 {
			if s > 5 && s < 5+seconds {
				continue
			}
			rec.Scrapes = append(rec.Scrapes, processScrape{At: start.Add(time.Duration(s) * time.Second), Series: map[string]float64{"requests_count": float64(s + 10)}})
		}
		if err := writeIndentedJSON(filepath.Join(dir, judgeProcessesFile), rec); err != nil {
			t.Fatal(err)
		}
		j := readAssembledInput(t, dir)
		in := judgeInput{Window: j.Window, Void: j.Void, CPU: &cloudsqlCPUFile{Samples: 60, UtilizationMax: 0.99}, CPUFile: podCPUFileName}
		m := measureByID(t, runJudgeMeasures(in), "void.server_metrics")
		want := measurePass
		if seconds == 15 {
			want = measureFail
		}
		if m.State != want || (want == measureFail && (!strings.Contains(m.Reason, "dispatch-a") || !strings.Contains(m.Reason, "2026-12-01T12:00:05Z"))) {
			t.Errorf("%d-second gap: %+v, want %s naming server and time", seconds, m, want)
		}
	}
}

func TestCloudSQLCPUUsesTheRunWindowWhenTheFileOmitsItsBounds(t *testing.T) {
	w := reportWindow{From: winStart, To: winStart.Add(15 * time.Minute)}
	cpu := &cloudsqlCPUFile{Source: cloudsqlCPUSource, Samples: 15, UtilizationP95: 0.4, UtilizationMax: 0.4}
	in := judgeInput{Measured: w, CPU: cpu, CPUFile: cloudsqlCPUFileName, CPUMinutesExpected: 15}
	m := measureByID(t, runJudgeMeasures(in), measureDBCPUP95)
	if m.State != measureUnmeasured || !strings.Contains(m.Reason, stampUTC(winStart.Add(time.Minute))) {
		t.Fatalf("CPU file with no minute points: %+v", m)
	}
}

func TestServerMetricsDetectRestartAndTrailingGaps(t *testing.T) {
	ws, we := winStart, winStart.Add(time.Minute)
	for _, shape := range []string{"complete", "restart", "stopped scraping", "missing at start"} {
		t.Run(shape, func(t *testing.T) {
			var scrapes []processScrape
			for s := -5; s <= 65; s += 5 {
				if shape == "stopped scraping" && s > 30 || shape == "missing at start" && s < 20 {
					continue
				}
				scrapes = append(scrapes, processScrape{At: ws.Add(time.Duration(s) * time.Second), Series: map[string]float64{"count": float64(s + 10)}})
			}
			procs := []dispatchProcess{{Pod: "server-a", Address: "10.0.0.1", Scrapes: scrapes}}
			if shape == "restart" {
				procs = []dispatchProcess{
					{Pod: "server-a", Address: "10.0.0.1", Ended: true, Scrapes: scrapes[:4]},
					{Pod: "server-a", Address: "10.0.0.1", Scrapes: scrapes[7:]},
				}
			}
			r := serverMetricsOf(procs, ws, we)
			want := 1
			if shape == "complete" {
				want = 0
			}
			if len(r.Gaps) != want {
				t.Fatalf("%s: %+v, want %d gap", shape, r, want)
			}
		})
	}
}

func TestServerMetricsGapCountsOnlyTimeInsideTheRunWindow(t *testing.T) {
	ws, we := winStart, winStart.Add(time.Minute)
	var scrapes []processScrape
	for s := -20; s <= 80; s += 5 {
		if s > -20 && s < 5 || s > 50 && s < 80 {
			continue
		}
		scrapes = append(scrapes, processScrape{At: ws.Add(time.Duration(s) * time.Second), Series: map[string]float64{"count": float64(s + 20)}})
	}
	r := serverMetricsOf([]dispatchProcess{{Pod: "server-a", Scrapes: scrapes}}, ws, we)
	if len(r.Gaps) != 0 {
		t.Fatalf("only 5 seconds at the start and 10 seconds at the end are missing: %+v", r)
	}
}

func TestJudgeReportsOverScheduledMinutesWithoutGatingThem(t *testing.T) {
	for _, sent := range []int64{104, 106} {
		step := writeJudgeStep(t, nil)
		var input judgeInputJSON
		if err := readJSONFile(filepath.Join(step, judgeInputFile), &input); err != nil {
			t.Fatal(err)
		}
		input.Run.Schedule = &mixScheduleRecord{Minutes: []mixScheduleMinute{{Minute: 7, At: winStart, Offered: 100, Sent: sent}}}
		if err := writeIndentedJSON(filepath.Join(step, judgeInputFile), input); err != nil {
			t.Fatal(err)
		}
		in, run, err := readJudgeInput(step)
		if err != nil {
			t.Fatal(err)
		}
		ms := judgeDiagnostics(in)
		id := "schedule.replay.minute.7.over"
		if sent == 104 {
			if hasMeasure(ms, id) {
				t.Fatal("104% minute reported as above 105%")
			}
			continue
		}
		m := measureByID(t, ms, id)
		if m.Gated || m.Value == nil || *m.Value != 1.06 || strings.HasPrefix(m.ID, "void.") ||
			!strings.Contains(renderReportMarkdown(report{Run: run, Measures: ms}), "1.060") {
			t.Fatalf("106%% minute diagnostic: %+v", m)
		}
	}
}
