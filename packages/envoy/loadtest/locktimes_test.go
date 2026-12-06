package main

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// fixtureLocks keeps testdata/metrics_advisory_locks.txt, two scrapes of /metrics from a server
// taken before and after two creates in one project that queued behind its rank lock for 2 s, as
// in-window samples of the 5 s sampler, and answers the sampler.
func fixtureLocks(t *testing.T) *sampler {
	t.Helper()
	text, err := os.ReadFile("testdata/metrics_advisory_locks.txt")
	if err != nil {
		t.Fatal(err)
	}
	var scrapes []string
	for line := range strings.Lines(string(text)) {
		if strings.HasPrefix(line, "# scrape ") {
			scrapes = append(scrapes, "")
		}
		if len(scrapes) > 0 {
			scrapes[len(scrapes)-1] += line
		}
	}
	if len(scrapes) != 2 {
		t.Fatalf("the fixture holds %d scrapes, want 2", len(scrapes))
	}
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	s := &sampler{}
	for i, scrape := range scrapes {
		m, err := parseMetrics(strings.NewReader(scrape), metricsPrefixes...)
		if err != nil {
			t.Fatalf("scrape %d: %v", i+1, err)
		}
		s.keep(sample{At: at.Add(time.Duration(i) * 5 * time.Second), InWindow: true, Metrics: m})
	}
	return s
}

// The report reads each lock the window moved, by its row's name, from the deltas of the two
// histograms between the first and the latest in-window scrape.
// The fixture's creates each took the project's owner lock and the rank lock while a direct
// connection held the rank lock for 2 s: the first create waited about 2 s at the rank lock, the
// second about 2 s at the project's owner lock, which the first held, so each of those p99s is the
// slower take's bucket. The server's own passes took other locks in the same seconds. A lock taken
// only before the first scrape (the boot's migration lock) did not move, so the report leaves it
// out.
func TestTheReportSummarizesLockWaitsAndHoldsByName(t *testing.T) {
	s := fixtureLocks(t)
	if _, booted := s.locks.first[`envoy_dispatch_advisory_lock_wait_seconds_count{lock="migration"}`]; !booted {
		t.Fatal("the fixture's first scrape holds no migration lock series; the case of a lock that did not move reads nothing")
	}
	// The samples, which samples.json writes, keep no lock series.
	for i, sm := range s.all() {
		for key := range sm.Metrics {
			if strings.HasPrefix(key, advisoryLockPrefix) {
				t.Fatalf("sample %d keeps the lock series %s", i+1, key)
			}
		}
	}
	got := summarizeAdvisoryLocks(s.advisoryLocks())
	ms := func(v float64) *float64 { return &v }
	want := map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 2, P50Ms: ms(2), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}},
		"issue-rank":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(100), P99Ms: ms(200)}},
		"owner-lock/issue":   {Wait: lockTimer{Count: 2, P50Ms: ms(50), P99Ms: ms(50)}, Hold: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2)}},
		"document-room":      {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(5)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}},
		"duty-lease":         {Wait: lockTimer{Count: 3, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 4, P50Ms: ms(20), P99Ms: ms(100)}},
		"search-items":       {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 2, P50Ms: ms(5), P99Ms: ms(5)}},
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("advisory_locks = %s\nwant %s", gotJSON, wantJSON)
	}

	md := renderTables([]stepData{{name: "fixture", sum: summary{Config: summaryConfig{Step: "fixture"}, AdvisoryLocks: got}}, {name: "none", sum: summary{Config: summaryConfig{Step: "none"}}}})
	text := section(md, "Advisory locks")
	for _, row := range []string{
		"| fixture | owner-lock/project | 2 | 2 / 2,000 | 2 | 200 / 2,000 |",
		"| fixture | duty-lease | 3 | 1 / 1 | 4 | 20 / 100 |",
		"| none | - | - | - | - | - |",
	} {
		if !strings.Contains(text, row+"\n") {
			t.Errorf("the Advisory locks table lacks %q:\n%s", row, text)
		}
	}
	checkRowWidths(t, md)

	// One scrape gives no delta, so no reading.
	if one := summarizeAdvisoryLocks(lockScrapes{first: s.locks.first}); one != nil {
		t.Errorf("one in-window scrape reads %v, want none", one)
	}
}

// A wait past the last finite bound reads as above it, never as a bound it did not reach.
func TestALockTimerPastItsLastBoundReadsAsAbove(t *testing.T) {
	inf := math.Inf(1)
	timer := summarizeLockTimer([]histBucket{{0.001, 0}, {3600, 1}, {inf, 4}})
	if timer.Count != 4 || timer.P50Ms != nil || timer.P99Ms != nil || timer.AboveMs == nil || *timer.AboveMs != 3_600_000 {
		t.Fatalf("a timer whose percentiles are in +Inf reads %+v, want count 4, no p50 or p99, above 3,600,000 ms", timer)
	}
	if got := timer.percentiles(); got != ">3,600,000 / >3,600,000" {
		t.Fatalf("its cell reads %q", got)
	}
}

func TestAdvisoryLockWindowsRejectCounterResets(t *testing.T) {
	key := metricKey(advisoryLockWaitMetric+"_bucket", map[string]string{"lock": "issue-rank", "le": "+Inf"})
	for _, row := range []struct {
		name    string
		restart bool
		counts  []float64
	}{
		{"decrease", false, []float64{100, 5}},
		{"reset then recovery above the first scrape", false, []float64{100, 5, 150}},
		{"known restart with larger counters", true, []float64{100, 150}},
		{"series disappears at restart", false, []float64{100, -1, 150}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &sampler{}
			for i, count := range row.counts {
				if i == 1 && row.restart {
					s.setRestarting("dispatch")
					s.setRestarting("")
				}
				series := map[string]float64{}
				if count >= 0 {
					series[key] = count
				}
				s.keep(sample{InWindow: true, Metrics: series})
			}
			locks := s.advisoryLocks()
			if got := summarizeAdvisoryLocks(locks); got != nil || locks.unavailable == "" {
				t.Fatalf("reset window reports locks %v, reason %q; want unavailable", got, locks.unavailable)
			}
			sum := summary{AdvisoryLocks: summarizeAdvisoryLocks(locks), AdvisoryLocksUnavailable: locks.unavailable}
			data, err := json.Marshal(sum)
			if err != nil || !strings.Contains(string(data), `"advisory_locks_unavailable":`) || strings.Contains(string(data), `"advisory_locks":`) {
				t.Fatalf("reset summary = %s (%v), want an explicit unavailable reading and no deltas", data, err)
			}
			md := renderTables([]stepData{{name: "restart", sum: sum}})
			if !strings.Contains(section(md, "Advisory locks"), "unavailable:") {
				t.Fatalf("reset report hides the missing window:\n%s", md)
			}
			checkRowWidths(t, md)
		})
	}
}
