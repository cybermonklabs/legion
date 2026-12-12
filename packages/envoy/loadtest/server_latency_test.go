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

// reportRows reads the report's table of routes: the line that starts with "| route |" and the
// rows under it.
func reportRows(out string) map[string]map[string]string { return reportTable(out, "route") }

// reportTable reads the report's table whose first column is first, by its rows' first cells.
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

// serverLatencyOver runs server-latency over log with args, --log naming a file that holds it.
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
// request lines as two logs wrote them, production's and a stack's (testdata/request-lines-*.txt,
// each with its capture command), and to the generator's schedule a step's summary.json holds
// (testdata/summary-polls.json, captured from the polls capture step).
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
}

// pageLogLine is one request line of a scenario step's synthetic log: the client and the opening
// it belongs to, its method and route, and its text.
type pageLogLine struct {
	client string
	k      int
	key    routeKey
	text   string
}

// scenarioPageLines is the page scenario replayed in a step's window as sum records it: for each
// client at each of its openings, the 40 request lines of client-00's first opening in the
// capture-only step (testdata/request-lines-scenario.txt), each moved to that client's User-Agent
// and address and by its opening's offset from the first, its elapsed_ms set to 20 ms. The limits'
// own boundaries are TestTheServerLatencyReducerReadsCapturedRequestLines' rows; the captured
// opening's own times are its cold first load, several routes above 300 ms.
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
				text := withFields(texts[i], "time", r.at.Add(shift).UTC().Format(time.RFC3339Nano), "user_agent", c.UserAgent,
					"caller", c.Login, "elapsed_ms", "20")
				out = append(out, pageLogLine{client: c.ID, k: o.K, key: r.routeKey, text: text})
			}
		}
	}
	return out
}

