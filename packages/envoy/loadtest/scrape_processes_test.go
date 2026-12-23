package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// envoyMetricsBody is a minimal envoy_dispatch_* exposition a pod's /metrics serves, enough for
// scrapeEnvoyMetrics to keep a series.
const envoyMetricsBody = "envoy_dispatch_http_request_duration_seconds_count{method=\"GET\",route=\"/api/v1/issues/{key}\",code=\"2xx\"} 42\n"

func envoyMetricsServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, envoyMetricsBody)
	}))
}

// readProcessRecords reads envoy-processes.jsonl back into its records.
func readProcessRecords(t *testing.T, path string) []judgeProcessRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recs []judgeProcessRecord
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec judgeProcessRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("a line of %s is not a process record: %v", path, err)
		}
		recs = append(recs, rec)
	}
	return recs
}

// TestScrapeProcessesSamplesEachPodAndMergesItsPodRecord: a pod that stops answering mid-run keeps
// its address with null-series scrapes after it stops, a pod that appears mid-run gets its own
// record from its first scrape, and each address's -pods record fills the edges the scrapes do not
// hold (an address with no record keeps a zero start and empty final log).
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes.
func TestScrapeProcessesSamplesEachPodAndMergesItsPodRecord(t *testing.T) {
	srvA := envoyMetricsServer()
	srvB := envoyMetricsServer()
	defer srvB.Close()
	addrA := strings.TrimPrefix(srvA.URL, "http://")
	addrB := strings.TrimPrefix(srvB.URL, "http://")

	rounds := 0
	resolve := func() ([]string, error) {
		rounds++
		if rounds <= 2 { // B appears from the third round
			return []string{addrA}, nil
		}
		return []string{addrA, addrB}, nil
	}
	tick := winStart
	var nowMu sync.Mutex
	now := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		at := tick
		tick = tick.Add(judgeScrapeInterval)
		return at
	}
	s := newProcessScraper(resolve, now, noWindowStart)

	s.round() // 1: A answers
	s.round() // 2: A answers
	srvA.Close()
	s.round() // 3: A stopped answering (null series); B answers
	s.round() // 4: A still gone; B answers

	podsPath := filepath.Join(t.TempDir(), "pods.json")
	pb, err := json.Marshal([]podEntry{{Address: addrA, Ended: true, FinalLog: "final-a.log", Unstamped: 7}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(podsPath, pb, 0o600); err != nil {
		t.Fatal(err)
	}
	pods, err := readPodsFile(podsPath)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), judgeProcessesFile)
	if err := s.writeRecords(out, pods); err != nil {
		t.Fatal(err)
	}

	recs := readProcessRecords(t, out)
	if len(recs) != 2 || recs[0].Address != addrA || recs[1].Address != addrB {
		t.Fatalf("records = %+v, want A then B in first-seen order", recs)
	}
	a := recs[0]
	if len(a.Scrapes) != 4 {
		t.Fatalf("pod A has %d scrapes, want the 4 rounds", len(a.Scrapes))
	}
	if a.Scrapes[0].Series == nil || a.Scrapes[1].Series == nil {
		t.Error("pod A's first two scrapes have no series though it answered")
	}
	if a.Scrapes[2].Series != nil || a.Scrapes[3].Series != nil {
		t.Error("pod A's scrapes after it stopped answering carry a series, not the null a failed scrape says")
	}
	if !a.Ended || a.FinalLog != "final-a.log" || a.Unstamped != 7 || !a.StartTime.IsZero() {
		t.Errorf("pod A's record did not take its -pods edges: %+v", a)
	}
	b := recs[1]
	if len(b.Scrapes) != 2 || b.Scrapes[0].Series == nil || b.Scrapes[1].Series == nil {
		t.Errorf("pod B has %d scrapes (want the 2 after it appeared, each with a series): %+v", len(b.Scrapes), b.Scrapes)
	}
	if b.Ended || b.FinalLog != "" || !b.StartTime.IsZero() {
		t.Errorf("pod B, absent from -pods, did not keep a zero start and empty final log: %+v", b)
	}
}

// TestRoundScrapesAddressesConcurrently: one slow address does not shift a later address's scrape
// time, because a round scrapes every address at once. Seen failing first: round scraped the
// addresses one after another, so the fast address's At trailed the slow one's whole read.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes; its 100 ms bound is time the load of tests running beside it could use up.
func TestRoundScrapesAddressesConcurrently(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, envoyMetricsBody)
	}))
	defer slow.Close()
	fast := envoyMetricsServer()
	defer fast.Close()
	slowAddr := strings.TrimPrefix(slow.URL, "http://")
	fastAddr := strings.TrimPrefix(fast.URL, "http://")
	// resolve returns the slow address first, so a sequential round would scrape it before the fast
	// one and stamp the fast one 200 ms late.
	s := newProcessScraper(func() ([]string, error) { return []string{slowAddr, fastAddr}, nil }, time.Now, noWindowStart)
	start := time.Now()
	s.round()
	if len(s.scrapes[fastAddr]) != 1 {
		t.Fatalf("the fast address has %d scrapes, want 1", len(s.scrapes[fastAddr]))
	}
	if d := s.scrapes[fastAddr][0].At.Sub(start); d > 100*time.Millisecond {
		t.Errorf("the fast address was stamped %s after the round's start; a slow address shifted it", d)
	}
}

// TestScrapeProcessesKeepsThePoolGaugesOfEveryScrape: a pod that serves the server's pool gauges
// beside its envoy_dispatch_* series has each scrape keep its pool's connections in use, the
// interior scrapes too, which the scraper cuts to what every scrape needs, so the sizing reads the
// in-use reading of every scrape; a series of neither kind is not kept, and an interior scrape
// drops its buckets.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes.
func TestScrapeProcessesKeepsThePoolGaugesOfEveryScrape(t *testing.T) {
	var scrapes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := scrapes.Add(1)
		_, _ = fmt.Fprintf(w, "%s"+
			"envoy_dispatch_db_pool_acquire_seconds_bucket{pool=\"shared\",le=\"0.005\"} %d\n"+
			"dispatch_db_pool_in_use_conns{pool=\"shared\"} %d\n"+
			"dispatch_db_pool_max_conns{pool=\"shared\"} 64\n"+
			"go_goroutines 12\n", envoyMetricsBody, n, 10*n)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	s := newProcessScraper(func() ([]string, error) { return []string{addr}, nil }, time.Now, noWindowStart)
	for range 3 {
		s.round()
	}
	got := s.scrapes[addr]
	if len(got) != 3 {
		t.Fatalf("%d scrapes, want 3", len(got))
	}
	inUse := metricKey(poolInUseGauge, map[string]string{"pool": "shared"})
	bucket := metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "shared", "le": "0.005"})
	for i, scrape := range got {
		if v, ok := scrape.Series[inUse]; !ok || v != float64(10*(i+1)) {
			t.Errorf("scrape %d holds the pool's connections in use %v (kept %t), want %d", i+1, v, ok, 10*(i+1))
		}
		if _, ok := scrape.Series["go_goroutines"]; ok {
			t.Errorf("scrape %d kept a series that is neither the server's nor a pool gauge", i+1)
		}
	}
	if _, ok := got[1].Series[bucket]; ok {
		t.Error("the interior scrape kept its buckets, which only a process's first and last scrapes need")
	}
}
