package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTheServerLatencyReducerReadsCapturedRequestLines(t *testing.T) {
	question := routeKey{"GET", "/api/v1/references/questions"}
	answers := routeKey{"GET", "/api/v1/agents/{session_id}/answers"}
	from, err := time.Parse(time.RFC3339, latencyFixtureFrom)
	if err != nil {
		t.Fatal(err)
	}
	to := from.Add(time.Minute)
	line := func(at time.Time, key routeKey, status, elapsed, db int) string {
		return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s status=%d elapsed_ms=%d db_ms=%d`,
			at.Format(time.RFC3339Nano), key.method, key.route, status, elapsed, db)
	}

	t.Run("log", func(t *testing.T) {
		valid := line(from, question, 200, 12, 3)
		log := strings.Join([]string{
			line(from.Add(-time.Second), question, 200, 900, 800),
			valid,
			line(from.Add(time.Second), question, 304, 5, 0),
			line(from.Add(2*time.Second), question, 401, 20, 2),
			line(from.Add(3*time.Second), question, 499, 30, 7),
			line(to, question, 503, 1000, 8),
			strings.Replace(line(to, answers, 200, 9, 1), "route="+answers.route, `route="`+answers.route+`"`, 1) + ` github_calls=0 commit=0123456789abcdef0123456789abcdef01234567`,
			line(to.Add(time.Second), answers, 200, 800, 700),
			strings.Replace(valid, `msg="dispatch: request"`, `msg="dispatch: request closed by its client"`, 1),
			strings.Replace(valid, " elapsed_ms=12", "", 1),
			valid + ` caller="unterminated`,
		}, "\n")
		got, err := readLatencyLog(strings.NewReader(log), from, to, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.inWindow != 6 || got.outside != 2 || got.other != 1 {
			t.Errorf("read %d in-window, %d outside, %d unrelated; want 6, 2, 1", got.inWindow, got.outside, got.other)
		}
		if len(got.malformed) != 2 || got.malformed[0].line != 10 || got.malformed[1].line != 11 {
			t.Errorf("malformed lines = %+v, want 10 and 11", got.malformed)
		}
		q := got.routes[question]
		if q == nil {
			t.Fatal("no question-map latency was read")
		}
		if !slices.Equal(q.elapsed, []int64{5, 12, 20, 30, 1000}) || q.dbSum != 20 || q.fiveXX != 1 || q.five03 != 1 || q.slow != 1 ||
			!maps.Equal(q.status, map[int]int{200: 1, 304: 1, 401: 1, 499: 1, 503: 1}) {
			t.Errorf("question-map metrics = %+v, want sorted durations, 20 ms in the database, and one 503 slow response", q)
		}
		if a := got.routes[answers]; a == nil || !slices.Equal(a.elapsed, []int64{9}) || a.dbSum != 1 || a.status[200] != 1 {
			t.Errorf("answers metrics = %+v, want the single quoted route on the window boundary", a)
		}
	})

	t.Run("latency limits", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			p95, p99 int64
			failures int
		}{
			{"both bounds inclusive", 300, 1000, 0},
			{"p95 exceeds its bound", 301, 1000, 1},
			{"p99 exceeds its bound", 300, 1001, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				elapsed := append(slices.Repeat([]int64{10}, 94), slices.Repeat([]int64{tc.p95}, 4)...)
				elapsed = append(elapsed, tc.p99, tc.p99)
				row := latencyRow{key: question, rl: &routeLatency{elapsed: elapsed}}
				row.judge()
				if len(row.reasons) != tc.failures {
					t.Errorf("p95 %d, p99 %d: reasons %v, want %d", tc.p95, tc.p99, row.reasons, tc.failures)
				}
			})
		}
		for _, n := range []int{1, 2} {
			row := latencyRow{key: question, rl: &routeLatency{elapsed: slices.Repeat([]int64{10}, 1000), fiveXX: n}}
			row.judge()
			if len(row.reasons) != n-1 {
				t.Errorf("%d server errors out of 1000: reasons %v, want %d", n, row.reasons, n-1)
			}
		}
	})

	t.Run("schedule limits", func(t *testing.T) {
		for _, tc := range []struct {
			name                                       string
			scheduled, sent, ok, notModified, rejected int
			failures                                   int
		}{
			{"all refused", 100, 100, 0, 0, 100, 1},
			{"all not modified", 100, 100, 0, 100, 0, 2},
			{"one unexpected 304", 100, 100, 99, 1, 0, 1},
			{"exactly 95 percent", 100, 100, 95, 0, 5, 0},
			{"below 95 percent", 100, 100, 94, 0, 6, 1},
			{"one missing request line", 100, 100, 99, 0, 0, 1},
			{"multiple missing request lines", 100, 100, 98, 0, 0, 1},
			{"listed route never scheduled", 0, 0, 10, 0, 0, 1},
			{"listed route has no lines", 100, 100, 0, 0, 0, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				row := latencyRow{key: answers, sched: &scheduledCounts{lines: 1, scheduled: tc.scheduled, sent: tc.sent},
					rl: &routeLatency{elapsed: slices.Repeat([]int64{9}, tc.ok+tc.notModified+tc.rejected),
						status: map[int]int{200: tc.ok, 304: tc.notModified, 401: tc.rejected}}}
				row.judge()
				if len(row.reasons) != tc.failures {
					t.Errorf("verdict has %d reasons (%v), want %d", len(row.reasons), row.reasons, tc.failures)
				}
			})
		}
	})

	const empty = "browser GET /api/v1/agents/{empty}/answers?max_chars=8000"
	const full = "browser GET /api/v1/agents/{full}/answers?max_chars=8000"
	t.Run("credit", func(t *testing.T) {
		var sum latencySummary
		sum.Requests.Routes = map[string]routeSummary{
			empty: {Scheduled: 20, DroppedInflightCap: 3, Count: 17, Status: map[string]int{"0": 1}},
			full:  {Scheduled: 36, DroppedInflightCap: 3, Count: 33},
		}
		counts, credited, refused := creditMixLines(sum, []routeKey{question, answers})
		want := scheduledCounts{lines: 2, scheduled: 56, dropped: 6, sent: 50, answered: 49}
		if counts[answers] == nil || *counts[answers] != want || *counts[question] != (scheduledCounts{}) || len(credited) != 2 || len(refused) != 0 {
			t.Errorf("answers route = %+v, want %+v; credits %v refusals %v", counts[answers], want, credited, refused)
		}
		const stray = "browser GET /api/v1/references?kind=artifact"
		sum.Requests.Routes[stray] = routeSummary{Scheduled: 10, Count: 10}
		counts, credited, refused = creditMixLines(sum, []routeKey{question, answers})
		if *counts[answers] != want || *counts[question] != (scheduledCounts{}) || len(credited) != 2 || len(refused) != 1 || !strings.Contains(refused[0], stray) {
			t.Errorf("an unmatched mix line must be refused without a credit: %v / %v", credited, refused)
		}
		twin := routeKey{"GET", "/api/v1/agents/{id}/answers"}
		counts, credited, refused = creditMixLines(sum, []routeKey{question, answers, twin})
		if *counts[answers] != (scheduledCounts{}) || *counts[twin] != (scheduledCounts{}) || len(credited) != 0 || len(refused) != 3 {
			t.Errorf("ambiguous mix lines must be refused without a credit: %v / %v", credited, refused)
		}
	})

	t.Run("command", func(t *testing.T) {
		good := line(from, question, 200, 12, 4)
		lines := []string{
			line(from, question, 200, 5, 1), good, line(from, question, 200, 17, 7),
			strings.Replace(good, `msg="dispatch: request"`, `msg="dispatch: request closed by its client"`, 1),
		}
		for rank := 1; rank <= 100; rank++ {
			status, elapsed := 200, 12
			switch {
			case rank == 100:
				status, elapsed = 503, 2700
			case rank == 99:
				elapsed = 1300
			case rank == 98:
				elapsed = 1000
			case rank >= 95:
				elapsed = 240
			case rank == 1:
				status = 500
			}
			lines = append(lines, line(from, answers, status, elapsed, 10))
		}
		log := strings.Join(lines, "\n")
		out, err := runLatencyFixture(t, log, []string{question.String()}, nil)
		if err != nil {
			t.Errorf("an unlisted failing route took a verdict: %v", err)
		}
		wantLatencyCells(t, out, question.String(), map[string]string{"count": "3", "p50 ms": "12", "mean db_ms": "4.0", "verdict": "pass"})
		wantLatencyCells(t, out, answers.String(), map[string]string{
			"count": "100", "p50 ms": "12", "p95 ms": "240", "p99 ms": "1,300", "max ms": "2,700",
			"≥ 1 s": "3", "5xx": "2", "503": "1", "verdict": "not listed",
		})

		malformed := good + "\n" + strings.TrimSuffix(good, " elapsed_ms=12 db_ms=4") + "\n" + good + ` caller="unterminated`
		out, err = runLatencyFixture(t, malformed, []string{question.String()}, nil)
		if err == nil || !strings.Contains(err.Error(), "2 malformed request lines") {
			t.Errorf("command verdict for malformed requests = %v", err)
		}
		for _, diagnostic := range []string{"malformed request line 2: no elapsed_ms, no db_ms", "malformed request line 3: field caller has an unterminated quoted value"} {
			if !strings.Contains(out, diagnostic) {
				t.Errorf("report is missing %q:\n%s", diagnostic, out)
			}
		}
		wantLatencyCells(t, out, question.String(), map[string]string{"count": "1", "verdict": "pass"})

		out, err = runLatencyFixture(t, line(from, answers, 200, 9, 1), []string{question.String()}, nil)
		if err == nil || !strings.Contains(err.Error(), question.String()+": no request line") {
			t.Errorf("the command must refuse the missing question-map route, got %v", err)
		}
		row := latencyCommandCells(t, out, question.String())
		if !strings.HasPrefix(row["verdict"], "FAIL: no request line") {
			t.Errorf("missing route verdict = %q, want a refusal naming the missing lines", row["verdict"])
		}
	})

	t.Run("set aside has no verdict", func(t *testing.T) {
		var sum latencySummary
		const reason = "the fixture generator fell behind"
		sum.SetAside = &setAsideSummary{Why: reason}
		sum.Requests.Routes = map[string]routeSummary{
			"browser GET /api/v1/references/questions?kind=artifact": {Scheduled: 1, Count: 1},
			empty: {Scheduled: 1, Count: 1},
		}
		log := line(from, question, 200, 9, 1) + "\n" + line(from, answers, 200, 4, 1)
		out, err := runLatencyFixture(t, log, []string{question.String(), answers.String()}, &sum)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("the set-aside step took a verdict: %v", err)
		}
		for _, route := range []routeKey{question, answers} {
			row := latencyCommandCells(t, out, route.String())
			if !strings.HasPrefix(row["verdict"], "no verdict: the step is set aside") || !strings.Contains(row["verdict"], reason) {
				t.Errorf("route %s got a verdict %q on a set-aside step", route, row["verdict"])
			}
		}
	})

	t.Run("empty window has no verdict", func(t *testing.T) {
		dir := t.TempDir()
		logPath, windowPath := filepath.Join(dir, "dispatch.log"), filepath.Join(dir, "window-requests.txt")
		for path, data := range map[string]string{logPath: line(from, question, 200, 9, 1), windowPath: "\n"} {
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var out bytes.Buffer
		err := serverLatency([]string{"--log", logPath, "--window", windowPath}, &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "no verdict") || !strings.Contains(err.Error(), windowPath) {
			t.Errorf("command verdict = %v, want none, naming %s", err, windowPath)
		}
		if report := out.String(); strings.Contains(report, "verdict: pass") || !strings.Contains(report, "verdict: none") {
			t.Errorf("the report must take no verdict:\n%s", report)
		}
	})
}

