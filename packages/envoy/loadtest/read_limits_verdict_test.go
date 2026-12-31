package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	askPattern          = "GET /api/v1/asks/{id}"
	askMixName          = "plain GET /api/v1/asks/{ask_id}"
	v1SubscriberPattern = "GET /api/v1/issues/{key}/subscribers"
	v2SubscriberPattern = "GET /api/v2/issues/{key}/subscribers"
	threadFloorPattern  = "GET /api/v2/me/threads"
)

type verdictWitness struct {
	t                                               *testing.T
	mix, readers, v1, v2, window, log, latency, sum string
	summary                                         summary
	mixText                                         string
	logText                                         strings.Builder
	recs                                            []reqRec
	listed                                          []string
	n                                               int
}

func newVerdictWitness(t *testing.T) *verdictWitness {
	dir := t.TempDir()
	v := &verdictWitness{
		t:   t,
		mix: filepath.Join(dir, "mix.txt"), readers: filepath.Join(dir, "readers.txt"),
		v1: filepath.Join(dir, "routes-v1.json"), v2: filepath.Join(dir, "routes-v2.json"),
		window: filepath.Join(dir, "window-requests.txt"), log: filepath.Join(dir, "dispatch.log"),
		latency: filepath.Join(dir, "server-latency.md"), sum: filepath.Join(dir, "summary.json"),
	}
	writeLatencyInput(t, v.readers, "alice@example.test\n")
	for _, f := range []struct {
		path, key string
		patterns  []string
	}{
		{v.v1, "routes", []string{v1SubscriberPattern}},
		{v.v2, "items", []string{v2SubscriberPattern, threadFloorPattern}},
	} {
		var index map[string]any
		readFixtureJSON(t, filepath.Join("testdata", filepath.Base(f.path)), &index)
		rows := index[f.key].([]any)
		for _, p := range f.patterns {
			rows = append(rows, map[string]string{"method": "GET", "path": strings.TrimPrefix(p, "GET ")})
		}
		index[f.key] = rows
		if f.key == "items" {
			index["limit"], index["total"] = len(rows), len(rows)
		}
		b, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		writeLatencyInput(t, f.path, string(b))
	}
	v.summary.Config = summaryConfig{Step: "s1", RouteMix: v.mix, Readers: v.readers, ReaderCount: 1,
		DurationS: 1800, Schedule: schedule{{Factor: 1, DurationS: 1800}}}
	v.summary.Requests.Routes = make(map[string]routeSummary)
	return v
}

func (v *verdictWitness) mixLine(name string, day float64, trees bool) {
	v.weightedMixLine(name, day, day, trees)
}

func (v *verdictWitness) weightedMixLine(name string, day, weight float64, trees bool) {
	caller, template, _ := strings.Cut(name, " GET ")
	option := ""
	if trees {
		option = " trees"
	}
	v.mixText += fmt.Sprintf("# requests_per_day=%g\n%g %s person GET %s%s\n", day, weight, caller, template, option)
	v.summary.Config.RequestsPerS += weight / 8640
}

func (v *verdictWitness) request(name, pattern string, status, ms int, transport, logLine bool) {
	v.n++
	rec := reqRec{route: name, seq: uint64(v.n), status: status, transport: transport}
	v.recs = append(v.recs, rec)
	if logLine {
		v.logRequest(v.n, pattern, status, ms)
	}
	one := summarizeRequests([]reqRec{rec}, 0, map[string]routeSchedule{name: {scheduled: 1}}, 0, readLimitsWindowS).Routes[name]
	r := v.summary.Requests.Routes[name]
	r.Count += one.Count
	r.Scheduled += one.Scheduled
	r.Answered += one.Answered
	r.TransportErrors += one.TransportErrors
	r.Failures += one.Failures
	v.summary.Requests.Routes[name] = r
}

func (v *verdictWitness) logRequest(n int, pattern string, status, ms int) {
	v.logRequestAt("2026-12-03T08:00:01.500Z", n, pattern, status, ms, 0)
}

func (v *verdictWitness) logRequestAt(end string, n int, pattern string, status, ms, waitMs int) {
	fmt.Fprintf(&v.logText, `time=%s level=INFO msg="dispatch: request" method=GET route=%s user_agent="loadgen/1 s1 %d" status=%d elapsed_ms=%d bytes=52 db_ms=0 db_calls=0 db_wait_ms=%d roster_wait_ms=0`+"\n", end, strings.TrimPrefix(pattern, "GET "), n, status, ms, waitMs)
}

