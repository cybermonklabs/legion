package main

import (
	"encoding/json"
	"io"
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
	// The mix lines of routes-polls.txt, as summary.json keys them (routeSummary).
	qmapBlocksLine   = "browser GET /api/v1/references/questions?kind=artifact&id={qmap_doc_blocks}"
	answersEmptyLine = "host GET /api/v1/agents/{answers_session_empty}/answers?max_chars=8000"
	answersFullLine  = "host GET /api/v1/agents/{answers_session_full}/answers?max_chars=8000"
)

// latencyResult is one server-latency run: its report, the report's table by route and column, and
// the error it answered.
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

// reportRows reads the report's table: the line that starts with "| route |" and the rows under it.
func reportRows(out string) map[string]map[string]string {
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
		if cells[0] == "route" {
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

// serverLatencyOver runs server-latency over log with args, --log naming a file that holds it.
func serverLatencyOver(t *testing.T, log string, args ...string) latencyResult {
	t.Helper()
	path := writeTemp(t, "dispatch.log", log)
	var out strings.Builder
	err := serverLatency(append([]string{"--log", path}, args...), &out, io.Discard)
	return latencyResult{out: out.String(), rows: reportRows(out.String()), err: err}
}

// serverLatencyTo runs server-latency with args and --out, and reads the report it wrote there.
func serverLatencyTo(t *testing.T, out string, args ...string) latencyResult {
	t.Helper()
	err := serverLatency(slices.Concat(args, []string{"--out", out}), io.Discard, io.Discard)
	b, readErr := os.ReadFile(out)
	if readErr != nil {
		t.Fatalf("server-latency wrote no report (%v): %v", err, readErr)
	}
	return latencyResult{out: string(b), rows: reportRows(string(b)), err: err}
}

func writeLatencyInput(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
	return writeTemp(t, "routes.txt", "# the routes the run must cover\n"+strings.Join(routes, "\n")+"\n")
}

// summaryFile writes a step's summary.json holding these mix lines and set_aside.
func summaryFile(t *testing.T, lines map[string]routeSummary, aside *setAsideSummary) string {
	t.Helper()
	var sum struct {
		Requests struct {
			Routes map[string]routeSummary `json:"routes"`
		} `json:"requests"`
		SetAside *setAsideSummary `json:"set_aside"`
	}
	sum.Requests.Routes, sum.SetAside = lines, aside
	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	return writeTemp(t, "summary.json", string(b))
}

// sentAll is a mix line whose n scheduled arrivals were all sent and answered status.
func sentAll(n, status int) routeSummary {
	return routeSummary{Count: n, Scheduled: n, Status: map[string]int{strconv.Itoa(status): n}}
}

// fixtureRequestLine is the first request line of a fixture whose route is route.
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

// withFields is line with each named field's value replaced: pairs of name and value.
func withFields(line string, pairs ...string) string {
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

// latencyWindowStart is the synthetic windows' start: the polls capture step's.
var latencyWindowStart = time.Date(2026, 12, 3, 22, 4, 30, 0, time.UTC)

// logLines appends n copies of base to b, a millisecond apart from at (which it moves on), each
// with status and elapsed_ms set.
func logLines(b *strings.Builder, at *time.Time, base string, n, status int, elapsedMs int64) {
	for range n {
		b.WriteString(withFields(base, "time", at.Format(time.RFC3339Nano), "status", strconv.Itoa(status),
			"elapsed_ms", strconv.FormatInt(elapsedMs, 10)))
		b.WriteByte('\n')
		*at = at.Add(time.Millisecond)
	}
}

// pollsLog is a window of fast question-map and answers lines of the stack fixture's shape: for
// each route, the count of answers of each status.
func pollsLog(t *testing.T, qmap, answers map[int]int) string {
	t.Helper()
	qmapBase := fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/references/questions")
	answersBase := fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/agents/{session_id}/answers")
	var b strings.Builder
	at := latencyWindowStart
	for _, status := range []int{200, 304, 401, 499, 503} {
		logLines(&b, &at, qmapBase, qmap[status], status, 9)
		logLines(&b, &at, answersBase, answers[status], status, 4)
	}
	return b.String()
}

// TestTheServerLatencyReducerReadsCapturedRequestLines holds loadgen server-latency to Dispatch's
// request lines as two logs wrote them, production's and a stack's
// (testdata/request-lines-production.txt and request-lines-stack.txt, each with its capture
// command), to production's lines of the read-limits routes
// (testdata/request-lines-production-reads.txt), and to the generator's schedule a step's
// summary.json holds (testdata/summary-polls.json, captured from the polls capture step).
func TestTheServerLatencyReducerReadsCapturedRequestLines(t *testing.T) {
	from := latencyWindowStart.Format(time.RFC3339Nano)
	both := []string{questionMapRoute, answersRoute}

	t.Run("production's lines", func(t *testing.T) {
		r := serverLatencyOver(t, readTestdata(t, "request-lines-production.txt"),
			"--from", "2026-12-03T19:00:00Z", "--routes", routesFile(t, both...))
		r.wantPass(t)
		r.wantCells(t, answersRoute, map[string]string{"count": "10", "p50 ms": "3", "p95 ms": "5", "p99 ms": "5",
			"max ms": "5", "≥ 1 s": "0", "5xx": "0", "503": "0", "mean db_ms": "2.8", "verdict": "pass"})
		r.wantCells(t, questionMapRoute, map[string]string{"count": "5", "p50 ms": "8", "p95 ms": "11", "p99 ms": "11",
			"max ms": "11", "mean db_ms": "8.2", "verdict": "pass"})
		if !strings.Contains(r.out, "3 lines that are no request line") {
			t.Errorf("the fixture's three comment lines are not skipped as no request:\n%s", r.out)
		}
	})

	t.Run("a stack's lines, and the lines that are no request", func(t *testing.T) {
		r := serverLatencyOver(t, readTestdata(t, "request-lines-stack.txt"),
			"--from", "2026-12-03T17:00:00Z", "--routes", routesFile(t, both...))
		r.wantPass(t)
		// The caller-share line carries caller_kind, caller and db_ms=276981, and no request.
		r.wantCells(t, questionMapRoute, map[string]string{"count": "10", "p50 ms": "59", "p95 ms": "82", "p99 ms": "82",
			"max ms": "82", "mean db_ms": "41.9"})
		r.wantCells(t, answersRoute, map[string]string{"count": "6", "p50 ms": "3", "p95 ms": "4", "mean db_ms": "2.8"})
		if len(r.rows) != 2 || !strings.Contains(r.out, "11 lines that are no request line") {
			t.Errorf("want the two polls' rows alone and 11 lines that are no request skipped:\n%s", r.out)
		}
	})

	t.Run("a line outside the window", func(t *testing.T) {
		r := serverLatencyOver(t, readTestdata(t, "request-lines-production.txt"),
			"--from", "2026-12-03T19:33:00Z", "--to", "2026-12-03T19:33:55.5Z")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "3", "max ms": "11"})
		if _, ok := r.rows[answersRoute]; ok || !strings.Contains(r.out, "3 in the window, 12 outside it") {
			t.Errorf("the answers lines before --from and the question-map lines after --to are read:\n%s", r.out)
		}
	})

	t.Run("a 200, a 304, a 401, a 499 and a 503", func(t *testing.T) {
		r := serverLatencyOver(t, pollsLog(t, map[int]int{200: 1, 304: 1, 401: 1, 499: 1, 503: 1}, nil), "--from", from)
		r.wantCells(t, questionMapRoute, map[string]string{"count": "5", "5xx": "1", "503": "1"})
		r.wantVerdict(t, questionMapRoute, "FAIL", "1 of 5 answers are 5xx")
	})

	t.Run("elapsed_ms of 300 and of 1,000 pass, one more fails", func(t *testing.T) {
		base := fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/references/questions")
		over := func(p95, p99 int64) latencyResult {
			var b strings.Builder
			at := latencyWindowStart
			logLines(&b, &at, base, 94, 200, 5)
			logLines(&b, &at, base, 4, 200, p95)
			logLines(&b, &at, base, 2, 200, p99)
			return serverLatencyOver(t, b.String(), "--from", from, "--routes", routesFile(t, questionMapRoute))
		}
		at := over(300, 1000)
		at.wantPass(t)
		at.wantCells(t, questionMapRoute, map[string]string{"count": "100", "p95 ms": "300", "p99 ms": "1,000", "≥ 1 s": "2"})
		p95 := over(301, 1000)
		p95.wantFail(t)
		p95.wantVerdict(t, questionMapRoute, "FAIL", "p95 301 ms > 300 ms")
		if v := p95.cell(t, questionMapRoute, "verdict"); strings.Contains(v, "p99") {
			t.Errorf("a p99 of 1,000 ms fails: %s", v)
		}
		p99 := over(300, 1001)
		p99.wantFail(t)
		p99.wantVerdict(t, questionMapRoute, "FAIL", "p99 1001 ms > 1,000 ms")
		if v := p99.cell(t, questionMapRoute, "verdict"); strings.Contains(v, "p95") {
			t.Errorf("a p95 of 300 ms fails: %s", v)
		}
	})

	t.Run("1,000 × 5xx equal to the count passes, one 5xx more fails", func(t *testing.T) {
		at := serverLatencyOver(t, pollsLog(t, map[int]int{200: 999, 503: 1}, nil), "--from", from)
		at.wantPass(t)
		at.wantCells(t, questionMapRoute, map[string]string{"count": "1,000", "5xx": "1", "503": "1", "verdict": "pass"})
		over := serverLatencyOver(t, pollsLog(t, map[int]int{200: 998, 503: 2}, nil), "--from", from)
		over.wantFail(t)
		over.wantVerdict(t, questionMapRoute, "FAIL", "2 of 1,000 answers are 5xx")
	})

	t.Run("a malformed request line is counted and named", func(t *testing.T) {
		log := readTestdata(t, "request-lines-stack.txt")
		line := fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/references/questions")
		cut, _, _ := strings.Cut(line, " elapsed_ms=")
		log += cut + "\n" + strings.Replace(line, `caller=caller-a@example.test`, `caller="caller-a@example.test`, 1) + "\n"
		r := serverLatencyOver(t, log, "--from", "2026-12-03T17:00:00Z", "--routes", routesFile(t, both...))
		r.wantFail(t, "2 malformed", "malformed request line 28: no elapsed_ms, no db_ms",
			"malformed request line 29: field caller has an unterminated quoted value")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "10", "verdict": "pass"})
	})

	t.Run("a listed route with no line fails", func(t *testing.T) {
		r := serverLatencyOver(t, readTestdata(t, "request-lines-production.txt"),
			"--from", "2026-12-03T19:00:00Z", "--routes", routesFile(t, questionMapRoute, answersRoute, "GET /api/v1/references"))
		r.wantFail(t, "GET /api/v1/references: no request line in the window")
		r.wantVerdict(t, "GET /api/v1/references", "FAIL", "no request line")
		r.wantVerdict(t, questionMapRoute, "pass")
	})

	scheduled := func(t *testing.T, log string, routes []string, lines map[string]routeSummary) latencyResult {
		t.Helper()
		return serverLatencyOver(t, log, "--from", from, "--routes", routesFile(t, routes...),
			"--scheduled", summaryFile(t, lines, nil))
	}
	hundredEach := map[string]routeSummary{qmapBlocksLine: sentAll(100, 200), answersEmptyLine: sentAll(100, 200)}

	t.Run("the answers requests refused fast fail their route, and the question map passes", func(t *testing.T) {
		lines := map[string]routeSummary{qmapBlocksLine: sentAll(100, 200), answersEmptyLine: sentAll(100, 401)}
		r := scheduled(t, pollsLog(t, map[int]int{200: 100}, map[int]int{401: 100}), both, lines)
		r.wantFail(t)
		r.wantCells(t, answersRoute, map[string]string{"count": "100", "p95 ms": "4", "scheduled": "100", "200s": "0"})
		r.wantVerdict(t, answersRoute, "FAIL", "0 answered 200 of 100 scheduled")
		r.wantVerdict(t, questionMapRoute, "pass")
	})

	t.Run("question-map reads answered 304 fail on the unexpected 304s", func(t *testing.T) {
		r := scheduled(t, pollsLog(t, map[int]int{304: 100}, map[int]int{200: 100}), both, hundredEach)
		r.wantFail(t)
		r.wantCells(t, questionMapRoute, map[string]string{"p95 ms": "9", "304s": "100"})
		r.wantVerdict(t, questionMapRoute, "FAIL", "100 unexpected 304s")
		r.wantVerdict(t, answersRoute, "pass")
	})

	t.Run("99 fast 200s and one fast 304 of 100 scheduled: the bound holds, the 304 fails", func(t *testing.T) {
		r := scheduled(t, pollsLog(t, map[int]int{200: 99, 304: 1}, map[int]int{200: 100}), both, hundredEach)
		r.wantFail(t)
		r.wantCells(t, questionMapRoute, map[string]string{"200s": "99", "304s": "1"})
		r.wantVerdict(t, questionMapRoute, "FAIL", "1 unexpected 304")
		if v := r.cell(t, questionMapRoute, "verdict"); strings.Contains(v, "scheduled") {
			t.Errorf("99 answers of 100 scheduled fail the 95%% bound: %s", v)
		}
	})

	t.Run("successes at exactly 95% of the schedule pass, one fewer fails", func(t *testing.T) {
		at := scheduled(t, pollsLog(t, map[int]int{200: 95, 401: 5}, map[int]int{200: 100}), both, hundredEach)
		at.wantPass(t)
		below := scheduled(t, pollsLog(t, map[int]int{200: 94, 401: 6}, map[int]int{200: 100}), both, hundredEach)
		below.wantFail(t)
		below.wantVerdict(t, questionMapRoute, "FAIL", "94 answered 200 of 100 scheduled")
	})

	t.Run("a sent request with no line fails", func(t *testing.T) {
		r := scheduled(t, pollsLog(t, map[int]int{200: 98}, map[int]int{200: 100}), both, hundredEach)
		r.wantFail(t)
		r.wantCells(t, questionMapRoute, map[string]string{"sent": "100", "count": "98"})
		r.wantVerdict(t, questionMapRoute, "FAIL", "2 sent requests have no request line")
	})

	t.Run("a listed route with lines in the log and nothing scheduled fails", func(t *testing.T) {
		// The stack fixture's answers lines, with only the question map's mix line in the schedule.
		unlisted := serverLatencyOver(t, readTestdata(t, "request-lines-stack.txt"), "--from", "2026-12-03T17:00:00Z",
			"--routes", routesFile(t, both...), "--scheduled", summaryFile(t, map[string]routeSummary{qmapBlocksLine: sentAll(10, 200)}, nil))
		unlisted.wantFail(t, answersRoute+": nothing was scheduled for it (no mix line is credited to it)")
		unlisted.wantCells(t, answersRoute, map[string]string{"count": "6", "scheduled": "0", "sent": "0", "200s": "6"})
		unlisted.wantVerdict(t, answersRoute, "FAIL", "nothing was scheduled for it")
		unlisted.wantVerdict(t, questionMapRoute, "pass")

		// Both answers mix lines credited to the route, neither of them with an arrival scheduled.
		lines := map[string]routeSummary{qmapBlocksLine: sentAll(100, 200), answersEmptyLine: {}, answersFullLine: {}}
		zero := scheduled(t, pollsLog(t, map[int]int{200: 100}, map[int]int{200: 100}), both, lines)
		zero.wantFail(t, answersRoute+": nothing was scheduled for it (the 2 mix lines credited to it scheduled no arrival)")
		zero.wantCells(t, answersRoute, map[string]string{"count": "100", "scheduled": "0", "200s": "100"})
		zero.wantVerdict(t, answersRoute, "FAIL", "nothing was scheduled for it")
		zero.wantVerdict(t, questionMapRoute, "pass")
	})

	// summary-polls.json, the polls capture step's schedule: its routes and its set_aside.
	var polls struct {
		Requests struct {
			Routes map[string]routeSummary `json:"routes"`
		} `json:"requests"`
		SetAside *setAsideSummary `json:"set_aside"`
	}
	if err := json.Unmarshal([]byte(readTestdata(t, "summary-polls.json")), &polls); err != nil {
		t.Fatal(err)
	}
	pollsSum := func(prefix string) (n int) {
		for name, line := range polls.Requests.Routes {
			if strings.HasPrefix(name, prefix) {
				n += line.Scheduled
			}
		}
		return n
	}
	qmapScheduled := pollsSum("browser GET /api/v1/references/questions?")
	empty, full := polls.Requests.Routes[answersEmptyLine].Scheduled, polls.Requests.Routes[answersFullLine].Scheduled
	if empty == 0 || full == 0 || empty == full || polls.SetAside != nil || qmapScheduled == 0 {
		t.Fatalf("summary-polls.json: answers lines scheduled %d and %d, question map %d, set_aside %+v; want two unequal answers lines, a question map and no set_aside",
			empty, full, qmapScheduled, polls.SetAside)
	}
	sum := empty + full
	ninetyFive := func(n int) int { return (95*n + 99) / 100 }
	overPolls := func(t *testing.T, summary string, answers200 int) latencyResult {
		t.Helper()
		log := pollsLog(t, map[int]int{200: qmapScheduled}, map[int]int{200: answers200, 401: sum - answers200})
		return serverLatencyOver(t, log, "--from", from, "--routes", routesFile(t, both...), "--scheduled", summary)
	}

	t.Run("a step set aside gives no verdict", func(t *testing.T) {
		_, aside := judgePacing(arrivalsFile{Window: []arrivalSecond{{Second: 35, RequestsScheduled: 60, RequestsSent: 924}}}, paceTargets{requests: true})
		if aside == nil {
			t.Fatal("judgePacing sets no burst aside")
		}
		r := overPolls(t, summaryFile(t, polls.Requests.Routes, aside), sum)
		r.wantFail(t, aside.Why)
		for _, route := range both {
			r.wantVerdict(t, route, "no verdict: the step is set aside", aside.Why)
		}
		if strings.Contains(r.out, "| pass |") || strings.Contains(r.out, "verdict: pass") {
			t.Errorf("a route of a set-aside step takes a verdict:\n%s", r.out)
		}
	})

	t.Run("the answers poll's two window lines sum into its schedule", func(t *testing.T) {
		summary := writeTemp(t, "summary.json", readTestdata(t, "summary-polls.json"))
		at := overPolls(t, summary, ninetyFive(sum))
		at.wantPass(t)
		at.wantCells(t, answersRoute, map[string]string{"scheduled": num(float64(sum), 0), "200s": num(float64(ninetyFive(sum)), 0)})
		at.wantCells(t, questionMapRoute, map[string]string{"scheduled": num(float64(qmapScheduled), 0)})
		below := overPolls(t, summary, ninetyFive(sum)-1)
		below.wantFail(t)
		below.wantVerdict(t, answersRoute, "FAIL", "of "+num(float64(sum), 0)+" scheduled")
		for _, alone := range []int{empty, full} {
			r := overPolls(t, summary, ninetyFive(alone))
			r.wantFail(t)
			r.wantVerdict(t, answersRoute, "FAIL", num(float64(ninetyFive(alone)), 0)+" answered 200 of "+num(float64(sum), 0)+" scheduled")
		}
	})

	t.Run("a mix line that matches no listed route fails the command", func(t *testing.T) {
		const stray = "browser GET /api/v1/references?kind=artifact&id={qmap_doc_plain}"
		lines := map[string]routeSummary{qmapBlocksLine: sentAll(100, 200), answersEmptyLine: sentAll(100, 200), stray: sentAll(10, 200)}
		r := scheduled(t, pollsLog(t, map[int]int{200: 100}, map[int]int{200: 100}), both, lines)
		r.wantFail(t, "mix line "+stray+" matches no listed route")
		r.wantVerdict(t, questionMapRoute, "pass")
	})

	t.Run("a mix line that matches two listed routes fails the command and credits neither", func(t *testing.T) {
		const twin = "GET /api/v1/agents/{id}/answers"
		r := scheduled(t, pollsLog(t, map[int]int{200: 100}, map[int]int{200: 100}), []string{questionMapRoute, answersRoute, twin}, hundredEach)
		r.wantFail(t, "mix line "+answersEmptyLine+" matches 2 listed routes ("+answersRoute+", "+twin+"); it is credited to neither")
		r.wantCells(t, answersRoute, map[string]string{"scheduled": "0"})
		r.wantCells(t, twin, map[string]string{"scheduled": "0"})
		r.wantVerdict(t, questionMapRoute, "pass")
	})

	reads := readTestdata(t, "request-lines-production-reads.txt")
	firstRead, _, _ := strings.Cut(reads, "\n")

	t.Run("production's read lines reduce to their routes", func(t *testing.T) {
		lg, err := readLatencyLog(strings.NewReader(reads), time.Time{}, time.Time{}, nil)
		if err != nil || len(lg.malformed) != 0 {
			t.Fatalf("read the fixture: %v, malformed lines %v", err, lg.malformed)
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
		if len(lg.routes) != len(want) {
			t.Errorf("got %d routes, want %d", len(lg.routes), len(want))
		}
		for key, rl := range lg.routes {
			s := rl.stats()
			if got := [9]int{s.Count, s.P50, s.P95, s.P99, s.Max, s.Slow, s.ServerErrors, s.Unavailable, s.ClientErrors}; got != want[key.String()] {
				t.Errorf("%s: got %v, want %v", key, got, want[key.String()])
			}
		}
	})

	t.Run("production's read lines are judged by the time window's rules", func(t *testing.T) {
		r := serverLatencyOver(t, reads, "--from", "2026-12-01T00:00:00Z")
		r.wantFail(t)
		r.wantVerdict(t, "GET /api/v1/asks/{id}", "pass")
		r.wantVerdict(t, "GET /api/v1/comments/{id}", "pass")
		r.wantVerdict(t, "GET /api/v1/references", "FAIL", "p95 1152 ms > 300 ms", "p99 1152 ms > 1,000 ms")
		r.wantVerdict(t, "GET /api/v1/search", "FAIL", "p95 16878 ms", "p99 16878 ms", "3 of 4 answers are 5xx, over")
		r.wantVerdict(t, "GET unmatched", "pass")
	})

	t.Run("without --window a 429 is no error and the table has no 429 column", func(t *testing.T) {
		var b strings.Builder
		at := latencyWindowStart
		logLines(&b, &at, fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/references/questions"), 1, 429, 5)
		r := serverLatencyOver(t, b.String(), "--from", from)
		r.wantPass(t)
		r.wantCells(t, questionMapRoute, map[string]string{"count": "1", "5xx": "0"})
		if _, ok := r.rows[questionMapRoute]["429"]; ok {
			t.Errorf("a report without --window has a 429 column:\n%s", r.out)
		}
	})

	for _, tc := range []struct{ name, line, why string }{
		{"a read line cut in the middle of a field is malformed", strings.Replace(firstRead, `user_agent="loadgen/1"`, `user_agent="loadgen/1`, 1),
			"malformed request line 1: field user_agent has an unterminated quoted value"},
		{"a read line with no route is malformed", strings.Replace(firstRead, " route=/api/v1/asks/{id}", "", 1),
			"malformed request line 1: no route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverLatencyOver(t, tc.line+"\n", "--from", "2026-12-01T00:00:00Z").wantFail(t, tc.why)
		})
	}

	t.Run("a listed route with no line of the window fails", func(t *testing.T) {
		dir := t.TempDir()
		log := writeLatencyInput(t, filepath.Join(dir, "dispatch.log"), strings.Replace(firstRead, `"loadgen/1"`, `"loadgen/1 s1 41"`, 1)+"\n")
		window := writeLatencyInput(t, filepath.Join(dir, "window-requests.txt"), "41 shared GET /api/v1/asks/{ask_id}\n")
		r := serverLatencyTo(t, filepath.Join(dir, "latency.md"), "--log", log, "--window", window,
			"--routes", routesFile(t, "GET /api/v1/asks/open"))
		r.wantFail(t, "GET /api/v1/asks/open: no request line in the window")
		r.wantCells(t, "GET /api/v1/asks/open", map[string]string{"count": "0"})
		r.wantVerdict(t, "GET /api/v1/asks/{id}", "not listed")
	})

	t.Run("with --window a 429 counts against the error limit and an unmatched route is not judged", func(t *testing.T) {
		v := newVerdictWitness(t)
		v.request(askMixName, askPattern, 429, 1, false, true)
		v.request("plain GET /api/v1/unrouted", "GET "+unmatchedRoute, 404, 1, false, true)
		writeLatencyInput(t, v.window, v.windowText.String())
		writeLatencyInput(t, v.log, v.logText.String())
		r := serverLatencyTo(t, v.latency, "--log", v.log, "--window", v.window)
		r.wantFail(t)
		r.wantCells(t, askPattern, map[string]string{"429": "1", "5xx": "0"})
		r.wantVerdict(t, askPattern, "FAIL", "1 of 1 answers are 5xx or 429")
		r.wantVerdict(t, "GET "+unmatchedRoute, "not judged")
	})

	t.Run("the subscriber routes reported are not judged", func(t *testing.T) {
		v := newVerdictWitness(t)
		v.request("browser GET /api/v1/issues/{key}/subscribers", v1SubscriberPattern, 503, 1001, false, true)
		writeLatencyInput(t, v.window, v.windowText.String())
		writeLatencyInput(t, v.log, v.logText.String())
		r := serverLatencyTo(t, v.latency, "--log", v.log, "--window", v.window,
			"--routes", routesFile(t, v2SubscriberPattern), "--subscribers", "reported")
		r.wantPass(t)
		r.wantVerdict(t, v1SubscriberPattern, "report-only")
		r.wantVerdict(t, v2SubscriberPattern, "report-only")
	})
}

