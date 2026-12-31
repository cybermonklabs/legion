package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func noWindowStart() (reportWindow, bool) { return reportWindow{}, false }

func windowOf(length time.Duration) func() (reportWindow, bool) {
	return func() (reportWindow, bool) { return reportWindow{From: winStart, To: winStart.Add(length)}, true }
}

// TestTheScraperKeepsWholeTheNewestScrapeAtOrBeforeEachEdgeOfTheWindow: of an address's scrapes over
// the warm-up and the window, the scraper keeps whole the newest one completed by the window's start,
// the count the window starts from, the newest completed by its end, and the newest of all; it cuts
// the others to what every scrape needs, dropping their buckets.
func TestTheScraperKeepsWholeTheNewestScrapeAtOrBeforeEachEdgeOfTheWindow(t *testing.T) {
	t.Parallel()
	s := newProcessScraper(nil, nil, windowOf(2*judgeScrapeInterval))
	const addr = "10.0.0.1:8080"
	for i := range 7 {
		series := map[string]float64{}
		httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 10*(i+1))...)
		at := winStart.Add(time.Duration(i-2) * judgeScrapeInterval)
		s.record(addr, processScrape{At: at, CompletedAt: at, Series: series})
	}
	bucket := metricKey(httpDurationMetric+"_bucket", map[string]string{"method": "GET", "route": "/api/v1/issues/{key}", "code": "2xx", "le": "+Inf"})
	for i, s := range s.scrapes[addr] {
		_, whole := s.Series[bucket]
		if want := i == 2 || i == 4 || i == 6; whole != want {
			t.Errorf("scrape %d (%s from the window's start) kept whole %t, want %t", i, s.At.Sub(winStart), whole, want)
		}
	}
	straddled := newProcessScraper(nil, nil, windowOf(10*time.Second))
	for _, times := range [][2]int{{-2, -1}, {-1, 1}, {2, 3}, {9, 11}, {12, 13}} {
		series := map[string]float64{}
		httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", 0.1)
		straddled.record(addr, processScrape{At: winStart.Add(time.Duration(times[0]) * time.Second), CompletedAt: winStart.Add(time.Duration(times[1]) * time.Second), Series: series})
	}
	for i, edge := range map[int]string{0: "start", 2: "end"} {
		if _, kept := straddled.scrapes[addr][i].Series[bucket]; !kept {
			t.Errorf("a scrape that crosses the window's %s displaced the buckets of the last one completed before it", edge)
		}
	}
}

// TestTheWindowCountsFromTheLastScrapeAtOrBeforeItsStart: a process up before the window counts
// from its newest scrape at or before the window's start, not its first, so the warm-up's requests
// count for nothing; one whose newest such scrape is three intervals old, or that has none, leaves
// the window unmeasured.
func TestTheWindowCountsFromTheLastScrapeAtOrBeforeItsStart(t *testing.T) {
	t.Parallel()
	scrape := func(offset time.Duration, n int) processScrape {
		series := map[string]float64{}
		httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, n)...)
		return processScrape{At: winStart.Add(offset), Series: series}
	}
	w := sampleWindow(winStart, winEnd, []dispatchProcess{{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		scrape(-2*judgeScrapeInterval, 50), scrape(0, 100), scrape(judgeScrapeInterval, 150)}}}, judgeScrapeInterval)
	if h := aggregateHistogram(w.Delta, httpDurationMetric, keepRoute("GET", "/api/v1/issues/{key}")); w.Unmeasured || h.Count != 50 {
		t.Errorf("the window holds %g requests (unmeasured %t: %s), want the 50 after its start", h.Count, w.Unmeasured, w.Reason)
	}
	for name, scrapes := range map[string][]processScrape{
		"three intervals before": {scrape(-3*judgeScrapeInterval, 50), scrape(judgeScrapeInterval, 150)},
		"none before the start":  {scrape(judgeScrapeInterval, 150), scrape(2*judgeScrapeInterval, 160)},
	} {
		if w := sampleWindow(winStart, winEnd, []dispatchProcess{{Address: "10.0.0.1:8080", Scrapes: scrapes}}, judgeScrapeInterval); !w.Unmeasured {
			t.Errorf("a process whose newest scrape at or before the window's start is %s: the window is measured", name)
		}
	}
}