func TestServerLatencyJudgesTheRecordedSchedule(t *testing.T) {
	const route = "GET /api/v1/agents/{session_id}/answers"
	for _, tc := range []struct {
		name                                     string
		scheduled, sent, served, ok, notModified int
		failure                                  string
	}{
		{"95 percent passes", 100, 100, 100, 95, 0, ""},
		{"94 percent fails", 100, 100, 100, 94, 0, "94 answered 200 of 100 scheduled"},
		{"unexpected 304 fails", 100, 100, 100, 99, 1, "1 unexpected 304"},
		{"missing request line fails", 100, 100, 99, 99, 0, "1 sent request has no request line"},
		{"nothing scheduled fails", 0, 0, 10, 10, 0, "nothing was scheduled for it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			for i := range tc.served {
				status := 401
				switch {
				case i < tc.ok:
					status = 200
				case i < tc.ok+tc.notModified:
					status = 304
				}
				writeLatencyRequestLine(&log, route, status, 9, 1)
			}
			var sum latencySummary
			sum.Requests.Routes = map[string]routeSummary{
				"host GET /api/v1/agents/{full}/answers?max_chars=8000": {Scheduled: tc.scheduled, Count: tc.sent},
			}
			out, err := runLatencyFixture(t, log.String(), []string{route}, &sum)
			if tc.failure == "" {
				if err != nil {
					t.Errorf("command refused measured schedule: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.failure) {
				t.Errorf("command verdict = %v, want a failure for %q", err, tc.failure)
			}
			cells := latencyCommandCells(t, out, route)
			for col, want := range map[string]int{"count": tc.served, "scheduled": tc.scheduled, "dropped": 0,
				"sent": tc.sent, "answered": tc.sent, "200s": tc.ok, "304s": tc.notModified} {
				if got := cells[col]; got != fmt.Sprint(want) {
					t.Errorf("reported %s = %q, want %d", col, got, want)
				}
			}
			if got := cells["verdict"]; tc.failure == "" && got != "pass" ||
				tc.failure != "" && (!strings.HasPrefix(got, "FAIL:") || !strings.Contains(got, tc.failure)) {
				t.Errorf("reported verdict = %q, failure reason = %q", got, tc.failure)
			}
		})
	}
}