func (v *verdictWitness) run(mode string) (int, string) {
	v.t.Helper()
	b, err := json.Marshal(v.summary)
	if err != nil {
		v.t.Fatal(err)
	}
	writeLatencyInput(v.t, v.sum, string(b))
	writeLatencyInput(v.t, v.mix, v.mixText)
	if err := (&step{cfg: runConfig{out: filepath.Dir(v.window)}, pops: []*population{{rs: v.recs}}}).writeWindowRequests(); err != nil {
		v.t.Fatal(err)
	}
	writeLatencyInput(v.t, v.log, v.logText.String())
	reduce := []string{"--log", v.log, "--window", v.window, "--out", v.latency}
	if len(v.listed) > 0 {
		reduce = append(reduce, "--routes", writeLatencyInput(v.t, v.log+".routes", strings.Join(v.listed, "\n")+"\n"))
	}
	_ = serverLatency(reduce, io.Discard, io.Discard)
	var output strings.Builder
	var code commandExit
	if err := runReadLimitsVerdict([]string{"--summary", v.sum, "--latency", v.latency, "--mix", v.mix, "--readers", v.readers,
		"--routes-v1", v.v1, "--routes-v2", v.v2, "--subscribers", mode}, &output, &output); err != nil && !errors.As(err, &code) {
		v.t.Fatal(err)
	}
	return int(code), output.String()
}

