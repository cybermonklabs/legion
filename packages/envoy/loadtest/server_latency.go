package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// loadgen server-latency reads the server's own time per route from Dispatch's request lines in a
// step's dispatch.log: the one line each served request writes, msg="dispatch: request"
// (internal/dispatch/accesslog, recorder.write), in slog's text form, as cmd/dispatch installs it.
//
//	loadgen server-latency --log <dispatch.log> (--from <RFC 3339> [--to <RFC 3339>] | --window <window-requests.txt>)
//	  [--routes <file>] [--scheduled <summary.json>] [--subscribers judged|reported] [--out <file>]
//
// It reduces the request lines whose time is in [--from, --to] (--to defaults to the log's end) by
// method and route pattern to their count, p50, p95 and p99 by nearest rank of elapsed_ms, the max,
// the count of 1 s or more, the 5xx and 503 counts and the mean of db_ms, and judges each route:
// p95 at most 300 ms, p99 at most 1,000 ms and 1,000 × 5xx at most the count. --routes names the
// routes the run must cover, one `<METHOD> <route pattern>` a line, as the request line names them;
// a listed route with no line fails the run, and a route it does not list is reported and not
// judged. With --subscribers reported the issue and artifact subscriber routes of /api/v1 and
// /api/v2 are reported and not judged (reportOnly). A request line that does not parse is counted
// and named, and fails the run. A line that is no request line is skipped. It exits non-zero when
// the run fails.
//
// --window reads the step's window-requests.txt (step.writeWindowRequests): each request the
// generator sent in its window, by the sequence number its user agent carries, loadgen/1 <step>
// <sequence>. The reduction then reads the request lines of those requests alone, whatever their
// time, and needs --from only to narrow them further. A second line of one request, or a line of
// another step, stops it with no report. A request of the window with no line takes the run's
// verdict away, and the report ends with a JSON data block, each route's counts and each mix line's
// matches, that loadgen read-limits-verdict reads (readLatencyReport). The read limits that run
// judges count a 429 as an error, so with --window the table has a 429 column, the error limit is
// 1,000 × (5xx + 429) at most the count, and a route Dispatch matched to no pattern
// (route=unmatched) is not judged.
//
// --scheduled reads the step's summary.json (routeSummary, keyed by the mix line's name
// `<caller> GET <template>`) and needs --routes. Each mix line is credited to the one listed route
// whose pattern its template's path (the template before its ?) matches segment by segment, a
// {...} segment of either matching any one segment; a mix line that matches no listed route, or
// more than one, fails the run, naming it, and is credited to none. Beside each listed route the
// report gives the generator's scheduled, dropped, sent and answered counts (summed over its mix
// lines) and the server's 200s and 304s, and the route fails where nothing was scheduled for it (no
// mix line is credited to it, or those credited scheduled no arrival), where its 200s, the answers
// that read its rows, are more than 5% below its scheduled count, where it answered any 304 (the
// run sends no If-None-Match, so a 304 read no row), or where a sent request has no request line. A
// step that summary.json sets aside (set_aside: its generator broke its schedule) takes no verdict:
// each route's verdict is the set-aside reason, and the command exits non-zero.
//
// The report also gives one line for the whole run of the request lines it reduces: how many waited
// 100 ms or more for a pooled connection (db_wait_ms, internal/dispatch/store's pool tracer) and the
// longest wait, the same two numbers in the --window data block. A line with no db_wait_ms is still
// reduced, but leaves no count, since one over the other lines would be partial; with --window the
// report names each such line.

const (
	latencyP95LimitMs = 300
	latencyP99LimitMs = 1000
	slowRequestMs     = 1000
)

// requestLineMarker is the request line's msg field, quotes and all, so that a message that starts
// with the same words (the previous-shared-token warning, "dispatch: request closed by its client")
// is no request line.
const requestLineMarker = `msg="dispatch: request"`

// unmatchedRoute is the route a request line names when no pattern of Dispatch's mux matched it.
const unmatchedRoute = "unmatched"

// routeKey is a request line's method and route pattern, which the reduction groups by.
type routeKey struct{ method, route string }

func (k routeKey) String() string { return k.method + " " + k.route }

// requestLine is what the reduction reads of one request line; agent is its user_agent, "" for a
// line that carries none, and hasDBWait whether it carries db_wait_ms.
type requestLine struct {
	at time.Time
	routeKey
	status    int
	elapsedMs int64
	dbMs      int64
	dbWaitMs  int64
	hasDBWait bool
	agent     string
}