func TestServerLatencyCreditsTheRecordedMixLines(t *testing.T) {
	const (
		questions = "GET /api/v1/references/questions"
		answers   = "GET /api/v1/agents/{session_id}/answers"
		twin      = "GET /api/v1/agents/{id}/answers"
		qmap      = "browser GET /api/v1/references/questions?kind=artifact"
		empty     = "host GET /api/v1/agents/{empty}/answers?max_chars=8000"
		full      = "host GET /api/v1/agents/{full}/answers?max_chars=8000"
		stray     = "browser GET /api/v1/references?kind=artifact"
	)
	both := []string{questions, answers}
	run := func(t *testing.T, routes []string, lines map[string]routeSummary, answered int) (string, error) {
		t.Helper()
		var log strings.Builder
		for i := range 100 {
			writeLatencyRequestLine(&log, questions, 200, 12, 4)
			status := 401
			if i < answered {
				status = 200
			}
			writeLatencyRequestLine(&log, answers, status, 9, 1)
		}
		var sum latencySummary
		sum.Requests.Routes = lines
		return runLatencyFixture(t, log.String(), routes, &sum)
	}
	sched := func(n int) routeSummary { return routeSummary{Scheduled: n, Count: n} }

	t.Run("two answer windows sum at the pass boundary", func(t *testing.T) {
		lines := map[string]routeSummary{qmap: sched(100), empty: sched(40), full: sched(60)}
		for _, answered := range []int{95, 94} {
			out, err := run(t, both, lines, answered)
			if answered == 95 && err != nil || answered == 94 && (err == nil || !strings.Contains(err.Error(), "94 answered 200 of 100 scheduled")) {
				t.Errorf("%d answered requests: command verdict %v", answered, err)
			}
			wantLatencyCells(t, out, answers, map[string]string{"scheduled": "100", "sent": "100", "200s": fmt.Sprint(answered)})
			wantLatencyCells(t, out, questions, map[string]string{"scheduled": "100", "verdict": "pass"})
		}
	})

	t.Run("not credited differs from credited but not scheduled", func(t *testing.T) {
		for _, tc := range []struct {
			answers map[string]routeSummary
			reason  string
		}{
			{nil, answers + ": nothing was scheduled for it (no mix line is credited to it)"},
			{map[string]routeSummary{empty: {}, full: {}}, answers + ": nothing was scheduled for it (the 2 mix lines credited to it scheduled no arrival)"},
		} {
			lines := map[string]routeSummary{qmap: sched(100)}
			maps.Copy(lines, tc.answers)
			out, err := run(t, both, lines, 100)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("command verdict = %v, want refusal %q", err, tc.reason)
			}
			wantLatencyCells(t, out, answers, map[string]string{"count": "100", "scheduled": "0", "sent": "0", "200s": "100"})
			wantLatencyCells(t, out, questions, map[string]string{"verdict": "pass"})
		}
	})

	t.Run("unmatched mix line is refused", func(t *testing.T) {
		out, err := run(t, both, map[string]routeSummary{qmap: sched(100), empty: sched(100), stray: sched(10)}, 100)
		if err == nil || !strings.Contains(err.Error(), "mix line "+stray+" matches no listed route") {
			t.Errorf("unmatched mix line: %v", err)
		}
		wantLatencyCells(t, out, questions, map[string]string{"verdict": "pass"})
		wantLatencyCells(t, out, answers, map[string]string{"scheduled": "100", "verdict": "pass"})
	})

	t.Run("ambiguous mix line is credited to neither route", func(t *testing.T) {
		out, err := run(t, []string{questions, answers, twin}, map[string]routeSummary{qmap: sched(100), empty: sched(100)}, 100)
		want := "mix line " + empty + " matches 2 listed routes (" + answers + ", " + twin + "); it is credited to neither"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ambiguous mix line: %v, want %q", err, want)
		}
		wantLatencyCells(t, out, questions, map[string]string{"verdict": "pass"})
		for _, route := range []string{answers, twin} {
			wantLatencyCells(t, out, route, map[string]string{"scheduled": "0"})
		}
	})
}

