package main

import (
	"bufio"
	"errors"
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
// step's dispatch.log: the one line each served request writes (internal/dispatch/accesslog,
// recorder.write), in either form (mix_line.go): the JSON object logging.NewCloudHandler writes,
// "message":"dispatch: request", as cmd/dispatch installs it, or slog's text form,
// msg="dispatch: request", which an older build wrote.
//
//	loadgen server-latency --log <dispatch.log> --from <RFC 3339> [--to <RFC 3339>] [--routes <file>]
//	  [--scheduled <summary.json>]
//
// It reduces the request lines whose time is in [--from, --to] (--to defaults to the log's end) by
// method and route pattern to their count, p50, p95 and p99 by nearest rank of elapsed_ms, the max,
// the count of 1 s or more, the 5xx and 503 counts and the mean of db_ms, and judges each route: p95
// at most 300 ms, p99 at most 1,000 ms and 1,000 × 5xx at most the count. --routes names the routes
// the run must cover, one `<METHOD> <route pattern>` a line, as the request line names them; a listed
// route with no line fails the run, and a route it does not list is reported and not judged. A
// request line that does not parse is counted and named, and fails the run. A line that is no
// request line is skipped. It exits non-zero when the run fails.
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

const (
	latencyP95LimitMs = 300
	latencyP99LimitMs = 1000
	slowRequestMs     = 1000
)

// requestLineMarker and jsonRequestLineMarker are the request line's message in the text and the
// JSON form, quotes and all, so that a message that starts with the same words (the
// previous-shared-token warning, "dispatch: request closed by its client") is no request line.
const (
	requestLineMarker     = `msg="dispatch: request"`
	jsonRequestLineMarker = `"message":"dispatch: request"`
)

// routeKey is a request line's method and route pattern, which the reduction groups by.
type routeKey struct{ method, route string }

func (k routeKey) String() string { return k.method + " " + k.route }

// latencyLine is what the reduction reads of one request line.
type latencyLine struct {
	at time.Time
	routeKey
	status    int
	elapsedMs int64
	dbMs      int64
}

// isRequestLine reports whether line carries the request line's message whole: a line of the JSON
// form its message member, any other its msg field.
func isRequestLine(line string) bool {
	if strings.HasPrefix(strings.TrimSpace(line), "{") {
		return strings.Contains(line, jsonRequestLineMarker)
	}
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

// eachLatencyField calls fn with each field of a request line in either form: each member of the
// JSON form, its value unquoted (quoted false), or each key=value field of the text form
// (eachField).
func eachLatencyField(line string, fn func(key, value string, quoted bool) error) error {
	if !strings.HasPrefix(strings.TrimSpace(line), "{") {
		return eachField(line, fn)
	}
	fields, err := parseLineFields(line)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if err := fn(field.Key, field.Value, false); err != nil {
			return err
		}
	}
	return nil
}

// latencyLineFields are the fields parseLatencyLine reads, each one's bit in its mask its index.
var latencyLineFields = [...]string{"time", "method", "route", "status", "elapsed_ms", "db_ms"}

// parseLatencyLine reads a request line's time, method, route, status, elapsed_ms and db_ms. It
// returns the time it read even when the line fails, so that a broken line outside the window is
// not counted as one in it; at is zero when the time itself did not parse.
func parseLatencyLine(line string) (latencyLine, error) {
	var r latencyLine
	var have uint8
	err := eachLatencyField(line, func(key, value string, quoted bool) error {
		field := slices.Index(latencyLineFields[:], key)
		if field < 0 {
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
		}
		if err != nil {
			if key == "time" {
				r.at = time.Time{}
			}
			return fmt.Errorf("%s=%q does not parse", key, clipField(value))
		}
		have |= 1 << field
		return nil
	})
	if err != nil {
		return r, err
	}
	var missing []string
	for field, key := range latencyLineFields {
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

func (rl *routeLatency) add(r latencyLine) {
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

// malformedLine is a request line in the window that did not parse, by its line number.
type malformedLine struct {
	line   int
	reason string
}

// latencyLog is what a dispatch.log holds of the window.
type latencyLog struct {
	routes    map[routeKey]*routeLatency
	inWindow  int
	outside   int
	other     int
	malformed []malformedLine
}

// readLatencyLog reduces the request lines of r whose time is in [from, to]; a zero to reads to the
// log's end. Each route's elapsed_ms come back sorted.
func readLatencyLog(r io.Reader, from, to time.Time) (latencyLog, error) {
	out := latencyLog{routes: map[routeKey]*routeLatency{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if !isRequestLine(line) {
			out.other++
			continue
		}
		req, err := parseLatencyLine(line)
		if !req.at.IsZero() && (req.at.Before(from) || (!to.IsZero() && req.at.After(to))) {
			out.outside++
			continue
		}
		if err != nil {
			out.malformed = append(out.malformed, malformedLine{line: n, reason: err.Error()})
			continue
		}
		out.inWindow++
		rl := out.routes[req.routeKey]
		if rl == nil {
			rl = &routeLatency{}
			out.routes[req.routeKey] = rl
		}
		rl.add(req)
	}
	for _, rl := range out.routes {
		slices.Sort(rl.elapsed)
	}
	return out, sc.Err()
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

// latencyRow is one route's row of the report and its verdict. sched is nil without --scheduled
// and for a route --routes does not list; aside is the step's set_aside.
type latencyRow struct {
	key     routeKey
	rl      *routeLatency
	judged  bool
	sched   *scheduledCounts
	aside   *setAsideSummary
	reasons []string
}

func (row *latencyRow) lines() int {
	if row.rl == nil {
		return 0
	}
	return len(row.rl.elapsed)
}

func (row *latencyRow) judge() {
	if !row.judged || row.aside != nil {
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
	if p95 := nearestRank(sorted, 0.95); p95 > latencyP95LimitMs {
		row.reasons = append(row.reasons, fmt.Sprintf("p95 %d ms > %d ms", p95, latencyP95LimitMs))
	}
	if p99 := nearestRank(sorted, 0.99); p99 > latencyP99LimitMs {
		row.reasons = append(row.reasons, fmt.Sprintf("p99 %d ms > %s ms", p99, num(latencyP99LimitMs, 0)))
	}
	if 1000*row.rl.fiveXX > count {
		row.reasons = append(row.reasons, fmt.Sprintf("%s of %s answers are 5xx, over 1 in 1,000", num(float64(row.rl.fiveXX), 0), num(float64(count), 0)))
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
	case !row.judged:
		return "not listed"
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
		out = []string{"0", "-", "-", "-", "-", "-", "-", "-", "-"}
	} else {
		sorted := row.rl.elapsed
		ms := func(v int64) string { return num(float64(v), 0) }
		out = []string{n(count), ms(nearestRank(sorted, 0.50)), ms(nearestRank(sorted, 0.95)), ms(nearestRank(sorted, 0.99)),
			ms(sorted[count-1]), n(row.rl.slow), n(row.rl.fiveXX), n(row.rl.five03), num(float64(row.rl.dbSum)/float64(count), 1)}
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
	return serverLatency(args, os.Stdout)
}

// serverLatency runs the command with args, writes its report to stdout and answers an error when
// the run fails or takes no verdict.
func serverLatency(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("server-latency", "-log <step>/dispatch.log -from <RFC 3339> [-to <RFC 3339>] [-routes <file>] [-scheduled <step>/summary.json]",
		fmt.Sprintf(`Judges the server's own time per route from Dispatch's request lines in a step's dispatch.log:
the one line each served request writes (msg="dispatch: request", internal/dispatch/accesslog).
It reduces the lines whose time is in [-from, -to] by method and route pattern to a table: the
count, p50, p95 and p99 of elapsed_ms by nearest rank, the max, the count of %s ms or more, the
5xx and 503 counts, and the mean of db_ms. Each judged route passes with p95 at most %d ms, p99
at most %s ms, and 1,000 x its 5xx at most its count.

-routes lists the routes the run must cover, one "<METHOD> <route pattern>" a line, as the request
line names them (blank lines and # lines skipped). A listed route with no line fails the run, and
a route it does not list is reported as "not listed" and not judged. Without -routes every route
is judged. A request line that does not parse is counted, named by its line number, and fails the
run; a line that is no request line is skipped and counted.

-scheduled reads the step's summary.json and needs -routes. Each mix line of requests.routes,
keyed "<caller> GET <template>", is credited to the one listed route whose pattern its template's
path (before its ?) matches segment by segment, a {...} segment of either matching any one
segment; a mix line that matches no listed route, or several, fails the run and is credited to
none. Beside each listed route the table gives the generator's scheduled, dropped, sent and
answered counts and the server's 200s and 304s, and the route also fails where nothing was
scheduled for it, where its 200s are more than 5%% below its schedule, where it answered any 304
(the mix sends no If-None-Match), or where a sent request has no request line. A step that
summary.json sets aside takes no verdict: each route's verdict is the set-aside reason.

It prints the report, then exits 1 when the run fails or takes no verdict. polls-limits.sh judges
each polls step with it.`, num(slowRequestMs, 0), latencyP95LimitMs, num(latencyP99LimitMs, 0)))
	logPath := fs.String("log", "", "the step's dispatch.log (required)")
	fromText := fs.String("from", "", "the window's start, RFC 3339 (required): meta.json's window_start")
	toText := fs.String("to", "", "the window's end, RFC 3339 (default: the log's end)")
	routesPath := fs.String("routes", "", "the routes the run must cover, one `<METHOD> <route pattern>` a line; a route it does not list is not judged")
	scheduledPath := fs.String("scheduled", "", "the step's summary.json: each listed route's schedule, summed over the mix lines whose path matches it, and set_aside (needs -routes)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *logPath == "" || *fromText == "" {
		return errors.New("--log and --from are required")
	}
	from, err := time.Parse(time.RFC3339Nano, *fromText)
	if err != nil {
		return fmt.Errorf("--from: %w", err)
	}
	var to time.Time
	if *toText != "" {
		if to, err = time.Parse(time.RFC3339Nano, *toText); err != nil {
			return fmt.Errorf("--to: %w", err)
		}
		if to.Before(from) {
			return errors.New("--to is before --from")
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
	lg, err := readLatencyLog(f, from, to)
	if err != nil {
		return fmt.Errorf("read %s: %w", *logPath, err)
	}

	var rows []*latencyRow
	seen := map[routeKey]bool{}
	for _, key := range listed {
		rows = append(rows, &latencyRow{key: key, rl: lg.routes[key], judged: true, sched: sched[key], aside: aside})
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
		rows = append(rows, &latencyRow{key: key, rl: lg.routes[key], judged: listed == nil, aside: aside})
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

	var md markdown
	window := "the log's end"
	if !to.IsZero() {
		window = to.Format(time.RFC3339Nano)
	}
	md.line("server-latency: %s, request lines from %s to %s: %s in the window, %s outside it, %s malformed; %s that are no request line.\n",
		*logPath, from.Format(time.RFC3339Nano), window, num(float64(lg.inWindow), 0), num(float64(lg.outside), 0),
		num(float64(len(lg.malformed)), 0), plural(lg.other, "line"))
	if aside != nil {
		md.line("The step is set aside (%s set_aside), so no route takes a verdict: %s\n", *scheduledPath, aside.Why)
	}
	header := []string{"route", "count", "p50 ms", "p95 ms", "p99 ms", "max ms", "≥ 1 s", "5xx", "503", "mean db_ms"}
	if withSchedule {
		header = append(header, "scheduled", "dropped", "sent", "answered", "200s", "304s")
	}
	md.header(append(header, "verdict")...)
	for _, row := range rows {
		md.row(append(append([]string{mdEscape(row.key.String())}, row.cells(withSchedule)...), row.verdict())...)
	}
	md.line("")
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
	var verdict error
	switch {
	case aside != nil:
		verdict = fmt.Errorf("no verdict: the step is set aside (%s set_aside): %s", *scheduledPath, aside.Why)
		md.line("verdict: none: the step is set aside: %s", aside.Why)
	case len(failures) > 0:
		verdict = fmt.Errorf("the run fails: %s", strings.Join(failures, "; "))
		md.line("verdict: FAIL: %s", strings.Join(failures, "; "))
	default:
		md.line("verdict: pass")
	}
	if _, err := io.WriteString(stdout, md.String()); err != nil {
		return err
	}
	return verdict
}