// TestAScrapeAcrossTheWindowsStartCountsNoWarmUp: a scrape that begins before the window's start and
// ends after it is no first reading of the window, whether the run has written its window by then or
// writes it a scrape later. The judge counts the time histograms from the scrape before it, so the
// warm-up's slow or fast requests stay out of every percentile.
func TestAScrapeAcrossTheWindowsStartCountsNoWarmUp(t *testing.T) {
	t.Parallel()
	const addr, warm, measured = "10.0.0.1:8080", 1000, 40
	bucket := func(le string) string {
		return metricKey(httpDurationMetric+"_bucket", map[string]string{"method": "GET", "route": "/api/v1/issues/{key}", "code": "2xx", "le": le})
	}
	for name, knownFrom := range map[string]int{"known before it": 0, "known at the scrape after it": 4} {
		scrape := 0
		s := newProcessScraper(nil, nil, func() (reportWindow, bool) {
			return reportWindow{From: winStart, To: winEnd}, scrape >= knownFrom
		})
		for i, edge := range []struct {
			at, took time.Duration
			slow     int
		}{
			{-3 * judgeScrapeInterval, time.Millisecond, 0},
			{-2 * judgeScrapeInterval, time.Millisecond, 0},
			{-judgeScrapeInterval, time.Millisecond, 0},
			{-time.Millisecond, 20 * time.Millisecond, 0},
			{judgeScrapeInterval, time.Millisecond, measured / 2},
			{2 * judgeScrapeInterval, time.Millisecond, measured},
		} {
			scrape = i
			series := map[string]float64{}
			httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.01}, warm)...)
			httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{7}, edge.slow)...)
			s.record(addr, processScrape{At: winStart.Add(edge.at), CompletedAt: winStart.Add(edge.at + edge.took), Series: series})
		}
		w := sampleWindow(winStart, winEnd, []dispatchProcess{{Address: addr, Scrapes: s.scrapes[addr]}}, judgeScrapeInterval)
		h := aggregateHistogram(w.Delta, httpDurationMetric, keepRoute("GET", "/api/v1/issues/{key}"))
		p95, ok := h.interpolatedPercentile(0.95)
		if w.Unmeasured || h.Count != measured || w.Delta[bucket("+Inf")] != measured || !ok || p95 < 5 {
			t.Errorf("a window %s: %g requests, %g in the last bucket, p95 %g s (unmeasured %t: %s); want the %d of 7 s after the warm-up's %d of 10 ms",
				name, h.Count, w.Delta[bucket("+Inf")], p95, w.Unmeasured, w.Reason, measured, warm)
		}
	}
}

// TestAWindowWithACutEdgeIsUnmeasured: where the first or the last scrape of a process holds only
// the counts of its histograms, the window has no distribution, and says so.
func TestAWindowWithACutEdgeIsUnmeasured(t *testing.T) {
	t.Parallel()
	whole := func(n int) map[string]float64 {
		series := map[string]float64{}
		httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, n)...)
		return series
	}
	window := func(first, last map[string]float64) windowSeries {
		return sampleWindow(winStart, winEnd, []dispatchProcess{{Address: "10.0.0.1:8080", Scrapes: []processScrape{
			{At: winStart, Series: first}, {At: winStart.Add(judgeScrapeInterval), Series: last}}}}, judgeScrapeInterval)
	}
	if w := window(whole(10), whole(30)); w.Unmeasured {
		t.Errorf("two whole scrapes leave the window unmeasured: %s", w.Reason)
	}
	for name, w := range map[string]windowSeries{
		"first": window(reducedScrapeSeries(whole(10)), whole(30)),
		"last":  window(whole(10), reducedScrapeSeries(whole(30))),
	} {
		if !w.Unmeasured || !strings.Contains(w.Reason, httpDurationMetric) {
			t.Errorf("a cut %s scrape gives a measured window (unmeasured %t: %q)", name, w.Unmeasured, w.Reason)
		}
	}
}

