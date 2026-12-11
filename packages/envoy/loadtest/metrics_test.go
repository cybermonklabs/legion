package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const metricsText = `# HELP dispatch_db_pool_waiting Acquires of the pool in progress.
# TYPE dispatch_db_pool_waiting gauge
dispatch_db_pool_waiting{pool="requests"} 3
dispatch_db_pool_waiting{pool="rooms"} 0

dispatch_db_pool_acquire_seconds_bucket{pool="requests",le="0.001"} 10
dispatch_db_pool_acquire_seconds_bucket{le="+Inf", pool="requests"} 12 1730000000000
dispatch_http_refused_total{class="read",reason="queue_full"} 1.5e1
dispatch_doc_writer_queued 0
dispatch_label_escapes{path="a\"b\\c\nd"} 1
envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"} 2
envoy_dispatch_advisory_lock_wait_seconds_bucket{lock="issue-rank",le="+Inf"} 4
envoy_dispatch_http_requests_total 9
go_goroutines 42
process_cpu_seconds_total 1.25
`

func TestParseMetricsKeepsTheDispatchSeries(t *testing.T) {
	m, err := parseMetrics(strings.NewReader(metricsText), metricsPrefixes...)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		`dispatch_db_pool_waiting{pool="requests"}`:                                     3,
		`dispatch_db_pool_waiting{pool="rooms"}`:                                        0,
		`dispatch_db_pool_acquire_seconds_bucket{le="0.001",pool="requests"}`:           10,
		`dispatch_db_pool_acquire_seconds_bucket{le="+Inf",pool="requests"}`:            12,
		`dispatch_http_refused_total{class="read",reason="queue_full"}`:                 15,
		`dispatch_doc_writer_queued`:                                                    0,
		`dispatch_label_escapes{path="a\"b\\c\nd"}`:                                     1,
		`envoy_dispatch_advisory_lock_wait_seconds_bucket{le="+Inf",lock="issue-rank"}`: 4,
		`envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"}`:    2,
	}
	if len(m) != len(want) {
		t.Fatalf("parsed %d series %v, want %d", len(m), m, len(want))
	}
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			t.Errorf("%s = %v (present %t), want %v", k, got, ok, v)
		}
	}
	name, labels := splitMetricKey(`dispatch_label_escapes{path="a\"b\\c\nd"}`)
	if name != "dispatch_label_escapes" || labels["path"] != "a\"b\\c\nd" {
		t.Errorf("splitMetricKey: %q %q", name, labels)
	}
	for _, bad := range []string{
		"dispatch_x{pool=\"requests\" 1\n",
		"dispatch_x{pool=requests} 1\n",
		"dispatch_x\n",
		"dispatch_x one\n",
		"dispatch_x 1 2 3\n",
	} {
		if _, err := parseMetrics(strings.NewReader(bad), metricsPrefixes...); err == nil {
			t.Errorf("%q parsed without an error", bad)
		}
	}
}

func TestScrapeMetricsFailsWithoutTheEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/ok/"):
			_, _ = fmt.Fprint(w, metricsText)
		case strings.HasPrefix(r.URL.Path, "/locks/"):
			_, _ = fmt.Fprint(w, "envoy_dispatch_advisory_lock_hold_seconds_count{lock=\"issue-rank\"} 2\n")
		case strings.HasPrefix(r.URL.Path, "/other/"):
			_, _ = fmt.Fprint(w, "go_goroutines 3\nenvoy_dispatch_http_requests_total 9\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, err := scrapeMetrics(srv.URL + "/ok")
	if err != nil || m[`dispatch_doc_writer_queued`] != 0 || m[`envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"}`] != 2 || len(m) != 9 {
		t.Fatalf("scrapeMetrics = %v, %v", m, err)
	}
	// No envoy_dispatch_* series but the advisory-lock timers is kept.
	if _, kept := m[`envoy_dispatch_http_requests_total`]; kept {
		t.Errorf("scrapeMetrics kept envoy_dispatch_http_requests_total, which no reader of the scrape reads")
	}
	// A Dispatch that serves only the lock timers is answered: its scrape holds series the
	// summary reads.
	if m, err := scrapeMetrics(srv.URL + "/locks"); err != nil || m[`envoy_dispatch_advisory_lock_hold_seconds_count{lock="issue-rank"}`] != 2 {
		t.Fatalf("scrapeMetrics of the lock timers alone = %v, %v", m, err)
	}
	for _, base := range []string{srv.URL + "/missing", srv.URL + "/other", "http://127.0.0.1:1"} {
		if _, err := scrapeMetrics(base); err == nil {
			t.Errorf("scrapeMetrics(%s) found no dispatch series and no error", base)
		}
	}
}