const latencyFixtureFrom = "2026-01-01T00:00:00Z"

func writeLatencyRequestLine(w io.Writer, route string, status, elapsedMs, dbMs int) {
	method, pattern, _ := strings.Cut(route, " ")
	fmt.Fprintf(w, "time=%s level=INFO msg=\"dispatch: request\" method=%s route=%s status=%d elapsed_ms=%d db_ms=%d\n",
		latencyFixtureFrom, method, pattern, status, elapsedMs, dbMs)
}

func runLatencyFixture(t *testing.T, log string, routes []string, schedule *latencySummary) (string, error) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, contents []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	args := []string{"--from", latencyFixtureFrom, "--log", write("dispatch.log", []byte(log)), "--routes", write("routes.txt", []byte(strings.Join(routes, "\n")))}
	if schedule != nil {
		body, err := json.Marshal(schedule)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "--scheduled", write("summary.json", body))
	}
	var output bytes.Buffer
	err := serverLatency(args, &output, io.Discard)
	return output.String(), err
}

func wantLatencyCells(t *testing.T, out, route string, want map[string]string) {
	t.Helper()
	got := latencyCommandCells(t, out, route)
	for column, expect := range want {
		if got[column] != expect {
			t.Errorf("%s column %q = %q, want %q", route, column, got[column], expect)
		}
	}
}

