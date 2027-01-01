package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	prewarmWindowStart = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	prewarmRestartAt   = time.Date(2026, 12, 22, 10, 3, 30, 0, time.UTC)
	prewarmReadyAt     = time.Date(2026, 12, 22, 10, 5, 0, 0, time.UTC)
)

func prewarmStep(t *testing.T, perWindowMS []int64, tailS int, tailMS int64) string {
	t.Helper()
	dir := t.TempDir()
	end := prewarmReadyAt.Add(time.Duration(len(perWindowMS))*time.Minute + time.Duration(tailS)*time.Second)
	meta, err := json.Marshal(metaFile{Step: "replay", WindowStart: prewarmWindowStart, WindowEnd: end})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	searches := []struct{ method, route string }{{"GET", "/api/v1/search"}, {"POST", "/api/v1/projects/{key}/related"}}
	pods := [2][]string{}
	for i := range 5 {
		pods[0] = append(pods[0], requestLineAt(prewarmRestartAt.Add(time.Duration(10+i)*time.Second), "GET", "/api/v1/search", 503, 1))
	}
	window := func(start time.Time, ms int64, first bool) {
		for i := range 20 {
			s, status := searches[i%2], 200
			if first && i == 0 {
				status = 500
			}
			pods[i%2] = append(pods[i%2], requestLineAt(start.Add(time.Duration(1+2*i)*time.Second), s.method, s.route, status, ms))
		}
	}
	for k, ms := range perWindowMS {
		start := prewarmReadyAt.Add(time.Duration(k) * time.Minute)
		pods[1] = append(pods[1], requestLineAt(start.Add(30*time.Second), "GET", "/api/v1/issues/{key}/comments", 200, 9000))
		if ms >= 0 {
			window(start, ms, k == 0)
		}
	}
	if tailS > 0 {
		start := prewarmReadyAt.Add(time.Duration(len(perWindowMS)) * time.Minute)
		for i := range tailS / 2 {
			pods[0] = append(pods[0], requestLineAt(start.Add(time.Duration(i*2)*time.Second), "GET", "/api/v1/search", 200, tailMS))
		}
	}
	for i, lines := range pods {
		path := filepath.Join(dir, fmt.Sprintf("final-metrics-10.0.0.%d.log", i+1))
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeArrivals(t, dir, int(end.Sub(prewarmWindowStart)/time.Second), func(int) int { return 30 })
	return dir
}

func TestPrewarmReportTimesTheReadOfSearchItemsFromTheDatabasesStart(t *testing.T) {
	const line = "dispatch: read the pages of search_items into the memory of the database's machine"
	started := prewarmServerStarted
	for _, c := range []struct {
		at   []time.Duration
		want *float64
		by   string
	}{{[]time.Duration{-time.Minute, 312 * time.Second}, new(312.0), `{"limit_s":15,"until_read":{"count":86,"over_limit":40},"after_read":{"count":154,"over_limit":20}}`},
		{[]time.Duration{-time.Minute}, nil, `{"limit_s":15,"until_read":{"count":240,"over_limit":60}}`}} {
		step := prewarmStep(t, []int64{16000, 16000, 100, 100, 100, 100, 16000, 100, 100, 100, 100, 100}, 0, 0)
		before := filepath.Join(step, "search-read.json")
		if err := os.WriteFile(before, []byte(`{"expected":true,"relations":[{"name":"table","bytes":8192}],"effective_cache_size_bytes":8192}`), 0o644); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		for _, at := range c.at {
			fmt.Fprintf(&log, "time=%s level=INFO msg=%q bytes=8192\n", started.Add(at).Format(time.RFC3339Nano), line)
		}
		if err := os.WriteFile(filepath.Join(step, "final-metrics-dispatch-worker-1.log"), []byte(log.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := prewarmReportCommand(t.Context(), []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339),
			"-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
			"-walkable", walkableFile(t, started, &prewarmReadyAt), "-search-read-line", line, "-search-read-before", before}, cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatal(err)
		}
		r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json")).SearchRead
		if r == nil || !r.Expected || r.DatabaseStartedAt == nil || !r.DatabaseStartedAt.Equal(started) || (r.ReadAt == nil) != (c.want == nil) ||
			(c.want != nil && (*r.SinceDatabaseStartS != *c.want || r.Pod != "dispatch-worker-1" || !strings.HasSuffix(r.Said, " bytes=8192"))) {
			t.Errorf("with the line %v from the database's start, the restart's report holds %+v, want %v s", c.at, r, orNull(c.want))
		}
		counts, _, err := readStepFile[struct {
			ByRead  json.RawMessage `json:"searches_by_read"`
			Checked struct {
				ExpectedBytes int64  `json:"expected_bytes"`
				Refused       string `json:"refused"`
			} `json:"search_read"`
		}](filepath.Join(step, "prewarm-a.json"), "prewarm step", "a prewarm-report output", false)
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := json.Compact(&got, counts.ByRead); err != nil || got.String() != c.by {
			t.Errorf("with the line %v from the database's start, the searches by the read are %s (%v), want %s", c.at, got.String(), err, c.by)
		}
		if c.want != nil && (counts.Checked.ExpectedBytes != 8192 || counts.Checked.Refused != "") {
			t.Errorf("the restart's read of every byte is judged %+v", counts.Checked)
		}
	}
}

func writeArrivals(t *testing.T, dir string, seconds int, offered func(second int) int) {
	t.Helper()
	var f arrivalsFile
	for s := range seconds {
		f.Window = append(f.Window, arrivalSecond{Second: s, RequestsScheduled: offered(s), RequestsSent: offered(s)})
	}
	if err := writeIndentedJSON(filepath.Join(dir, "arrivals.json"), f); err != nil {
		t.Fatal(err)
	}
}

func TestPrewarmReportNeedsLoadOfferedThroughTheRestartAndTheRecovery(t *testing.T) {
	windows := slices.Concat([]int64{5000}, slices.Repeat([]int64{700}, 11))
	seconds := int(prewarmReadyAt.Add(12*time.Minute).Sub(prewarmWindowStart) / time.Second)
	restart := int(prewarmRestartAt.Sub(prewarmWindowStart) / time.Second)
	at := func(second int) string { return stampUTC(prewarmWindowStart.Add(time.Duration(second) * time.Second)) }
	for _, c := range []struct {
		name    string
		length  int
		offered func(second int) int
		names   string
	}{
		{"offered to the end", seconds, func(int) int { return 30 }, ""},
		{"offered requests dropped at the in-flight cap", seconds, func(int) int { return 30 }, ""},
		{"a pause of nine seconds", seconds, func(s int) int { return map[bool]int{false: 30}[s >= 400 && s < 409] }, ""},
		{"silent before the restart alone", seconds, func(s int) int { return map[bool]int{false: 30}[s < restart] }, at(0)},
		{"the driver ends early and its last requests are answered", seconds, func(s int) int { return map[bool]int{true: 30}[s < 600] }, at(600)},
		{"the driver's record ends early", 600, func(int) int { return 30 }, at(600)},
		{"nothing offered while the database restarts", seconds, func(s int) int { return map[bool]int{false: 30}[s >= restart+5 && s < restart+60] }, at(restart + 5)},
		{"no record of what was offered", 0, nil, "arrivals.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := prewarmStep(t, windows, 0, 0)
			if c.offered == nil {
				if err := os.Remove(filepath.Join(step, "arrivals.json")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeArrivals(t, step, c.length, c.offered)
			}
			if c.name == "offered requests dropped at the in-flight cap" {
				var f arrivalsFile
				if err := readJSONFile(filepath.Join(step, "arrivals.json"), &f); err != nil {
					t.Fatal(err)
				}
				for i := restart; i < restart+90; i++ {
					f.Window[i].RequestsSent = 0
				}
				if err := writeIndentedJSON(filepath.Join(step, "arrivals.json"), f); err != nil {
					t.Fatal(err)
				}
			}
			if err := prewarmReportCommand(t.Context(), []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339),
				"-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
				"-walkable", walkableFile(t, prewarmServerStarted, &prewarmReadyAt)}, cloudsqlTestTokens, loggingPacing{}); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(step, "prewarm-a.json"))
			if err != nil {
				t.Fatal(err)
			}
			var said struct {
				Unmeasured string `json:"unmeasured"`
			}
			if err := json.Unmarshal(b, &said); err != nil {
				t.Fatal(err)
			}
			r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json"))
			if c.names == "" {
				if said.Unmeasured != "" || r.ReadyToBackWithinLimitS == nil {
					t.Errorf("the step says unmeasured %q, back after %v s, want it measured and back", said.Unmeasured, orNull(r.ReadyToBackWithinLimitS))
				}
				return
			}
			if !strings.Contains(said.Unmeasured, c.names) || r.ReadyToBackWithinLimitS != nil || r.SearchCheck.Passed {
				t.Errorf("the step says unmeasured %q, back after %v s, its check passed %t; want it unmeasured naming %s, and neither",
					said.Unmeasured, orNull(r.ReadyToBackWithinLimitS), r.SearchCheck.Passed, c.names)
			}
		})
	}
}