// TestTheReducerMatchesTheWindowsRequestsOneForOne holds --window to a stack's request lines of
// one step's window (testdata/request-lines-window.txt, whose last line is another step's) and that
// window's requests (testdata/window-requests.txt): each request is read once, by the sequence
// number of its user agent, a request with no line takes the verdict away and is named in the
// data block, and a second line of one request stops the reduction.
func TestTheReducerMatchesTheWindowsRequestsOneForOne(t *testing.T) {
	log := readTestdata(t, "request-lines-window.txt")
	dir := t.TempDir()
	logPath, out := filepath.Join(dir, "dispatch.log"), filepath.Join(dir, "latency.md")
	args := []string{"--log", logPath, "--window", filepath.Join("testdata", "window-requests.txt")}
	run := func(text string) (latencyResult, latencyReport) {
		t.Helper()
		writeLatencyInput(t, logPath, text)
		r := serverLatencyTo(t, out, args...)
		report, err := readLatencyReport(out)
		if err != nil {
			t.Fatal(err)
		}
		return r, report
	}
	r, report := run(log)
	r.wantPass(t)
	routes := []string{"GET /api/v1/asks/open", "GET /api/v1/asks/{id}", "GET /api/v1/references", "GET /api/v2/asks"}
	if report.Step != "s1" || len(report.Routes) != len(routes) {
		t.Fatalf("report: %+v", report)
	}
	lines := strings.Split(log, "\n")
	for i, path := range routes {
		if s := report.Routes[path]; s.Count != 1 {
			t.Errorf("%s: %d requests, want one", path, s.Count)
		}
		without := strings.Join(append(lines[:i:i], lines[i+1:]...), "\n")
		short, shortReport := run(without)
		short.wantFail(t, "verdict: none: request")
		found := false
		for _, route := range shortReport.Window {
			found = found || route.Missing == uint64(41+i)
		}
		if !found {
			t.Errorf("report does not name missing request %d: %+v", 41+i, shortReport)
		}
	}
	first, _, _ := strings.Cut(log, "\n")
	writeLatencyInput(t, logPath, log+first+"\n")
	if err := serverLatency(slices.Concat(args, []string{"--out", out}), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "duplicate request 41") {
		t.Fatalf("a second line of request 41: %v, want a refusal naming it", err)
	}
}

