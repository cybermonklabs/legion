package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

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

// The report reads each lock the window moved, by its row's name, from the increase of the two
// histograms over the in-window scrapes.
// The fixture's creates each took the project's owner lock and the rank lock while a direct
// connection held the rank lock for 2 s: the first create waited about 2 s at the rank lock, the
// second about 2 s at the project's owner lock, which the first held, so each of those p99s is the
// slower take's bucket. The server's own passes took other locks in the same seconds. A lock taken
// only before the first scrape (the boot's migration lock) did not move, so the report leaves it
// out.
func TestTheReportSummarizesLockWaitsAndHoldsByName(t *testing.T) {
	t.Parallel()
	s := fixtureLocks(t)
	if v, kept := s.locks.increase[`envoy_dispatch_advisory_lock_wait_seconds_count{lock="migration"}`]; !kept || v != 0 {
		t.Fatal("the fixture's scrapes hold no unmoved migration lock series; the case of a lock that did not move reads nothing")
	}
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

	var one lockScrapes
	one.add(s.locks.latest)
	if got := summarizeAdvisoryLocks(one); got != nil {
		t.Errorf("one in-window scrape reads %v, want none", got)
	}
}

// A restart of Dispatch (`--restart-at`) starts its histograms again from 0, so the report sums
// each scrape's increase over the one before it and counts a restarted Dispatch's scrape whole:
// a lock's waits on both sides of the restart count, a lock taken only before it keeps its waits,
// and the restarted Dispatch's boot counts its own take of the migration lock, though that series
// reads 1 as the first Dispatch's did. A restart that ends before the second scrape that worked
// counts the new Dispatch's first scrape whole too, not as the window's baseline. A scrape taken
// while the restart runs, or one kept after a restart boundary that it began before, counts nothing.
func TestTheReportCountsLockWaitsOnBothSidesOfARestart(t *testing.T) {
	t.Parallel()
	waits := func(lock string, fast, slow int) string {
		var b strings.Builder
		for _, bucket := range []struct {
			le string
			n  int
		}{{"0.001", fast}, {"2", fast + slow}, {"+Inf", fast + slow}} {
			fmt.Fprintf(&b, "%s_bucket{lock=%q,le=%q} %d\n", advisoryLockWaitMetric, lock, bucket.le, bucket.n)
		}
		return b.String()
	}
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	keep := func(s *sampler, scrape string) {
		m, err := parseMetrics(strings.NewReader(scrape), metricsPrefixes...)
		if err != nil {
			t.Fatalf("scrape %d: %v", len(s.samples)+1, err)
		}
		s.keep(sample{At: at.Add(time.Duration(len(s.samples)) * 5 * time.Second), InWindow: true, Metrics: m, lockGeneration: s.lockScrapeGeneration()})
	}
	ms := func(v float64) *float64 { return &v }
	read := func(what string, s *sampler, want map[string]advisoryLockTimes) {
		gotJSON, _ := json.Marshal(summarizeAdvisoryLocks(s.advisoryLocks()))
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("advisory_locks %s = %s\nwant %s", what, gotJSON, wantJSON)
		}
	}

	between := &sampler{}
	for _, scrape := range []string{
		waits("owner-lock/project", 10, 0) + waits("migration", 1, 0) + waits("issue-rank", 5, 0),
		waits("owner-lock/project", 14, 1) + waits("migration", 1, 0) + waits("issue-rank", 6, 0),
		waits("owner-lock/project", 2, 1) + waits("migration", 1, 0),
		waits("owner-lock/project", 3, 1) + waits("migration", 1, 0) + waits("duty-lease", 2, 0),
	} {
		keep(between, scrape)
	}
	read("across a restart", between, map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 9, P50Ms: ms(1), P99Ms: ms(2000)}},
		"migration":          {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"issue-rank":         {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"duty-lease":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}},
	})

	afterTheNew := map[string]advisoryLockTimes{
		"owner-lock/project": {Wait: lockTimer{Count: 6, P50Ms: ms(1), P99Ms: ms(2000)}},
		"migration":          {Wait: lockTimer{Count: 1, P50Ms: ms(1), P99Ms: ms(1)}},
		"issue-rank":         {Wait: lockTimer{Count: 2, P50Ms: ms(1), P99Ms: ms(1)}},
	}
	first := &sampler{}
	first.setRestarting("dispatch")
	first.endRestart(true)
	keep(first, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(first, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("across a restart before the second scrape", first, afterTheNew)

	during := &sampler{}
	keep(during, waits("owner-lock/project", 10, 0))
	during.setRestarting("dispatch")
	keep(during, waits("owner-lock/project", 1, 0)+waits("migration", 1, 0))
	during.endRestart(true)
	keep(during, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(during, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("with a scrape of the new Dispatch while the restart runs", during, afterTheNew)

	late := &sampler{}
	oldMetrics, err := parseMetrics(strings.NewReader(waits("owner-lock/project", 10, 0)), metricsPrefixes...)
	if err != nil {
		t.Fatal(err)
	}
	oldSample := sample{At: at, InWindow: true, Metrics: oldMetrics}
	late.setRestarting("dispatch")
	late.endRestart(true)
	late.keep(oldSample)
	keep(late, waits("owner-lock/project", 3, 1)+waits("migration", 1, 0))
	keep(late, waits("owner-lock/project", 5, 1)+waits("migration", 1, 0)+waits("issue-rank", 2, 0))
	read("with a pre-restart scrape kept after the restart", late, afterTheNew)
}

// A wait past the last finite bound reads as above it, never as a bound it did not reach.
func TestALockTimerPastItsLastBoundReadsAsAbove(t *testing.T) {
	t.Parallel()
	inf := math.Inf(1)
	timer := summarizeLockTimer([]histBucket{{0.001, 0}, {3600, 1}, {inf, 4}})
	if timer.Count != 4 || timer.P50Ms != nil || timer.P99Ms != nil || timer.AboveMs == nil || *timer.AboveMs != 3_600_000 {
		t.Fatalf("a timer whose percentiles are in +Inf reads %+v, want count 4, no p50 or p99, above 3,600,000 ms", timer)
	}
	if got := timer.percentiles(); got != ">3,600,000 / >3,600,000" {
		t.Fatalf("its cell reads %q", got)
	}
}

func section(md, title string) string {
	_, rest, _ := strings.Cut(md, "## "+title+"\n")
	text, _, _ := strings.Cut(rest, "\n## ")
	return text
}

func checkRowWidths(t *testing.T, md string) {
	t.Helper()
	width := 0
	for line := range strings.SplitSeq(md, "\n") {
		if strings.HasPrefix(line, "|---") {
			continue
		}
		if !strings.HasPrefix(line, "| ") {
			width = 0
			continue
		}
		cells := len(strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | "))
		if width == 0 {
			width = cells
			continue
		}
		if cells != width {
			t.Errorf("row has %d cells, its header %d: %s", cells, width, line)
		}
	}
}