// isRequestLine reports whether line carries the request line's msg field whole.
func isRequestLine(line string) bool {
	for rest := line; ; {
		i := strings.Index(rest, requestLineMarker)
		if i < 0 {
			return false
		}
		end := i + len(requestLineMarker)
		if (i == 0 || rest[i-1] == ' ') && (end == len(rest) || rest[end] == ' ') {
			return true
		}
		rest = rest[end:]
	}
}

// eachField calls fn with each key=value field of a line slog's text handler wrote: a value is
// bare up to the next space, or quoted as strconv.Quote quotes it, and then passed still quoted.
func eachField(line string, fn func(key, value string, quoted bool) error) error {
	rest := strings.TrimSpace(line)
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		if sp := strings.IndexByte(rest, ' '); eq <= 0 || (sp >= 0 && sp < eq) {
			return fmt.Errorf("%q is no key=value field", clipField(rest))
		}
		key, value := rest[:eq], rest[eq+1:]
		var raw string
		quoted := strings.HasPrefix(value, `"`)
		if quoted {
			q, err := strconv.QuotedPrefix(value)
			if err != nil {
				return fmt.Errorf("field %s has an unterminated quoted value", key)
			}
			raw = q
		} else {
			raw, _, _ = strings.Cut(value, " ")
		}
		rest = value[len(raw):]
		if rest != "" && rest[0] != ' ' {
			return fmt.Errorf("field %s runs into the next one", key)
		}
		if err := fn(key, raw, quoted); err != nil {
			return err
		}
		rest = strings.TrimLeft(rest, " ")
	}
	return nil
}