func readPrewarmReport(t *testing.T, path string) prewarmReport {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("prewarm-report wrote no %s: %v", path, err)
	}
	var r prewarmReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("%s does not decode: %v\n%s", path, err, b)
	}
	return r
}

// The search family's p95 is read in windows of 60 s from the ready time, and the time to back
// within 1 s is the start of the first window at or under it from which ten whole windows in all,
// ten minutes, hold under it: a window that dips under the limit and rises again within those ten
// is no return, and a window with no search request holds nothing.
func TestPrewarmReportTimesTheSearchP95BackWithinItsLimit(t *testing.T) {
	for _, c := range []struct {
		name     string
		windows  []int64
		hold     string
		tailS    int
		backAtS  float64
		wantP95s []any
	}{
		{name: "back at the limit and holding ten windows", windows: slices.Concat([]int64{5000, 3000, 1000}, slices.Repeat([]int64{700}, 9)),
			backAtS: 120, wantP95s: slices.Concat([]any{5.0, 3.0, 1.0}, slices.Repeat([]any{0.7}, 9))},
		{name: "a rise in the tenth window of a dip under the limit is no return",
			windows: slices.Concat([]int64{5000, 800}, slices.Repeat([]int64{700}, 8), []int64{2000}, slices.Repeat([]int64{600}, 10)),
			backAtS: 660, wantP95s: slices.Concat([]any{5.0, 0.8}, slices.Repeat([]any{0.7}, 8), []any{2.0}, slices.Repeat([]any{0.6}, 10))},
		{name: "never back", windows: []int64{5000, 800, 2000, 3000},
			wantP95s: []any{5.0, 0.8, 2.0, 3.0}},
		{name: "under the limit only as the step ends, nine windows of the hold", windows: slices.Concat([]int64{5000, 3000}, slices.Repeat([]int64{800}, 9)), tailS: 30,
			wantP95s: slices.Concat([]any{5.0, 3.0}, slices.Repeat([]any{0.8}, 9))},
		{name: "a window with no search holds nothing", windows: slices.Concat([]int64{5000, 800, -1}, slices.Repeat([]int64{700}, 10)),
			backAtS: 180, wantP95s: slices.Concat([]any{5.0, 0.8, nil}, slices.Repeat([]any{0.7}, 10))},
		{name: "a hold of two windows", windows: []int64{5000, 800, 900, 2000, 700, 600}, hold: "2",
			backAtS: 60, wantP95s: []any{5.0, 0.8, 0.9, 2.0, 0.7, 0.6}},
		{name: "the same windows under the default hold of ten", windows: []int64{5000, 800, 900, 2000, 700, 600},
			wantP95s: []any{5.0, 0.8, 0.9, 2.0, 0.7, 0.6}},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := prewarmStep(t, c.windows, c.tailS, 100)
			args := []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339),
				"-ready-at", prewarmReadyAt.Format(time.RFC3339), "-walkable", walkableFile(t, prewarmServerStarted, &prewarmReadyAt)}
			if c.hold != "" {
				args = append(args, "-hold", c.hold)
			}
			if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
				t.Fatalf("prewarm-report: %v", err)
			}
			r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json"))
			if len(r.Windows) != len(c.windows) {
				t.Fatalf("%d windows, want %d whole windows of 60 s", len(r.Windows), len(c.windows))
			}
			var p95s []any
			for i, w := range r.Windows {
				if w.P95S == nil {
					p95s = append(p95s, nil)
				} else {
					p95s = append(p95s, *w.P95S)
				}
				wantStart := prewarmReadyAt.Add(time.Duration(i) * time.Minute)
				if !w.Start.Equal(wantStart) || !w.End.Equal(wantStart.Add(time.Minute)) {
					t.Errorf("window %d runs %s to %s, want %s to %s", i, w.Start, w.End, wantStart, wantStart.Add(time.Minute))
				}
				if want := map[bool]int{true: 0, false: 20}[c.windows[i] < 0]; w.Count != want {
					t.Errorf("window %d counts %d searches, want %d", i, w.Count, want)
				}
				if want := map[bool]int{true: 1}[i == 0 && c.windows[0] >= 0]; w.Count5xx != want {
					t.Errorf("window %d counts %d 5xx searches, want %d", i, w.Count5xx, want)
				}
			}
			if !slices.Equal(p95s, c.wantP95s) {
				t.Errorf("window p95s %v, want %v", p95s, c.wantP95s)
			}
			if c.backAtS == 0 {
				if r.ReadyToBackWithinLimitS != nil || r.BackWithinLimitAt != nil || r.NotBackReason == nil || *r.NotBackReason == "" {
					t.Errorf("back after %v s at %v, reason %v; want null with a reason", orNull(r.ReadyToBackWithinLimitS), orNull(r.BackWithinLimitAt), orNull(r.NotBackReason))
				}
				return
			}
			if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != c.backAtS {
				t.Fatalf("back after %v s (reason %v), want %v s", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason), c.backAtS)
			}
			if want := prewarmReadyAt.Add(time.Duration(c.backAtS) * time.Second); r.BackWithinLimitAt == nil || !r.BackWithinLimitAt.Equal(want) {
				t.Errorf("back at %v, want %s", orNull(r.BackWithinLimitAt), want)
			}
			if r.NotBackReason != nil {
				t.Errorf("a return carries a not-back reason %q", *r.NotBackReason)
			}
		})
	}
}