func latencyCommandCells(t *testing.T, text, route string) map[string]string {
	t.Helper()
	var header []string
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := runEvidenceCells(line)
		if header == nil {
			header = cells
			continue
		}
		if cells[0] != route {
			continue
		}
		if len(cells) != len(header) {
			t.Fatalf("route %q has %d cells for %d columns", route, len(cells), len(header))
		}
		row := make(map[string]string, len(header))
		for i, name := range header {
			row[name] = cells[i]
		}
		return row
	}
	t.Fatalf("report omits route %q", route)
	return nil
}

func TestSequencedRouteTagsKeepTheRequestWindow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "window-requests.txt")
	const requests = "1 cli GET /api/v1/references?to={key_ref}\n2 cli GET /api/v1/references?from={key_ref}\n3 browser GET-IF /api/v1/issues/{key}/events\n4 browser GET /api/v1/inbox\n"
	if err := os.WriteFile(path, []byte(requests), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, agent string
		want        bool
	}{
		{"unknown tag", "loadgen/1 measured 1 unknown-tag", false},
		{"invalid sequence", "loadgen/1 measured nope loadgen-route-cost/references-to", false},
		{"priming", "dispatch-loadgen-conditional", false},
		{"legacy tag", "Go-http-client/1.1 loadgen-route-cost/references-to", false},
		{"references to", "loadgen/1 measured 1 loadgen-route-cost/references-to", true},
		{"references from", "loadgen/1 measured 2 loadgen-route-cost/references-from", true},
		{"conditional", "loadgen/1 measured 3 dispatch-loadgen-conditional", true},
		{"plain", "loadgen/1 measured 4", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window, err := readLatencyWindow(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := window.match(requestLine{agent: tc.agent, routeKey: routeKey{"GET", "/api/v1/inbox"}})
			if err != nil || got != tc.want {
				t.Fatalf("match %q = %t, %v, want %t", tc.agent, got, err, tc.want)
			}
			if tc.want {
				if _, err := window.match(requestLine{agent: tc.agent}); err == nil || !strings.Contains(err.Error(), "duplicate request") {
					t.Errorf("duplicate tagged request: %v", err)
				}
				window.finish()
				if window.step != "measured" {
					t.Errorf("step %q, want measured", window.step)
				}
			}
		})
	}
	window, err := readLatencyWindow(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := window.match(requestLine{agent: "loadgen/1 measured 1 loadgen-route-cost/references-to"}); err != nil {
		t.Fatal(err)
	}
	if _, err := window.match(requestLine{agent: "loadgen/1 other 2 loadgen-route-cost/references-from"}); err == nil || !strings.Contains(err.Error(), "not \"measured\"") {
		t.Errorf("another step's tagged request: %v", err)
	}
}