func clipField(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// requestLineFields are the fields parseRequestLine needs, each one's bit in its mask its index.
var requestLineFields = [...]string{"time", "method", "route", "status", "elapsed_ms", "db_ms"}

// parseRequestLine reads a request line's time, method, route, status, elapsed_ms and db_ms, and
// its user_agent and db_wait_ms where it has them. It returns the time it read even when the line
// fails, so that a broken line outside the window is not counted as one in it; at is zero when the
// time itself did not parse.
func parseRequestLine(line string) (requestLine, error) {
	var r requestLine
	var have uint8
	err := eachField(line, func(key, value string, quoted bool) error {
		field := slices.Index(requestLineFields[:], key)
		if field < 0 && key != "user_agent" && key != "db_wait_ms" {
			return nil
		}
		if quoted {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return fmt.Errorf("field %s: %w", key, err)
			}
			value = unquoted
		}
		var err error
		switch key {
		case "time":
			r.at, err = time.Parse(time.RFC3339Nano, value)
		case "method":
			r.method = value
		case "route":
			r.route = value
		case "status":
			r.status, err = strconv.Atoi(value)
		case "elapsed_ms":
			r.elapsedMs, err = strconv.ParseInt(value, 10, 64)
		case "db_ms":
			r.dbMs, err = strconv.ParseInt(value, 10, 64)
		case "db_wait_ms":
			r.dbWaitMs, err = strconv.ParseInt(value, 10, 64)
			r.hasDBWait = err == nil
		case "user_agent":
			r.agent = value
		}
		if err != nil {
			if key == "time" {
				r.at = time.Time{}
			}
			return fmt.Errorf("%s=%q does not parse", key, clipField(value))
		}
		if field >= 0 {
			have |= 1 << field
		}
		return nil
	})
	if err != nil {
		return r, err
	}
	var missing []string
	for field, key := range requestLineFields {
		if have&(1<<field) == 0 {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return r, fmt.Errorf("no %s", strings.Join(missing, ", no "))
	}
	if r.method == "" || r.route == "" {
		return r, errors.New("an empty method or route")
	}
	return r, nil
}

// routeLatency is one method and route pattern's request lines in the window; elapsed is sorted
// once the log is read.
type routeLatency struct {
	elapsed []int64
	dbSum   int64
	status  map[int]int
	fiveXX  int
	five03  int
	slow    int
}

func (rl *routeLatency) add(r requestLine) {
	rl.elapsed = append(rl.elapsed, r.elapsedMs)
	rl.dbSum += r.dbMs
	if rl.status == nil {
		rl.status = map[int]int{}
	}
	rl.status[r.status]++
	if r.status/100 == 5 {
		rl.fiveXX++
	}
	if r.status == 503 {
		rl.five03++
	}
	if r.elapsedMs >= slowRequestMs {
		rl.slow++
	}
}

// stats is the route's row of the report's data block, once elapsed is sorted.
func (rl *routeLatency) stats() latencyStats {
	n := len(rl.elapsed)
	s := latencyStats{Count: n, P50: int(nearestRank(rl.elapsed, 50)), P95: int(nearestRank(rl.elapsed, 95)),
		P99: int(nearestRank(rl.elapsed, 99)), Max: int(rl.elapsed[n-1]), Slow: rl.slow,
		ServerErrors: rl.fiveXX, Unavailable: rl.five03, Throttled: rl.status[429]}
	for status, count := range rl.status {
		if status/100 == 4 && status != 429 {
			s.ClientErrors += count
		}
	}
	return s
}

// nearestRank is the p-th percentile of sorted by nearest rank: the value at rank ⌈p/100 × n⌉.
func nearestRank(sorted []int64, p int) int64 {
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

// malformedLine is a request line in the window that did not parse, by its line number.
type malformedLine struct {
	line   int
	reason string
}

// latencyLog is what a dispatch.log holds of the window: waits holds the pool waits of the lines
// that carry db_wait_ms, and noDBWait the line numbers of those that do not.
type latencyLog struct {
	routes    map[routeKey]*routeLatency
	inWindow  int
	outside   int
	other     int
	malformed []malformedLine
	waits     poolWaits
	noDBWait  []int
}

// readLatencyLog reduces the request lines of r whose time is in [from, to] and, with a window,
// that are one of its requests; a zero from reads from the log's start and a zero to to its end.
// Each route's elapsed_ms come back sorted, and the window's mix lines hold their matches.
func readLatencyLog(r io.Reader, from, to time.Time, window *requestWindow) (latencyLog, error) {
	out := latencyLog{routes: map[routeKey]*routeLatency{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if !isRequestLine(line) {
			out.other++
			continue
		}
		req, err := parseRequestLine(line)
		if !req.at.IsZero() && (req.at.Before(from) || (!to.IsZero() && req.at.After(to))) {
			out.outside++
			continue
		}
		if err != nil {
			out.malformed = append(out.malformed, malformedLine{line: n, reason: err.Error()})
			continue
		}
		if window != nil {
			in, err := window.match(req)
			if err != nil {
				return out, fmt.Errorf("line %d: %w", n, err)
			}
			if !in {
				out.outside++
				continue
			}
		}
		out.inWindow++
		if req.hasDBWait {
			if req.dbWaitMs >= poolWaitMs {
				out.waits.Waited++
			}
			out.waits.LongestMs = max(out.waits.LongestMs, req.dbWaitMs)
		} else {
			out.noDBWait = append(out.noDBWait, n)
		}
		rl := out.routes[req.routeKey]
		if rl == nil {
			rl = &routeLatency{}
			out.routes[req.routeKey] = rl
		}
		rl.add(req)
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	for _, rl := range out.routes {
		slices.Sort(rl.elapsed)
	}
	if window != nil {
		window.finish()
	}
	return out, nil
}

// latencyStats is one route's row of the report's data block.
type latencyStats struct {
	Count, P50, P95, P99, Max, Slow                    int
	ServerErrors, Unavailable, Throttled, ClientErrors int
}

// latencyWindowRoute is one mix line of the window: the requests it sent, including those that got
// no HTTP answer, how many of them matched a line of each route pattern, and its first request with
// no line (zero where each had one). The matches are kept by mix line as well as the timings by
// pattern, so that two lines of one pattern cannot hide a missing or misrouted request of either.
type latencyWindowRoute struct {
	Sent    int
	Matched map[string]int
	Missing uint64
}

// latencyReport is the report's data block: the step the window's lines name, each route's row by
// `<METHOD> <pattern>`, each mix line of the window, and the run's pool waits.
type latencyReport struct {
	Step      string
	Routes    map[string]latencyStats
	Window    map[string]latencyWindowRoute
	PoolWaits poolWaits
}

// poolWaitMs is the wait for a pooled connection from which the report counts a request.
const poolWaitMs = 100

// poolWaits is the run's waits for a pooled connection: how many requests waited poolWaitMs or
// more and the longest wait, or, where NoDBWait request lines carry no db_wait_ms, neither.
type poolWaits struct {
	Waited    int
	LongestMs int64
	NoDBWait  int
}

func (p poolWaits) String() string {
	if p.NoDBWait > 0 {
		return fmt.Sprintf("Pool waits: not counted, as the run has %s with no db_wait_ms.", plural(p.NoDBWait, "request line"))
	}
	return fmt.Sprintf("Pool waits: %s waited %d ms or more for a pool connection; the longest waited %s ms.",
		plural(p.Waited, "request"), poolWaitMs, num(float64(p.LongestMs), 0))
}

// poolWaits is the log's figure of pool waits, which a line with no db_wait_ms leaves out.
func (lg latencyLog) poolWaits() poolWaits {
	if n := len(lg.noDBWait); n > 0 {
		return poolWaits{NoDBWait: n}
	}
	return lg.waits
}

const latencyDataBlock = "\n```json\n"

// readLatencyReport reads the data block of a report server-latency wrote with --window.
func readLatencyReport(path string) (latencyReport, error) {
	var report latencyReport
	b, err := os.ReadFile(path)
	if err != nil {
		return report, err
	}
	_, data, found := strings.Cut(string(b), latencyDataBlock)
	data, _, closed := strings.Cut(data, "\n```\n")
	if !found || !closed {
		return report, fmt.Errorf("%s has no server-latency data block", path)
	}
	if err := json.Unmarshal([]byte(data), &report); err != nil {
		return report, fmt.Errorf("%s: %w", path, err)
	}
	return report, nil
}

// requestWindow is a step's window-requests.txt as the reduction matches request lines to it:
// each request by its sequence number, the step its lines name and each mix line's matches.
type requestWindow struct {
	requests map[uint64]windowRequest
	step     string
	lines    map[string]latencyWindowRoute
}

// windowRequest is one request of the window: the mix line that sent it, `<caller> GET
// <template>`, and whether a request line matched it.
type windowRequest struct {
	name string
	seen bool
}

// readLatencyWindow reads a window-requests.txt: one `<sequence> <caller> GET <template>` a line.
func readLatencyWindow(path string) (*requestWindow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	w := &requestWindow{requests: make(map[uint64]windowRequest), lines: make(map[string]latencyWindowRoute)}
	for i := 1; s.Scan(); i++ {
		line := s.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		seq, name, _ := strings.Cut(line, " ")
		n, err := strconv.ParseUint(seq, 10, 64)
		fields := strings.Fields(name)
		if err != nil || n == 0 || len(fields) != 3 || fields[1] != "GET" || !strings.HasPrefix(fields[2], "/") {
			return nil, fmt.Errorf("%s line %d: want <sequence> <caller> GET <template>", path, i)
		}
		if _, exists := w.requests[n]; exists {
			return nil, fmt.Errorf("%s line %d: duplicate request %d", path, i, n)
		}
		w.requests[n] = windowRequest{name: name}
	}
	return w, s.Err()
}

// match reports whether req is a request of the window, by the sequence number of its user agent,
// and counts its pattern under the mix line that sent it. A second line of one request, or a line
// of a step other than the one the window's earlier lines name, is an error.
func (w *requestWindow) match(req requestLine) (bool, error) {
	rest, ok := strings.CutPrefix(req.agent, "loadgen/1 ")
	if !ok {
		return false, nil
	}
	step, seqText, _ := strings.Cut(rest, " ")
	seq, err := strconv.ParseUint(seqText, 10, 64)
	r, wanted := w.requests[seq]
	if err != nil || !wanted {
		return false, nil
	}
	if r.seen {
		return false, fmt.Errorf("duplicate request %d (%s)", seq, r.name)
	}
	if step == "" || (w.step != "" && w.step != step) {
		return false, fmt.Errorf("request %d (%s) is from step %q, not %q", seq, r.name, step, w.step)
	}
	w.step = step
	r.seen = true
	w.requests[seq] = r
	wr := w.lines[r.name]
	if wr.Matched == nil {
		wr.Matched = make(map[string]int)
	}
	wr.Matched[req.String()]++
	w.lines[r.name] = wr
	return true, nil
}

// finish counts each mix line's requests and finds its first one with no line, once the log is read.
func (w *requestWindow) finish() {
	for n, r := range w.requests {
		wr := w.lines[r.name]
		wr.Sent++
		if !r.seen && (wr.Missing == 0 || n < wr.Missing) {
			wr.Missing = n
		}
		w.lines[r.name] = wr
	}
}

// missing names the window's first mix line, by name, that has a request with no line, and "" where
// every request had one.
func (w *requestWindow) missing() string {
	for _, name := range slices.Sorted(maps.Keys(w.lines)) {
		if n := w.lines[name].Missing; n != 0 {
			return fmt.Sprintf("request %d (%s) has no request line", n, name)
		}
	}
	return ""
}

// report is the window's data block over the routes of lg.
func (w *requestWindow) report(lg latencyLog) latencyReport {
	out := latencyReport{Step: w.step, Routes: make(map[string]latencyStats, len(lg.routes)), Window: w.lines, PoolWaits: lg.poolWaits()}
	for key, rl := range lg.routes {
		out.Routes[key.String()] = rl.stats()
	}
	return out
}

func validSubscriberMode(mode string) bool { return mode == "judged" || mode == "reported" }

// reportOnly reports whether route, `<METHOD> <pattern>`, is reported and not judged under
// --subscribers mode.
func reportOnly(route, mode string) bool {
	if mode != "reported" {
		return false
	}
	switch route {
	case "GET /api/v1/issues/{key}/subscribers", "GET /api/v1/artifacts/{id}/subscribers",
		"GET /api/v2/issues/{key}/subscribers", "GET /api/v2/artifacts/{id}/subscribers":
		return true
	}
	return false
}

// readLatencyRoutes reads a --routes file: one `<METHOD> <route pattern>` a line, blank lines and
// lines that start with # skipped.
func readLatencyRoutes(path string) ([]routeKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var routes []routeKey
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 || !strings.HasPrefix(f[1], "/") || strings.ToUpper(f[0]) != f[0] {
			return nil, fmt.Errorf("%s line %d: %q is not `<METHOD> <route pattern>`", path, i+1, line)
		}
		key := routeKey{method: f[0], route: f[1]}
		if slices.Contains(routes, key) {
			return nil, fmt.Errorf("%s line %d: repeats %s", path, i+1, key)
		}
		routes = append(routes, key)
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("%s lists no route", path)
	}
	return routes, nil
}

// scheduledCounts is what the generator's mix lines credited to one listed route hold
// (routeSummary): how many mix lines they are, the arrivals they scheduled in the window, those the
// in-flight cap dropped, those they sent and those that got an HTTP status.
type scheduledCounts struct {
	lines, scheduled, dropped, sent, answered int
}

// unscheduled is the reason a listed route fails when nothing was scheduled for it: a route the
// step did not schedule is no route it measured, whatever request lines the log holds of it.
func (c *scheduledCounts) unscheduled() string {
	if c.lines == 0 {
		return "nothing was scheduled for it (no mix line is credited to it)"
	}
	return fmt.Sprintf("nothing was scheduled for it (the %s credited to it scheduled no arrival)", plural(c.lines, "mix line"))
}

// latencySummary is what --scheduled reads of a step's summary.json.
type latencySummary struct {
	Requests struct {
		Routes map[string]routeSummary `json:"routes"`
	} `json:"requests"`
	SetAside *setAsideSummary `json:"set_aside"`
}

// mixLineRoute is the method and the template's path of a mix line's name, `<caller> <METHOD>
// <template>` (routes.go), and false for a name that is not one.
func mixLineRoute(name string) (routeKey, bool) {
	f := strings.Fields(name)
	if len(f) != 3 {
		return routeKey{}, false
	}
	path, _, _ := strings.Cut(f[2], "?")
	return routeKey{method: f[1], route: path}, strings.HasPrefix(path, "/")
}

// patternsMatch reports whether two paths match segment by segment, a {...} segment of either
// matching any one segment.
func patternsMatch(a, b string) bool {
	hole := func(s string) bool { return len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' }
	for {
		sa, ra, moreA := strings.Cut(a, "/")
		sb, rb, moreB := strings.Cut(b, "/")
		if sa != sb && !hole(sa) && !hole(sb) {
			return false
		}
		if !moreA || !moreB {
			return moreA == moreB
		}
		a, b = ra, rb
	}
}

// creditMixLines credits each mix line of sum to the one listed route its path matches. It answers
// the counts by listed route, a line for each credit, and a refusal for each mix line that matches
// none or several, in the order of the mix lines' names.
func creditMixLines(sum latencySummary, listed []routeKey) (map[routeKey]*scheduledCounts, []string, []string) {
	counts := map[routeKey]*scheduledCounts{}
	for _, key := range listed {
		counts[key] = &scheduledCounts{}
	}
	var credited, refused []string
	names := slices.Sorted(maps.Keys(sum.Requests.Routes))
	for _, name := range names {
		line := sum.Requests.Routes[name]
		var matches []string
		var to routeKey
		if mk, ok := mixLineRoute(name); ok {
			for _, key := range listed {
				if key.method == mk.method && patternsMatch(key.route, mk.route) {
					matches = append(matches, key.String())
					to = key
				}
			}
		}
		switch len(matches) {
		case 0:
			refused = append(refused, fmt.Sprintf("mix line %s matches no listed route", name))
		case 1:
			c := counts[to]
			c.lines++
			c.scheduled += line.Scheduled
			c.dropped += line.DroppedInflightCap
			c.sent += line.Count
			c.answered += line.Count - line.Status["0"]
			credited = append(credited, fmt.Sprintf("%s: %s (scheduled %s)", name, to, num(float64(line.Scheduled), 0)))
		default:
			none := "neither"
			if len(matches) > 2 {
				none = "none of them"
			}
			refused = append(refused, fmt.Sprintf("mix line %s matches %d listed routes (%s); it is credited to %s",
				name, len(matches), strings.Join(matches, ", "), none))
		}
	}
	return counts, credited, refused
}

// latencyRow is one route's row of the report and its verdict. unjudged is why the route takes no
// verdict, "" for a judged route; sched is nil without --scheduled and for a route --routes does
// not list; aside is the step's set_aside. windowed marks a row of a --window run, whose error
// limit counts 429s beside 5xx and whose table has a 429 column.
type latencyRow struct {
	key      routeKey
	rl       *routeLatency
	unjudged string
	sched    *scheduledCounts
	aside    *setAsideSummary
	windowed bool
	reasons  []string
}

func (row *latencyRow) lines() int {
	if row.rl == nil {
		return 0
	}
	return len(row.rl.elapsed)
}

func (row *latencyRow) judge() {
	if row.unjudged != "" || row.aside != nil {
		return
	}
	if row.sched != nil && row.sched.scheduled == 0 {
		row.reasons = append(row.reasons, row.sched.unscheduled())
	}
	count := row.lines()
	if count == 0 {
		row.reasons = append(row.reasons, "no request line in the window")
		return
	}
	sorted := row.rl.elapsed
	if p95 := nearestRank(sorted, 95); p95 > latencyP95LimitMs {
		row.reasons = append(row.reasons, fmt.Sprintf("p95 %d ms > %d ms", p95, latencyP95LimitMs))
	}
	if p99 := nearestRank(sorted, 99); p99 > latencyP99LimitMs {
		row.reasons = append(row.reasons, fmt.Sprintf("p99 %d ms > %s ms", p99, num(latencyP99LimitMs, 0)))
	}
	errs, what := row.rl.fiveXX, "5xx"
	if row.windowed {
		errs, what = errs+row.rl.status[429], "5xx or 429"
	}
	if 1000*errs > count {
		row.reasons = append(row.reasons, fmt.Sprintf("%s of %s answers are %s, over 1 in 1,000", num(float64(errs), 0), num(float64(count), 0), what))
	}
	if row.sched == nil {
		return
	}
	if ok := row.rl.status[200]; 100*ok < 95*row.sched.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%s answered 200 of %s scheduled, more than 5%% below the schedule",
			num(float64(ok), 0), num(float64(row.sched.scheduled), 0)))
	}
	if n := row.rl.status[304]; n > 0 {
		row.reasons = append(row.reasons, plural(n, "unexpected 304")+" (the run sends no If-None-Match)")
	}
	if missing := row.sched.sent - count; missing == 1 {
		row.reasons = append(row.reasons, "1 sent request has no request line")
	} else if missing > 1 {
		row.reasons = append(row.reasons, num(float64(missing), 0)+" sent requests have no request line")
	}
}

func (row *latencyRow) verdict() string {
	switch {
	case row.unjudged != "":
		return row.unjudged
	case row.aside != nil:
		return "no verdict: the step is set aside: " + mdEscape(row.aside.Why)
	case len(row.reasons) == 0:
		return "pass"
	default:
		return "FAIL: " + mdEscape(strings.Join(row.reasons, "; "))
	}
}

// cells are the row's cells between its route and its verdict; withSchedule adds the generator's
// counts and the server's 200s and 304s.
func (row *latencyRow) cells(withSchedule bool) []string {
	n := func(v int) string { return num(float64(v), 0) }
	var out []string
	if count := row.lines(); count == 0 {
		out = []string{"0", "-", "-", "-", "-", "-", "-", "-"}
		if row.windowed {
			out = append(out, "-")
		}
		out = append(out, "-")
	} else {
		sorted := row.rl.elapsed
		ms := func(v int64) string { return num(float64(v), 0) }
		out = []string{n(count), ms(nearestRank(sorted, 50)), ms(nearestRank(sorted, 95)), ms(nearestRank(sorted, 99)),
			ms(sorted[count-1]), n(row.rl.slow), n(row.rl.fiveXX), n(row.rl.five03)}
		if row.windowed {
			out = append(out, n(row.rl.status[429]))
		}
		out = append(out, num(float64(row.rl.dbSum)/float64(count), 1))
	}
	if !withSchedule {
		return out
	}
	if row.sched == nil {
		return append(out, "-", "-", "-", "-", "-", "-")
	}
	var ok, notModified int
	if row.rl != nil {
		ok, notModified = row.rl.status[200], row.rl.status[304]
	}
	return append(out, n(row.sched.scheduled), n(row.sched.dropped), n(row.sched.sent), n(row.sched.answered), n(ok), n(notModified))
}

func runServerLatency(args []string) error {
	return serverLatency(args, os.Stdout, os.Stderr)
}

// serverLatency runs the command with args, writes its report to stdout, or to --out, and answers
// an error when the run fails or takes no verdict.
func serverLatency(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("server-latency", flag.ContinueOnError)
	fs.SetOutput(stderr)
	logPath := fs.String("log", "", "the step's dispatch.log (required)")
	fromText := fs.String("from", "", "the window's start, RFC 3339: meta.json's window_start (required without --window)")
	toText := fs.String("to", "", "the window's end, RFC 3339 (default: the log's end)")
	windowPath := fs.String("window", "", "the step's window-requests.txt: the request lines of its requests alone, matched by the sequence number of their user agent (required without --from)")
	routesPath := fs.String("routes", "", "the routes the run must cover, one `<METHOD> <route pattern>` a line; a route it does not list is not judged")
	scheduledPath := fs.String("scheduled", "", "the step's summary.json: each listed route's schedule, summed over the mix lines whose path matches it, and set_aside (needs --routes)")
	mode := fs.String("subscribers", "judged", "judge the issue and artifact subscriber routes or report them only (judged|reported)")
	outPath := fs.String("out", "", "write the report to this file rather than to stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *logPath == "" || (*fromText == "" && *windowPath == "") {
		return errors.New("--log, and --from or --window, are required")
	}
	if !validSubscriberMode(*mode) {
		return fmt.Errorf("--subscribers takes judged or reported, not %q", *mode)
	}
	var from, to time.Time
	var err error
	if *fromText != "" {
		if from, err = time.Parse(time.RFC3339Nano, *fromText); err != nil {
			return fmt.Errorf("--from: %w", err)
		}
	}
	if *toText != "" {
		if to, err = time.Parse(time.RFC3339Nano, *toText); err != nil {
			return fmt.Errorf("--to: %w", err)
		}
		if to.Before(from) {
			return errors.New("--to is before --from")
		}
	}
	var window *requestWindow
	if *windowPath != "" {
		if window, err = readLatencyWindow(*windowPath); err != nil {
			return err
		}
	}
	var listed []routeKey
	if *routesPath != "" {
		if listed, err = readLatencyRoutes(*routesPath); err != nil {
			return err
		}
	}
	withSchedule := *scheduledPath != ""
	var (
		sched             map[routeKey]*scheduledCounts
		aside             *setAsideSummary
		credited, refused []string
	)
	if withSchedule {
		if listed == nil {
			return errors.New("--scheduled needs --routes: each mix line is credited to the listed route its path matches")
		}
		var sum latencySummary
		if err := readJSONFile(*scheduledPath, &sum); err != nil {
			return err
		}
		if len(sum.Requests.Routes) == 0 {
			return fmt.Errorf("%s holds no requests.routes", *scheduledPath)
		}
		aside = sum.SetAside
		sched, credited, refused = creditMixLines(sum, listed)
	}
	f, err := os.Open(*logPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lg, err := readLatencyLog(f, from, to, window)
	if err != nil {
		return fmt.Errorf("read %s: %w", *logPath, err)
	}

	windowed := window != nil
	unjudged := func(key routeKey, judged bool) string {
		switch {
		case reportOnly(key.String(), *mode):
			return "report-only"
		case windowed && key.route == unmatchedRoute:
			return "not judged: no route matched"
		case !judged:
			return "not listed"
		}
		return ""
	}
	var rows []*latencyRow
	seen := map[routeKey]bool{}
	for _, key := range listed {
		rows = append(rows, &latencyRow{key: key, rl: lg.routes[key], unjudged: unjudged(key, true), sched: sched[key], aside: aside, windowed: windowed})
		seen[key] = true
	}
	var rest []routeKey
	for key := range lg.routes {
		if !seen[key] {
			rest = append(rest, key)
		}
	}
	slices.SortFunc(rest, func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) })
	for _, key := range rest {
		rows = append(rows, &latencyRow{key: key, rl: lg.routes[key], unjudged: unjudged(key, listed == nil), aside: aside, windowed: windowed})
	}

	var failures []string
	for _, row := range rows {
		row.judge()
		if len(row.reasons) > 0 {
			failures = append(failures, row.key.String()+": "+strings.Join(row.reasons, "; "))
		}
	}
	failures = append(failures, refused...)
	if n := len(lg.malformed); n > 0 {
		failures = append(failures, plural(n, "malformed request line"))
	}
	var missing string
	if window != nil {
		missing = window.missing()
	}

	var md markdown
	end := "the log's end"
	if !to.IsZero() {
		end = to.Format(time.RFC3339Nano)
	}
	scope := fmt.Sprintf("request lines from %s to %s", from.Format(time.RFC3339Nano), end)
	if window != nil {
		times := ""
		if *fromText != "" {
			times = fmt.Sprintf(" from %s to %s", from.Format(time.RFC3339Nano), end)
		}
		scope = fmt.Sprintf("request lines of the %s requests of %s%s", num(float64(len(window.requests)), 0), *windowPath, times)
	}
	md.line("server-latency: %s, %s: %s in the window, %s outside it, %s malformed; %s that are no request line.\n",
		*logPath, scope, num(float64(lg.inWindow), 0), num(float64(lg.outside), 0),
		num(float64(len(lg.malformed)), 0), plural(lg.other, "line"))
	if aside != nil {
		md.line("The step is set aside (%s set_aside), so no route takes a verdict: %s\n", *scheduledPath, aside.Why)
	}
	header := []string{"route", "count", "p50 ms", "p95 ms", "p99 ms", "max ms", "≥ 1 s", "5xx", "503"}
	if windowed {
		header = append(header, "429")
	}
	header = append(header, "mean db_ms")
	if withSchedule {
		header = append(header, "scheduled", "dropped", "sent", "answered", "200s", "304s")
	}
	md.header(append(header, "verdict")...)
	for _, row := range rows {
		md.row(append(append([]string{mdEscape(row.key.String())}, row.cells(withSchedule)...), row.verdict())...)
	}
	md.line("")
	md.line("%s\n", lg.poolWaits())
	if withSchedule {
		md.line("Mix lines of %s, each credited to the listed route its path matches:", *scheduledPath)
		for _, line := range append(credited, refused...) {
			md.line("- %s", line)
		}
		md.line("")
	}
	for _, m := range lg.malformed {
		md.line("malformed request line %d: %s", m.line, m.reason)
	}
	if windowed {
		for _, n := range lg.noDBWait {
			md.line("request line %d has no db_wait_ms", n)
		}
	}
	var verdict error
	switch {
	case aside != nil:
		verdict = fmt.Errorf("no verdict: the step is set aside (%s set_aside): %s", *scheduledPath, aside.Why)
		md.line("verdict: none: the step is set aside: %s", aside.Why)
	case missing != "":
		verdict = fmt.Errorf("no verdict: %s", missing)
		md.line("verdict: none: %s (%s)", missing, *windowPath)
	case len(failures) > 0:
		verdict = fmt.Errorf("the run fails: %s", strings.Join(failures, "; "))
		md.line("verdict: FAIL: %s", strings.Join(failures, "; "))
	default:
		md.line("verdict: pass")
	}
	if window != nil {
		md.WriteString(latencyDataBlock)
		if err := json.NewEncoder(&md).Encode(window.report(lg)); err != nil {
			return err
		}
		md.WriteString("```\n")
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, []byte(md.String()), 0o644); err != nil {
			return err
		}
	} else if _, err := io.WriteString(stdout, md.String()); err != nil {
		return err
	}
	return verdict
}