func TestHistogramPctIsTheUpperBoundOfThePercentilesBucket(t *testing.T) {
	inf := math.Inf(1)
	for _, c := range []struct {
		name    string
		buckets []histBucket
		want    float64
		found   bool
	}{
		{"p99 in a middle bucket", []histBucket{{inf, 1000}, {0.001, 980}, {0.005, 995}, {30, 1000}}, 0.005, true},
		{"p99 in the first bucket", []histBucket{{0.001, 100}, {0.005, 100}, {inf, 100}}, 0.001, true},
		{"p99 past the last finite bound", []histBucket{{0.001, 10}, {30, 90}, {inf, 100}}, inf, true},
		{"no acquire", []histBucket{{0.001, 0}, {inf, 0}}, 0, false},
		{"no bucket", nil, 0, false},
	} {
		got, found := histogramPct(c.buckets, 99)
		if found != c.found || (found && got != c.want) {
			t.Errorf("%s: %v, %t; want %v, %t", c.name, got, found, c.want, c.found)
		}
	}
}

func TestLockHoldReadingCountsEachCreateOnceAndGivesItsPercentiles(t *testing.T) {
	// Use hand-made scrapes so this test needs no server with the advisory-lock histogram.
	const beforeText = `envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.01"} 10
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.02"} 20
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.05"} 50
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="+Inf"} 50
envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"} 50
envoy_dispatch_advisory_lock_hold_seconds_sum{lock="owner-lock/project"} 0.75
envoy_dispatch_advisory_lock_wait_seconds_bucket{lock="owner-lock/project",le="0.05"} 40
envoy_dispatch_advisory_lock_wait_seconds_bucket{lock="owner-lock/project",le="+Inf"} 50
envoy_dispatch_advisory_lock_wait_seconds_count{lock="owner-lock/project"} 50
envoy_dispatch_advisory_lock_wait_seconds_sum{lock="owner-lock/project"} 0.5
`
	const afterText = `envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.01"} 70
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.02"} %d
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="0.05"} 150
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/project",le="+Inf"} %d
envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"} %d
envoy_dispatch_advisory_lock_hold_seconds_sum{lock="owner-lock/project"} 2
envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/issue"} 1000
envoy_dispatch_advisory_lock_hold_seconds_bucket{lock="owner-lock/issue",le="+Inf"} 1000
envoy_dispatch_advisory_lock_hold_seconds_sum{lock="owner-lock/issue"} 42
envoy_dispatch_advisory_lock_wait_seconds_bucket{lock="owner-lock/project",le="+Inf"} 150
envoy_dispatch_advisory_lock_wait_seconds_count{lock="owner-lock/project"} 150
envoy_dispatch_advisory_lock_wait_seconds_sum{lock="owner-lock/project"} 3
`
	const afterWait50 = `envoy_dispatch_advisory_lock_wait_seconds_bucket{lock="owner-lock/project",le="0.05"} %d
`
	before, err := parseMetrics(strings.NewReader(beforeText), metricsPrefixes...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                string
		after20, afterTotal int
		// afterWait50 is the after scrape's cumulative count of waits at most 50 ms; -1 leaves
		// that bucket out.
		afterWait50        int
		wantP99, wantShare float64
		wantErr            string
	}{
		// Of 100 observed creates, the 99th is either in the 20 ms bucket (99 there
		// cumulatively) or in the next one (only 98 at or under 20 ms). Of their 100 waits, 99 or
		// 98 took at most 50 ms.
		{"p99 below 20ms boundary", 119, 150, 139, 0.02, 0.99, ""},
		{"p99 above 20ms boundary", 118, 150, 138, 0.05, 0.98, ""},
		{"zero count refused", 20, 50, 139, 0, 0, "non-positive"},
		{"negative count refused", 20, 49, 139, 0, 0, "non-positive"},
		{"no 50 ms wait bucket refused", 119, 150, -1, 0, 0, "no wait bucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := fmt.Sprintf(afterText, tc.after20, tc.afterTotal, tc.afterTotal)
			if tc.afterWait50 >= 0 {
				text += fmt.Sprintf(afterWait50, tc.afterWait50)
			}
			after, err := parseMetrics(strings.NewReader(text), metricsPrefixes...)
			if err != nil {
				t.Fatal(err)
			}
			got, err := lockHoldReading(before, after, "owner-lock/project")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("lockHoldReading error = %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Count != 100 || got.Sum != 1.25 || got.P50 != 0.01 || got.P95 != 0.02 || got.P99 != tc.wantP99 {
				t.Errorf("lock hold = %+v, want count 100, sum 1.25 s, p50 0.01 s, p95 0.02 s, p99 %g s", got, tc.wantP99)
			}
			wantBuckets := []histBucket{{0.01, 60}, {0.02, float64(tc.after20 - 20)}, {0.05, 100}, {math.Inf(1), 100}}
			if !slices.Equal(got.Buckets, wantBuckets) {
				t.Errorf("buckets = %v, want %v", got.Buckets, wantBuckets)
			}
			if got.Waits != 100 || got.WaitsWithinBound != float64(tc.afterWait50-40) || got.WaitShareWithinBound != tc.wantShare {
				t.Errorf("lock waits = %g, %g of them at most 50 ms (share %g); want 100, %d and %g",
					got.Waits, got.WaitsWithinBound, got.WaitShareWithinBound, tc.afterWait50-40, tc.wantShare)
			}
		})
	}

	// The JSON fixture copies the owner-lock/project series from the two real scrapes in
	// testdata/metrics_advisory_locks.txt, with metricKey's sorted labels and unchanged values.
	// The capture records no timestamps, so the fixture omits them. Its two creates move the
	// project's owner lock from one hold and one wait to three of each.
	// Worked by hand: the two holds fall in the 0.2 s and 2 s buckets, so p50 (rank
	// ceil(0.5 × 2) = 1) is 0.2 s and p95 and p99 (rank 2) are 2 s. One of the two waits is
	// in the 2 ms bucket and the other in the 2 s bucket: the share at most 50 ms is 0.5.
	t.Run("the captured scrapes", func(t *testing.T) {
		data, err := os.ReadFile("testdata/metrics-bracket-lock-hold.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Creates int `json:"creates"`
			replayMetricsBracket
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		captured := fixtureLocks(t).locks
		for _, scrape := range []struct{ source, derived map[string]float64 }{
			{captured.first, fixture.Before.Metrics},
			{captured.last, fixture.After.Metrics},
		} {
			for key, value := range scrape.source {
				_, labels := splitMetricKey(key)
				if labels["lock"] == "owner-lock/project" {
					if got, ok := scrape.derived[key]; !ok || got != value {
						t.Errorf("derived fixture %s = %g (present %t), want captured value %g", key, got, ok, value)
					}
				}
			}
		}
		got, err := lockHoldReading(fixture.Before.Metrics, fixture.After.Metrics, "owner-lock/project")
		if err != nil {
			t.Fatal(err)
		}
		if got.Count != float64(fixture.Creates) || got.Count != 2 || got.P50 != 0.2 || got.P95 != 2 || got.P99 != 2 || math.Abs(got.Sum-1.967507839) > 1e-9 {
			t.Errorf("lock hold = %+v, want count 2, sum 1.967507839 s, p50 0.2 s, p95 and p99 2 s", got)
		}
		if got.Waits != 2 || got.WaitsWithinBound != 1 || got.WaitShareWithinBound != 0.5 {
			t.Errorf("lock waits = %g, %g of them at most 50 ms (share %g); want 2, 1 and 0.5",
				got.Waits, got.WaitsWithinBound, got.WaitShareWithinBound)
		}
	})
}