func TestServerLatencyReadsBothFormsOfTheRequestLine(t *testing.T) {
	const route = "GET /api/v1/references/questions"
	var text strings.Builder
	writeLatencyRequestLine(&text, route, 200, 12, 4)
	jsonLine := `{"time":"2026-12-18T17:42:14Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/references/questions","path":"/api/v1/references/questions","caller_kind":"token","caller":"person@example.com","user_agent":"loadgen test","status":200,"elapsed_ms":82,"bytes":10,"db_ms":1,"db_calls":1}`
	warning := `time=2026-12-18T17:42:15Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=2 address=192.0.2.1 user_agent=x path=/api/v1/whoami`
	log := text.String() + jsonLine + "\n" + warning + "\n"
	out, err := runLatencyFixture(t, log, []string{route}, nil)
	if err != nil {
		t.Fatalf("server-latency: %v\n%s", err, out)
	}
	wantLatencyCells(t, out, route, map[string]string{"count": "2", "max ms": "82", "verdict": "pass"})
	if !strings.Contains(out, "2 in the window, 0 outside it, 0 malformed; 1 line that are no request line") {
		t.Errorf("want both lines in the window and the warning passed over:\n%s", out)
	}
	out, err = runLatencyFixture(t, log+jsonLine[:len(jsonLine)/2]+"\n", []string{route}, nil)
	if err == nil || !strings.Contains(err.Error(), "1 malformed request line") || !strings.Contains(out, "malformed request line 4:") {
		t.Errorf("a cut JSON line was not refused and named: %v\n%s", err, out)
	}
	at := time.Date(2026, 12, 18, 17, 42, 14, 0, time.UTC)
	textLine := strings.TrimSpace(text.String())
	cut, longer := jsonLine[:len(jsonLine)/2], strings.Replace(jsonLine, `dispatch: request"`, `dispatch: request authenticated with a previous shared agent token"`, 1)
	frontLost := func(line string) string { return line[strings.Index(line, "INFO")+2:] }
	cutBehindStatus, _, _ := strings.Cut(textLine, " elapsed_ms=")
	unclosed := func(agent string) string {
		return strings.TrimSuffix(strings.Replace(jsonLine, "loadgen test", agent, 1), "}")
	}
	const wholeText = `time=2026-12-18T17:42:14Z level=INFO msg="dispatch: roles" roles=api`
	for _, tc := range []struct {
		name, line                string
		from                      time.Time
		malformed, outside, other int
	}{
		{"a cut Cloud line inside the window", cut, at, 1, 0, 0},
		{"a cut Cloud line outside the window", cut, at.Add(time.Second), 0, 1, 0},
		{"a cut Cloud line that lost its time too", strings.Replace(cut, `"time":"2026-12-18T17:42:14Z",`, "", 1), at.Add(time.Second), 1, 0, 0},
		{"a Cloud line that lost its front", frontLost(jsonLine), at, 1, 0, 0},
		{"a Cloud line behind another writer's partial line", "gc 52 @0.554s 28%: 0.18" + jsonLine, at, 1, 0, 0},
		{"a Cloud line behind a partial Cloud line from before the window", `{"time":"2026-12-18T17:42:13Z","severity":"IN` + jsonLine, at, 1, 0, 0},
		{"a Cloud line inside the last member of a Cloud line from before the window", `{"time":"2026-12-18T17:42:13Z","severity":"INFO","message":"dispatch: roles","roles":` + jsonLine, at, 1, 0, 0},
		{"a Cloud line behind a partial text line from before the window", `time=2026-12-18T17:42:13Z level=INFO msg="dispatch: li` + jsonLine, at, 1, 0, 0},
		{"a text line behind a partial Cloud line from before the window", `{"time":"2026-12-18T17:42:13Z","severity":"IN` + textLine, at, 1, 0, 0},
		{"a text line behind a partial text line from before the window", `time=2026-12-18T17:42:13Z level=IN` + textLine, at, 1, 0, 0},
		{"a text line cut behind its status, and a whole text line right behind it", cutBehindStatus + wholeText, at, 1, 0, 0},
		{"a text line cut behind its status, a space, and a whole text line", cutBehindStatus + " " + wholeText, at, 1, 0, 0},
		{"a whole text line with no newline, and a whole text line right behind it", textLine + wholeText, at, 1, 0, 0},
		{"a whole text line with a second message", textLine + ` msg="dispatch: roles"`, time.Time{}, 1, 0, 0},
		{"a cut Cloud line outside the window whose user agent is the word time", unclosed("time"), at.Add(time.Second), 0, 1, 0},
		{"a cut Cloud line outside the window whose user agent holds time=", unclosed("time=3"), at.Add(time.Second), 0, 1, 0},
		{"a cut text line outside the window", textLine[:len(textLine)-len(" db_ms=4")+3], at.Add(time.Hour), 0, 1, 0},
		{"a Cloud line that mentions the message inside another value", strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: note","detail":"\"message\":\"dispatch: request\""`, 1), at, 0, 0, 1},
		{"a whole line of another message that holds the message in a member of its own", strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: note","detail":{"message":"dispatch: request"}`, 1), at, 0, 0, 1},
		{"the same line with a severity the server never writes", strings.NewReplacer(`"severity":"INFO"`, `"severity":"NOTICE"`, `"message":"dispatch: request"`, `"message":"dispatch: note","detail":{"message":"dispatch: request"}`).Replace(jsonLine), at, 0, 0, 1},
		{"a whole request line with a severity the server never writes", strings.Replace(jsonLine, `"severity":"INFO"`, `"severity":"NOTICE"`, 1), at, 1, 0, 0},
		{"a Cloud line with a longer message", longer, at, 0, 0, 1},
		{"a Cloud line with a longer message that lost its front", frontLost(longer), at, 0, 0, 1},
	} {
		got, err := readLatencyLog(strings.NewReader(tc.line), tc.from, time.Time{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.malformed) != tc.malformed || got.outside != tc.outside || got.other != tc.other || got.inWindow != 0 {
			t.Errorf("%s: %d malformed, %d outside, %d unrelated, %d in the window; want %d, %d, %d, 0",
				tc.name, len(got.malformed), got.outside, got.other, got.inWindow, tc.malformed, tc.outside, tc.other)
		}
	}
	numbered, err := parseRequestLine(strings.Replace(jsonLine, `"user_agent":"loadgen test"`, `"user_agent":"loadgen/1 measured 7","db_wait_ms":140,"dry_run":true,"embed_ms":610,"search_ms":240,"model_ms":4100`, 1))
	if err != nil || numbered.agent != "loadgen/1 measured 7" || !numbered.hasDBWait || numbered.dbWaitMs != 140 || !numbered.dryRun || numbered.embedMs != 610 || numbered.searchMs != 240 || numbered.modelMs != 4100 {
		t.Errorf("a numbered JSON line reads as %+v, %v; want its user agent, its 140 ms of pool wait, its mark of a try and the times of its embedder, its search and its model", numbered, err)
	}
}
