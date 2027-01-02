package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestTheWindowsUnstampedCountIsMeasuredWhereTheWindowIs(t *testing.T) {
	t.Parallel()
	const unstampedOf = 2
	series := func(n int) map[string]float64 {
		d := map[string]float64{}
		socket := map[string]string{"path": string(events.DeliveredSocket)}
		histObs(d, liveDeliveryMetric, socket, slices.Repeat([]float64{0.1}, n)...)
		d[metricKey(events.LiveDeliveryUnstampedMetric, socket)] = float64(unstampedOf * n)
		return d
	}
	scrape := func(intervals int, n int) processScrape {
		at := winStart.Add(time.Duration(intervals) * judgeScrapeInterval)
		return processScrape{At: at, CompletedAt: at, Series: series(n)}
	}
	const otherLines = "msg=\"dispatch: roles\" roles=all shared=32 rooms=4 connections=87\n"
	finalLog := func(complete bool) string {
		var b strings.Builder
		b.WriteString(otherLines)
		final := series(40)
		for key, value := range final {
			fmt.Fprintf(&b, "msg=%q\n", fmt.Sprintf("dispatch: final metrics %s %g", key, value))
		}
		fmt.Fprintf(&b, "msg=\"dispatch: final metrics end\" lines=%d complete=%t\n", len(final), complete)
		return b.String()
	}
	completeLog, incompleteLog := finalLog(true), finalLog(false)
	windowEnd := winStart.Add(4 * judgeScrapeInterval)
	drained := []processScrape{scrape(0, 10)}
	for i := 1; winStart.Add(time.Duration(i) * judgeScrapeInterval).Before(windowEnd.Add(finalScrapeDrain + judgeScrapeInterval)); i++ {
		drained = append(drained, scrape(i, 40))
	}
	before := drained[:len(drained)-1]

	for _, c := range []struct {
		name       string
		record     judgeProcessRecord
		log        string
		wantCount  float64
		unmeasured bool
		byScrape   bool
	}{
		{name: "record without scrapes", unmeasured: true},
		{name: "log without scrapes", log: otherLines, unmeasured: true},
		{name: "complete final without scrapes", record: judgeProcessRecord{Ended: true}, log: completeLog, unmeasured: true},
		{name: "no baseline", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(1, 40)}}, log: completeLog, unmeasured: true},
		{name: "stale baseline", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(-3, 10), scrape(1, 40)}}, log: completeLog, unmeasured: true},
		{name: "incomplete final", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, log: incompleteLog, wantCount: 30, unmeasured: true},
		{name: "missing final", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, wantCount: 10, unmeasured: true},
		{name: "missing final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, wantCount: 30, byScrape: true},
		{name: "a log with no final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, log: otherLines, wantCount: 30, byScrape: true},
		{name: "a process still up whose log has no final, scraped after the drain", record: judgeProcessRecord{Scrapes: drained}, log: otherLines, wantCount: 30, byScrape: true},
		{name: "a process still up whose log has no final, last scraped in the drain", record: judgeProcessRecord{Scrapes: before}, log: otherLines, wantCount: 30, unmeasured: true},
		{name: "incomplete final, scraped after the drain", record: judgeProcessRecord{Ended: true, Scrapes: drained}, log: incompleteLog, wantCount: 30, byScrape: true},
		{name: "missing final, last scraped in the drain", record: judgeProcessRecord{Ended: true, Scrapes: before}, wantCount: 30, unmeasured: true},
		{name: "lost scrape", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(3, 40)}}, wantCount: 30, unmeasured: true},
		{name: "late first scrape", record: judgeProcessRecord{StartTime: winStart.Add(judgeScrapeInterval), Scrapes: []processScrape{scrape(4, 40)}}, wantCount: 40, unmeasured: true},
		{name: "counter reset", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(1, 20), scrape(2, 5), scrape(3, 8)}}, log: otherLines, wantCount: 10, unmeasured: true},
		{name: "measured record", record: judgeProcessRecord{Scrapes: []processScrape{scrape(0, 10), scrape(1, 40)}}, wantCount: 30},
		{name: "measured log", record: judgeProcessRecord{Ended: true, Scrapes: []processScrape{scrape(0, 10), scrape(1, 20)}}, log: completeLog, wantCount: 30},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, withOther := range []bool{false, true} {
				name := "alone"
				if withOther {
					name = "with measured process"
				}
				t.Run(name, func(t *testing.T) {
					dir := t.TempDir()
					r := c.record
					r.Address = "10.0.0.1:8080"
					if c.log != "" {
						r.FinalLog = "process.log"
						if err := os.WriteFile(filepath.Join(dir, r.FinalLog), []byte(c.log), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					records := []judgeProcessRecord{r}
					wantCount := c.wantCount
					if withOther {
						records = append(records, judgeProcessRecord{Address: "10.0.0.2:8080",
							Scrapes: []processScrape{scrape(0, 3), scrape(1, 8)}})
						wantCount += 5
					}
					var encoded strings.Builder
					enc := json.NewEncoder(&encoded)
					for _, record := range records {
						if err := enc.Encode(record); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), []byte(encoded.String()), 0o600); err != nil {
						t.Fatal(err)
					}
					procs, err := readEnvoyProcesses(dir)
					if err != nil {
						t.Fatal(err)
					}
					window := sampleWindow(winStart, windowEnd, procs, judgeScrapeInterval)
					if window.Unmeasured != c.unmeasured {
						t.Errorf("window unmeasured = %t (%s), want %t", window.Unmeasured, window.Reason, c.unmeasured)
					}
					if h := aggregateHistogram(window.Delta, liveDeliveryMetric, keepDeliveryPath(events.DeliveredSocket)); h.Count != wantCount {
						t.Errorf("the histogram counts %g deliveries, want %g", h.Count, wantCount)
					}
					measures := runJudgeMeasures(judgeInput{Window: window})
					m := measureByID(t, measures, measureLiveUnstamped)
					if c.unmeasured && (m.State != measureUnmeasured || m.Value != nil || m.Gated) {
						t.Errorf("live.unstamped is %+v, want it ungated and unmeasured", m)
					}
					if !c.unmeasured && (m.Value == nil || *m.Value != unstampedOf*wantCount || m.State != measurePass || m.Gated) {
						t.Errorf("live.unstamped is %+v, want an ungated count of %g", m, unstampedOf*wantCount)
					}
					named := slices.ContainsFunc(measures, func(m measure) bool {
						return m.ID == measureLastScrapeAfterWindow+".10.0.0.1:8080" && *m.Value == finalScrapeDrain.Seconds() && strings.Contains(m.Reason, "10.0.0.1:8080")
					})
					if named != c.byScrape {
						t.Errorf("the report names the process that its last scrape stands for: %t, want %t (%+v)", named, c.byScrape, window.ByScrape)
					}
					if c.unmeasured {
						if m := measureByID(t, measures, liveP99ID(events.DeliveredSocket)); m.State != measureUnmeasured || m.Value != nil {
							t.Errorf("the unusable histogram gives %+v, want an unmeasured percentile", m)
						}
					}
				})
			}
		})
	}
}

