package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLatencyInput(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheServerLatencyReducerReadsCapturedRequestLines(t *testing.T) {
	log := string(readTestFixture(t, "request-lines-production.txt"))
	report, err := reduceServerLatency(strings.NewReader(log), nil)
	if err != nil {
		t.Fatal(err)
	}
	// n, p50, p95, p99, max, >= 1000 ms, 5xx, 503, non-429 4xx.
	want := map[string][9]int{
		"GET /api/v1/asks/{id}":                            {3, 75, 262, 262, 262, 0, 0, 0, 0},
		"GET /api/v1/references":                           {4, 400, 1152, 1152, 1152, 2, 0, 0, 0},
		"GET /api/v1/inbox":                                {2, 742, 870, 870, 870, 0, 0, 0, 0},
		"GET /api/v1/comments/{id}":                        {2, 18, 84, 84, 84, 0, 0, 0, 0},
		"GET /api/v1/search":                               {4, 16397, 16878, 16878, 16878, 4, 3, 3, 1},
		"GET /api/v1/agents/{session_id}/answers":          {1, 81, 81, 81, 81, 0, 0, 0, 1},
		"GET /api/v1/issues/{key}":                         {2, 7725, 24500, 24500, 24500, 2, 0, 0, 2},
		"GET /api/v1/issues/{key}/artifacts/{slug}/blocks": {1, 12, 12, 12, 12, 0, 0, 0, 1},
		"GET unmatched":                                    {2, 0, 0, 0, 0, 0, 0, 0, 2},
		"POST /api/v1/issues/{key}/comments":               {1, 1000, 1000, 1000, 1000, 1, 0, 0, 0},
	}
	if len(report.Routes) != len(want) {
		t.Errorf("got %d routes, want %d", len(report.Routes), len(want))
	}
	for path, expected := range want {
		s := report.Routes[path]
		if got := [9]int{s.Count, s.P50, s.P95, s.P99, s.Max, s.Slow, s.ServerErrors, s.Unavailable, s.ClientErrors}; got != expected {
			t.Errorf("%s: got %v, want %v", path, got, expected)
		}
	}
	for _, tc := range []struct{ route, want string }{
		{"GET /api/v1/asks/{id}", "pass (n=3)"},
		{"GET /api/v1/comments/{id}", "pass (n=2)"},
		{"GET /api/v1/references", "fail: p95, p99 (n=4)"},
		{"GET /api/v1/search", "fail: p95, p99, errors (n=4)"},
		{"GET unmatched", "not judged"},
	} {
		if got := latencyDecision(tc.route, report.Routes[tc.route], false); got != tc.want {
			t.Errorf("%s: decision %q, want %q", tc.route, got, tc.want)
		}
	}

	first, _, _ := strings.Cut(log, "\n")
	for _, tc := range []struct{ name, line, why string }{
		{"cut in the middle of a field", strings.Replace(first, `user_agent="loadgen/1"`, `user_agent="loadgen/1`, 1), "line 1"},
		{"missing route", strings.Replace(first, " route=/api/v1/asks/{id}", "", 1), "route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := reduceServerLatency(strings.NewReader(tc.line), nil)
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("got %v, want %q", err, tc.why)
			}
		})
	}
	t.Run("uncovered required route", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "latency.md")
		log := writeLatencyInput(t, filepath.Join(dir, "dispatch.log"), strings.Replace(first, `"loadgen/1"`, `"loadgen/1 s1 41"`, 1)+"\n")
		window := writeLatencyInput(t, filepath.Join(dir, "window-requests.txt"), "41 shared GET /api/v1/asks/{ask_id}\n")
		routes := writeLatencyInput(t, filepath.Join(dir, "routes"), "GET /api/v1/asks/open\n")
		if code := runServerLatency([]string{"--log", log, "--window", window, "--routes", routes, "--out", out}, io.Discard); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		b, err := os.ReadFile(out)
		if err != nil || !strings.Contains(string(b), "`GET /api/v1/asks/open` | 0") || !strings.Contains(string(b), "fail: no request lines") {
			t.Fatalf("report: %s (%v)", b, err)
		}
	})
	t.Run("429 fails the server error limit", func(t *testing.T) {
		v := newVerdictWitness(t)
		v.request(askMixName, askPattern, 429, 1, false, true)
		writeLatencyInput(t, v.window, v.windowText.String())
		writeLatencyInput(t, v.log, v.logText.String())
		if code := runServerLatency([]string{"--log", v.log, "--window", v.window, "--out", v.latency}, io.Discard); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		b, err := os.ReadFile(v.latency)
		if err != nil || !strings.Contains(string(b), "fail: errors") {
			t.Fatalf("report: %s (%v)", b, err)
		}
	})
	t.Run("subscriber routes are report-only", func(t *testing.T) {
		v := newVerdictWitness(t)
		v.request("browser GET /api/v1/issues/{key}/subscribers", v1SubscriberPattern, 503, 1001, false, true)
		writeLatencyInput(t, v.window, v.windowText.String())
		writeLatencyInput(t, v.log, v.logText.String())
		routes := writeLatencyInput(t, filepath.Join(t.TempDir(), "routes"), v2SubscriberPattern+"\n")
		args := []string{"--log", v.log, "--window", v.window, "--routes", routes, "--out", v.latency, "--subscribers", "reported"}
		if code := runServerLatency(args, io.Discard); code != 0 {
			t.Fatalf("exit %d, want 0", code)
		}
		b, err := os.ReadFile(v.latency)
		if err != nil || strings.Count(string(b), "| report-only |") != 2 {
			t.Fatalf("report: %s (%v)", b, err)
		}
	})
}

func TestTheReducerMatchesTheWindowsRequestsOneForOne(t *testing.T) {
	log := string(readTestFixture(t, "request-lines-window.txt"))
	dir := t.TempDir()
	logPath, out := filepath.Join(dir, "dispatch.log"), filepath.Join(dir, "latency.md")
	args := []string{"--log", logPath, "--window", filepath.Join("testdata", "window-requests.txt"), "--out", out}
	run := func(text string, want int) latencyReport {
		t.Helper()
		writeLatencyInput(t, logPath, text)
		var stderr strings.Builder
		if code := runServerLatency(args, &stderr); code != want {
			t.Fatalf("exit %d, want %d; stderr: %s", code, want, &stderr)
		}
		r, err := readLatencyReport(out)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	report := run(log, 0)
	routes := []string{"GET /api/v1/asks/open", "GET /api/v1/asks/{id}", "GET /api/v1/references", "GET /api/v2/asks"}
	if report.Step != "s1" || len(report.Routes) != len(routes) {
		t.Fatalf("report: %+v", report)
	}
	for i, path := range routes {
		if s := report.Routes[path]; s.Count != 1 {
			t.Errorf("%s: %d requests, want one", path, s.Count)
		}
		lines := strings.Split(log, "\n")
		without := strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		short := run(without, 2)
		found := false
		for _, route := range short.Window {
			found = found || route.Missing == uint64(41+i)
		}
		if !found {
			t.Errorf("report does not name missing request %d: %+v", 41+i, short)
		}
	}
	first, _, _ := strings.Cut(log, "\n")
	writeLatencyInput(t, logPath, log+first+"\n")
	var stderr strings.Builder
	if code := runServerLatency(args, &stderr); code != 2 || !strings.Contains(stderr.String(), "duplicate request 41") {
		t.Fatalf("duplicate: exit %d, stderr %s", code, &stderr)
	}
}
