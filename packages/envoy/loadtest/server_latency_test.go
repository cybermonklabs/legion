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
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	questionMapRoute = "GET /api/v1/references/questions"
	answersRoute     = "GET /api/v1/agents/{session_id}/answers"
	qmapBlocksLine   = "browser GET /api/v1/references/questions?kind=artifact&id={qmap_doc_blocks}"
	answersEmptyLine = "host GET /api/v1/agents/{answers_session_empty}/answers?max_chars=8000"
)

type latencyResult struct {
	out  string
	rows map[string]map[string]string
	err  error
}

func (r latencyResult) cell(t *testing.T, route, column string) string {
	t.Helper()
	row, ok := r.rows[route]
	if !ok {
		t.Fatalf("the report has no row for %s:\n%s", route, r.out)
	}
	cell, ok := row[column]
	if !ok {
		t.Fatalf("the report has no column %q:\n%s", column, r.out)
	}
	return cell
}

func (r latencyResult) wantCells(t *testing.T, route string, want map[string]string) {
	t.Helper()
	for column, cell := range want {
		if got := r.cell(t, route, column); got != cell {
			t.Errorf("%s %s = %q, want %q\n%s", route, column, got, cell, r.out)
		}
	}
}

func (r latencyResult) wantVerdict(t *testing.T, route, prefix string, mentions ...string) {
	t.Helper()
	got := r.cell(t, route, "verdict")
	if !strings.HasPrefix(got, prefix) {
		t.Errorf("%s verdict = %q, want it to start with %q\n%s", route, got, prefix, r.out)
	}
	for _, m := range mentions {
		if !strings.Contains(got, m) {
			t.Errorf("%s verdict = %q, want it to name %q\n%s", route, got, m, r.out)
		}
	}
}

func (r latencyResult) wantPass(t *testing.T) {
	t.Helper()
	if r.err != nil || !strings.Contains(r.out, "verdict: pass") {
		t.Errorf("the run fails (%v), want a pass:\n%s", r.err, r.out)
	}
}

func (r latencyResult) wantFail(t *testing.T, mentions ...string) {
	t.Helper()
	if r.err == nil {
		t.Errorf("the run passes, want it to fail:\n%s", r.out)
	}
	for _, m := range mentions {
		if !strings.Contains(r.out, m) {
			t.Errorf("the report does not name %q:\n%s", m, r.out)
		}
	}
}

func reportRows(out string) map[string]map[string]string { return reportTable(out, "route") }

func reportTable(out, first string) map[string]map[string]string {
	rows := map[string]map[string]string{}
	var columns []string
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "| ") {
			if columns != nil && !strings.HasPrefix(line, "|-") {
				columns = nil
			}
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "| "), " |"), " | ")
		if cells[0] == first {
			columns = cells
			continue
		}
		if columns == nil || len(cells) != len(columns) {
			continue
		}
		row := map[string]string{}
		for i, c := range columns {
			row[c] = cells[i]
		}
		rows[strings.ReplaceAll(cells[0], `\|`, "|")] = row
	}
	return rows
}

