package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const metricsText = `# HELP envoy_dispatch_question_blocks_cache_entries Cached document versions.
# TYPE envoy_dispatch_question_blocks_cache_entries gauge
envoy_dispatch_question_blocks_cache_entries 3
envoy_dispatch_question_blocks_cache_bytes 0
envoy_dispatch_markdown_engine_calls 12 1730000000000
envoy_dispatch_result_roles_named_total{role="tester",session="agent"} 1.5e1
envoy_dispatch_label_escapes{path="a\"b\\c\nd"} 1
go_goroutines 42
process_cpu_seconds_total 1.25
dispatch_db_pool_waiting{pool="requests"} 99
`

func TestParseMetricsKeepsTheDispatchSeries(t *testing.T) {
	m, err := parseMetrics(strings.NewReader(metricsText), metricsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		`envoy_dispatch_question_blocks_cache_entries`:                           3,
		`envoy_dispatch_question_blocks_cache_bytes`:                             0,
		`envoy_dispatch_markdown_engine_calls`:                                   12,
		`envoy_dispatch_result_roles_named_total{role="tester",session="agent"}`: 15,
		`envoy_dispatch_label_escapes{path="a\"b\\c\nd"}`:                        1,
	}
	if len(m) != len(want) {
		t.Fatalf("parsed %d series %v, want %d", len(m), m, len(want))
	}
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			t.Errorf("%s = %v (present %t), want %v", k, got, ok, v)
		}
	}
	labels, _, err := parseLabels(`path="a\"b\\c\nd"} 1`)
	if err != nil || labels["path"] != "a\"b\\c\nd" {
		t.Errorf("parseLabels: %q, %v", labels, err)
	}
	for _, bad := range []string{
		"envoy_dispatch_x{pool=\"requests\" 1\n",
		"envoy_dispatch_x{pool=requests} 1\n",
		"envoy_dispatch_x\n",
		"envoy_dispatch_x one\n",
		"envoy_dispatch_x 1 2 3\n",
	} {
		if _, err := parseMetrics(strings.NewReader(bad), metricsPrefix); err == nil {
			t.Errorf("%q parsed without an error", bad)
		}
	}
}

func TestScrapeMetricsFailsWithoutTheEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/metrics":
			_, _ = fmt.Fprint(w, metricsText)
		case "/other/metrics":
			_, _ = fmt.Fprint(w, "go_goroutines 3\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if m, err := scrapeMetrics(srv.URL + "/ok"); err != nil || m[`envoy_dispatch_markdown_engine_calls`] != 12 || m[`envoy_dispatch_question_blocks_cache_entries`] != 3 || len(m) != 5 {
		t.Fatalf("scrapeMetrics = %v, %v", m, err)
	}
	for _, base := range []string{srv.URL + "/missing", srv.URL + "/other", "http://127.0.0.1:1"} {
		if _, err := scrapeMetrics(base); err == nil {
			t.Errorf("scrapeMetrics(%s) found no dispatch series and no error", base)
		}
	}
}