// TestTheScraperWritesEachPodByNameAndAPodItNeverScraped: each record carries the pod its -pods
// record names at its address, and a pod the scraper never reached (gone between two scrapes, at
// the address recorded when its log was first followed) still gets a record, which judge-input reads
// as one process of that pod.
func TestTheScraperWritesEachPodByNameAndAPodItNeverScraped(t *testing.T) {
	t.Parallel()
	const addr, gone = "10.0.0.1:8080", "10.0.0.9:8080"
	s := newProcessScraper(nil, nil, noWindowStart)
	s.seen[addr], s.order = true, []string{addr}
	series := map[string]float64{}
	httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", 0.1)
	s.record(addr, processScrape{At: winStart, Series: series})
	dir := t.TempDir()
	out := filepath.Join(dir, judgeProcessesFile)
	if err := s.writeRecords(out, []podEntry{{Pod: "api-a", Address: addr}, {Pod: "api-gone", Address: gone, Ended: true}}); err != nil {
		t.Fatal(err)
	}
	recs := readProcessRecords(t, out)
	if len(recs) != 2 || recs[0].Pod != "api-a" || recs[1].Pod != "api-gone" || recs[1].Address != gone || !recs[1].Ended || len(recs[1].Scrapes) != 0 {
		t.Fatalf("records %+v, want api-a scraped and api-gone with no scrape", recs)
	}
	procs, err := readEnvoyProcesses(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 2 || procs[1].Pod != "api-gone" || !procs[1].Ended {
		t.Errorf("processes %+v, want api-gone as one ended process", procs)
	}
}

// TestAnAddressTwoPodsHeldInTurnGivesEachPodItsScrapes: a pod gone in the window and a later pod
// given its address are two records, each with its own scrapes, split at the later pod's start,
// and its own final log and edges, so neither pod's final log is lost.
func TestAnAddressTwoPodsHeldInTurnGivesEachPodItsScrapes(t *testing.T) {
	t.Parallel()
	const addr = "10.0.0.1:8080"
	s := newProcessScraper(nil, nil, windowOf(time.Minute))
	s.seen[addr], s.order = true, []string{addr}
	for i, n := range []int{10, 20, 30, 5, 15} {
		series := map[string]float64{}
		httpObs(series, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, n)...)
		s.record(addr, processScrape{At: winStart.Add(time.Duration(i) * judgeScrapeInterval), Series: series})
	}
	later := winStart.Add(3*judgeScrapeInterval - time.Second)
	dir := t.TempDir()
	out := filepath.Join(dir, judgeProcessesFile)
	pods := []podEntry{
		{Pod: "api-b", Address: addr, StartTime: later, FinalLog: "final-metrics-api-b.log", Unstamped: 2},
		{Pod: "api-a", Address: addr, Ended: true, FinalLog: "final-metrics-api-a.log", Unstamped: 1},
	}
	if err := s.writeRecords(out, pods); err != nil {
		t.Fatal(err)
	}
	recs := readProcessRecords(t, out)
	if len(recs) != 2 {
		t.Fatalf("records %+v, want one for each pod that held %s", recs, addr)
	}
	a, b := recs[0], recs[1]
	if a.Pod != "api-a" || !a.Ended || a.FinalLog != "final-metrics-api-a.log" || a.Unstamped != 1 || len(a.Scrapes) != 3 || a.Scrapes[2].At.After(later) {
		t.Errorf("the first record is %+v, want api-a ended with its final log and the three scrapes before api-b started", a)
	}
	if b.Pod != "api-b" || !b.StartTime.Equal(later) || b.FinalLog != "final-metrics-api-b.log" || len(b.Scrapes) != 2 || b.Scrapes[0].At.Before(later) {
		t.Errorf("the second record is %+v, want api-b from its start with its final log and its two scrapes", b)
	}
}