// TestPageScenarioReducerSeparatesPopulations holds loadgen server-latency --scenario to the
// capture-only scenario step's own records: its scenario-summary.json
// (testdata/signin-check-scenario-summary.json: ten clients at three openings) and the request
// lines of one page load (testdata/request-lines-scenario.txt), the user_agent and route fields as
// the server wrote them, replayed for each client and opening beside the polls' lines of the cookie
// log (testdata/signin-check-cookie.log). A scenario request is reported in its own `scenario`
// row and never in the polls' rows, the bare GET /api/v1/references/questions row that a control
// step is read by among them; of the scenario's rows only
// `scenario GET /api/v1/references/questions` takes a verdict, and it fails at each bound, while a
// slow or refused row of another route is reported with its numbers, not judged, and fails no run;
// the polls' lines cannot stand in for the scenario's; each client and opening is accounted for; a
// scenario request line no route of the file is credited to fails as an attribution failure; and
// fast refusals, an unexpected 304, a sent request with no line, an empty map row and a set-aside
// scenario-summary.json cannot pass. As a control (--control), a scenario step passes only where
// its bare and its scenario question-map rows both fail p95, and a polls step only where its bare
// question-map row fails p95 and its answers poll passes; and signin-check's header control passes
// only where a request line names a caller_kind=user caller signins.json does not list.
func TestPageScenarioReducerSeparatesPopulations(t *testing.T) {
	var sum pageScenarioSummary
	if err := readJSONFile(filepath.Join("testdata", "signin-check-scenario-summary.json"), &sum); err != nil {
		t.Fatal(err)
	}
	from := sum.WindowStart.Format(time.RFC3339Nano)
	page := scenarioPageLines(t, sum)
	routes := map[routeKey]bool{}
	for _, l := range page {
		routes[l.key] = true
	}
	const polls = 500
	// pollsOf is the polls' lines of the cookie log, the question map's elapsed_ms set to qmapMs and
	// the answers poll's to answersMs.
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

	// logWith is pollsLines, then the lines of lines, then extra.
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
	// without is page less the lines drop holds for.
	without := func(drop func(pageLogLine) bool) []pageLogLine { return slices.DeleteFunc(slices.Clone(page), drop) }
	// withReads is lines with the first n of key's scenario reads' fields set: pairs of name and value.
	withReads := func(lines []pageLogLine, key routeKey, n int, pairs ...string) []pageLogLine {
		out := slices.Clone(lines)
		for i := range out {
			if n > 0 && out[i].key == key {
				out[i].text = withFields(out[i].text, pairs...)
				n--
			}
		}
		return out
	}
	// withMapReads is page with the first n scenario map reads' fields set: pairs of name and value.
	withMapReads := func(n int, pairs ...string) []pageLogLine { return withReads(page, mapKey, n, pairs...) }
	// verdictLine is the report's last line, `verdict: ...`, which names each failure of the run.
	verdictLine := func(r latencyResult) string {
		for _, line := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(line, "verdict: ") {
				return line
			}
		}
		return ""
	}
	clientRows := func(r latencyResult) map[string]map[string]string { return reportTable(r.out, "client") }

	t.Run("the scenario's requests are reported in their own rows and the polls' in theirs", func(t *testing.T) {
		r := over(t, logOf(page), sum)
		r.wantPass(t)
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
		r.wantCells(t, scenarioMap, map[string]string{"count": "60", "scheduled": "60", "sent": "60", "answered": "60", "200s": "60",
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
			if row := clients[c.ID]; row["openings"] != "k=0: 40, k=1: 40, k=2: 40" || row["count"] != "120" || row["verdict"] != "pass" {
				t.Errorf("%s's account is %v, want 40 lines in each of its 3 openings and a pass\n%s", c.ID, row, r.out)
			}
		}
		pops := reportTable(r.out, "population")
		if p, s := pops["polls"], pops["page scenario"]; p["count"] != "1,000" || p["scheduled"] != "1,000" ||
			s["count"] != "1,200" || s["scheduled"] != "1,200" || s["sent"] != "1,200" || s["failed"] != "0" || s["attribution failures"] != "0" {
			t.Errorf("the populations are %v and %v, want the polls' 1,000 lines and the scenario's 1,200\n%s", p, s, r.out)
		}
	})

	t.Run("a slow or refused row of another route than the map is reported and fails no run", func(t *testing.T) {
		const eventsRow = "scenario GET /api/v1/issues/{key}/events"
		events := routeKey{method: "GET", route: "/api/v1/issues/{key}/events"}
		lines := withReads(page, events, 90, "elapsed_ms", "2000")
		lines = withReads(lines, events, 10, "status", "503")
		lines = withReads(lines, events, 5, "status", "401")
		r := over(t, logOf(lines), sum)
		r.wantPass(t)
		r.wantCells(t, eventsRow, map[string]string{"count": "90", "p95 ms": "2,000", "p99 ms": "2,000", "≥ 1 s": "90",
			"4xx": "5", "5xx": "5", "scheduled": "90", "sent": "90", "200s": "80", "verdict": "not judged"})
		r.wantCells(t, scenarioMap, map[string]string{"count": "60", "verdict": "pass"})
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})
	})

	t.Run("the scenario's map row fails at each bound", func(t *testing.T) {
		// Of its 60 reads, three above 300 ms leave the 57th by rank at 20 ms; a fourth puts it there.
		r := over(t, logOf(withMapReads(3, "elapsed_ms", "301")), sum)
		r.wantPass(t)
		r = over(t, logOf(withMapReads(4, "elapsed_ms", "301")), sum)
		r.wantFail(t, scenarioMap+": p95 301 ms > 300 ms")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})

		// One read of 1,000 ms, the 60th by rank, passes; one more millisecond fails p99 alone.
		r = over(t, logOf(withMapReads(1, "elapsed_ms", "1000")), sum)
		r.wantPass(t)
		r = over(t, logOf(withMapReads(1, "elapsed_ms", "1001")), sum)
		r.wantFail(t, scenarioMap+": p99 1001 ms > 1,000 ms")
		if v := r.cell(t, scenarioMap, "verdict"); strings.Contains(v, "p95") {
			t.Errorf("one slow read fails p95: %s", v)
		}
	})

	t.Run("the polls' map reads cannot stand in for the scenario's", func(t *testing.T) {
		r := over(t, logOf(without(func(l pageLogLine) bool { return l.key == mapKey })), sum)
		r.wantFail(t, scenarioMap+": no request line in the window")
		r.wantCells(t, scenarioMap, map[string]string{"count": "0", "scheduled": "60", "sent": "60"})
		r.wantCells(t, questionMapRoute, map[string]string{"count": "500", "verdict": "pass"})
		r.wantFail(t, "client-00: 6 sent requests have no request line")

		// The scenario's map reads sent without their User-Agent are the polls' to the reducer,
		// whatever their query was, and the scenario's row has none.
		r = over(t, logOf(withMapReads(60, "user_agent", "Go-http-client/1.1")), sum)
		r.wantFail(t, scenarioMap+": no request line in the window")
		r.wantCells(t, questionMapRoute, map[string]string{"count": "560"})
	})

	t.Run("each client and each opening is accounted for", func(t *testing.T) {
		r := over(t, logOf(without(func(l pageLogLine) bool { return l.client == "client-07" })), sum)
		r.wantFail(t, "client-07: no request line in the window")
		if v := clientRows(r)["client-07"]["verdict"]; !strings.HasPrefix(v, "FAIL") {
			t.Errorf("client-07 with no request line: %s", v)
		}

		r = over(t, logOf(without(func(l pageLogLine) bool { return l.client == "client-03" && l.k == 1 })), sum)
		r.wantFail(t, "client-03: its opening k=1 has no request line between its time and the next opening's; 40 sent requests have no request line")
		if row := clientRows(r)["client-03"]; row["openings"] != "k=0: 40, k=1: 0, k=2: 40" {
			t.Errorf("client-03's openings: %v", row)
		}

		nine := sum
		nine.Clients = sum.Clients[:9]
		r = over(t, logOf(page), nine)
		r.wantFail(t, "client-09: scenario-summary.json lists no client-09; 120 request lines of its User-Agent that no client of scenario-summary.json accounts for")
		r.wantCells(t, scenarioMap, map[string]string{"count": "60", "scheduled": "60"})

		short := sum
		short.Clients = slices.Clone(sum.Clients)
		short.Clients[5].Openings = short.Clients[5].Openings[:2]
		r = over(t, logOf(page), short)
		r.wantFail(t, "client-05: no opening k=2 in scenario-summary.json, which another client records")
	})

	t.Run("fast refusals that the replay counts answered fail", func(t *testing.T) {
		r := over(t, logOf(withMapReads(10, "status", "401", "elapsed_ms", "1")), sum)
		r.wantFail(t)
		r.wantCells(t, scenarioMap, map[string]string{"count": "60", "4xx": "10", "answered": "60"})
		r.wantVerdict(t, scenarioMap, "FAIL", "10 refusals (4xx other than 499, or 5xx) that scenario-summary.json counts answered",
			"50 answered 2xx of 60 scheduled")
		if v := r.cell(t, scenarioMap, "verdict"); strings.Contains(v, "p95") {
			t.Errorf("fast refusals fail the p95 bound rather than as refusals: %s", v)
		}

		r = over(t, logOf(withMapReads(1, "status", "503")), sum)
		r.wantVerdict(t, scenarioMap, "FAIL", "1 refusal (4xx other than 499, or 5xx)", "1 of 60 answers are 5xx")

		// A read its client closed at the window's end is no refusal: the replay counts it failed.
		r = over(t, logOf(withMapReads(1, "status", "499")), sum)
		r.wantVerdict(t, scenarioMap, "FAIL", "59 answered 2xx of 60 scheduled")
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
		r.wantCells(t, put, map[string]string{"count": "0", "scheduled": "30", "verdict": "not judged"})
		r.wantFail(t, "client-00: 3 sent requests have no request line")
		if v := verdictLine(r); strings.Contains(v, put) {
			t.Errorf("the empty row of another route than the map fails the run itself: %s", v)
		}
	})

	t.Run("a scenario request of a route the scenario never sends fails", func(t *testing.T) {
		stray := withFields(fixtureRequestLine(t, "signin-check-cookie.log", "/api/v1/agents/{session_id}/answers"),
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
		r.wantFail(t, "scenario-summary.json records no opening of any client", "client-00: scenario-summary.json lists no client-00")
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

	// control runs server-latency --control over log, with --scenario s where s is not nil, and
	// answers its result and its report's lines that start `verdict: `.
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
	// wantControl requires a control pass where pass is true, and none otherwise, its verdict line
	// naming each of mentions.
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
	slowMapReads := withMapReads(60, "elapsed_ms", "412")

	t.Run("a scenario step passes as the control only where both question-map rows fail p95", func(t *testing.T) {
		r, v := control(t, logWith(pollsOf(412, 4), slowMapReads), nil, &sum)
		wantControl(t, r, v, true, questionMapRoute+" fails p95 (p95 412 ms > 300 ms)", scenarioMap+" fails p95 (p95 412 ms > 300 ms)")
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
	})

	t.Run("signin-check's header control passes only on a caller signins.json does not list", func(t *testing.T) {
		fx := readSignInCheckFixtures(t)
		headerControl := func(t *testing.T, dir, scenario string, people map[string]*time.Time) (string, error) {
			t.Helper()
			var out strings.Builder
			err := signInCheck([]string{"--header-control", "--step", dir, "--scenario", scenario}, &out, io.Discard, standInPeopleRows(people))
			return out.String(), err
		}
		// The stack's header fixture, with no signins.json: the identity header named its people.
		header := signInCheckStep(t, readTestdata(t, "request-lines-stack.txt"), nil, time.Date(2026, 12, 3, 17, 0, 0, 0, time.UTC))
		out, err := headerControl(t, header, fx.scenarioAt, nil)
		if err != nil || !strings.Contains(out, "\nFAIL: unsigned callers: ") ||
			!strings.Contains(out, "\nverdict: control passes: ") || !strings.Contains(out, "caller_kind=user caller=caller-a@example.test") {
			t.Errorf("the header fixture is no control pass naming its caller (%v):\n%s", err, out)
		}

		// The cookie step with its signins.json and none of the scenario clients' lines, so that its
		// clients condition fails as a header step's does: every caller of it is signed in.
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

		// A summary or a step that is not there is no control pass.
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