func TestHistogramEdgesCannotSupplyTheResultsSampleFloor(t *testing.T) {
	t.Parallel()
	end := winStart.Add(2 * judgeScrapeInterval)
	for _, tc := range []struct {
		name     string
		warmup   int
		inside   int
		cooldown int
		measured bool
	}{
		{name: "one warmup and 999 measured", warmup: 1, inside: 999},
		{name: "one cooldown and 999 measured", inside: 999, cooldown: 1},
		{name: "1000 measured with warmup", warmup: 1, inside: 1000, measured: true},
		{name: "1000 exact-window requests", inside: 1000, measured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := func(at time.Time, n int) processScrape {
				series := map[string]float64{}
				httpObs(series, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, n)...)
				return processScrape{At: at, CompletedAt: at, Series: series}
			}
			scrapes := []processScrape{snapshot(winStart.Add(-time.Second), 0)}
			for i := range 4 {
				n := tc.warmup
				if i >= 2 {
					n += tc.inside
				}
				if i == 3 {
					n += tc.cooldown
				}
				scrapes = append(scrapes, snapshot(winStart.Add(time.Duration(1+4*i)*time.Second), n))
			}
			p := dispatchProcess{Address: "10.0.0.1:8080", Scrapes: scrapes}
			window := sampleWindow(winStart, end, []dispatchProcess{p}, judgeScrapeInterval)
			if window.Unmeasured {
				t.Fatalf("bounded scrapes are usable: %s", window.Reason)
			}
			if h := aggregateHistogram(window.Delta, httpDurationMetric, keepResults); h.Count != float64(tc.warmup+tc.inside+tc.cooldown) {
				t.Errorf("the full histogram lost traffic: %+v", h)
			}
			measures := resultsMeasures(judgeInput{Window: window, ResultsMix: true})
			for _, id := range []string{measureResultsP95, measureResultsP99, measureResults5xx} {
				m := measureByID(t, measures, id)
				if tc.measured {
					if m.State != measurePass {
						t.Errorf("%s = %+v, want a pass with 1000 guaranteed window requests", id, m)
					}
				} else if m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "999") {
					t.Errorf("%s = %+v, want unmeasured with only 999 guaranteed requests", id, m)
				}
			}
		})
	}
}