func TestTheReadLimitsVerdictNeedsTheDeliveredLoad(t *testing.T) {
	t.Parallel()
	ask := func(v *verdictWitness, n int, status, ms int) {
		for range n {
			v.request(askMixName, askPattern, status, ms, false, true)
		}
	}
	good := func(v *verdictWitness) { ask(v, 1, 200, 10) }
	changeCounts := func(v *verdictWitness, change func(*routeSummary)) {
		r := v.summary.Requests.Routes[askMixName]
		change(&r)
		v.summary.Requests.Routes[askMixName] = r
	}
	loggedTimeout := func(v *verdictWitness) {
		v.request(askMixName, askPattern, 0, 0, true, false)
		v.logRequest(v.n, askPattern, 200, 10)
	}
	subscriber := func(pattern string, status, ms int, day float64) func(*verdictWitness) {
		return func(v *verdictWitness) {
			good(v)
			name := "agent " + pattern
			v.weightedMixLine(name, day, 8640, false)
			v.request(name, pattern, status, ms, false, true)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*verdictWitness)
		mode  string
		code  int
		want  []string
	}{
		{"half rate", func(v *verdictWitness) { good(v); v.summary.Config.RequestsPerS /= 2 }, "judged", 2, []string{"no verdict", "requests_per_s"}},
		{"no readers file", func(v *verdictWitness) { good(v); v.summary.Config.Readers = "" }, "judged", 2, []string{"no verdict", "readers"}},
		{"another readers file", func(v *verdictWitness) {
			good(v)
			v.summary.Config.Readers = writeLatencyInput(t, v.readers+".other", "alice@example.test\n")
		}, "judged", 2, []string{"no verdict", "readers"}},
		{"half schedule factor", func(v *verdictWitness) { good(v); v.summary.Config.Schedule[0].Factor = 0.5 }, "judged", 2, []string{"no verdict", "1x:30m"}},
		{"short window", func(v *verdictWitness) { good(v); v.summary.Config.DurationS-- }, "judged", 2, []string{"no verdict", "30-minute"}},
		{"one factor for the full window", good, "judged", 0, []string{"Verdict: pass", askPattern}},
		{"set aside", func(v *verdictWitness) { good(v); v.summary.SetAside = new(setAsideSummary) }, "judged", 2, []string{"no verdict", "set_aside"}},
		{"dropped", func(v *verdictWitness) {
			good(v)
			changeCounts(v, func(r *routeSummary) { r.Scheduled++; r.DroppedInflightCap++ })
		}, "judged", 2, []string{"no verdict", "dropped", askMixName}},
		{"sent fewer than scheduled", func(v *verdictWitness) {
			good(v)
			v.summary.Requests = summarizeRequests([]reqRec{{route: askMixName, status: 200}}, 0,
				map[string]routeSchedule{askMixName: {scheduled: 2}}, 1, readLimitsWindowS)
		}, "judged", 2, []string{"no verdict", "sent 1 of 2 scheduled", askMixName}},
		{"log count not answered count", func(v *verdictWitness) { good(v); changeCounts(v, func(r *routeSummary) { r.Answered-- }) }, "judged", 2, []string{"no verdict", "answered", askMixName}},
		{"all routes within limits", func(v *verdictWitness) { ask(v, 999, 200, 300); ask(v, 1, 503, 300) }, "judged", 0, []string{"Verdict: pass", askPattern}},
		{"p99 exceeds one second", func(v *verdictWitness) { ask(v, 19, 200, 10); ask(v, 1, 200, 1001) }, "judged", 1, []string{"Verdict: fail", askPattern, "fail: p99"}},
		{"transport plus 5xx", func(v *verdictWitness) {
			ask(v, 998, 200, 10)
			ask(v, 1, 503, 10)
			v.request(askMixName, askPattern, 0, 0, true, false)
		}, "judged", 1, []string{"Verdict: fail", askPattern, "fail: errors"}},
		{"503 without its line beside a timeout with one", func(v *verdictWitness) {
			ask(v, 998, 200, 10)
			v.request(askMixName, askPattern, 503, 0, false, false)
			loggedTimeout(v)
		}, "judged", 1, []string{"Verdict: fail", askPattern, "fail: errors"}},
		{"503s without their lines", func(v *verdictWitness) {
			ask(v, 998, 200, 10)
			for range 2 {
				v.request(askMixName, askPattern, 503, 0, false, false)
			}
		}, "judged", 1, []string{"Verdict: fail", askPattern, "fail: errors"}},
		{"answer without its line beside a timeout with one", func(v *verdictWitness) {
			ask(v, 998, 200, 10)
			v.request(askMixName, askPattern, 200, 0, false, false)
			loggedTimeout(v)
		}, "judged", 2, []string{"no verdict", "request 999", askMixName}},
		{"503 whose body is cut off counts once", func(v *verdictWitness) {
			ask(v, 999, 200, 10)
			v.request(askMixName, askPattern, 503, 10, true, true)
		}, "judged", 0, []string{"Verdict: pass", askPattern}},
		{"no request line for a route", func(v *verdictWitness) { good(v); v.weightedMixLine("plain GET /api/v1/asks/open", 1, 8640, false) }, "judged", 1, []string{"Verdict: fail", "`GET /api/v1/asks/open` | 0", "fail: no request lines"}},
		{"fast 400", func(v *verdictWitness) { ask(v, 2, 400, 1) }, "judged", 2, []string{"no verdict", "4xx", askPattern}},
		{"arrival at 07:59:59.999 with server start and end past 08:00:00", func(v *verdictWitness) {
			v.request(askMixName, askPattern, 200, 1, false, false)
			v.logRequestAt("2026-12-03T08:00:00.002Z", v.n, askPattern, 200, 1, 0)
		}, "judged", 0, []string{"Verdict: pass", "`" + askPattern + "` | 1 | 1"}},
		{"outside sequence left out", func(v *verdictWitness) { good(v); v.logRequest(2, askPattern, 503, 1001) }, "judged", 0, []string{"Verdict: pass", "`" + askPattern + "` | 1"}},
		{"in-window answer missing its line", func(v *verdictWitness) { good(v); v.request(askMixName, askPattern, 200, 10, false, false) }, "judged", 2, []string{"no verdict", "request 2", askMixName}},
		{"cut request line beside a complete window", func(v *verdictWitness) {
			good(v)
			v.logText.WriteString(`time=2026-12-03T08:00:02.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/asks/{id} user_ag` + "\n")
		}, "judged", 2, []string{"no verdict", "1 malformed request line, the first line 2"}},
		{"listed route without a line beside a complete window", func(v *verdictWitness) {
			good(v)
			v.listed = []string{askPattern, "GET /api/v1/asks/open"}
		}, "judged", 2, []string{"no verdict", "GET /api/v1/asks/open is listed and has no request line"}},
		{"every listed route with a line", func(v *verdictWitness) { good(v); v.listed = []string{askPattern} }, "judged", 0, []string{"Verdict: pass", askPattern}},
		{"429 counts as an error", func(v *verdictWitness) { ask(v, 998, 200, 10); ask(v, 2, 429, 10) }, "judged", 1, []string{"Verdict: fail", askPattern, "fail: errors"}},
		{"slow subscriber reported", subscriber(v1SubscriberPattern, 200, 1001, 1), "reported", 0, []string{"Verdict: pass", v1SubscriberPattern, "report-only"}},
		{"slow subscriber judged", subscriber(v1SubscriberPattern, 200, 1001, 1), "judged", 1, []string{"Verdict: fail", v1SubscriberPattern, "p99"}},
		{"me threads floor misses", subscriber(threadFloorPattern, 200, 1001, 0), "reported", 1, []string{"Verdict: fail", threadFloorPattern, "p99"}},
		{"v2 subscriber floor judged", subscriber(v2SubscriberPattern, 200, 1001, 0), "judged", 1, []string{"Verdict: fail", v2SubscriberPattern, "p99"}},
		{"v2 subscriber floor reported", subscriber(v2SubscriberPattern, 200, 1001, 0), "reported", 0, []string{"Verdict: pass", v2SubscriberPattern, "report-only"}},
		{"listener 503 reported without changing other verdicts", subscriber(v2SubscriberPattern, 503, 10, 0), "reported", 0, []string{"Verdict: pass", v2SubscriberPattern, "report-only"}},
		{"pool waits of the whole run", func(v *verdictWitness) {
			good(v)
			for _, wait := range []int{99, 100, 2500} {
				v.request(askMixName, askPattern, 200, 10, false, false)
				v.logRequestAt("2026-12-03T08:00:01.500Z", v.n, askPattern, 200, 10, wait)
			}
		}, "judged", 0, []string{"Verdict: pass", "Pool waits: 2 requests waited 100 ms or more", "the longest waited 2,500 ms"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newVerdictWitness(t)
			v.mixLine(askMixName, 8640, false)
			tc.setup(v)
			code, output := v.run(tc.mode)
			if code != tc.code {
				t.Errorf("exit %d, want %d\n%s", code, tc.code, output)
			}
			if tc.code != 0 && strings.Contains(output, "Verdict: pass") {
				t.Errorf("exit %d beside a pass:\n%s", code, output)
			}
			for _, want := range tc.want {
				if !strings.Contains(output, want) {
					t.Errorf("output lacks %q:\n%s", want, output)
				}
			}
		})
	}
}