// TestTheServerLatencyReducerCountsPoolWaits holds the report's one line of the run's waits for a
// pooled connection (db_wait_ms) to the request lines it reduces: a wait of 100 ms counts and one of
// 99 does not, across routes, beside the longest wait; and a line with no db_wait_ms leaves no count.
func TestTheServerLatencyReducerCountsPoolWaits(t *testing.T) {
	const end = "2026-12-03T08:00:01.500Z"
	windowed := func(t *testing.T, v *verdictWitness, log string) (latencyResult, latencyReport) {
		t.Helper()
		writeLatencyInput(t, v.window, v.windowText.String())
		writeLatencyInput(t, v.log, log)
		r := serverLatencyTo(t, v.latency, "--log", v.log, "--window", v.window)
		report, err := readLatencyReport(v.latency)
		if err != nil {
			t.Fatal(err)
		}
		return r, report
	}

	t.Run("with --window, waits of 100 ms or more across routes and the longest", func(t *testing.T) {
		v := newVerdictWitness(t)
		for _, w := range []struct {
			name, pattern string
			waitMs        int
		}{
			{askMixName, askPattern, 0},
			{askMixName, askPattern, 99},
			{"plain GET /api/v1/asks/open", "GET /api/v1/asks/open", 100},
			{"plain GET /api/v1/asks/open", "GET /api/v1/asks/open", 7001},
		} {
			v.request(w.name, w.pattern, 200, 0, false, false)
			v.logRequestAt(end, v.n, w.pattern, 200, w.waitMs+5, w.waitMs)
		}
		r, report := windowed(t, v, v.logText.String())
		if want := (poolWaits{Waited: 2, LongestMs: 7001}); report.PoolWaits != want {
			t.Errorf("data block pool waits %+v, want %+v", report.PoolWaits, want)
		}
		if !strings.Contains(r.out, "\nPool waits: 2 requests waited 100 ms or more for a pool connection; the longest waited 7,001 ms.\n") {
			t.Errorf("the report does not give 2 waits of 100 ms or more and the longest of 7,001 ms:\n%s", r.out)
		}
	})

	t.Run("with --window, a line with no db_wait_ms is named and leaves no count", func(t *testing.T) {
		v := newVerdictWitness(t)
		for _, waitMs := range []int{150, 0} {
			v.request(askMixName, askPattern, 200, 0, false, false)
			v.logRequestAt(end, v.n, askPattern, 200, 10, waitMs)
		}
		r, report := windowed(t, v, strings.Replace(v.logText.String(), " db_wait_ms=150", "", 1))
		r.wantPass(t)
		r.wantCells(t, askPattern, map[string]string{"count": "2"})
		if want := (poolWaits{NoDBWait: 1}); report.PoolWaits != want {
			t.Errorf("data block pool waits %+v, want %+v", report.PoolWaits, want)
		}
		if !strings.Contains(r.out, "request line 1 has no db_wait_ms") || strings.Contains(r.out, "waited 100 ms or more") {
			t.Errorf("want request line 1 named for its missing db_wait_ms and no count of waits:\n%s", r.out)
		}
	})

	t.Run("without --window, a line with no db_wait_ms is reduced and leaves no count", func(t *testing.T) {
		base := fixtureRequestLine(t, "request-lines-stack.txt", "/api/v1/references/questions")
		var b strings.Builder
		at := latencyWindowStart
		logLines(&b, &at, base, 2, 200, 5)
		logLines(&b, &at, strings.Replace(base, " db_wait_ms=0", "", 1), 1, 200, 5)
		r := serverLatencyOver(t, b.String(), "--from", latencyWindowStart.Format(time.RFC3339Nano), "--routes", routesFile(t, questionMapRoute))
		r.wantPass(t)
		r.wantCells(t, questionMapRoute, map[string]string{"count": "3"})
		if !strings.Contains(r.out, "1 request line with no db_wait_ms") || strings.Contains(r.out, "waited 100 ms or more") {
			t.Errorf("want the line with no db_wait_ms counted and no count of waits:\n%s", r.out)
		}
	})
}