func TestHistogramEdgesKeepAmbiguousPercentilesUnmeasured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		good    int
		bad     int
		outside int
		state   measureState
	}{
		{name: "bounded pass", good: 1000, outside: 1, state: measurePass},
		{name: "bounded failure", good: 900, bad: 100, outside: 1, state: measureFail},
		{name: "outside good can mask failure", good: 950, bad: 50, outside: 1, state: measureUnmeasured},
		{name: "outside slow can imply failure", good: 950, bad: 51, outside: 1, state: measureUnmeasured},
		{name: "no guaranteed observation", good: 1, outside: 1, state: measureUnmeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delta := map[string]float64{}
			httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, tc.good)...)
			httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{2}, tc.bad)...)
			count := metricKey(httpDurationMetric+"_count", map[string]string{"method": "GET", "route": resultsV1, "code": "2xx"})
			window := windowSeries{Delta: delta, Outside: map[string]float64{count: float64(tc.outside)}}
			m := percentileMeasure(measureResultsP95, window.histogram(httpDurationMetric, keepResults), 0.95, resultsP95Limit)
			if m.State != tc.state || !strings.Contains(m.Reason, "outside") {
				t.Errorf("bounded percentile = %+v, want %s naming the outside bound", m, tc.state)
			}
		})
	}
}

func TestHistogramBoundsPreserveDeployAndHubSampleFloors(t *testing.T) {
	t.Parallel()
	for _, inside := range []int{99, 100} {
		t.Run(fmt.Sprint(inside), func(t *testing.T) {
			delta := map[string]float64{}
			httpObs(delta, "POST", "/api/v1/deploys", "2xx", slices.Repeat([]float64{0.1}, inside+1)...)
			histObs(delta, hubRecomputeMetric, nil, slices.Repeat([]float64{0.1}, inside+1)...)
			outside := map[string]float64{
				metricKey(httpDurationMetric+"_count", map[string]string{"method": "POST", "route": "/api/v1/deploys", "code": "2xx"}): 1,
				metricKey(hubRecomputeMetric+"_count", nil): 1,
			}
			window := windowSeries{Delta: delta, Outside: outside}
			deploy := measureByID(t, deployMeasures(judgeInput{Window: window, DeployMix: true}), measureDeployP95)
			hub := hubPercentile(window, hubRecomputeMetric, measureHubRecomputeP95, 0.95, hubRecomputeP95Limit)
			for _, m := range []measure{deploy, hub} {
				want := measureUnmeasured
				if inside == 100 {
					want = measurePass
				}
				if m.State != want || !strings.Contains(m.Reason, "outside") {
					t.Errorf("%s = %+v, want %s with the outside bound", m.ID, m, want)
				}
			}
		})
	}
}

func TestHistogramErrorRateBoundsRefuseAnAmbiguousPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		good    int
		bad     int
		outside int
		state   measureState
	}{
		{name: "bounded zero errors", good: 1000, outside: 1, state: measurePass},
		{name: "bounded failure", good: 998, bad: 2, outside: 1, state: measureFail},
		{name: "outside success masks error", good: 999, bad: 1, outside: 1, state: measureUnmeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delta := map[string]float64{}
			httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, tc.good)...)
			httpObs(delta, "GET", resultsV1, "5xx", slices.Repeat([]float64{0.1}, tc.bad)...)
			count := metricKey(httpDurationMetric+"_count", map[string]string{"method": "GET", "route": resultsV1, "code": "2xx"})
			m := errorShareMeasure(measureResults5xx, windowSeries{Delta: delta, Outside: map[string]float64{count: float64(tc.outside)}}, keepResults, errorShareLimitFamily)
			if m.State != tc.state || !strings.Contains(m.Reason, "outside") {
				t.Errorf("error share = %+v, want %s with outside bound", m, tc.state)
			}
		})
	}
}