func metricsSample(at int, series map[string]float64) sample {
	return sample{At: time.Date(2026, 10, 28, 9, 0, at, 0, time.UTC), InWindow: true, Metrics: series}
}

func TestSummarizeMetricsTakesMaximaAndDeltas(t *testing.T) {
	bucket := func(pool, le string) string {
		return metricKey("dispatch_db_pool_acquire_seconds_bucket", map[string]string{"pool": pool, "le": le})
	}
	pool := func(name, p string) string { return metricKey(name, map[string]string{"pool": p}) }
	class := func(name, c string) string { return metricKey(name, map[string]string{"class": c}) }
	refused := func(c, reason string) string {
		return metricKey("dispatch_http_refused_total", map[string]string{"class": c, "reason": reason})
	}
	dropped := func(level string) string {
		return metricKey("dispatch_log_dropped_total", map[string]string{"level": level})
	}
	first := map[string]float64{
		bucket("requests", "0.001"): 100, bucket("requests", "0.005"): 100, bucket("requests", "30"): 100, bucket("requests", "+Inf"): 100,
		pool("dispatch_db_pool_acquire_seconds_count", "requests"): 100,
		pool("dispatch_db_pool_waiting", "requests"):               1, pool("dispatch_db_pool_in_use_conns", "requests"): 10,
		class("dispatch_http_queued", "read"): 0, class("dispatch_http_queued", "write"): 2,
		class("dispatch_http_in_flight", "read"): 5, class("dispatch_http_in_flight", "write"): 1,
		refused("read", "queue_full"): 3, refused("write", "queue_full"): 1, refused("read", "wait_exceeded"): 0,
		"dispatch_doc_writer_queued": 0, "dispatch_settlements_running": 1, "dispatch_settlements_waiting": 0,
		dropped("info"): 5, dropped("debug"): 0,
	}
	mid := map[string]float64{
		pool("dispatch_db_pool_waiting", "requests"): 40, pool("dispatch_db_pool_in_use_conns", "requests"): 64,
		class("dispatch_http_queued", "write"): 9, "dispatch_doc_writer_queued": 4, "dispatch_settlements_waiting": 3,
	}
	last := map[string]float64{
		bucket("requests", "0.001"): 1080, bucket("requests", "0.005"): 1095, bucket("requests", "30"): 1100, bucket("requests", "+Inf"): 1100,
		pool("dispatch_db_pool_acquire_seconds_count", "requests"): 1100,
		bucket("background", "0.001"):                              0, bucket("background", "30"): 0, bucket("background", "+Inf"): 10,
		pool("dispatch_db_pool_acquire_seconds_count", "background"): 10,
		pool("dispatch_db_pool_waiting", "requests"):                 0, pool("dispatch_db_pool_in_use_conns", "requests"): 12,
		class("dispatch_http_queued", "read"): 1, class("dispatch_http_queued", "write"): 0,
		class("dispatch_http_in_flight", "read"): 7, class("dispatch_http_in_flight", "write"): 1,
		refused("read", "queue_full"): 10, refused("write", "queue_full"): 4, refused("read", "wait_exceeded"): 2,
		"dispatch_doc_writer_queued": 1, "dispatch_settlements_running": 2, "dispatch_settlements_waiting": 0,
		dropped("info"): 9, dropped("debug"): 1,
	}
	failed := sample{At: time.Date(2026, 10, 28, 9, 0, 7, 0, time.UTC), InWindow: true, FailedReads: []string{readMetrics}}
	outside := metricsSample(59, map[string]float64{pool("dispatch_db_pool_waiting", "requests"): 999})
	outside.InWindow = false
	m := summarizeMetrics([]sample{metricsSample(0, first), metricsSample(5, mid), failed, metricsSample(10, last), outside}, 500)

	if m.Scraped != 3 || m.Skipped != 1 {
		t.Fatalf("scraped %d skipped %d, want 3 and 1", m.Scraped, m.Skipped)
	}
	req := m.Pools["requests"]
	if req.WaitingMax == nil || *req.WaitingMax != 40 || req.InUseMax == nil || *req.InUseMax != 64 {
		t.Errorf("requests pool waiting %v in use %v, want maxima 40 and 64", req.WaitingMax, req.InUseMax)
	}
	if req.AcquireP99Ms == nil || *req.AcquireP99Ms != 5 || req.AcquireP99AboveMs != nil {
		t.Errorf("requests pool acquire p99 %v (above %v), want the 5 ms bucket", req.AcquireP99Ms, req.AcquireP99AboveMs)
	}
	if req.Checkouts == nil || *req.Checkouts != 1000 {
		t.Errorf("requests pool checkouts %v, want 1000", req.Checkouts)
	}
	bg := m.Pools["background"]
	if bg.AcquireP99Ms != nil || bg.AcquireP99AboveMs == nil || *bg.AcquireP99AboveMs != 30000 || bg.WaitingMax != nil {
		t.Errorf("background pool: p99 %v above %v waiting %v; want past 30,000 ms and no waiting series", bg.AcquireP99Ms, bg.AcquireP99AboveMs, bg.WaitingMax)
	}
	if m.CheckoutsPerRequest == nil || *m.CheckoutsPerRequest != 2 {
		t.Errorf("checkouts per request %v, want 1000 / 500 = 2", m.CheckoutsPerRequest)
	}
	if m.HTTPQueuedMax["read"] != 1 || m.HTTPQueuedMax["write"] != 9 || m.HTTPInFlightMax["read"] != 7 || m.HTTPInFlightMax["write"] != 1 {
		t.Errorf("HTTP queued %v in flight %v", m.HTTPQueuedMax, m.HTTPInFlightMax)
	}
	if m.HTTPRefused["queue_full"] != 10 || m.HTTPRefused["wait_exceeded"] != 2 {
		t.Errorf("HTTP refused %v, want queue_full 10 (both classes) and wait_exceeded 2", m.HTTPRefused)
	}
	if *m.DocWriterQueuedMax != 4 || *m.SettlementsRunningMax != 2 || *m.SettlementsWaitingMax != 3 || *m.LogDropped != 5 {
		t.Errorf("doc writer %v settlements %v / %v log dropped %v; want 4, 2 / 3, 5",
			*m.DocWriterQueuedMax, *m.SettlementsRunningMax, *m.SettlementsWaitingMax, *m.LogDropped)
	}

	none := summarizeMetrics([]sample{failed, failed}, 500)
	if none.Scraped != 0 || none.Skipped != 2 || none.Pools != nil || none.CheckoutsPerRequest != nil || none.LogDropped != nil {
		t.Errorf("no scrape worked: %+v", none)
	}
	one := summarizeMetrics([]sample{metricsSample(0, first)}, 500)
	if one.Pools["requests"].WaitingMax == nil || one.Pools["requests"].Checkouts != nil || one.CheckoutsPerRequest != nil || one.LogDropped != nil {
		t.Errorf("one sample: %+v", one)
	}
}
