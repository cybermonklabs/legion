package main

import (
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

// requestLineAt is one Dispatch request line as its slog text handler writes it.
func requestLineAt(at time.Time, method, route string, status int, elapsedMS int64) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s path=/x caller_kind=user caller=person-1 status=%d elapsed_ms=%d bytes=10 db_ms=1`,
		at.Format(time.RFC3339Nano), method, route, status, elapsedMS)
}

// prewarmStep writes a step directory whose meta.json window starts before the restart and ends
// whole windows of 60 s after prewarmReadyAt (plus tailS seconds), and whose two Dispatch pod logs
// hold, in window k after the ready time, 20 search requests each taking perWindowMS[k] ms (none
// where it is -1) split across the pods and the family's routes, and one comments read of 9 s,
// which is of another family. Before the ready time, while the instance restarts, five searches
// answer 503 at once; in the tail, every search takes tailMS.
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
	return dir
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
// within 1 s is the end of the first window at or under it from which ten whole windows in all,
// ten minutes, hold under it: a window that dips under the limit and rises again within those ten
// is no return, and a window with no search request holds nothing.
func TestPrewarmReportTimesTheSearchP95BackWithinItsLimit(t *testing.T) {
	for _, c := range []struct {
		name     string
		windows  []int64
		hold     string
		tailS    int
		backAtS  float64 // seconds after the ready time; 0 is never
		wantP95s []any   // each window's p95 in seconds, nil for a window with no search
	}{
		{name: "back at the limit and holding ten windows", windows: slices.Concat([]int64{5000, 3000, 1000}, slices.Repeat([]int64{700}, 9)),
			backAtS: 180, wantP95s: slices.Concat([]any{5.0, 3.0, 1.0}, slices.Repeat([]any{0.7}, 9))},
		{name: "a rise in the tenth window of a dip under the limit is no return",
			windows: slices.Concat([]int64{5000, 800}, slices.Repeat([]int64{700}, 8), []int64{2000}, slices.Repeat([]int64{600}, 10)),
			backAtS: 720, wantP95s: slices.Concat([]any{5.0, 0.8}, slices.Repeat([]any{0.7}, 8), []any{2.0}, slices.Repeat([]any{0.6}, 10))},
		{name: "never back", windows: []int64{5000, 800, 2000, 3000},
			wantP95s: []any{5.0, 0.8, 2.0, 3.0}},
		{name: "under the limit only as the step ends, nine windows of the hold", windows: slices.Concat([]int64{5000, 3000}, slices.Repeat([]int64{800}, 9)), tailS: 30,
			wantP95s: slices.Concat([]any{5.0, 3.0}, slices.Repeat([]any{0.8}, 9))},
		{name: "a window with no search holds nothing", windows: slices.Concat([]int64{5000, 800, -1}, slices.Repeat([]int64{700}, 10)),
			backAtS: 240, wantP95s: slices.Concat([]any{5.0, 0.8, nil}, slices.Repeat([]any{0.7}, 10))},
		{name: "a hold of two windows", windows: []int64{5000, 800, 900, 2000, 700, 600}, hold: "2",
			backAtS: 120, wantP95s: []any{5.0, 0.8, 0.9, 2.0, 0.7, 0.6}},
		{name: "the same windows under the default hold of ten", windows: []int64{5000, 800, 900, 2000, 700, 600},
			wantP95s: []any{5.0, 0.8, 0.9, 2.0, 0.7, 0.6}},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := prewarmStep(t, c.windows, c.tailS, 100)
			args := []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339),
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
	args := []string{"-step", step, "-name", "b", "-out", out, "-restart-at", prewarmRestartAt.Format(time.RFC3339),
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
	// Two-minute windows: [5000, 800] then [700, 600], so p95s 5 s and 0.7 s; the second is the
	// last whole window, so nothing follows it to hold.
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
// than any other.
func TestPrewarmReportHoldsNoAnswerWithoutAWarmMeaningGraph(t *testing.T) {
	step := prewarmStep(t, slices.Repeat([]int64{700}, 17), 0, 0)
	at := func(k int) time.Time { return prewarmReadyAt.Add(time.Duration(k)*time.Minute + 50*time.Second) }
	marked := []string{
		requestLineAt(at(0), "GET", "/api/v1/search", 200, 100) + markGraphCold,
		requestLineAt(at(5), "POST", "/api/v1/projects/{key}/related", 200, 100) + markGraphMissing,
		requestLineAt(at(7), "GET", "/api/v1/search", 200, 100) + markReachFailed,
		requestLineAt(at(7), "GET", "/api/v1/search", 200, 100) + markMeaningTimeout,
		requestLineAt(at(8), "GET", "/api/v1/issues/{key}", 200, 100) + markGraphCold,
	}
	if err := os.WriteFile(filepath.Join(step, "final-metrics-10.0.0.3.log"), []byte(strings.Join(marked, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-step", step, "-name", "a", "-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339),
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
	// Windows 0 and 5 each answered without a warm meaning graph, so the first ten clear windows
	// run from window 6 to window 15.
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 420 {
		t.Errorf("back after %v s (reason %v), want 420 s, the end of window 6", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
}

// A base build's restart, -base-build, returns on the search p95 alone: its build has no meaning
// graph to wait for, so the report asks for no -walkable and refuses one given.
func TestPrewarmReportOfABaseBuildReturnsOnTheP95Alone(t *testing.T) {
	step := prewarmStep(t, slices.Concat([]int64{5000}, slices.Repeat([]int64{700}, 10)), 0, 0)
	out := filepath.Join(t.TempDir(), "base.json")
	args := []string{"-step", step, "-name", "base", "-out", out, "-restart-at", prewarmRestartAt.Format(time.RFC3339),
		"-ready-at", prewarmReadyAt.Format(time.RFC3339), "-base-build"}
	if err := prewarmReportCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
		t.Fatalf("prewarm-report -base-build: %v", err)
	}
	r := readPrewarmReport(t, out)
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 120 {
		t.Errorf("back after %v s (reason %v), want 120 s, the end of window 1", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
	}
	if !r.BaseBuild || r.WalkableAt != nil || r.SecondsFromStart != nil || r.Rule == "" {
		t.Errorf("base build %t, walkable at %v, %v s from start, rule %q; want a base build with no walkable time and its rule", r.BaseBuild, orNull(r.WalkableAt), orNull(r.SecondsFromStart), r.Rule)
	}
	walkable := prewarmReadyAt
	if err := prewarmReportCommand(context.Background(), append(args, "-walkable", walkableFile(t, prewarmServerStarted, &walkable)), cloudsqlTestTokens, loggingPacing{}); err == nil {
		t.Error("a base build's report took a -walkable")
	}
}

// orNull is what p points to, or nil, for a message.
func orNull[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// prewarmServerStarted is when the restarted server started, by graph-walkable's server_started:
// after the restart was requested and before the instance accepted connections.
var prewarmServerStarted = prewarmRestartAt.Add(30 * time.Second)

// walkableFile writes loadgen graph-walkable -wait's output for a server started at started whose
// meaning graphs all became walkable at walkableAt, or never where it is nil (its -timeout).
func walkableFile(t *testing.T, started time.Time, walkableAt *time.Time) string {
	t.Helper()
	return writeWalkable(t, walkableBody(started, walkableAt))
}

// walkableBody is graph-walkable -wait's output walkableFile writes: its last reading, of one large
// graph, and a series of one reading, a minute after the server's start.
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

// writeWalkable writes body as a graph-walkable output file and is its path.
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
	// The step ends 6 min 30 s after the restart's request, so minutes 0 to 5 are whole.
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
	run := func(extra ...string) prewarmReport {
		t.Helper()
		out := filepath.Join(t.TempDir(), "r.json")
		if err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "m", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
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

	if base := run("-base-build"); base.GraphsByMinute != nil || base.GraphsStillCold != nil {
		t.Errorf("a base build's report posts graphs by minute %+v and still cold %+v, want neither", base.GraphsByMinute, base.GraphsStillCold)
	}
}

// until_walkable posts the search from the restart's request until the meaning graphs were
// walkable, or the step's end where they never were: the family's and each search route's p95 and
// p99 by nearest rank with their counts, and the share of answers marked meaning_partial for a
// missing or cold graph. A line before the restart, at or after the window's end, or of another
// family counts for none; a route or a window with no search answer is unmeasured, never 0. A base
// build's report has no until_walkable.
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
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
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
		if (l.P95S == nil) != (l.Unmeasured != "") {
			t.Errorf("a latency of %d answers has p95 %v and unmeasured %q, want one or the other", l.Count, orNull(l.P95S), l.Unmeasured)
		}
		return stat{l.Count, orNull(l.P95S), orNull(l.P99S)}
	}
	unmeasured := stat{0, nil, nil}

	// Until 10:07: the five 503s at 1 ms, windows 0 and 1 (20 answers each at 5 s and 3 s, half on
	// each route) and three of the added searches, 48 answers: by nearest rank the 46th is 5 s and
	// the 48th the 9 s cold one. The search route's 28 give 5 s and 9 s, the related one's 20 5 s.
	walkable := at("10:07:00")
	r := run("-walkable", walkableFile(t, prewarmServerStarted, &walkable))
	u := r.UntilWalkable
	if u == nil {
		t.Fatal("the report holds no until_walkable")
	}
	if !u.Start.Equal(prewarmRestartAt) || !u.End.Equal(walkable) || u.EndSource != "walkable_at" {
		t.Errorf("the window runs %s to %s (%s), want %s to %s (walkable_at)", u.Start, u.End, u.EndSource, prewarmRestartAt, walkable)
	}
	if got, want := statOf(u.Family), (stat{48, 5.0, 9.0}); got != want {
		t.Errorf("the family %+v, want %+v", got, want)
	}
	routes := map[string]stat{}
	for _, rt := range u.Routes {
		routes[rt.Method+" "+rt.Route] = statOf(rt.prewarmLatency)
	}
	if want := map[string]stat{
		"GET /api/v1/search":                  {28, 5.0, 9.0},
		"GET /api/v1/search/results":          unmeasured,
		"POST /api/v1/projects/{key}/related": {20, 5.0, 5.0},
	}; !maps.Equal(routes, want) {
		t.Errorf("the routes %+v, want %+v", routes, want)
	}
	if c := u.ColdGraph; c.Count != 2 || c.Answers != 48 || c.Share == nil || math.Abs(*c.Share-2.0/48) > 1e-12 {
		t.Errorf("the cold-graph share %+v (share %v), want 2 of 48", c, orNull(c.Share))
	}

	// Never walkable: the window runs to the step's end, 10:10, and holds 110 answers, 3 of them cold.
	u = run("-walkable", walkableFile(t, prewarmServerStarted, nil)).UntilWalkable
	if u == nil || !u.End.Equal(at("10:10:00")) || u.EndSource != "step_end" || u.Family.Count != 110 || u.ColdGraph.Count != 3 || u.ColdGraph.Answers != 110 {
		t.Errorf("graphs never walkable: until_walkable %+v, want the window to the step's end with 110 answers, 3 cold", u)
	}

	// Walkable 5 s after the restart's request, before any search answered.
	early := prewarmRestartAt.Add(5 * time.Second)
	u = run("-walkable", walkableFile(t, prewarmRestartAt.Add(time.Second), &early)).UntilWalkable
	if u == nil || statOf(u.Family) != unmeasured || u.ColdGraph.Share != nil || u.ColdGraph.Unmeasured == "" || u.ColdGraph.Answers != 0 {
		t.Errorf("no search answer before the graphs were walkable: until_walkable %+v, want the family and the cold share unmeasured", u)
	}

	if base := run("-base-build").UntilWalkable; base != nil {
		t.Errorf("a base build's report holds until_walkable %+v", base)
	}
}

// The return is the end of the first whole window that starts at or after the meaning graphs
// became walkable (graph-walkable's walkable_at) and with the windows after it holds for ten: a
// return that would fall before then moves to the first such window after it. With walkable_at
// null the graphs never became walkable and there is no return. A graph-walkable output of a
// server started before the restart is another boot's, and refused, as is a report without one.
func TestPrewarmReportReturnsOnceTheMeaningGraphsAreWalkable(t *testing.T) {
	step := prewarmStep(t, slices.Repeat([]int64{700}, 13), 0, 0)
	run := func(extra ...string) (prewarmReport, error) {
		out := filepath.Join(t.TempDir(), "r.json")
		err := prewarmReportCommand(context.Background(), append([]string{"-step", step, "-name", "c", "-out", out,
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-at", prewarmReadyAt.Format(time.RFC3339)}, extra...),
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
	// Every window holds; window 2 is the one the graphs became walkable in, so window 3, the first
	// to start after, starts the ten, which end with window 12.
	if r.ReadyToBackWithinLimitS == nil || *r.ReadyToBackWithinLimitS != 240 {
		t.Errorf("back after %v s (reason %v), want 240 s, the end of window 3", orNull(r.ReadyToBackWithinLimitS), orNull(r.NotBackReason))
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

	// A wait whose last reading failed holds no server_started: the graphs did not return.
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

// fakeCloudSQLLog is Cloud Logging's entries:list over a Cloud SQL instance's Postgres log: it
// answers the entries of the instance's postgres.log whose text holds the filter's phrase, within
// the filter's timestamp bounds, oldest first, and nothing to a filter that names another
// instance or log.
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
			Resource: &loggingResource{Type: "cloudsql_database", Labels: map[string]string{"database_id": "example-project:dispatch-scratch-a"}}}
	}
	ready := prewarmRestartAt.Add(95 * time.Second)
	fake := &fakeCloudSQLLog{project: "example-project", instance: "dispatch-scratch-a", entries: []loggingEntry{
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
			"-restart-at", prewarmRestartAt.Format(time.RFC3339), "-ready-from-log",
			"-project", "example-project", "-instance", instance, "-logging-api", srv.URL, "-walkable", walkableFile(t, prewarmServerStarted, &ready)}, cloudsqlTestTokens, loggingPacing{})
	}
	if err := run("dispatch-scratch-a"); err != nil {
		t.Fatalf("prewarm-report -ready-from-log: %v (filters asked: %q)", err, fake.filters)
	}
	r := readPrewarmReport(t, filepath.Join(step, "prewarm-a.json"))
	if !r.ReadyAt.Equal(ready) || r.ReadySource != "cloud_logging" {
		t.Errorf("ready at %s from %q, want %s from cloud_logging", r.ReadyAt, r.ReadySource, ready)
	}
	if r.ReadyLog == nil || r.ReadyLog.Project != "example-project" || r.ReadyLog.Instance != "dispatch-scratch-a" ||
		!strings.Contains(r.ReadyLog.Text, "ready to accept connections") {
		t.Errorf("ready log %+v does not name the instance and its line", r.ReadyLog)
	}
	if len(r.Windows) == 0 || !r.Windows[0].Start.Equal(ready) {
		t.Errorf("windows start at %v, want the log's ready time %s", r.Windows, ready)
	}

	err := run("dispatch-scratch-b")
	if err == nil || !strings.Contains(err.Error(), "dispatch-scratch-b") {
		t.Fatalf("an instance whose log holds no ready line answered %v; want a refusal naming it", err)
	}
}