func TestHistogramUnknownCollectionEdgesStayUnknown(t *testing.T) {
	t.Parallel()
	series := func(n int) map[string]float64 {
		delta := map[string]float64{}
		httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, n)...)
		return delta
	}
	for _, tc := range []struct {
		name  string
		first processScrape
	}{
		{name: "legacy missing completion", first: processScrape{At: winStart, Series: series(1)}},
		{name: "collection crosses start", first: processScrape{At: winStart.Add(-time.Second), CompletedAt: winStart.Add(time.Second), Series: series(1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := winStart.Add(judgeScrapeInterval)
			p := dispatchProcess{Address: "api", Scrapes: []processScrape{tc.first, {At: end, CompletedAt: end, Series: series(1001)}}}
			window := sampleWindow(winStart, end, []dispatchProcess{p}, judgeScrapeInterval)
			if !window.Unmeasured {
				t.Errorf("unknown baseline was measured: %+v", window)
			}
			if h := aggregateHistogram(window.Delta, httpDurationMetric, keepResults); h.Count != 1000 {
				t.Errorf("unknown baseline discarded observed traffic: %+v", h)
			}
			for _, m := range resultsMeasures(judgeInput{Window: window, ResultsMix: true}) {
				if m.Gated && (m.State != measureUnmeasured || m.Value != nil) {
					t.Errorf("unknown baseline gave %+v", m)
				}
			}
		})
	}
}

func TestFinalHistogramCountsCannotSupplyTheResultsSampleFloor(t *testing.T) {
	t.Parallel()
	end := winStart.Add(2 * judgeScrapeInterval)
	for _, inside := range []int{999, 1000} {
		t.Run(fmt.Sprint(inside), func(t *testing.T) {
			series := func(n int) map[string]float64 {
				delta := map[string]float64{}
				httpObs(delta, "GET", resultsV1, "2xx", slices.Repeat([]float64{0.1}, n)...)
				return delta
			}
			p := dispatchProcess{
				Address: "api", Ended: true,
				Scrapes: []processScrape{
					{At: winStart, CompletedAt: winStart, Series: series(0)},
					{At: end.Add(-judgeScrapeInterval), CompletedAt: end.Add(-judgeScrapeInterval), Series: series(inside)},
				},
				Final: &finalMetrics{Series: series(inside + 1), Complete: true},
			}
			window := sampleWindow(winStart, end, []dispatchProcess{p}, judgeScrapeInterval)
			if window.Unmeasured {
				t.Fatalf("complete final record lost its bounded interior population: %s", window.Reason)
			}
			h := window.histogram(httpDurationMetric, keepResults)
			if h.Count != float64(inside+1) || h.guaranteedCount() != float64(inside) {
				t.Errorf("final histogram = %+v, want %d retained and %d guaranteed", h, inside+1, inside)
			}
			m := measureByID(t, resultsMeasures(judgeInput{Window: window, ResultsMix: true}), measureResultsP95)
			want := measureUnmeasured
			if inside == 1000 {
				want = measurePass
			}
			if m.State != want || !strings.Contains(m.Reason, "outside") {
				t.Errorf("final results p95 = %+v, want %s with outside bound", m, want)
			}
		})
	}
}

const finalSettingAddress = "10.0.0.1:8766"

func finalSettingStep(t *testing.T, record judgeProcessRecord, listing string) string {
	t.Helper()
	dir := t.TempDir()
	record.Address, record.Pod, record.FinalLog = finalSettingAddress, "dispatch-a", "final-metrics-dispatch-a.log"
	writeJudgeStepJSON(t, dir, judgeProcessesFile, record)
	for name, text := range map[string]string{
		record.FinalLog:     `time=2026-12-01T11:59:00Z level=INFO msg="dispatch: serving"` + "\n",
		podsWindowStartFile: listing,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func finalSettingListing(pod, extraEnv string) string {
	return fmt.Sprintf(`{"metadata":{"resourceVersion":"100"},"items":[{"metadata":{"name":%q,"labels":{"dispatch-loadtest/role":"dispatch"}},`+
		`"spec":{"containers":[{"name":"envoy-dispatch","env":[{"name":"DISPATCH_LISTEN_HOST","value":"0.0.0.0"}%s]}]}}]}`, pod, extraEnv)
}

func issueReadScrape(intervals, n int) processScrape {
	at := winStart.Add(time.Duration(intervals) * judgeScrapeInterval)
	series := map[string]float64{}
	httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, n)...)
	return processScrape{At: at, CompletedAt: at, Series: series}
}