// The report records the restart's request and ready times, the rule's settings, and that the
// ready time came from the flag.
func TestPrewarmReportRecordsTheRestartAndItsRule(t *testing.T) {
	step := prewarmStep(t, []int64{5000, 800, 700, 600, 500}, 0, 0)
	out := filepath.Join(t.TempDir(), "elsewhere.json")
	walkable := prewarmReadyAt.Add(10 * time.Second)
	args := []string{"-step", step, "-name", "b", "-out", out, "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339),
		"-ready-at", prewarmReadyAt.Format(time.RFC3339), "-window", "2m", "-limit", "750ms", "-hold", "2",
		"-walkable", walkableFile(t, prewarmServerStarted, &walkable)}
	if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatalf("prewarm-report: %v", err)
	}
	r := readPrewarmReport(t, out)
	if r.Name != "b" || r.Family != familySearch || !r.RestartRequestedAt.Equal(prewarmRestartAt) || !r.ReadyAt.Equal(prewarmReadyAt) ||
		r.ReadySource != "flag" || r.ReadyLog != nil || r.RestartToReadyS != 90 {
		t.Errorf("restart record %+v", r)
	}
	if r.WindowS != 120 || r.LimitS != 0.75 || r.HoldWindows != 2 || len(r.Windows) != 2 || r.Rule == "" {
		t.Errorf("rule window %v s, limit %v s, hold %d, %d windows, rule %q; want 120, 0.75, 2, 2 and the rule stated", r.WindowS, r.LimitS, r.HoldWindows, len(r.Windows), r.Rule)
	}
	if r.ReadyToBackWithinLimitS != nil {
		t.Errorf("back after %v s; the window under 0.75 s has no window after it to hold", *r.ReadyToBackWithinLimitS)
	}
	if r.WalkableAt == nil || !r.WalkableAt.Equal(walkable) || r.SecondsFromStart == nil || *r.SecondsFromStart != 70 {
		t.Errorf("walkable at %v, %v s from the server's start; want %s, 70 s", orNull(r.WalkableAt), orNull(r.SecondsFromStart), walkable)
	}
	if _, err := os.Stat(filepath.Join(step, "prewarm-b.json")); err == nil {
		t.Error("-out was given, yet the report went to the step too")
	}
}