func TestReadLimitsEndsItsReportWithItsOneVerdict(t *testing.T) {
	t.Parallel()
	const pass, fail = "| routes |\n\nVerdict: pass\n", "| routes |\n\nVerdict: fail\n"
	for _, tc := range []struct {
		name, report, preflight   string
		verdict, step, statistics int
		code                      int
		last                      string
	}{
		{name: "pass", report: pass, last: "Verdict: pass"},
		{name: "fail", report: fail, verdict: 1, code: 1, last: "Verdict: fail"},
		{name: "no verdict", report: "Verdict: no verdict: the counts differ\n", verdict: 2, code: 2, last: "Verdict: no verdict: the counts differ"},
		{name: "a pass whose step failed", report: pass, step: 3, code: 2, last: "Verdict: no verdict: the step exited 3, "},
		{name: "a pass without its statistics", report: pass, statistics: 1, code: 2, last: "Verdict: no verdict: the run did not record its statement statistics"},
		{name: "a fail without its statistics", report: fail, verdict: 1, statistics: 1, code: 1, last: "Verdict: fail"},
		{name: "a pass with a reported refusal", report: pass, preflight: "preflight person GET /x: HTTP 503 ENVOY_UNAVAILABLE\n", last: "Verdict: pass"},
		{name: "a verdict that stopped early", report: "panic\n", verdict: 2, code: 2, last: "Verdict: no verdict: read-limits-verdict exited 2 and gave none"},
		{name: "no report", verdict: 2, code: 2, last: "Verdict: no verdict: the judged step did not write a usable request-window report. "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, step := t.TempDir(), t.TempDir()
			path := filepath.Join(run, "verdict.md")
			if tc.report != "" {
				writeLatencyInput(t, path, tc.report)
			}
			if tc.preflight != "" {
				writeLatencyInput(t, filepath.Join(step, "preflight.log"), tc.preflight)
			}
			cmd := exec.Command("bash", "read-limits.sh", "--finish-report", run, step, strconv.Itoa(tc.verdict), strconv.Itoa(tc.step), strconv.Itoa(tc.statistics))
			if out, err := cmd.CombinedOutput(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Errorf("exit %v, want %d: %v\n%s", cmd.ProcessState, tc.code, err, out)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if last := lines[len(lines)-1]; !strings.HasPrefix(last, tc.last) || strings.Count(string(b), "Verdict: ") != 1 {
				t.Errorf("want one verdict line, the last, that starts %q:\n%s", tc.last, b)
			}
			if tc.preflight != "" && !strings.Contains(string(b), "ENVOY_UNAVAILABLE (report-only)") {
				t.Errorf("the reported refusal is gone:\n%s", b)
			}
		})
	}
}