// A process whose pod ran without DISPATCH_FINAL_METRICS_LOG, as every pod of a build that does not
// define it does, writes no final metrics line by design: the window ends that process at its last
// scrape and stays measured, the window's record names the process and that scrape, and a window
// measure's reason says so, while a measure with no request keeps its own reason.
func TestAProcessRunWithoutTheFinalMetricsSettingEndsAtItsLastScrape(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		record judgeProcessRecord
		lastAt string
	}{
		{"alive through the drain", judgeProcessRecord{Scrapes: []processScrape{
			issueReadScrape(0, 0), issueReadScrape(1, 400), issueReadScrape(2, 1000), issueReadScrape(3, 1000)}}, "2026-12-01T12:00:15Z"},
		{"ended in the window", judgeProcessRecord{Ended: true, Scrapes: []processScrape{
			issueReadScrape(0, 0), issueReadScrape(1, 400)}}, "2026-12-01T12:00:05Z"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			procs, err := readEnvoyProcesses(finalSettingStep(t, c.record, finalSettingListing("dispatch-a", "")))
			if err != nil {
				t.Fatal(err)
			}
			window := sampleWindow(winStart, winStart.Add(2*judgeScrapeInterval), procs, judgeScrapeInterval)
			if window.Unmeasured {
				t.Fatalf("the window is unmeasured: %s", window.Reason)
			}
			lastAt, err := time.Parse(time.RFC3339, c.lastAt)
			if err != nil {
				t.Fatal(err)
			}
			if len(window.ScrapeEnds) != 1 || window.ScrapeEnds[0].Address != finalSettingAddress || !window.ScrapeEnds[0].At.Equal(lastAt) {
				t.Errorf("the window's scrape ends are %+v, want only %s at %s", window.ScrapeEnds, finalSettingAddress, c.lastAt)
			}
			measures := runJudgeMeasures(judgeInput{Window: window, Families: []routeClass{{familyIssueRead, kindRead}, {familyComments, kindRead}}})
			m := measureByID(t, measures, "family.issue-read.read.p95")
			if m.State != measurePass {
				t.Errorf("%s is %+v, want a pass", m.ID, m)
			}
			for _, want := range []string{finalSettingAddress, "DISPATCH_FINAL_METRICS_LOG", "last scrape", c.lastAt} {
				if !strings.Contains(m.Reason, want) {
					t.Errorf("%s's reason %q does not name %s", m.ID, m.Reason, want)
				}
			}
			if m := measureByID(t, measures, "family.comments.read.p95"); m.Reason != "no request in the window" {
				t.Errorf("%s with no request has the reason %q, want no request in the window", m.ID, m.Reason)
			}
		})
	}
}

// A process whose pod ran with DISPATCH_FINAL_METRICS_LOG=1, or whose pod no listing of the step
// names, owed or may have owed a final metrics line, so ending with no complete one leaves the
// window unmeasured.
func TestAMissingFinalLineThatWasOrMayHaveBeenOwedLeavesTheWindowUnmeasured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, listing string }{
		{"the pod ran with the setting", finalSettingListing("dispatch-a", `,{"name":"DISPATCH_FINAL_METRICS_LOG","value":"1"}`)},
		{"no listing names the pod", finalSettingListing("dispatch-b", "")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			record := judgeProcessRecord{Scrapes: []processScrape{
				issueReadScrape(0, 0), issueReadScrape(1, 400), issueReadScrape(2, 1000), issueReadScrape(3, 1000)}}
			procs, err := readEnvoyProcesses(finalSettingStep(t, record, c.listing))
			if err != nil {
				t.Fatal(err)
			}
			window := sampleWindow(winStart, winStart.Add(2*judgeScrapeInterval), procs, judgeScrapeInterval)
			if !window.Unmeasured || !strings.Contains(window.Reason, "no complete final metrics line") || len(window.ScrapeEnds) != 0 {
				t.Errorf("the window is unmeasured %t (%s) with scrape ends %+v, want unmeasured for the missing final line and no scrape end",
					window.Unmeasured, window.Reason, window.ScrapeEnds)
			}
		})
	}
}
