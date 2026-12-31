package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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
		if rounds <= 2 {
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

	s.round()
	s.round()
	srvA.Close()
	s.round()
	s.round()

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
	for _, scrape := range a.Scrapes {
		if !scrape.CompletedAt.After(scrape.At) {
			t.Errorf("scrape at %s has no later completion bound: %s", scrape.At, scrape.CompletedAt)
		}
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
// time, because a round scrapes every address at once: the slow address answers only once the fast
// address has been asked, so a round that scraped them one after another would see the slow
// scrape give up at its client's bound with no series.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes.
func TestRoundScrapesAddressesConcurrently(t *testing.T) {
	asked := make(chan struct{})
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		_, _ = io.WriteString(w, envoyMetricsBody)
	}))
	defer fast.Close()
	answered := make(chan time.Time, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-asked:
		case <-r.Context().Done():
			return
		}
		answered <- time.Now()
		_, _ = io.WriteString(w, envoyMetricsBody)
	}))
	defer slow.Close()
	slowAddr := strings.TrimPrefix(slow.URL, "http://")
	fastAddr := strings.TrimPrefix(fast.URL, "http://")
	s := newProcessScraper(func() ([]string, error) { return []string{slowAddr, fastAddr}, nil }, time.Now, noWindowStart)
	s.round()
	if len(s.scrapes[fastAddr]) != 1 || len(s.scrapes[slowAddr]) != 1 {
		t.Fatalf("the fast address has %d scrapes and the slow %d, want 1 each", len(s.scrapes[fastAddr]), len(s.scrapes[slowAddr]))
	}
	if s.scrapes[slowAddr][0].Series == nil {
		t.Fatal("the slow address's scrape gave up before the fast address was asked: the round scraped them one after another")
	}
	slowAnswered := <-answered
	if at := s.scrapes[fastAddr][0].At; at.After(slowAnswered) {
		t.Errorf("the fast address was stamped at %s, after the slow address answered at %s; a slow address shifted it", at, slowAnswered)
	}
	if completed := s.scrapes[slowAddr][0].CompletedAt; completed.Before(slowAnswered) || completed.IsZero() {
		t.Errorf("the slow scrape's completion %s precedes the response at %s", completed, slowAnswered)
	}
}

// TestScrapeProcessesKeepsThePoolGaugesOfEveryScrape: a pod that serves the server's pool gauges
// beside its envoy_dispatch_* series has each scrape keep its pool's connections in use, the
// older scrapes too, which the scraper cuts to what every scrape needs, so the sizing reads the
// in-use reading of every scrape; a series of neither kind is not kept, and a scrape older than
// those that stay whole while no window is known drops its buckets.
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
			"dispatch_db_pool_backend_conns{pool=\"shared\"} 70\n"+
			"go_goroutines 12\n", envoyMetricsBody, n, 10*n)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	s := newProcessScraper(func() ([]string, error) { return []string{addr}, nil }, time.Now, noWindowStart)
	const rounds = wholeUntilTheWindowIsKnown + 1
	for range rounds {
		s.round()
	}
	got := s.scrapes[addr]
	if len(got) != rounds {
		t.Fatalf("%d scrapes, want %d", len(got), rounds)
	}
	inUse := metricKey(poolInUseGauge, map[string]string{"pool": "shared"})
	bucket := metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "shared", "le": "0.005"})
	for i, scrape := range got {
		if v, ok := scrape.Series[inUse]; !ok || v != float64(10*(i+1)) {
			t.Errorf("scrape %d holds the pool's connections in use %v (kept %t), want %d", i+1, v, ok, 10*(i+1))
		}
		if v, ok := scrape.Series[metricKey("dispatch_db_pool_backend_conns", map[string]string{"pool": "shared"})]; !ok || v != 70 {
			t.Errorf("scrape %d lost the actual backend count: %g (kept %t)", i+1, v, ok)
		}
		if _, ok := scrape.Series["go_goroutines"]; ok {
			t.Errorf("scrape %d kept a series that is neither the server's nor a pool gauge", i+1)
		}
	}
	for i, scrape := range got {
		if _, whole := scrape.Series[bucket]; whole != (i > 0) {
			t.Errorf("scrape %d of %d kept its buckets: %t, want the newest %d alone to keep them", i+1, rounds, whole, wholeUntilTheWindowIsKnown)
		}
	}
}

// An interior scrape keeps each outcome of the outbox's lane runs beside the counts every scrape
// keeps, so the judge reads envoy_dispatch_outbox_windows_total at the window's end, not only at
// its start and at the process's last scrape.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes.
func TestScrapeProcessesKeepsTheOutboxLaneRunsOfEveryScrape(t *testing.T) {
	var scrapes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := scrapes.Add(1)
		_, _ = fmt.Fprintf(w, "%senvoy_dispatch_outbox_windows_total{outcome=\"batch\"} %d\nenvoy_dispatch_outbox_windows_total{outcome=\"one_at_a_time\"} %d\n",
			envoyMetricsBody, 5*n, n)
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
	batch := metricKey(outboxWindowsMetric, map[string]string{"outcome": "batch"})
	single := metricKey(outboxWindowsMetric, map[string]string{"outcome": "one_at_a_time"})
	if b, one := got[1].Series[batch], got[1].Series[single]; b != 10 || one != 2 {
		t.Errorf("the interior scrape holds %g batch and %g one-at-a-time lane runs, want 10 and 2", b, one)
	}
}

// TestScrapeProcessesRecordsTheSeriesEachProcessDeclares: a process's first scrape names every
// series its /metrics declares, one with no sample and one outside the kept prefixes included, and
// a later scrape names them again only when they change.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient's scrapes), whose idle connections another test's httptest.Server.Close closes.
func TestScrapeProcessesRecordsTheSeriesEachProcessDeclares(t *testing.T) {
	var scrapes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "# HELP envoy_dispatch_live_delivery_seconds Quiet.\n# TYPE envoy_dispatch_live_delivery_seconds histogram\n"+
			"# TYPE dispatch_http_queued gauge\ndispatch_http_queued{class=\"read\"} 1\n"+envoyMetricsBody)
		if scrapes.Add(1) == 3 {
			_, _ = io.WriteString(w, "# TYPE envoy_dispatch_late_total counter\n")
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	s := newProcessScraper(func() ([]string, error) { return []string{addr}, nil }, time.Now, noWindowStart)
	for range 3 {
		s.round()
	}
	out := filepath.Join(t.TempDir(), judgeProcessesFile)
	if err := s.writeRecords(out, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Scrapes []struct {
			Declared []string
			Series   map[string]float64
		} `json:"scrapes"`
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	first := []string{"dispatch_http_queued", "envoy_dispatch_live_delivery_seconds"}
	for i, want := range [][]string{first, nil, append([]string{first[0], "envoy_dispatch_late_total"}, first[1])} {
		if got := rec.Scrapes[i].Declared; !slices.Equal(got, want) {
			t.Errorf("scrape %d declares %q, want %q", i+1, got, want)
		}
		if _, kept := rec.Scrapes[i].Series[`dispatch_http_queued{class="read"}`]; kept {
			t.Errorf("scrape %d kept the value of a series outside its prefixes", i+1)
		}
	}
}