func serverLatencyOver(t *testing.T, log string, args ...string) latencyResult {
	t.Helper()
	path := writeTemp(t, "dispatch.log", log)
	var out strings.Builder
	err := serverLatency(append([]string{"--log", path}, args...), &out, io.Discard)
	return latencyResult{out: out.String(), rows: reportRows(out.String()), err: err}
}

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeTemp(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func routesFile(t *testing.T, routes ...string) string {
	t.Helper()
	return writeTemp(t, "routes.txt", strings.Join(routes, "\n")+"\n")
}

func summaryFile(t *testing.T, lines map[string]routeSummary, aside *setAsideSummary) string {
	t.Helper()
	var sum latencySummary
	sum.Requests.Routes, sum.SetAside = lines, aside
	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	return writeTemp(t, "summary.json", string(b))
}

func sentAll(n, status int) routeSummary {
	return routeSummary{Count: n, Scheduled: n, Status: map[string]int{strconv.Itoa(status): n}}
}

func fixtureRequestLine(t *testing.T, fixture, route string) string {
	t.Helper()
	for _, line := range strings.Split(readTestdata(t, fixture), "\n") {
		if isRequestLine(line) && strings.Contains(line, " route="+route+" ") {
			return line
		}
	}
	t.Fatalf("%s holds no request line of %s", fixture, route)
	return ""
}

func setFields(line string, pairs ...string) string {
	for i := 0; i+1 < len(pairs); i += 2 {
		name, value := pairs[i], pairs[i+1]
		at := strings.Index(line, " "+name+"=") + 1
		if strings.HasPrefix(line, name+"=") {
			at = 0
		}
		end := strings.IndexByte(line[at:], ' ')
		if end < 0 {
			end = len(line) - at
		}
		line = line[:at] + name + "=" + value + line[at+end:]
	}
	return line
}

func logLines(b *strings.Builder, at *time.Time, base string, n, status int, elapsedMs int64) {
	for range n {
		b.WriteString(setFields(base, "time", at.Format(time.RFC3339Nano), "status", strconv.Itoa(status),
			"elapsed_ms", strconv.FormatInt(elapsedMs, 10)))
		b.WriteByte('\n')
		*at = at.Add(time.Millisecond)
	}
}

func TestTheServerLatencyReducerReadsCapturedRequestLines(t *testing.T) {
	question := routeKey{"GET", "/api/v1/references/questions"}
	answers := routeKey{"GET", "/api/v1/agents/{session_id}/answers"}
	from, err := time.Parse(time.RFC3339, latencyFixtureFrom)
	if err != nil {
		t.Fatal(err)
	}
	to := from.Add(time.Minute)
	line := func(at time.Time, key routeKey, status, elapsed, db int) string {
		return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s status=%d user_agent=Go-http-client/1.1 db_wait_ms=0 elapsed_ms=%d db_ms=%d`,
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
			strings.Replace(line(to, answers, 200, 9, 1), "route="+answers.route, `route="`+answers.route+`"`, 1),
			line(to.Add(time.Second), answers, 200, 800, 700),
			strings.Replace(valid, `msg="dispatch: request"`, `msg="dispatch: request closed by its client"`, 1),
			strings.Replace(valid, " elapsed_ms=12", "", 1),
			valid + ` caller="unterminated`,
		}, "\n")
		got, err := readLatencyLog(strings.NewReader(log), from, to)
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

	t.Run("each reader refuses a line that lacks a field it needs", func(t *testing.T) {
		line := []string{"time=2026-12-09T10:00:00.5Z", `msg="dispatch: request"`, "method=GET", "route=/api/v1/references/questions", "status=200",
			"elapsed_ms=12", "db_ms=4", "db_wait_ms=1", "caller_kind=user", "caller=person-0@loadtest.test", "user_agent=Go-http-client/1.1"}
		for _, reader := range []struct {
			name   string
			need   requestFields
			fields []string
		}{
			{"latency", latencyFields, []string{"time", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms", "user_agent"}},
			{"identity", identityFields, []string{"time", "method", "route", "status", "caller_kind", "caller", "user_agent"}},
		} {
			if _, err := parseRequestLine(strings.Join(line, " "), reader.need); err != nil {
				t.Fatalf("%s: the whole line is refused: %v", reader.name, err)
			}
			for _, field := range reader.fields {
				short := slices.DeleteFunc(slices.Clone(line), func(f string) bool { return strings.HasPrefix(f, field+"=") })
				if _, err := parseRequestLine(strings.Join(short, " "), reader.need); err == nil || err.Error() != "no "+field {
					t.Errorf("%s: a line without %s gave %v, want the refusal %q", reader.name, field, err, "no "+field)
				}
			}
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
				row := latencyRow{key: question, judged: true, rl: &routeLatency{elapsed: elapsed}}
				row.judge()
				if len(row.reasons) != tc.failures {
					t.Errorf("p95 %d, p99 %d: reasons %v, want %d", tc.p95, tc.p99, row.reasons, tc.failures)
				}
			})
		}
		for _, n := range []int{1, 2} {
			row := latencyRow{key: question, judged: true, rl: &routeLatency{elapsed: slices.Repeat([]int64{10}, 1000), fiveXX: n}}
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
				row := latencyRow{key: answers, judged: true, sched: &scheduledCounts{lines: 1, scheduled: tc.scheduled, sent: tc.sent, answered: tc.sent},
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
				writeLatencyRequestLine(t, &log, route, status, 9, 1)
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
	t.Run("client receipts threshold", func(t *testing.T) {
		var log strings.Builder
		for range 100 {
			writeLatencyRequestLine(t, &log, route, 200, 9, 1)
		}
		for _, tc := range []struct {
			name     string
			answered int
			failure  string
		}{
			{"95 percent passes", 95, ""},
			{"94 percent fails despite all server 200s", 94, "94 client-answered of 100 scheduled"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var sum latencySummary
				sum.Requests.Routes = map[string]routeSummary{
					"host GET /api/v1/agents/{full}/answers?max_chars=8000": {
						Scheduled: 100, Count: 100, Status: map[string]int{"200": tc.answered, "0": 100 - tc.answered},
					},
				}
				out, err := runLatencyFixture(t, log.String(), []string{route}, &sum)
				if tc.failure == "" {
					if err != nil {
						t.Errorf("command refused 95%% client receipts: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Errorf("command verdict = %v, want a failure for %q", err, tc.failure)
				}
				wantLatencyCells(t, out, route, map[string]string{
					"count": "100", "scheduled": "100", "sent": "100", "answered": fmt.Sprint(tc.answered), "200s": "100",
				})
			})
		}
	})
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
			writeLatencyRequestLine(t, &log, questions, 200, 12, 4)
			status := 401
			if i < answered {
				status = 200
			}
			writeLatencyRequestLine(t, &log, answers, status, 9, 1)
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

func writeLatencyRequestLine(t *testing.T, w io.Writer, route string, status, elapsedMs, dbMs int) {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	if _, err := fmt.Fprintf(w, "time=%s level=INFO msg=\"dispatch: request\" method=%s route=%s status=%d user_agent=Go-http-client/1.1 db_wait_ms=0 elapsed_ms=%d db_ms=%d\n",
		latencyFixtureFrom, method, pattern, status, elapsedMs, dbMs); err != nil {
		t.Fatal(err)
	}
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

type pageLogLine struct {
	client string
	k      int
	key    routeKey
	text   string
}

func scenarioPageLines(t *testing.T, sum pageScenarioSummary) []pageLogLine {
	t.Helper()
	var page []requestLine
	var texts []string
	for _, line := range strings.Split(readTestdata(t, "request-lines-scenario.txt"), "\n") {
		if !isRequestLine(line) {
			continue
		}
		r, err := parseRequestLine(line, latencyFields)
		if err != nil {
			t.Fatal(err)
		}
		page, texts = append(page, r), append(texts, line)
	}
	if len(page) != 40 || sum.Clients[0].Openings[0].K != 0 {
		t.Fatalf("request-lines-scenario.txt holds %d request lines and the summary's first opening is k=%d; want the 40 of one page and k=0",
			len(page), sum.Clients[0].Openings[0].K)
	}
	first := sum.Clients[0].Openings[0].ScheduledOffsetS
	var out []pageLogLine
	for _, c := range sum.Clients {
		for _, o := range c.Openings {
			shift := time.Duration((o.ScheduledOffsetS - first) * float64(time.Second))
			for i, r := range page {
				text := setFields(texts[i], "time", r.at.Add(shift).UTC().Format(time.RFC3339Nano), "user_agent", c.UserAgent,
					"caller", c.Login, "elapsed_ms", "20")
				out = append(out, pageLogLine{client: c.ID, k: o.K, key: r.routeKey, text: text})
			}
		}
	}
	return out
}

func syntheticPageScenarioSummary(t *testing.T, from time.Time) pageScenarioSummary {
	t.Helper()
	frozen := readTestdata(t, "page-scenario/scenario.json")
	var scenario pageScenario
	if err := json.Unmarshal([]byte(frozen), &scenario); err != nil {
		t.Fatal(err)
	}
	sum := pageScenarioSummary{ScenarioSHA256: sha256Hex([]byte(frozen)), WindowStart: from,
		Routes: map[string]pageScenarioRouteSummary{}}
	for _, client := range scenario.Clients {
		rec := pageScenarioClientSummary{ID: client.ID, UserAgent: client.UserAgent, Login: signInLogin(client.Name)}
		for _, opening := range scenario.Openings {
			n := len(scenario.Requests)
			rec.Openings = append(rec.Openings, pageScenarioOpeningSummary{K: opening.K,
				ScheduledOffsetS: float64(opening.OffsetS), ActualOffsetS: float64(opening.OffsetS),
				Scheduled: n, Sent: n, Answered: n})
			rec.Scheduled += n
			rec.Sent += n
			rec.Answered += n
			for _, request := range scenario.Requests {
				path, _, _ := strings.Cut(request.Path, "?")
				key := request.Method + " " + path
				counts := sum.Routes[key]
				counts.Scheduled++
				counts.Sent++
				counts.Answered++
				sum.Routes[key] = counts
			}
		}
		sum.Clients = append(sum.Clients, rec)
	}
	return sum
}

func TestPageScenarioReducerSeparatesPopulations(t *testing.T) {
	t.Parallel()

	var sum pageScenarioSummary
	if err := readJSONFile(filepath.Join("testdata", "signin-check-scenario-summary.json"), &sum); err != nil {
		t.Fatal(err)
	}
	historical := sum
	sum = syntheticPageScenarioSummary(t, historical.WindowStart)
	from := sum.WindowStart.Format(time.RFC3339Nano)
	page := scenarioPageLines(t, sum)
	routes := map[routeKey]bool{}
	for _, l := range page {
		routes[l.key] = true
	}
	const polls = 500
	pollsOf := func(qmapMs, answersMs int64) string {
		var b strings.Builder
		at := sum.WindowStart.Add(time.Second)
		logLines(&b, &at, fixtureRequestLine(t, "signin-check-cookie.log", "/api/v1/references/questions"), polls, 200, qmapMs)
		logLines(&b, &at, fixtureRequestLine(t, "signin-check-cookie.log", "/api/v1/agents/{session_id}/answers"), polls, 200, answersMs)
		return b.String()
	}
	pollsText := pollsOf(9, 4)
	mix := map[string]routeSummary{qmapBlocksLine: sentAll(polls, 200), answersEmptyLine: sentAll(polls, 200)}
	both := []string{questionMapRoute, answersRoute}
	const scenarioMap = "scenario " + questionMapRoute
	mapKey := routeKey{method: "GET", route: "/api/v1/references/questions"}

	logWith := func(pollsLines string, lines []pageLogLine, extra ...string) string {
		var b strings.Builder
		b.WriteString(pollsLines)
		for _, l := range lines {
			b.WriteString(l.text + "\n")
		}
		for _, l := range extra {
			b.WriteString(l + "\n")
		}
		return b.String()
	}
	logOf := func(lines []pageLogLine, extra ...string) string { return logWith(pollsText, lines, extra...) }
	summaryOf := func(t *testing.T, s pageScenarioSummary) string {
		t.Helper()
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return writeTemp(t, "scenario-summary.json", string(b))
	}
	over := func(t *testing.T, log string, s pageScenarioSummary) latencyResult {
		t.Helper()
		return serverLatencyOver(t, log, "--from", from, "--routes", routesFile(t, both...),
			"--scheduled", summaryFile(t, mix, nil), "--scenario", summaryOf(t, s))
	}
	without := func(drop func(pageLogLine) bool) []pageLogLine { return slices.DeleteFunc(slices.Clone(page), drop) }
	withReads := func(lines []pageLogLine, key routeKey, n int, pairs ...string) []pageLogLine {
		out := slices.Clone(lines)
		for i := range out {
			if n > 0 && out[i].key == key {
				out[i].text = setFields(out[i].text, pairs...)
				n--
			}
		}
		return out
	}
	withMapReads := func(n int, pairs ...string) []pageLogLine { return withReads(page, mapKey, n, pairs...) }
	balancedMapLines := func(t *testing.T, otherClient string) []pageLogLine {
		t.Helper()
		lines := slices.Clone(page)
		first := slices.IndexFunc(lines, func(l pageLogLine) bool { return l.client == "client-00" && l.k == 0 && l.key == mapKey })
		second := slices.IndexFunc(lines, func(l pageLogLine) bool {
			return l.client == otherClient && l.k == 1 && l.key == (routeKey{method: "GET", route: "/api/v1/issues/{key}/events"})
		})
		if first < 0 || second < 0 {
			t.Fatal("the captured page lacks the map and event reads to exchange")
		}
		a, err := parseRequestLine(lines[first].text, identityFields)
		if err != nil {
			t.Fatal(err)
		}
		b, err := parseRequestLine(lines[second].text, identityFields)
		if err != nil {
			t.Fatal(err)
		}
		lines[first].text = setFields(lines[first].text, "time", b.at.UTC().Format(time.RFC3339Nano), "caller", b.caller, "user_agent", b.userAgent)
		lines[second].text = setFields(lines[second].text, "time", a.at.UTC().Format(time.RFC3339Nano), "caller", a.caller, "user_agent", a.userAgent)
		return lines
	}
	verdictLine := func(r latencyResult) string {
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "verdict: ") {
				return line
			}
		}
		return ""
	}
	clientRows := func(r latencyResult) map[string]map[string]string { return reportTable(r.out, "client") }
	cloneSummary := func(t *testing.T) pageScenarioSummary {
		t.Helper()
		b, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		var cloned pageScenarioSummary
		if err := json.Unmarshal(b, &cloned); err != nil {
			t.Fatal(err)
		}
		return cloned
	}

	t.Run("the historical three-opening capture is not a complete workload", func(t *testing.T) {
		r := over(t, logOf(scenarioPageLines(t, historical)), historical)
		r.wantFail(t, "3 openings, want 30", "no opening k=29")
	})

	integrityCases := []struct {
		name string
		edit func(*pageScenarioSummary)
		want string
	}{
		{"another digest", func(s *pageScenarioSummary) { s.ScenarioSHA256 = strings.Repeat("a", 64) }, "scenario_sha256"},
		{"no digest", func(s *pageScenarioSummary) { s.ScenarioSHA256 = "" }, "scenario_sha256"},
		{"duplicate client", func(s *pageScenarioSummary) { s.Clients = append(s.Clients, s.Clients[0]) }, "lists client-00 twice"},
		{"unknown client", func(s *pageScenarioSummary) { s.Clients[0].ID = "client-10" }, `client "client-10"`},
		{"wrong agent", func(s *pageScenarioSummary) { s.Clients[0].UserAgent = s.Clients[1].UserAgent }, "not \"dispatch-map-scenario/client-00\""},
		{"wrong summary login", func(s *pageScenarioSummary) { s.Clients[0].Login = s.Clients[1].Login }, "map-client-01@loadtest.test"},
		{"missing client", func(s *pageScenarioSummary) { s.Clients = s.Clients[:9] }, "lists no client-09"},
		{"duplicate opening", func(s *pageScenarioSummary) { s.Clients[0].Openings[1] = s.Clients[0].Openings[0] }, "opening k=0 twice"},
		{"unknown opening", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].K = 30 }, "opening k=30"},
		{"wrong offset", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].ScheduledOffsetS++ }, "offset 31"},
		{"missing opening", func(s *pageScenarioSummary) { s.Clients[0].Openings = s.Clients[0].Openings[1:] }, "no opening k=0"},
		{"extra opening", func(s *pageScenarioSummary) {
			s.Clients[0].Openings = append(s.Clients[0].Openings, s.Clients[0].Openings[0])
		}, "31 openings, want 30"},
		{"all clients use wrong offsets", func(s *pageScenarioSummary) {
			for _, c := range s.Clients {
				for i := range c.Openings {
					c.Openings[i].ScheduledOffsetS++
				}
			}
		}, "offset 31"},
		{"scheduled count", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].Scheduled-- }, "scheduled 39"},
		{"sent count", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].Sent-- }, "sent 39"},
		{"answered count", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].Answered-- }, "answered 39"},
		{"dropped count", func(s *pageScenarioSummary) {
			s.Clients[0].Openings[0].Dropped++
			s.Clients[0].Dropped++
		}, "dropped 1, failed 0"},
		{"failed count", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].Failed++ }, "failed 1, not_modified 0"},
		{"304 count", func(s *pageScenarioSummary) { s.Clients[0].Openings[0].NotModified++ }, "not_modified 1"},
		{"client scheduled total", func(s *pageScenarioSummary) { s.Clients[0].Scheduled-- }, "differ from its openings"},
		{"client sent total", func(s *pageScenarioSummary) { s.Clients[0].Sent-- }, "differ from its openings"},
		{"client answered total", func(s *pageScenarioSummary) { s.Clients[0].Answered-- }, "differ from its openings"},
		{"client dropped total", func(s *pageScenarioSummary) { s.Clients[0].Dropped++ }, "differ from its openings"},
		{"zero client map receipts", func(s *pageScenarioSummary) {
			r := s.Routes[questionMapRoute]
			r.Answered = 0
			s.Routes[questionMapRoute] = r
		}, "0 client-answered of 600 scheduled"},
		{"zero client map receipts with matching route totals", func(s *pageScenarioSummary) {
			r := s.Routes[questionMapRoute]
			r.Answered = 0
			s.Routes[questionMapRoute] = r
			ev := s.Routes["GET /api/v1/issues/{A}/events"]
			ev.Answered += 600
			s.Routes["GET /api/v1/issues/{A}/events"] = ev
		}, "0 client-answered of 600 scheduled"},
		{"unsent map", func(s *pageScenarioSummary) {
			r := s.Routes[questionMapRoute]
			r.Sent--
			s.Routes[questionMapRoute] = r
		}, "599 sent of 600 scheduled"},
		{"wrong map schedule", func(s *pageScenarioSummary) {
			s.Routes[questionMapRoute] = pageScenarioRouteSummary{599, 599, 599}
		}, "599 scheduled, want 600"},
		{"no map schedule", func(s *pageScenarioSummary) { delete(s.Routes, questionMapRoute) }, "0 scheduled, want 600"},
		{"route totals", func(s *pageScenarioSummary) {
			delete(s.Routes, "PUT /api/v1/me/issues/{A}/state")
		}, "route totals"},
	}
	for _, tc := range integrityCases {
		t.Run(tc.name+" fails independently of latency", func(t *testing.T) {
			broken := cloneSummary(t)
			tc.edit(&broken)
			r := over(t, logOf(page), broken)
			r.wantFail(t, tc.want)
			if r.err != nil && !strings.Contains(r.err.Error(), tc.want) {
				t.Errorf("the native error does not name %q: %v", tc.want, r.err)
			}
		})
	}

	t.Run("server 2xx lines do not substitute for client map receipts", func(t *testing.T) {
		broken := cloneSummary(t)
		rMap := broken.Routes[questionMapRoute]
		rMap.Answered = 0
		broken.Routes[questionMapRoute] = rMap
		ev := broken.Routes["GET /api/v1/issues/{A}/events"]
		ev.Answered += 600
		broken.Routes["GET /api/v1/issues/{A}/events"] = ev
		r := over(t, logOf(page), broken)
		r.wantFail(t, scenarioMap+": 0 client-answered of 600 scheduled")
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "200s": "600", "answered": "0",
			"verdict": "FAIL: 0 client-answered of 600 scheduled"})
		for _, c := range broken.Clients {
			if got := clientRows(r)[c.ID]["verdict"]; got != "pass" {
				t.Errorf("%s verdict = %q, want pass so only map receipt accounting fails", c.ID, got)
			}
		}
	})

	uniform39Summary := func(t *testing.T) (pageScenarioSummary, []pageLogLine) {
		t.Helper()
		broken := cloneSummary(t)
		for i := range broken.Clients {
			c := &broken.Clients[i]
			c.Scheduled, c.Sent, c.Answered = 0, 0, 0
			for j := range c.Openings {
				o := &c.Openings[j]
				o.Scheduled, o.Sent, o.Answered = 39, 39, 39
				c.Scheduled += o.Scheduled
				c.Sent += o.Sent
				c.Answered += o.Answered
			}
		}
		var lines []pageLogLine
		for _, l := range page {
			if l.key.method != "PUT" {
				lines = append(lines, l)
			}
		}
		broken.Routes = maps.Clone(sum.Routes)
		delete(broken.Routes, "PUT /api/v1/me/issues/{A}/state")
		return broken, lines
	}

	t.Run("uniformly wrong opening counts fail with consistent totals and request lines", func(t *testing.T) {
		broken, lines := uniform39Summary(t)
		r := over(t, logOf(lines), broken)
		r.wantFail(t, "scheduled 39", "sent 39", "answered 39")
		opening := reportTable(r.out, "client opening")["client-00 k=0"]
		for key, want := range map[string]string{"scheduled": "39", "sent": "39", "client-answered": "39", "dropped": "0",
			"failed": "0", "304s": "0", "server lines": "39"} {
			if opening[key] != want {
				t.Errorf("actual opening %s = %q, want %q", key, opening[key], want)
			}
		}
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "verdict": "pass"})
	})

	t.Run("balanced per-opening errors cannot hide in correct client totals", func(t *testing.T) {
		broken := cloneSummary(t)
		for _, c := range broken.Clients {
			c.Openings[0].Scheduled, c.Openings[0].Sent, c.Openings[0].Answered = 39, 39, 39
			c.Openings[1].Scheduled, c.Openings[1].Sent, c.Openings[1].Answered = 41, 41, 41
		}
		r := over(t, logOf(page), broken)
		r.wantFail(t, "scheduled 39", "scheduled 41")
	})

	t.Run("balanced map counts cannot move between clients or openings", func(t *testing.T) {
		for _, tc := range []struct {
			other string
			wants []string
		}{
			{"client-00", []string{"client-00: opening k=0 has 1 successful question-map request line, want 2; opening k=1 has 3 successful question-map request lines, want 2"}},
			{"client-01", []string{"client-00: opening k=0 has 1 successful question-map request line, want 2", "client-01: opening k=1 has 3 successful question-map request lines, want 2"}},
		} {
			t.Run(tc.other, func(t *testing.T) {
				r := over(t, logOf(balancedMapLines(t, tc.other)), sum)
				r.wantFail(t, tc.wants...)
				r.wantCells(t, scenarioMap, map[string]string{"count": "600", "200s": "600", "answered": "600", "verdict": "pass"})
			})
		}
	})

	t.Run("a failed or cut map line does not count as one of an opening's two successful reads", func(t *testing.T) {
		first := slices.IndexFunc(page, func(l pageLogLine) bool { return l.client == "client-00" && l.k == 0 && l.key == mapKey })
		if first < 0 {
			t.Fatal("the fixture has no question-map line for client-00 opening k=0")
		}
		for name, text := range map[string]string{
			"status 500":              setFields(page[first].text, "status", "500"),
			"status 200 aborted=true": page[first].text + " aborted=true",
		} {
			t.Run(name, func(t *testing.T) {
				lines := slices.Clone(page)
				lines[first].text = text
				r := over(t, logOf(lines), sum)
				r.wantFail(t, "client-00: opening k=0 has 1 successful question-map request line, want 2",
					"599 answered 2xx of 600 scheduled")
				r.wantCells(t, scenarioMap, map[string]string{"200s": "599", "5xx": "1"})
			})
		}
	})

	t.Run("the scenario's requests are reported in their own rows and the polls' in theirs", func(t *testing.T) {
		r := over(t, logOf(page), sum)
		r.wantPass(t)
		if !strings.Contains(r.out, pageScenarioSHA256) {
			t.Errorf("the passing report omits scenario_sha256 %s:\n%s", pageScenarioSHA256, r.out)
		}
		var bare []string
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "| "+questionMapRoute+" |") {
				bare = append(bare, line)
			}
		}
		if len(bare) != 1 {
			t.Errorf("%d lines start with the bare question-map row a control step is read by, want 1:\n%s", len(bare), r.out)
		}
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "scheduled": "500", "200s": "500", "verdict": "pass"})
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "scheduled": "600", "sent": "600", "answered": "600", "200s": "600",
			"304s": "0", "verdict": "pass"})
		var scenarioRows int
		for label, row := range r.rows {
			if strings.HasPrefix(label, "scenario ") {
				scenarioRows++
				want := "not judged"
				if label == scenarioMap {
					want = "pass"
				}
				if row["verdict"] != want {
					t.Errorf("%s: %s, want %s", label, row["verdict"], want)
				}
			}
		}
		if scenarioRows != len(routes) {
			t.Errorf("%d scenario rows, want one for each of the page's %d routes:\n%s", scenarioRows, len(routes), r.out)
		}
		clients := clientRows(r)
		for _, c := range sum.Clients {
			var expectedOpenings []string
			for _, opening := range c.Openings {
				expectedOpenings = append(expectedOpenings, fmt.Sprintf("k=%d: 40", opening.K))
			}
			if row := clients[c.ID]; row["count"] != "1,200" || row["verdict"] != "pass" ||
				row["openings"] != strings.Join(expectedOpenings, ", ") {
				t.Errorf("%s's account is %v, want 40 lines in each of its 30 openings and a pass\n%s", c.ID, row, r.out)
			}
		}
		pops := reportTable(r.out, "population")
		if p, s := pops["polls"], pops["page scenario"]; p["count"] != "1,000" || p["scheduled"] != "1,000" ||
			s["count"] != "12,000" || s["scheduled"] != "12,000" || s["sent"] != "12,000" || s["failed"] != "0" || s["attribution failures"] != "0" {
			t.Errorf("the populations are %v and %v, want the polls' 1,000 lines and the synthetic scenario's 12,000\n%s", p, s, r.out)
		}
	})

	t.Run("a slow or refused row of another route than the map is reported and fails no run", func(t *testing.T) {
		const eventsRow = "scenario GET /api/v1/issues/{key}/events"
		events := routeKey{method: "GET", route: "/api/v1/issues/{key}/events"}
		lines := withReads(page, events, 900, "elapsed_ms", "2000")
		lines = withReads(lines, events, 10, "status", "503")
		lines = withReads(lines, events, 5, "status", "401")
		r := over(t, logOf(lines), sum)
		r.wantPass(t)
		r.wantCells(t, eventsRow, map[string]string{"count": "900", "p95 ms": "2,000", "p99 ms": "2,000", "≥ 1 s": "900",
			"4xx": "5", "5xx": "5", "scheduled": "900", "sent": "900", "200s": "890", "verdict": "not judged"})
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "verdict": "pass"})
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})
	})

	t.Run("the scenario's map row fails at each bound", func(t *testing.T) {
		r := over(t, logOf(withMapReads(30, "elapsed_ms", "301")), sum)
		r.wantPass(t)
		r = over(t, logOf(withMapReads(31, "elapsed_ms", "301")), sum)
		r.wantFail(t, scenarioMap+": p95 301 ms > 300 ms")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})

		r = over(t, logOf(withMapReads(7, "elapsed_ms", "1000")), sum)
		r.wantPass(t)
		r = over(t, logOf(withMapReads(7, "elapsed_ms", "1001")), sum)
		r.wantFail(t, scenarioMap+": p99 1001 ms > 1,000 ms")
		if v := r.cell(t, scenarioMap, "verdict"); strings.Contains(v, "p95") {
			t.Errorf("seven slow reads fail p95: %s", v)
		}
	})

	t.Run("the polls' map reads cannot stand in for the scenario's", func(t *testing.T) {
		r := over(t, logOf(without(func(l pageLogLine) bool { return l.key == mapKey })), sum)
		r.wantFail(t, scenarioMap+": no request line in the window")
		r.wantCells(t, scenarioMap, map[string]string{"count": "0", "scheduled": "600", "sent": "600"})
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})
		r.wantFail(t, "client-00: 60 sent requests have no request line")

		r = over(t, logOf(withMapReads(600, "user_agent", "Go-http-client/1.1")), sum)
		r.wantFail(t, scenarioMap+": no request line in the window")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "1,100"})
	})

	t.Run("each client and each opening is accounted for", func(t *testing.T) {
		r := over(t, logOf(without(func(l pageLogLine) bool { return l.client == "client-07" })), sum)
		r.wantFail(t, "client-07: no request line in the window")
		if v := clientRows(r)["client-07"]["verdict"]; !strings.HasPrefix(v, "FAIL") {
			t.Errorf("client-07 with no request line: %s", v)
		}

		r = over(t, logOf(without(func(l pageLogLine) bool { return l.client == "client-03" && l.k == 1 })), sum)
		r.wantFail(t, "client-03: its opening k=1 has no request line between its time and the next opening's; 40 sent requests have no request line")
		for k := range pageScenarioOpenings() {
			want := fmt.Sprintf("k=%d: 40", k)
			if k == 1 {
				want = "k=1: 0"
			}
			if row := clientRows(r)["client-03"]; !slices.Contains(strings.Split(row["openings"], ", "), want) {
				t.Errorf("client-03's openings omit %s: %v", want, row)
			}
		}

		nine := sum
		nine.Clients = sum.Clients[:9]
		r = over(t, logOf(page), nine)
		r.wantFail(t, "client-09: scenario-summary.json lists no client-09; 1,200 request lines of its User-Agent that no client of scenario-summary.json accounts for")
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "scheduled": "600"})

		short := sum
		short.Clients = slices.Clone(sum.Clients)
		short.Clients[5].Openings = short.Clients[5].Openings[:2]
		r = over(t, logOf(page), short)
		r.wantFail(t, "no opening k=2 in scenario-summary.json")
	})

	t.Run("fast refusals that the replay counts answered fail", func(t *testing.T) {
		r := over(t, logOf(withMapReads(10, "status", "401", "elapsed_ms", "1")), sum)
		r.wantFail(t)
		r.wantCells(t, scenarioMap, map[string]string{"count": "600", "4xx": "10", "answered": "600"})
		r.wantVerdict(t, scenarioMap, "FAIL", "10 refusals (4xx other than 499, or 5xx) that scenario-summary.json counts answered",
			"590 answered 2xx of 600 scheduled")
		if v := r.cell(t, scenarioMap, "verdict"); strings.Contains(v, "p95") {
			t.Errorf("fast refusals fail the p95 bound rather than as refusals: %s", v)
		}

		r = over(t, logOf(withMapReads(1, "status", "503")), sum)
		r.wantVerdict(t, scenarioMap, "FAIL", "1 refusal (4xx other than 499, or 5xx)", "1 of 600 answers are 5xx")

		r = over(t, logOf(withMapReads(1, "status", "499")), sum)
		r.wantVerdict(t, scenarioMap, "FAIL", "599 answered 2xx of 600 scheduled")
		if v := r.cell(t, scenarioMap, "verdict"); strings.Contains(v, "refusal") {
			t.Errorf("a 499 is judged a refusal: %s", v)
		}
	})

	t.Run("an unexpected 304 fails", func(t *testing.T) {
		r := over(t, logOf(withMapReads(1, "status", "304")), sum)
		r.wantCells(t, scenarioMap, map[string]string{"304s": "1"})
		r.wantVerdict(t, scenarioMap, "FAIL", "1 unexpected 304 (the replay sends no If-None-Match)")
	})

	t.Run("a sent request with no request line fails", func(t *testing.T) {
		lines := slices.Clone(page)
		i := slices.IndexFunc(lines, func(l pageLogLine) bool { return l.key == mapKey })
		lines = slices.Delete(lines, i, i+1)
		r := over(t, logOf(lines), sum)
		r.wantVerdict(t, scenarioMap, "FAIL", "1 sent request has no request line")
		r.wantFail(t, lines[0].client+": 1 sent request has no request line")
	})

	t.Run("a route with no request line is an empty row, and its clients' accounts fail", func(t *testing.T) {
		const put = "scenario PUT /api/v1/me/issues/{A}/state"
		r := over(t, logOf(without(func(l pageLogLine) bool { return l.key.method == "PUT" })), sum)
		r.wantCells(t, put, map[string]string{"count": "0", "scheduled": "300", "verdict": "not judged"})
		r.wantFail(t, "client-00: 30 sent requests have no request line")
		if v := verdictLine(r); strings.Contains(v, put) {
			t.Errorf("the empty row of another route than the map fails the run itself: %s", v)
		}
	})

	t.Run("a scenario request of a route the scenario never sends fails", func(t *testing.T) {
		stray := setFields(fixtureRequestLine(t, "signin-check-cookie.log", "/api/v1/agents/{session_id}/answers"),
			"time", sum.WindowStart.Add(40*time.Second).UTC().Format(time.RFC3339Nano), "user_agent", "dispatch-map-scenario/client-00")
		r := over(t, logOf(page, stray), sum)
		r.wantVerdict(t, "scenario "+answersRoute, "not judged")
		r.wantFail(t, "page scenario: attribution failure: 1 request line of scenario "+answersRoute+", a row no route of scenario-summary.json is credited to")
		r.wantFail(t, "client-00: 1 request line more than it sent")
		r.wantCells(t, answersRoute, map[string]string{"count": "500"})
		if a := reportTable(r.out, "population")["page scenario"]["attribution failures"]; a != "1" {
			t.Errorf("the page scenario's attribution failures are %q, want 1\n%s", a, r.out)
		}
	})

	t.Run("an empty scenario fails", func(t *testing.T) {
		r := over(t, logOf(nil), pageScenarioSummary{WindowStart: sum.WindowStart})
		r.wantFail(t, "scenario-summary.json lists 0 clients, want 10", "client-00: scenario-summary.json lists no client-00")
	})

	t.Run("a scenario-summary.json set aside gives no verdict", func(t *testing.T) {
		aside := sum
		aside.SetAside = &pageScenarioSetAside{Why: "the page scenario did not keep its schedule: 1 of its 30 client openings missed their time"}
		r := over(t, logOf(page), aside)
		r.wantFail(t, aside.SetAside.Why)
		for label := range r.rows {
			r.wantVerdict(t, label, "no verdict: the step is set aside", aside.SetAside.Why)
		}
		if strings.Contains(r.out, "| pass |") || strings.Contains(r.out, "verdict: pass") {
			t.Errorf("a row of a set-aside step takes a verdict:\n%s", r.out)
		}
	})

	t.Run("without --scenario the scenario's map row fails and the polls' rows hold no scenario request", func(t *testing.T) {
		r := serverLatencyOver(t, logOf(page), "--from", from, "--routes", routesFile(t, both...), "--scheduled", summaryFile(t, mix, nil))
		r.wantVerdict(t, scenarioMap, "FAIL", "no --scenario names the scenario-summary.json")
		r.wantVerdict(t, "scenario GET /api/v1/issues/{key}/events", "not judged")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})
	})

	t.Run("a --from other than the summary's window_start is refused", func(t *testing.T) {
		r := serverLatencyOver(t, logOf(page), "--from", sum.WindowStart.Add(-time.Second).Format(time.RFC3339Nano), "--scenario", summaryOf(t, sum))
		if r.err == nil || !strings.Contains(r.err.Error(), "window_start") {
			t.Errorf("a --from that is not the scenario's window_start is taken (%v)", r.err)
		}
	})

	control := func(t *testing.T, log string, aside *setAsideSummary, s *pageScenarioSummary) (latencyResult, []string) {
		t.Helper()
		args := []string{"--from", from, "--routes", routesFile(t, both...), "--scheduled", summaryFile(t, mix, aside), "--control"}
		if s != nil {
			args = append(args, "--scenario", summaryOf(t, *s))
		}
		r := serverLatencyOver(t, log, args...)
		var verdicts []string
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "verdict: ") {
				verdicts = append(verdicts, line)
			}
		}
		return r, verdicts
	}
	wantControl := func(t *testing.T, r latencyResult, verdicts []string, pass bool, mentions ...string) {
		t.Helper()
		if len(verdicts) != 1 {
			t.Fatalf("%d verdict lines, want the control's alone:\n%s", len(verdicts), r.out)
		}
		v := verdicts[0]
		switch {
		case pass && (r.err != nil || !strings.HasPrefix(v, "verdict: control passes: ")):
			t.Errorf("no control pass (%v), want one:\n%s", r.err, r.out)
		case !pass && (r.err == nil || !strings.HasPrefix(v, "verdict: no control pass: ")):
			t.Errorf("the step passes as a control (%v), want no control pass:\n%s", r.err, r.out)
		}
		for _, m := range mentions {
			if !strings.Contains(v, m) {
				t.Errorf("the control's verdict does not name %q: %s", m, v)
			}
		}
	}
	slowMapReads := withMapReads(600, "elapsed_ms", "412")

	for _, tc := range integrityCases {
		t.Run(tc.name+" cannot pass as a slow control", func(t *testing.T) {
			broken := cloneSummary(t)
			tc.edit(&broken)
			r, v := control(t, logWith(pollsOf(400, 4), withMapReads(600, "elapsed_ms", "400")), nil, &broken)
			wantControl(t, r, v, false, tc.want)
		})
	}
	t.Run("a slow control cannot hide a missing client, malformed line, refusal or uniform opening shortfall", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			log  string
			want string
		}{
			{"missing client", logWith(pollsOf(400, 4), withReads(without(func(l pageLogLine) bool { return l.client == "client-07" }),
				mapKey, 600, "elapsed_ms", "400")), "client-07"},
			{"malformed line", logWith(pollsOf(400, 4), withMapReads(600, "elapsed_ms", "400"), page[0].text+` caller="unterminated`), "malformed request line"},
			{"map refusal", logWith(pollsOf(400, 4), withReads(withMapReads(600, "elapsed_ms", "400"), mapKey, 1, "status", "401")), "1 refusal"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, v := control(t, tc.log, nil, &sum)
				wantControl(t, r, v, false, tc.want)
			})
		}
		broken39, lines39 := uniform39Summary(t)
		r, v := control(t, logWith(pollsOf(400, 4), withReads(lines39, mapKey, 600, "elapsed_ms", "400")), nil, &broken39)
		wantControl(t, r, v, false, "scheduled 39")
		r, v = control(t, pollsOf(400, 4)+page[0].text+` caller="unterminated`+"\n", nil, nil)
		wantControl(t, r, v, false, "malformed request line")
		r, v = control(t, logWith(pollsOf(400, 4), withMapReads(600, "elapsed_ms", "400")), nil, nil)
		wantControl(t, r, v, false, "no --scenario names the scenario-summary.json")
		r, v = control(t, logWith(pollsOf(400, 4), withReads(balancedMapLines(t, "client-01"), mapKey, 600, "elapsed_ms", "400")), nil, &sum)
		wantControl(t, r, v, false, "opening k=0 has 1 successful question-map request line, want 2",
			"opening k=1 has 3 successful question-map request lines, want 2")
	})

	t.Run("a scenario step passes as the control only where both question-map rows fail p95", func(t *testing.T) {
		r, v := control(t, logWith(pollsOf(412, 4), slowMapReads), nil, &sum)
		wantControl(t, r, v, true, questionMapRoute+" fails p95 (p95 412 ms > 300 ms)", scenarioMap+" fails p95 (p95 412 ms > 300 ms)")
		r, v = control(t, logWith(pollsOf(400, 4), withMapReads(600, "elapsed_ms", "400")), nil, &sum)
		wantControl(t, r, v, true, "p95 400 ms > 300 ms")
		r.wantCells(t, answersRoute, map[string]string{"verdict": "pass"})
		r, v = control(t, logWith(pollsOf(1200, 4), withMapReads(600, "elapsed_ms", "1200")), nil, &sum)
		wantControl(t, r, v, true, "p95 1200 ms > 300 ms")
		r, v = control(t, logWith(pollsOf(400, 400), withMapReads(600, "elapsed_ms", "400")), nil, &sum)
		wantControl(t, r, v, false, answersRoute+" does not pass")
		if !strings.Contains(r.out, "\nas a step: FAIL: ") {
			t.Errorf("the step's own verdict is not given as evidence:\n%s", r.out)
		}

		r, v = control(t, logWith(pollsOf(9, 4), slowMapReads), nil, &sum)
		wantControl(t, r, v, false, questionMapRoute+" does not fail p95 (its verdict: pass)")
		r, v = control(t, logWith(pollsOf(412, 4), page), nil, &sum)
		wantControl(t, r, v, false, scenarioMap+" does not fail p95 (its verdict: pass)")
		r, v = control(t, logOf(page), nil, &sum)
		wantControl(t, r, v, false, questionMapRoute+" does not fail p95", scenarioMap+" does not fail p95")

		aside := sum
		aside.SetAside = &pageScenarioSetAside{Why: "the page scenario did not keep its schedule: 1 of its 30 client openings missed their time"}
		r, v = control(t, logWith(pollsOf(412, 4), slowMapReads), nil, &aside)
		wantControl(t, r, v, false, "the step is set aside, so it is no control", aside.SetAside.Why)
	})

	t.Run("a polls step passes as the control only where its question map fails p95 and its answers poll passes", func(t *testing.T) {
		r, v := control(t, pollsOf(412, 4), nil, nil)
		wantControl(t, r, v, true, questionMapRoute+" fails p95 (p95 412 ms > 300 ms) and "+answersRoute+" passes")
		r, v = control(t, pollsOf(9, 4), nil, nil)
		wantControl(t, r, v, false, questionMapRoute+" does not fail p95 (its verdict: pass)")
		r, v = control(t, pollsOf(412, 412), nil, nil)
		wantControl(t, r, v, false, answersRoute+" does not pass (its verdict: FAIL: p95 412 ms > 300 ms)")
		r, v = control(t, pollsOf(412, 4), &setAsideSummary{Why: "the request generator broke its schedule"}, nil)
		wantControl(t, r, v, false, "the step is set aside, so it is no control: the request generator broke its schedule")
		shortMix := maps.Clone(mix)
		shortMix[qmapBlocksLine] = routeSummary{Count: polls, Scheduled: polls, Status: map[string]int{"200": 474, "0": 26}}
		r = serverLatencyOver(t, pollsOf(412, 4), "--from", from, "--routes", routesFile(t, both...),
			"--scheduled", summaryFile(t, shortMix, nil), "--control")
		var shortVerdicts []string
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "verdict: ") {
				shortVerdicts = append(shortVerdicts, line)
			}
		}
		wantControl(t, r, shortVerdicts, false, "474 client-answered of 500 scheduled")
	})

	t.Run("signin-check's header control passes only on a caller signins.json does not list", func(t *testing.T) {
		fx := readSignInCheckFixtures(t)
		headerControl := func(t *testing.T, dir, scenario string, people map[string]*time.Time) (string, error) {
			t.Helper()
			var out strings.Builder
			err := signInCheck([]string{"--header-control", "--step", dir, "--scenario", scenario}, &out, io.Discard, standInPeopleRows(people))
			return out.String(), err
		}
		header := signInCheckStep(t, headerRequestLines(fx.windowStart), nil, fx.windowStart)
		out, err := headerControl(t, header, fx.scenarioAt, nil)
		if err != nil || !strings.Contains(out, "\nFAIL: unsigned callers: ") ||
			!strings.Contains(out, "\nverdict: control passes: ") || !strings.Contains(out, "caller_kind=user caller=caller-a@example.test") {
			t.Errorf("the header fixture is no control pass naming its caller (%v):\n%s", err, out)
		}

		var kept []string
		for _, line := range strings.Split(fx.log, "\n") {
			if !strings.Contains(line, " user_agent=dispatch-map-scenario/") {
				kept = append(kept, line)
			}
		}
		out, err = headerControl(t, signInCheckStep(t, strings.Join(kept, "\n"), fx.signins, fx.windowStart), fx.scenarioAt, fx.people)
		if err == nil || !strings.Contains(out, "\nFAIL: scenario clients: ") || strings.Contains(out, "FAIL: unsigned callers: ") ||
			!strings.Contains(out, "\nverdict: no control pass: ") {
			t.Errorf("a cookie step whose clients condition alone fails passes as the header control (%v):\n%s", err, out)
		}
		out, err = headerControl(t, signInCheckStep(t, fx.log, fx.signins, fx.windowStart), fx.scenarioAt, fx.people)
		if err == nil || !strings.Contains(out, "\nverdict: no control pass: ") {
			t.Errorf("the captured cookie step passes as the header control (%v):\n%s", err, out)
		}
		agentMap := setFields(cookieLogLine(t, fx.log, holding(`msg="dispatch: request" `, " caller=person-3@loadtest.test ")),
			"caller_kind", "shared-token", "caller", `""`, "user_agent", "Go-http-client/1.1")
		out, err = headerControl(t, signInCheckStep(t, fx.log+agentMap+"\n", fx.signins, fx.windowStart), fx.scenarioAt, fx.people)
		if err == nil || !strings.Contains(out, "\nFAIL: question-map identity: ") || strings.Contains(out, "FAIL: unsigned callers: ") ||
			!strings.Contains(out, "\nverdict: no control pass: ") {
			t.Errorf("an agent-token map poll passed as the header control (%v):\n%s", err, out)
		}

		out, err = headerControl(t, header, filepath.Join(t.TempDir(), "scenario-summary.json"), nil)
		if err == nil || strings.Contains(out, "control passes") {
			t.Errorf("a missing scenario summary passes as the header control (%v):\n%s", err, out)
		}
		out, err = headerControl(t, filepath.Join(t.TempDir(), "head-polls"), fx.scenarioAt, nil)
		if err == nil || strings.Contains(out, "control passes") {
			t.Errorf("a missing step passes as the header control (%v):\n%s", err, out)
		}
	})
}