func TestTheVerdictRoutesEachLineAsTheServerDoes(t *testing.T) {
	t.Parallel()
	mux, err := readVerdictMux(filepath.Join("testdata", "routes-v1.json"), filepath.Join("testdata", "routes-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	for template, want := range map[string]string{
		"/api/v1/asks/open?project={project}":  "GET /api/v1/asks/open",
		"/api/v1/asks/{ask_id}":                askPattern,
		"/api/v2/asks/{ask_id}?include=thread": "GET /api/v2/asks/{id}",
		"/api/v2/asks?state=open":              "GET /api/v2/asks",
		"/api/v1/comments/{comment_id}":        "GET /api/v1/comments/{id}",
		"/api/v2/comments/{comment_id}":        "GET /api/v2/comments/{id}",
		"/api/v1/issues/{key}/asks?thread=1":   "GET /api/v1/issues/{key}/asks",
	} {
		got, err := verdictRoutePattern(mux, template)
		if got != want || err != nil {
			t.Errorf("%s: %q, %v; want %q", template, got, err, want)
		}
	}
	if _, pattern := mux.Handler(&http.Request{Method: "POST", URL: &url.URL{Path: "/api/v1/issues/TEST-1/asks"}}); pattern != "" {
		t.Errorf("registered POST %q", pattern)
	}
	v := newVerdictWitness(t)
	v.mixLine("person GET /api/v2/missing/{ask_id}", 8640, false)
	if code, out := v.run("judged"); code == 0 || !strings.Contains(out, "/api/v2/missing/{ask_id}") {
		t.Fatalf("unmatched template: exit %d, %s", code, out)
	}
}

// TestTheReadLimitsVerdictNamesEachRouteAtTheFloor drives GET /api/v1/asks/open at 4,799 requests a
// day, which at ten times gives 999.79 requests in 30 minutes, split 4,000:799 over its two lines,
// and GET /api/v1/comments/{id} at 4,800 a day, which gives 1,000: the first is driven at 1
// request/s and named with both rates, and the second keeps its ten-times rate.
func TestTheReadLimitsVerdictNamesEachRouteAtTheFloor(t *testing.T) {
	t.Parallel()
	const (
		openProject, openSession = "agent GET /api/v1/asks/open?project={project}", "person GET /api/v1/asks/open?author_session=ses-ask-seed"
		comment                  = "agent GET /api/v1/comments/{comment_id}"
	)
	v := newVerdictWitness(t)
	v.mixLine(askMixName, 8640, false)
	v.weightedMixLine(openProject, 4000, 7201.500313, false)
	v.weightedMixLine(openSession, 799, 1438.499687, false)
	v.mixLine(comment, 4800, false)
	v.request(askMixName, askPattern, 200, 10, false, true)
	v.request(openProject, "GET /api/v1/asks/open", 200, 10, false, true)
	v.request(openSession, "GET /api/v1/asks/open", 200, 10, false, true)
	v.request(comment, "GET /api/v1/comments/{id}", 200, 10, false, true)
	code, out := v.run("judged")
	if code != 0 {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	row := func(pattern string) string {
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "| `"+pattern+"` |") {
				return line
			}
		}
		t.Fatalf("no row for %s:\n%s", pattern, out)
		return ""
	}
	if got := row("GET /api/v1/asks/open"); !strings.Contains(got, "| 1.000000 (floor; 0.555440 at ten times) |") {
		t.Errorf("4,799 requests a day: want 1 request/s at the floor beside 0.555440 at ten times:\n%s", got)
	}
	if got := row("GET /api/v1/comments/{id}"); !strings.Contains(got, "| 0.555556 |") {
		t.Errorf("4,800 requests a day: want 0.555556 requests/s at ten times:\n%s", got)
	}
	_, mix, _ := strings.Cut(out, "\nMix: ")
	mix, _, _ = strings.Cut(mix, "\n")
	for _, want := range []string{"2.555556 requests/s", "1.555556 at ten times", "1 route block at 1 request/s"} {
		if !strings.Contains(mix, want) {
			t.Errorf("Mix line lacks %q: %s", want, mix)
		}
	}
}

func writeLatencyInput(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