// A window whose search p95 is within the limit holds only with no search answer marked
// meaning_partial for a missing or cold meaning graph, and each window records how many it had: an
// answer degraded for another reason or cause, or a line of another family, holds it back no more
// than any other, a degraded answer counting only in the p95, above every limit, where one of a
// window's 21 search answers leaves the p95 on another.
func TestPrewarmReportHoldsNoAnswerWithoutAWarmMeaningGraph(t *testing.T) {
	step := prewarmStep(t, slices.Repeat([]int64{700}, 17), 0, 0)
	at := func(k int) time.Time { return prewarmReadyAt.Add(time.Duration(k)*time.Minute + 50*time.Second) }
	marked := []string{
		requestLineAt(at(0), "GET", "/api/v1/search", 200, 100) + markGraphCold,
		requestLineAt(at(5), "POST", "/api/v1/projects/{key}/related", 200, 100) + markGraphMissing,
		requestLineAt(at(7), "GET", "/api/v1/search", 200, 100) + markReachFailed,
		requestLineAt(at(8), "GET", "/api/v1/search", 200, 100) + markMeaningTimeout,
		requestLineAt(at(8), "GET", "/api/v1/issues/{key}", 200, 100) + markGraphCold,
	}
	if err := os.WriteFile(filepath.Join(step, "final-metrics-10.0.0.3.log"), []byte(strings.Join(marked, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
		"-walkable", walkableFile(t, prewarmServerStarted, &prewarmReadyAt)}
	if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatalf("prewarm-report: %v", err)
	}
	r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json"))
	var cold []int
	for _, w := range r.Windows {
		cold = append(cold, w.ColdGraph)
		if !w.WithinLimit {
			t.Errorf("the window from %s has p95 %v, want each within the limit", w.Start, orNull(w.P95S))
		}
	}
	if want := []int{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}; !slices.Equal(cold, want) {
		t.Errorf("each window's cold-graph answers %v, want %v", cold, want)
	}
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 360 {
		t.Errorf("back after %v s (reason %v), want 360 s, the start of window 6", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
}

// A base build's restart, -base-build, returns on the search p95 alone: its build has no meaning
// graph to wait for, so the report asks for no -walkable and refuses one given.
func TestPrewarmReportOfABaseBuildReturnsOnTheP95Alone(t *testing.T) {
	step := prewarmStep(t, slices.Concat([]int64{5000}, slices.Repeat([]int64{700}, 10)), 0, 0)
	out := filepath.Join(t.TempDir(), "base.json")
	args := []string{"-step", step, "-name", "base", "-out", out, "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339),
		"-ready-at", prewarmReadyAt.Format(time.RFC3339), "-base-build"}
	if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatalf("prewarm-report -base-build: %v", err)
	}
	r := readPrewarmReport(t, out)
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 60 {
		t.Errorf("back after %v s (reason %v), want 60 s, the start of window 1", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
	if !r.BaseBuild || r.WalkableAt != nil || r.SecondsFromStart != nil || r.Rule == "" {
		t.Errorf("base build %t, walkable at %v, %v s from start, rule %q; want a base build with no walkable time and its rule", r.BaseBuild, orNull(r.WalkableAt), orNull(r.SecondsFromStart), r.Rule)
	}
	walkable := prewarmReadyAt
	if err := prewarmReportCommand(context.Background(), append(args, "-walkable", walkableFile(t, prewarmServerStarted, &walkable)), cloudsqlTestTokens, loggingPacing{}); err == nil {
		t.Error("a base build's report took a -walkable")
	}
}

func orNull[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

var prewarmServerStarted = prewarmRestartAt.Add(30 * time.Second)

func walkableFile(t *testing.T, started time.Time, walkableAt *time.Time) string {
	t.Helper()
	return writeWalkable(t, walkableBody(started, walkableAt))
}

func walkableBody(started time.Time, walkableAt *time.Time) map[string]any {
	var fromStart *float64
	resident, residentBytes := 0, 0
	if walkableAt != nil {
		fromStart = new(walkableAt.Sub(started).Seconds())
		resident, residentBytes = 1, 4096
	}
	why := "no residency row under this start"
	if walkableAt != nil {
		why = ""
	}
	return map[string]any{
		"read_at": prewarmReadyAt.Add(5 * time.Minute), "server_started": started, "bound": 10000,
		"graphs": []map[string]any{{"partition": "public.meaning_vectors_p0", "graph": "public.meaning_vectors_p0_hnsw", "large": true,
			"walkable": walkableAt != nil, "why": why, "bytes": 4096}},
		"series":             []map[string]any{{"read_at": started.Add(time.Minute), "large": 1, "large_resident": resident, "large_resident_bytes": residentBytes}},
		"all_large_walkable": walkableAt != nil, "all_valid_resident": walkableAt != nil,
		"walkable_at": walkableAt, "seconds_from_start": fromStart, "readings": 12,
	}
}

func writeWalkable(t *testing.T, body map[string]any) string {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "graph-walkable.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The report posts, for each whole minute from the restart's request, the last reading of
// graph-walkable's series in it: how many graphs were above the bound, how many of them recorded
// warm and their bytes; a minute with no reading carries the minute before it, marked carried, and
// minutes before the first reading or past the step's end are not posted. It names the last
// reading's large graphs not walkable, with why. A base build's report has neither.
func TestPrewarmReportPostsTheGraphsWarmByMinute(t *testing.T) {
	step := prewarmStep(t, slices.Repeat([]int64{700}, 5), 0, 0)
	walkable := prewarmRestartAt.Add(3*time.Minute + 30*time.Second)
	body := walkableBody(prewarmServerStarted, &walkable)
	reading := func(after time.Duration, resident, bytes int) map[string]any {
		return map[string]any{"read_at": prewarmRestartAt.Add(after), "large": 3, "large_resident": resident, "large_resident_bytes": bytes}
	}
	body["series"] = []map[string]any{
		reading(time.Minute+40*time.Second, 0, 0), reading(time.Minute+50*time.Second, 1, 100),
		reading(3*time.Minute+10*time.Second, 2, 300), reading(3*time.Minute+30*time.Second, 3, 600),
		reading(8*time.Minute, 3, 600),
	}
	body["graphs"] = []map[string]any{
		{"graph": "public.meaning_vectors_p_infra_hnsw", "large": true, "walkable": false, "why": "no residency row under this start", "bytes": 5000},
		{"graph": "public.meaning_vectors_p_small_hnsw", "large": false, "walkable": false, "why": "not resident", "bytes": 10},
		{"graph": "public.meaning_vectors_p_legion_hnsw", "large": true, "walkable": true, "why": "", "bytes": 7000},
	}
	body["graphs"].([]map[string]any)[0]["kind"] = "document_block"
	body["graphs"].([]map[string]any)[0]["kind_key"] = "document"
	body["graphs"].([]map[string]any)[0]["bound"] = map[string]any{"bound": 10000, "large_when": ">"}
	run := func(extra ...string) prewarmReport {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		if err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "m", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
			cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatalf("prewarm-report %v: %v", extra, err)
		}
		return readPrewarmReport(t, out)
	}
	r := run("-walkable", writeWalkable(t, body))
	type row struct {
		minute          int
		readAfter       time.Duration
		large, resident int
		bytes           int64
		carried         bool
	}
	want := []row{
		{1, time.Minute + 50*time.Second, 3, 1, 100, false},
		{2, time.Minute + 50*time.Second, 3, 1, 100, true},
		{3, 3*time.Minute + 30*time.Second, 3, 3, 600, false},
		{4, 3*time.Minute + 30*time.Second, 3, 3, 600, true},
		{5, 3*time.Minute + 30*time.Second, 3, 3, 600, true},
	}
	var got []row
	for _, m := range r.GraphsByMinute {
		got = append(got, row{m.Minute, m.ReadAt.Sub(prewarmRestartAt), m.Large, m.LargeResident, m.LargeResidentBytes, m.Carried})
	}
	if !slices.Equal(got, want) {
		t.Errorf("graphs by minute %+v, want %+v", got, want)
	}
	if len(r.GraphsStillCold) != 1 || r.GraphsStillCold[0].Graph != "public.meaning_vectors_p_infra_hnsw" ||
		r.GraphsStillCold[0].Why != "no residency row under this start" || r.GraphsStillCold[0].Bytes != 5000 {
		t.Errorf("graphs still cold %+v, want the large graph not walkable with why", r.GraphsStillCold)
	}
	if len(r.GraphsStillCold) != 1 || r.GraphsStillCold[0].Kind != "document_block" || r.GraphsStillCold[0].KindKey != "document" ||
		r.GraphsStillCold[0].Bound == nil || *r.GraphsStillCold[0].Bound != (meaningBound{Bound: 10000, LargeWhen: ">"}) {
		t.Fatalf("the still-cold graph lost its kind or bound: %+v", r.GraphsStillCold)
	}

	if base := run("-base-build"); base.GraphsByMinute != nil || base.GraphsStillCold != nil {
		t.Errorf("a base build's report posts graphs by minute %+v and still cold %+v, want neither", base.GraphsByMinute, base.GraphsStillCold)
	}
}

// until_walkable posts the search from the instance's accepting connections until the meaning
// graphs were walkable, or the step's end where they never were: the family's and each search
// route's p95 and p99 by nearest rank with their counts, each 2xx answer marked degraded counted
// above every limit, and the share of answers marked meaning_partial for a missing or cold graph.
// A line before that moment, at or after the window's end, or of another family counts for none;
// a route or a window with no search answer is unmeasured, never 0. A base build's report has no
// until_walkable.
func TestPrewarmReportPostsTheSearchUntilTheGraphsAreWalkable(t *testing.T) {
	step := prewarmStep(t, []int64{5000, 3000, 700, 700, 700}, 0, 0)
	at := func(clock string) time.Time {
		c, err := time.Parse(time.RFC3339, "2026-12-22T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	extra := []string{
		requestLineAt(at("10:03:00"), "GET", "/api/v1/search", 200, 100) + markGraphCold,
		requestLineAt(at("10:05:30"), "GET", "/api/v1/search", 200, 9000) + markGraphCold,
		requestLineAt(at("10:06:30"), "GET", "/api/v1/search", 200, 100) + markGraphMissing,
		requestLineAt(at("10:06:40"), "GET", "/api/v1/search", 200, 100) + markReachFailed,
		requestLineAt(at("10:06:50"), "GET", "/api/v1/issues/{key}", 200, 100) + markGraphCold,
		requestLineAt(at("10:08:00"), "GET", "/api/v1/search", 200, 100) + markGraphCold,
		requestLineAt(at("10:08:30"), "GET", "/api/v1/search/results", 200, 100),
	}
	if err := os.WriteFile(filepath.Join(step, "final-metrics-10.0.0.3.log"), []byte(strings.Join(extra, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) prewarmReport {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		if err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "u", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
			cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatalf("prewarm-report %v: %v", extra, err)
		}
		return readPrewarmReport(t, out)
	}
	type stat struct {
		count    int
		p95, p99 any
	}
	statOf := func(l prewarmLatency) stat {
		if (l.Count == 0) != (l.Unmeasured != "") {
			t.Errorf("a latency of %d answers is unmeasured %q, want it unmeasured with no answer alone", l.Count, l.Unmeasured)
		}
		return stat{l.Count, orNull(l.P95S), orNull(l.P99S)}
	}
	unmeasured := stat{0, nil, nil}

	walkable := at("10:07:00")
	r := run("-walkable", walkableFile(t, prewarmServerStarted, &walkable))
	u := r.UntilWalkable
	if u == nil {
		t.Fatal("the report holds no until_walkable")
	}
	if !u.Start.Equal(prewarmReadyAt) || !u.End.Equal(walkable) || u.EndSource != "walkable_at" {
		t.Errorf("the window runs %s to %s (%s), want %s to %s (walkable_at)", u.Start, u.End, u.EndSource, prewarmReadyAt, walkable)
	}
	if got, want := statOf(u.Family), (stat{43, nil, nil}); got != want {
		t.Errorf("the family %+v, want %+v", got, want)
	}
	routes := map[string]stat{}
	for _, rt := range u.Routes {
		routes[rt.Method+" "+rt.Route] = statOf(rt.prewarmLatency)
	}
	if want := map[string]stat{
		"GET /api/v1/search":                  {23, nil, nil},
		"GET /api/v1/search/results":          unmeasured,
		"POST /api/v1/projects/{key}/related": {20, 5.0, 5.0},
	}; !maps.Equal(routes, want) {
		t.Errorf("the routes %+v, want %+v", routes, want)
	}
	if c := u.ColdGraph; c.Count != 2 || c.Answers != 43 || c.Share == nil || math.Abs(*c.Share-2.0/43) > 1e-12 {
		t.Errorf("the cold-graph share %+v (share %v), want 2 of 43", c, orNull(c.Share))
	}

	u = run("-walkable", walkableFile(t, prewarmServerStarted, nil)).UntilWalkable
	if u == nil || !u.End.Equal(at("10:10:00")) || u.EndSource != "step_end" || u.Family.Count != 105 || u.ColdGraph.Count != 3 || u.ColdGraph.Answers != 105 {
		t.Errorf("graphs never walkable: until_walkable %+v, want the window to the step's end with 105 answers, 3 cold", u)
	}

	early := prewarmRestartAt.Add(5 * time.Second)
	u = run("-walkable", walkableFile(t, prewarmRestartAt.Add(time.Second), &early)).UntilWalkable
	if u == nil || statOf(u.Family) != unmeasured || u.ColdGraph.Share != nil || u.ColdGraph.Unmeasured == "" || u.ColdGraph.Answers != 0 {
		t.Errorf("no search answer before the graphs were walkable: until_walkable %+v, want the family and the cold share unmeasured", u)
	}

	if base := run("-base-build").UntilWalkable; base != nil {
		t.Errorf("a base build's report holds until_walkable %+v", base)
	}
}

// Every time and count of the report runs from -accepting-at, when the instance accepted
// connections again, not from the restart's request: until_walkable's 5xx answers leave out the
// five 503s while the instance restarted and keep window 0's one 500, all of the search route, and
// the report posts both moments, the time between them and the time from accepting connections
// until the meaning graphs were walkable, null where they never were. The search's own check fails
// on a 5xx answer from that moment, on a prewarm that ends more than an hour after it, or one that
// never ends, and passes otherwise.
func TestPrewarmReportCountsFromTheDatabasesLastStartOfTheStep(t *testing.T) {
	step, out := prewarmStep(t, []int64{5000, 700, 700, 700, 700}, 0, 0), filepath.Join(t.TempDir(), "r.json")
	walkable := prewarmRestartAt.Add(210 * time.Second)
	if err := prewarmReportCommand(context.Background(), []string{"-step", step, "-name", "stop", "-out", out, "-restart-at", prewarmRestartAt.Format(time.RFC3339),
		"-first-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Add(time.Minute).Format(time.RFC3339), "-database-starts", "2",
		"-ready-at", prewarmReadyAt.Add(time.Minute).Format(time.RFC3339), "-walkable", walkableFile(t, prewarmReadyAt.Add(50*time.Second), &walkable)}, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatal(err)
	}
	r, _, err := readStepFile[struct {
		FirstAcceptingAt    time.Time `json:"first_accepting_at"`
		DatabaseStarts      int       `json:"database_starts"`
		RestartToAcceptingS float64   `json:"restart_to_accepting_s"`
		Outage5xx           int       `json:"outage_count_5xx"`
		BetweenStarts5xx    int       `json:"between_starts_count_5xx"`
		SearchCheck         struct {
			Count5xx int  `json:"count_5xx"`
			Passed   bool `json:"passed"`
		} `json:"search_check"`
	}](out, "prewarm step", "a prewarm-report output", false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.FirstAcceptingAt.Equal(prewarmReadyAt) || r.DatabaseStarts != 2 || r.RestartToAcceptingS != 150 {
		t.Errorf("the record %+v does not hold both starts, the first one's connection and the outage of 150 s up to the last one's", r)
	}
	if !r.SearchCheck.Passed || r.SearchCheck.Count5xx != 0 || r.BetweenStarts5xx != 1 || r.Outage5xx != 6 {
		t.Errorf("the record %+v does not keep the 500 between the two starts out of the server's faults and among the outage's 6 failed answers", r)
	}
}

func TestPrewarmReportRunsEveryTimeFromTheAcceptingMoment(t *testing.T) {
	step := prewarmStep(t, []int64{5000, 3000, 700, 700, 700}, 0, 0)
	run := func(acceptingAt time.Time, walkableAt *time.Time) prewarmReport {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		if err := prewarmReportCommand(context.Background(), []string{"-step", step, "-name", "f", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", acceptingAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
			"-walkable", walkableFile(t, prewarmServerStarted, walkableAt)}, cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatalf("prewarm-report: %v", err)
		}
		return readPrewarmReport(t, out)
	}
	walkable := prewarmRestartAt.Add(210 * time.Second)
	r := run(prewarmReadyAt, &walkable)
	if !r.AcceptingAt.Equal(prewarmReadyAt) || r.RestartToAcceptingS != 90 {
		t.Errorf("accepting_at %s, restart_to_accepting_s %g, want %s and 90", r.AcceptingAt, r.RestartToAcceptingS, prewarmReadyAt)
	}
	if r.UntilWalkable == nil || !r.UntilWalkable.Start.Equal(prewarmReadyAt) || r.UntilWalkable.Family.Count5xx != 1 {
		t.Fatalf("until_walkable is %+v, want it from the accepting moment with the family's 1 answer of 5xx", r.UntilWalkable)
	}
	fives := map[string]int{}
	for _, rt := range r.UntilWalkable.Routes {
		fives[rt.Method+" "+rt.Route] = rt.Count5xx
	}
	if want := map[string]int{"GET /api/v1/search": 1, "POST /api/v1/projects/{key}/related": 0}; !maps.Equal(fives, want) {
		t.Errorf("each route's 5xx answers are %v, want %v", fives, want)
	}
	if r.AcceptingToWalkableS == nil || *r.AcceptingToWalkableS != 120 {
		t.Errorf("accepting_to_walkable_s is %v, want 120", orNull(r.AcceptingToWalkableS))
	}
	if c := r.SearchCheck; c.Passed || c.Count5xx != 1 || c.LimitS != 3600 || !strings.Contains(c.Why, "1 search answers 5xx") {
		t.Errorf("the search's check is %+v, want it failed on window 0's 500", c)
	}

	later := prewarmReadyAt.Add(time.Minute)
	if c := run(later, &walkable).SearchCheck; !c.Passed || c.Count5xx != 0 {
		t.Errorf("with no 5xx answer from the accepting moment the search's check is %+v, want it passed", c)
	}
	late := later.Add(3601 * time.Second)
	if c := run(later, &late).SearchCheck; c.Passed || !strings.Contains(c.Why, "3601 s after the instance accepted connections") {
		t.Errorf("a prewarm ending 3601 s after the accepting moment gives the check %+v, want it failed", c)
	}
	r = run(prewarmReadyAt, nil)
	if r.AcceptingToWalkableS != nil || r.SearchCheck.Passed || !strings.Contains(r.SearchCheck.Why, "never became walkable") {
		t.Errorf("graphs never walkable give accepting_to_walkable_s %v and the check %+v, want null and failed", orNull(r.AcceptingToWalkableS), r.SearchCheck)
	}
	for _, c := range []struct {
		accepting []string
		want      string
	}{
		{nil, "-accepting-at is required"},
		{[]string{"-accepting-at", prewarmRestartAt.Add(-time.Second).Format(time.RFC3339)}, "is not between -restart-at"},
	} {
		args := append([]string{"-step", step, "-name", "f", "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
			"-walkable", walkableFile(t, prewarmServerStarted, &walkable)}, c.accepting...)
		if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("prewarm-report %v gives %v, want an error naming %q", c.accepting, err, c.want)
		}
	}
}

// to_prewarm_end posts the search from the accepting moment until the prewarm's last pass line
// (-prewarm-rate's last_pass_end): its length, 5xx count, p95, p99 and cold-graph share. Where the
// step's prewarm-end record says the step ended sooner (a run waited for the place), the window
// runs to that end, its length a lower bound, with the record's bytes read and left and projected
// end. Without -prewarm-rate the prewarm's end is unmeasured, saying why, and a base build refuses
// the flag.
func TestPrewarmReportPostsTheWindowToThePrewarmsEnd(t *testing.T) {
	step := prewarmStep(t, []int64{700, 700, 700, 700, 700}, 0, 0)
	rate := filepath.Join(t.TempDir(), "prewarm-rate.json")
	writeJSON := func(path string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(rate, map[string]any{"last_pass_end": prewarmReadyAt.Add(4 * time.Minute)})
	walkable := prewarmReadyAt.Add(time.Minute)
	run := func(extra ...string) (prewarmReport, error) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "e", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
			cloudsqlTestTokens, loggingPacing{})
		if err != nil {
			return prewarmReport{}, err
		}
		return readPrewarmReport(t, out), nil
	}
	withWalkable := []string{"-walkable", walkableFile(t, prewarmServerStarted, &walkable)}
	r, err := run(append(withWalkable, "-prewarm-rate", rate)...)
	if err != nil {
		t.Fatal(err)
	}
	e := r.ToPrewarmEnd
	if e == nil || e.Search == nil || e.LengthS == nil || *e.LengthS != 240 || e.LowerBound || e.BytesRead != nil || e.ProjectedEnd != nil {
		t.Fatalf("to_prewarm_end is %+v, want 240 s to the last pass line, no lower bound and no bytes", e)
	}
	if s := e.Search; !s.Start.Equal(prewarmReadyAt) || s.EndSource != "last_pass_end" || s.Family.Count != 80 || s.Family.Count5xx != 1 ||
		s.Family.P95S == nil || *s.Family.P95S != 0.7 || s.Family.P99S == nil || *s.Family.P99S != 0.7 || s.ColdGraph.Share == nil || *s.ColdGraph.Share != 0 {
		t.Errorf("to_prewarm_end's search is %+v, want windows 0 to 3's 80 answers from the accepting moment, 1 of 5xx, p95 and p99 0.7 s, no cold graph", s)
	}

	writeJSON(filepath.Join(step, "prewarm-end-e.json"), map[string]any{"ended": "yield", "at": prewarmReadyAt.Add(2 * time.Minute),
		"bytes_read": 1000, "bytes_left": 3000, "projected_end": prewarmReadyAt.Add(8 * time.Minute)})
	if r, err = run(append(withWalkable, "-prewarm-rate", rate)...); err != nil {
		t.Fatal(err)
	}
	if e := r.ToPrewarmEnd; e == nil || e.Search == nil || e.Search.EndSource != "yield" || e.Search.Family.Count != 40 || e.LengthS == nil || *e.LengthS != 120 ||
		!e.LowerBound || e.CutBy != "yield" || e.BytesRead == nil || *e.BytesRead != 1000 || e.BytesLeft == nil || *e.BytesLeft != 3000 ||
		e.ProjectedEnd == nil || !e.ProjectedEnd.Equal(prewarmReadyAt.Add(8*time.Minute)) {
		t.Errorf("a step that yielded gives to_prewarm_end %+v, want 120 s so far as a lower bound cut by yield, with the record's bytes and projected end", e)
	}
	for _, cause := range []string{"instance_life", "hub_store", "fix_room"} {
		writeJSON(filepath.Join(step, "prewarm-end-e.json"), map[string]any{"ended": cause, "at": prewarmReadyAt.Add(3 * time.Minute),
			"bytes_read": 2000, "bytes_left": 2000, "projected_end": prewarmReadyAt.Add(6 * time.Minute)})
		if r, err = run(append(withWalkable, "-prewarm-rate", rate)...); err != nil {
			t.Fatal(err)
		}
		if e := r.ToPrewarmEnd; e == nil || e.Search == nil || e.Search.EndSource != cause || e.LengthS == nil || *e.LengthS != 180 || !e.LowerBound || e.CutBy != cause {
			t.Errorf("a step cut by %s gives to_prewarm_end %+v, want 180 s so far as a lower bound cut by it, never the last pass line's 240", cause, e)
		}
	}
	writeJSON(filepath.Join(step, "prewarm-end-e.json"), map[string]any{"ended": "max_window", "at": prewarmReadyAt.Add(3 * time.Minute)})
	if _, err := run(append(withWalkable, "-prewarm-rate", rate)...); err == nil || !strings.Contains(err.Error(), "max_window") {
		t.Errorf("a record ended max_window gives %v, want a refusal naming it", err)
	}
	if err := os.Remove(filepath.Join(step, "prewarm-end-e.json")); err != nil {
		t.Fatal(err)
	}

	if r, err = run(withWalkable...); err != nil || r.ToPrewarmEnd == nil || !strings.Contains(r.ToPrewarmEnd.Unmeasured, "-prewarm-rate") {
		t.Errorf("without -prewarm-rate to_prewarm_end is %+v (err %v), want it unmeasured naming the flag", r.ToPrewarmEnd, err)
	}
	if r, err = run("-walkable", walkableFile(t, prewarmServerStarted, nil), "-prewarm-rate", rate); err != nil || r.ToPrewarmEnd == nil || !strings.Contains(r.ToPrewarmEnd.Unmeasured, "never became walkable") {
		t.Errorf("with graphs never walkable to_prewarm_end is %+v (err %v), want it unmeasured: the last read is no end", r.ToPrewarmEnd, err)
	}
	silent := filepath.Join(step, "silent-rate.json")
	writeJSON(silent, map[string]any{"last_pass_end": prewarmReadyAt.Add(2 * time.Minute), "wait_limit_s": 120, "no_line_from": []string{"dispatch-b"}})
	if r, err = run(append(withWalkable, "-prewarm-rate", silent)...); err != nil || r.ToPrewarmEnd == nil || !strings.Contains(r.ToPrewarmEnd.Unmeasured, "no line within 120 s of the reads of dispatch-b") {
		t.Errorf("with no line of dispatch-b's read to_prewarm_end is %+v (err %v), want it unmeasured naming that pod", r.ToPrewarmEnd, err)
	}
	if _, err := run("-base-build", "-prewarm-rate", rate); err == nil || !strings.Contains(err.Error(), "-prewarm-rate") {
		t.Errorf("a base build with -prewarm-rate gives %v, want a refusal", err)
	}
}

// The return is the start of the first whole window that starts at or after the meaning graphs
// became walkable (graph-walkable's walkable_at) and with the windows after it holds for ten: a
// return that would fall before then moves to the first such window after it. With walkable_at
// null the graphs never became walkable and there is no return. A graph-walkable output of a
// server started before the restart is another boot's, and refused, as is a report without one.
func TestPrewarmReportReturnsOnceTheMeaningGraphsAreWalkable(t *testing.T) {
	step := prewarmStep(t, slices.Repeat([]int64{700}, 13), 0, 0)
	run := func(extra ...string) (prewarmReport, error) {
		out := filepath.Join(t.TempDir(), "r.json")
		err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "c", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
			cloudsqlTestTokens, loggingPacing{})
		if err != nil {
			return prewarmReport{}, err
		}
		return readPrewarmReport(t, out), nil
	}
	walkable := prewarmReadyAt.Add(2*time.Minute + 30*time.Second)
	r, err := run("-walkable", walkableFile(t, prewarmServerStarted, &walkable))
	if err != nil {
		t.Fatalf("prewarm-report: %v", err)
	}
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 180 {
		t.Errorf("back after %v s (reason %v), want 180 s, the start of window 3", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
	if r.WalkableAt == nil || !r.WalkableAt.Equal(walkable) || r.SecondsFromStart == nil || *r.SecondsFromStart != 210 {
		t.Errorf("walkable at %v, %v s from the server's start; want %s, 210 s", orNull(r.WalkableAt), orNull(r.SecondsFromStart), walkable)
	}

	r, err = run("-walkable", walkableFile(t, prewarmServerStarted, nil))
	if err != nil {
		t.Fatalf("prewarm-report: %v", err)
	}
	if r.ReadyToBackWithinLimitS != nil || r.BackWithinLimitAt != nil || r.NotBackReason == nil || *r.NotBackReason == "" || r.WalkableAt != nil || len(r.Windows) != 13 {
		t.Errorf("graphs never walkable: back after %v s at %v, reason %v, walkable at %v, %d windows; want no return with a reason and the 13 windows",
			orNull(r.ReadyToBackWithinLimitS), orNull(r.BackWithinLimitAt), orNull(r.NotBackReason), orNull(r.WalkableAt), len(r.Windows))
	}

	failed := walkableBody(prewarmServerStarted, nil)
	failed["server_started"], failed["unmeasured"] = nil, `relation "public.projects" does not exist`
	r, err = run("-walkable", writeWalkable(t, failed))
	if err != nil {
		t.Fatalf("prewarm-report of a wait whose last reading failed: %v", err)
	}
	if r.ReadyToBackWithinLimitS != nil || r.NotBackReason == nil {
		t.Errorf("a wait whose last reading failed: back after %v s, reason %v; want no return with a reason", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}

	if _, err := run("-walkable", walkableFile(t, prewarmRestartAt.Add(-time.Hour), &walkable)); err == nil {
		t.Error("a graph-walkable output of a server started before the restart was taken as this restart's")
	}
	if _, err := run(); err == nil {
		t.Error("a report with no -walkable was written")
	}
}

// A prewarm window's p95 counts each 2xx search answer marked degraded above every limit, on both
// line forms: two fast degraded answers of 20 put its p95 above the limit, null and not within it,
// while one leaves the p95 on a fast answer; a 503 with a busy shape is no degraded answer. Each
// window posts its degraded answers by class and, for meaning_partial, by cause.
func TestPrewarmWindowsCountDegradedAnswersAboveEveryLimit(t *testing.T) {
	var lines []requestLine
	add := func(window, i int, status int, marks string) {
		at := prewarmReadyAt.Add(time.Duration(window)*time.Minute + time.Duration(i)*time.Second)
		line, ok := parseRequestLine(time.Time{}, requestLineAt(at, "GET", "/api/v1/search", status, 100)+marks)
		if !ok {
			t.Fatalf("window %d line %d is no request line", window, i)
		}
		lines = append(lines, line)
	}
	for i := range 20 {
		switch {
		case i < 2:
			add(0, i, 200, markBusy)
		default:
			add(0, i, 200, ` search_degraded=""`)
		}
	}
	for i := range 20 {
		switch i {
		case 0:
			add(1, i, 200, todayTimeout)
		case 1:
			add(1, i, 503, todayBusy)
		default:
			add(1, i, 200, "")
		}
	}
	for i := range 20 {
		marks := ` search_degraded=""`
		if i == 0 {
			marks = markReachFailed
		}
		add(2, i, 200, marks)
	}
	windows := prewarmWindows(lines, prewarmReadyAt, prewarmReadyAt.Add(3*time.Minute), time.Minute, 1)
	if len(windows) != 3 {
		t.Fatalf("got %d windows, want 3", len(windows))
	}
	if w := windows[0]; w.P95S != nil || w.WithinLimit || w.Count != 20 || w.Degraded[searchClassBusy] != 2 {
		t.Errorf("window 0 is %+v (p95 %v), want 20 answers, 2 busy, the p95 above the limit, null and not within it", w, orNull(w.P95S))
	}
	if w := windows[1]; w.P95S == nil || *w.P95S != 0.1 || !w.WithinLimit || w.Degraded[searchClassMeaningTimeout] != 1 || w.Degraded[searchClassBusy] != 0 || w.Count5xx != 1 {
		t.Errorf("window 1 is %+v (p95 %v), want 1 meaning timeout, the 503 not degraded, and the p95 0.1 s within the limit", w, orNull(w.P95S))
	}
	if w := windows[2]; w.Degraded[searchClassOther] != 1 || w.DegradedByCause["reach_failed"] != 1 || !w.WithinLimit {
		t.Errorf("window 2 is %+v, want 1 other, by cause reach_failed, the p95 within the limit", w)
	}
	for k, w := range windows {
		if len(w.Degraded) != len(searchClasses) {
			t.Errorf("window %d posts the classes %v, want each of %v", k, w.Degraded, searchClasses)
		}
	}
}

// The search until the graphs are walkable counts each 2xx answer marked degraded above every limit
// in its p95 and p99, the family's and each route's, with the degraded counts by class and cause
// beside each: one fast degraded answer of a route's 50 puts its p99 above every limit, null, and
// leaves its p95 on a fast answer; a 503 with a busy shape is no degraded answer.
func TestPrewarmReportCountsDegradedAnswersAboveEveryLimitUntilWalkable(t *testing.T) {
	var lines []requestLine
	for i := range 50 {
		marks, status := ` search_degraded=""`, 200
		switch i {
		case 0:
			marks = markReachFailed
		case 1:
			marks, status = markBusy, 503
		}
		line, ok := parseRequestLine(time.Time{}, requestLineAt(prewarmReadyAt.Add(time.Duration(i)*time.Second), "GET", "/api/v1/search", status, 100)+marks)
		if !ok {
			t.Fatalf("line %d is no request line", i)
		}
		lines = append(lines, line)
	}
	u := untilWalkableOf(lines, prewarmReadyAt, prewarmReadyAt.Add(time.Hour), "walkable_at")
	for what, l := range map[string]prewarmLatency{"the family": u.Family, "the route": u.Routes[0].prewarmLatency} {
		if l.P99S != nil || l.P95S == nil || *l.P95S != 0.1 || l.Count != 50 || l.Count5xx != 1 {
			t.Errorf("%s is %+v (p95 %v, p99 %v), want 50 answers, the p99 above every limit, null, and the p95 0.1 s", what, l, orNull(l.P95S), orNull(l.P99S))
		}
		if l.Degraded[searchClassOther] != 1 || l.Degraded[searchClassBusy] != 0 || len(l.Degraded) != len(searchClasses) || l.DegradedByCause["reach_failed"] != 1 {
			t.Errorf("%s posts degraded %v by cause %v, want each class with other 1 and reach_failed 1, the 503 none", what, l.Degraded, l.DegradedByCause)
		}
	}
}

// A prewarm has 60 minutes from the ready time to recover: a return whose first window starts later
// is none, and the report says the prewarm did not recover in that time; with -recover-within set
// past it, the same windows return there.
func TestPrewarmReportGivesThePrewarmSixtyMinutesToRecover(t *testing.T) {
	step := prewarmStep(t, slices.Concat(slices.Repeat([]int64{3000}, 61), slices.Repeat([]int64{700}, 10)), 0, 0)
	run := func(extra ...string) prewarmReport {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		if err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "slow", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", prewarmReadyAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339), "-base-build"}, extra...),
			cloudsqlTestTokens, loggingPacing{}); err != nil {
			t.Fatalf("prewarm-report %v: %v", extra, err)
		}
		return readPrewarmReport(t, out)
	}
	r := run()
	if r.ReadyToBackWithinLimitS != nil || r.BackWithinLimitAt != nil || r.NotBackReason == nil || !strings.Contains(*r.NotBackReason, "did not recover in 1h0m0s") || r.RecoverWithinS != 3600 {
		t.Errorf("a return 61 minutes after the ready time: back after %v s, reason %v, recover_within_s %g; want no return, the 60 minutes named", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason), r.RecoverWithinS)
	}
	if r = run("-recover-within", "2h"); r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 3660 {
		t.Errorf("with -recover-within 2h: back after %v s (reason %v), want 3660 s, the start of window 61", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
}

type fakeCloudSQLLog struct {
	project, instance string
	entries           []loggingEntry
	filters           []string
}

var (
	logFromClause = regexp.MustCompile(`timestamp>="([^"]+)"`)
	logToClause   = regexp.MustCompile(`timestamp<"([^"]+)"`)
	logTextClause = regexp.MustCompile(`textPayload:"([^"]+)"`)
)

func (f *fakeCloudSQLLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" {
		http.Error(w, "no such route", http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
		http.Error(w, "no credential", http.StatusUnauthorized)
		return
	}
	var req entriesListRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.filters = append(f.filters, req.Filter)
	page := entriesListPage{}
	names := slices.Equal(req.ResourceNames, []string{"projects/" + f.project}) &&
		strings.Contains(req.Filter, fmt.Sprintf(`resource.labels.database_id=%q`, f.project+":"+f.instance)) &&
		strings.Contains(req.Filter, fmt.Sprintf(`logName=%q`, "projects/"+f.project+"/logs/cloudsql.googleapis.com%2Fpostgres.log"))
	from, to := logFromClause.FindStringSubmatch(req.Filter), logToClause.FindStringSubmatch(req.Filter)
	text := logTextClause.FindStringSubmatch(req.Filter)
	if names && from != nil && to != nil && text != nil {
		lo, _ := time.Parse(time.RFC3339, from[1])
		hi, _ := time.Parse(time.RFC3339, to[1])
		for _, e := range f.entries {
			if !e.Timestamp.Before(lo) && e.Timestamp.Before(hi) && strings.Contains(e.TextPayload, text[1]) {
				page.Entries = append(page.Entries, e)
			}
		}
	}
	_ = json.NewEncoder(w).Encode(page)
}

// With -ready-from-log the ready time is the first "ready to accept connections" line of the
// instance's Postgres log after the restart was requested: not the previous boot's before it, nor
// a later restart's.
func TestPrewarmReportReadsTheReadyTimeFromCloudSQLsLog(t *testing.T) {
	line := func(at time.Time, text string) loggingEntry {
		return loggingEntry{TextPayload: at.Format("2006-01-02 15:04:05.000 MST") + " [1]: [6-1] db=,user= LOG:  " + text, Timestamp: at,
			Resource: &loggingResource{Type: "cloudsql_database", Labels: map[string]string{"database_id": "example-project:example-scratch-a"}}}
	}
	ready := prewarmRestartAt.Add(95 * time.Second)
	fake := &fakeCloudSQLLog{project: "example-project", instance: "example-scratch-a", entries: []loggingEntry{
		line(prewarmRestartAt.Add(-time.Hour), "database system is ready to accept connections"),
		line(prewarmRestartAt.Add(20*time.Second), "database system was shut down at 2026-12-22 10:03:45 UTC"),
		line(ready, "database system is ready to accept connections"),
		line(ready.Add(3*time.Minute), "database system is ready to accept connections"),
	}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	step := prewarmStep(t, []int64{5000, 800, 700, 600, 500, 400}, 0, 0)
	run := func(instance string) error {
		return prewarmReportCommand(context.Background(), []string{"-step", step, "-name", "a",
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-accepting-at", ready.Format(time.RFC3339), "-ready-from-log",
			"-project", "example-project", "-instance", instance, "-logging-api", srv.URL, "-walkable", walkableFile(t, prewarmServerStarted, &ready)}, cloudsqlTestTokens, loggingPacing{})
	}
	if err := run("example-scratch-a"); err != nil {
		t.Fatalf("prewarm-report -ready-from-log: %v (filters asked: %q)", err, fake.filters)
	}
	r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json"))
	if !r.ReadyAt.Equal(ready) || r.ReadySource != "cloud_logging" {
		t.Errorf("ready at %s from %q, want %s from cloud_logging", r.ReadyAt, r.ReadySource, ready)
	}
	if r.ReadyLog == nil || r.ReadyLog.Project != "example-project" || r.ReadyLog.Instance != "example-scratch-a" ||
		!strings.Contains(r.ReadyLog.Text, "ready to accept connections") {
		t.Errorf("ready log %+v does not name the instance and its line", r.ReadyLog)
	}
	if len(r.Windows) == 0 || !r.Windows[0].Start.Equal(ready) {
		t.Errorf("windows start at %v, want the accepting moment, the log's ready time %s", r.Windows, ready)
	}

	err := run("example-scratch-b")
	if err == nil || !strings.Contains(err.Error(), "example-scratch-b") {
		t.Fatalf("an instance whose log holds no ready line answered %v; want a refusal naming it", err)
	}
}
