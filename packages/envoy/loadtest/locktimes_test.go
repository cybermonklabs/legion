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
		"owner-lock/project": {Wait: lockTimer{Count: 2, P50Ms: ms(2), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}, WaitsAtMost50Ms: ms(1), WaitShareAtMost50Ms: ms(0.5)},
		"issue-rank":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2000)}, Hold: lockTimer{Count: 2, P50Ms: ms(100), P99Ms: ms(200)}, WaitsAtMost50Ms: ms(1), WaitShareAtMost50Ms: ms(0.5)},
		"owner-lock/issue":   {Wait: lockTimer{Count: 2, P50Ms: ms(50), P99Ms: ms(50)}, Hold: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(2)}, WaitsAtMost50Ms: ms(2), WaitShareAtMost50Ms: ms(1)},
		"document-room":      {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(5)}, Hold: lockTimer{Count: 2, P50Ms: ms(200), P99Ms: ms(2000)}, WaitsAtMost50Ms: ms(2), WaitShareAtMost50Ms: ms(1)},
		"duty-lease":         {Wait: lockTimer{Count: 3, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 4, P50Ms: ms(20), P99Ms: ms(100)}, WaitsAtMost50Ms: ms(3), WaitShareAtMost50Ms: ms(1)},
		"search-items":       {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}, Hold: lockTimer{Count: 2, P50Ms: ms(5), P99Ms: ms(5)}, WaitsAtMost50Ms: ms(2), WaitShareAtMost50Ms: ms(1)},
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("advisory_locks = %s\nwant %s", gotJSON, wantJSON)
	}

	md := renderTables([]stepData{{name: "fixture", sum: summary{Config: summaryConfig{Step: "fixture"}, AdvisoryLocks: got}}, {name: "none", sum: summary{Config: summaryConfig{Step: "none"}}}})
	text := section(md, "Advisory locks")
	for _, row := range []string{
		"| fixture | owner-lock/project | 2 | 2 / 2,000 | 50.00% | 2 | 200 / 2,000 |",
		"| fixture | duty-lease | 3 | 1 / 1 | 100.00% | 4 | 20 / 100 |",
		"| none | - | - | - | - | - | - |",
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

// The report gives each lock's share of waits at most 50 ms from the wait histogram's 50 ms bucket
// over its +Inf bucket. The percentage is rounded down from the two counts: 98,999 of 100,000
// reads 98.99%, never 99.00%, and 57 of 100 reads 57.00%, where 0.57 × 10,000 in floating point
// would floor to 56.99. A lock with no wait, or whose wait histogram has no 50 ms bucket, omits
// the share in summary.json and shows `-` in the table. On the real capture the report's share is
// one lockHoldReading gives, since both read the window through the same functions.
func TestTheAdvisoryLocksTableGivesTheShareOfWaitsAtMost50msFromTheBuckets(t *testing.T) {
	bucket := func(metric, lock, le string) string {
		return metricKey(metric+"_bucket", map[string]string{"lock": lock, "le": le})
	}
	first := map[string]float64{
		bucket(advisoryLockWaitMetric, "owner-lock/project", "0.05"): 10,
		bucket(advisoryLockWaitMetric, "owner-lock/project", "+Inf"): 10,
	}
	last := map[string]float64{
		bucket(advisoryLockWaitMetric, "owner-lock/project", "0.05"): 10 + 98_999,
		bucket(advisoryLockWaitMetric, "owner-lock/project", "+Inf"): 10 + 100_000,
		bucket(advisoryLockWaitMetric, "issue-rank", "0.05"):         57,
		bucket(advisoryLockWaitMetric, "issue-rank", "+Inf"):         100,
		bucket(advisoryLockHoldMetric, "document-room", "0.01"):      5,
		bucket(advisoryLockHoldMetric, "document-room", "+Inf"):      5,
		bucket(advisoryLockWaitMetric, "duty-lease", "0.1"):          3,
		bucket(advisoryLockWaitMetric, "duty-lease", "+Inf"):         3,
	}
	got := summarizeAdvisoryLocks(lockScrapes{first: first, last: last})
	share := func(lock string) string {
		data, err := json.Marshal(got[lock])
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for lock, want := range map[string]string{
		"owner-lock/project": `"waits_at_most_50ms":98999,"wait_share_at_most_50ms":0.98999}`,
		"issue-rank":         `"waits_at_most_50ms":57,"wait_share_at_most_50ms":0.57}`,
	} {
		if data := share(lock); !strings.HasSuffix(data, want) {
			t.Errorf("advisory_locks.%s = %s, want it to end %s", lock, data, want)
		}
	}
	for _, lock := range []string{"document-room", "duty-lease"} {
		if data := share(lock); strings.Contains(data, "at_most_50ms") {
			t.Errorf("advisory_locks.%s = %s, want no share of waits at most 50 ms", lock, data)
		}
	}

	md := renderTables([]stepData{{name: "share", sum: summary{Config: summaryConfig{Step: "share"}, AdvisoryLocks: got}}})
	text := section(md, "Advisory locks")
	for _, row := range []string{
		"| share | document-room | 0 | - | - | 5 | 10 / 10 |",
		"| share | duty-lease | 3 | 100 / 100 | - | 0 | - |",
		"| share | issue-rank | 100 | 50 / >50 | 57.00% | 0 | - |",
		"| share | owner-lock/project | 100,000 | 50 / >50 | 98.99% | 0 | - |",
	} {
		if !strings.Contains(text, row+"\n") {
			t.Errorf("the Advisory locks table lacks %q:\n%s", row, text)
		}
	}
	checkRowWidths(t, md)

	locks := fixtureLocks(t).advisoryLocks()
	reported := summarizeAdvisoryLocks(locks)["owner-lock/project"].WaitShareAtMost50Ms
	reading, err := lockHoldReading(locks.first, locks.last, "owner-lock/project")
	if err != nil {
		t.Fatal(err)
	}
	if reported == nil || *reported != reading.WaitShareWithinBound || *reported != 0.5 {
		t.Errorf("the report's share of owner-lock/project waits at most 50 ms is %v and lockHoldReading's %g; want both 0.5", reported, reading.WaitShareWithinBound)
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
		{"known restart with smaller counters", true, []float64{100, 5}},
		{"series disappears after a known restart", true, []float64{100, -1}},
		{"series disappears at restart", false, []float64{100, -1, 150}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &sampler{}
			var restartReason string
			for i, count := range row.counts {
				if i == 1 && row.restart {
					s.setRestarting("dispatch")
					s.setRestarting("")
					restartReason = s.advisoryLocks().unavailable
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
			// The scrapes after a known restart keep its reason rather than the counter reset's.
			if row.restart && locks.unavailable != restartReason {
				t.Fatalf("a scrape after the known restart replaced its reason %q with %q", restartReason, locks.unavailable)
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

func TestInvalidAdvisoryLockBoundsCannotPoisonTheReport(t *testing.T) {
	const lock = "owner-lock/project"
	bucket := func(metric, bound string) string {
		return metricKey(metric+"_bucket", map[string]string{"lock": lock, "le": bound})
	}
	series := func(metric, suffix string) string {
		return metricKey(metric+suffix, map[string]string{"lock": lock})
	}
	for _, histogram := range []struct{ metric, what string }{
		{advisoryLockWaitMetric, "wait"},
		{advisoryLockHoldMetric, "hold"},
	} {
		for _, bound := range []string{"NaN", "not-a-number"} {
			t.Run(histogram.what+"/"+bound, func(t *testing.T) {
				first := map[string]float64{
					bucket(advisoryLockWaitMetric, "0.05"):   8,
					bucket(advisoryLockWaitMetric, "+Inf"):   10,
					bucket(advisoryLockHoldMetric, "0.02"):   8,
					bucket(advisoryLockHoldMetric, "+Inf"):   10,
					series(advisoryLockWaitMetric, "_count"): 10,
					series(advisoryLockHoldMetric, "_count"): 10,
					series(advisoryLockWaitMetric, "_sum"):   0.5,
					series(advisoryLockHoldMetric, "_sum"):   0.75,
				}
				last := map[string]float64{
					bucket(advisoryLockWaitMetric, "0.05"):   10,
					bucket(advisoryLockWaitMetric, "+Inf"):   14,
					bucket(advisoryLockHoldMetric, "0.02"):   10,
					bucket(advisoryLockHoldMetric, "+Inf"):   14,
					series(advisoryLockWaitMetric, "_count"): 14,
					series(advisoryLockHoldMetric, "_count"): 14,
					series(advisoryLockWaitMetric, "_sum"):   1.5,
					series(advisoryLockHoldMetric, "_sum"):   2,
				}
				// The valid observations straddle each histogram's last finite bound:
				// p50 is in that bucket and p99 is above it, not an invented zero.
				valid, err := lockHoldReading(first, last, lock)
				if err != nil {
					t.Fatalf("read the valid bracket: %v", err)
				}
				if valid.Count != 4 || valid.Sum != 1.25 || valid.P50 != 0.02 || !math.IsInf(valid.P99, 1) ||
					valid.Waits != 4 || valid.WaitsWithinBound != 2 || valid.WaitShareWithinBound != 0.5 {
					t.Fatalf("valid bracket = %+v, want four holds, sum 1.25 s, p50 0.02 s, p99 +Inf, and two of four waits at most 50 ms", valid)
				}
				first[bucket(histogram.metric, bound)] = 7
				last[bucket(histogram.metric, bound)] = 11
				got := summarizeAdvisoryLocks(lockScrapes{first: first, last: last})
				ms := func(value float64) *float64 { return &value }
				want := map[string]advisoryLockTimes{
					lock: {
						Wait:                lockTimer{Count: 4, P50Ms: ms(50), AboveMs: ms(50)},
						Hold:                lockTimer{Count: 4, P50Ms: ms(20), AboveMs: ms(20)},
						WaitsAtMost50Ms:     ms(2),
						WaitShareAtMost50Ms: ms(0.5),
					},
				}
				data, err := json.Marshal(summary{AdvisoryLocks: got})
				if err != nil {
					t.Fatalf("marshal the report with an invalid %s bound %q: %v", histogram.what, bound, err)
				}
				wantJSON, err := json.Marshal(summary{AdvisoryLocks: want})
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != string(wantJSON) {
					t.Errorf("report = %s, want %s", data, wantJSON)
				}
				md := renderTables([]stepData{{name: "invalid", sum: summary{AdvisoryLocks: got}}})
				if row := "| invalid | owner-lock/project | 4 | 50 / >50 | 50.00% | 4 | 20 / >20 |"; !strings.Contains(section(md, "Advisory locks"), row+"\n") {
					t.Errorf("the invalid bound changed valid observations in the report:\n%s", section(md, "Advisory locks"))
				}
				if _, err := lockHoldReading(first, last, lock); err == nil || !strings.Contains(err.Error(), "invalid "+histogram.what+" bucket bound") {
					t.Errorf("strict bracket with %s bound %q returned %v, want an invalid-bound refusal", histogram.what, bound, err)
				}
			})
		}
	}
}
