package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The read limits of c-limits (dispatch://INFRA-7293, R3): a route's p95 of its judged time
// (accessLine.judgedMs) at most 300 ms and its p99 at most 1,000 ms, at most one 5xx answer in
// 1,000, and a route that served fewer than 95% of the requests the generator offered it was not
// driven at its rate.
const (
	limitP95Ms        = 300
	limitP99Ms        = 1000
	limitFaultsPer    = 1000
	limitServedShare  = 0.95
	statusFaultLowest = 500
)

// accessLine is one request line of Dispatch's access log, in the text slog writes it in
// (internal/dispatch/accesslog, recorder.write): the same text in a stack step's dispatch.log and
// in production's textPayload. Every field the line can carry is read; a field the line leaves
// out reads as its zero value.
type accessLine struct {
	At           time.Time
	Method       string
	Route        string
	Path         string
	CallerKind   string
	Caller       string
	UserAgent    string
	Status       int
	ElapsedMs    int64
	Bytes        int64
	DBMs         int64
	DBCalls      int64
	DBWaitMs     int64
	RosterWaitMs int64
	Credential   string
	SearchKey    string
	SearchShape  string
	// QueryKeys and AdvancesForm are the issue list's fields of the line (dispatch://INFRA-7548,
	// "The request line"): the names of the query's keys, comma-joined, and the form of an issue
	// list's advances filter (one, keyword or several), which never names the priority.
	// Continuation is the page of a continued /api/v2 issue list (dispatch://INFRA-7641):
	// accesslog.ContinuationFirst or accesslog.ContinuationLater, empty on every other line.
	QueryKeys    string
	AdvancesForm string
	Continuation string
	// A streamed answer's fields (accesslog.Stream): Streamed where the line carries
	// stream_fetches, which every streamed answer's line does; Held where it carries
	// stream_hold_start_ms and stream_hold_ms, the hold of its pooled connection measured from the
	// request's start; FirstByte where it carries first_byte_ms, which the stream writes only where
	// a fetch after its first issue's write returned a row; StreamEnd the cause of an early end.
	Streamed          bool
	StreamFetches     int64
	Held              bool
	StreamHoldStartMs int64
	StreamHoldMs      int64
	FirstByte         bool
	FirstByteMs       int64
	StreamEnd         string
	Aborted           bool
	PageKnown         bool
	PageOffset        int64
	PageTotal         int64
	PageLimit         int64
}

// routeKey is the line's route as the report keys it: its method and its route pattern.
func (l accessLine) routeKey() string { return l.Method + " " + l.Route }

// judgedMs is the time the read limits judge the line by: first_byte_ms where the line carries
// it, a stream that wrote an issue before it read the list's last row, which R6 of
// dispatch://INFRA-7548 judges to its first byte, and elapsed_ms, the time to the last byte, for
// every other line, a streamed answer of one block among them.
func (l accessLine) judgedMs() int64 {
	if l.FirstByte {
		return l.FirstByteMs
	}
	return l.ElapsedMs
}

// fault says whether the line counts as a 5xx: a status of 500 or more, or an answer that ended
// before its last byte (aborted=true: a handler that panicked, a stream that broke off, a last
// flush that failed), whatever status it had already sent. A client's close is a 499 and carries
// no aborted.
func (l accessLine) fault() bool { return l.Status >= statusFaultLowest || l.Aborted }

// parseAborted reads a request line's aborted, as both readers of the line (parseAccessLine,
// parseRequestLine) read it: a value that is no boolean is an error, so that neither reader takes
// such a line for an answer that reached its last byte.
func parseAborted(value string) (bool, error) { return strconv.ParseBool(value) }

// textFields splits one line of slog's text handler into its key=value pairs. A value is either
// a run of characters up to the next space, or a Go-quoted string (strconv.Quote), which is how
// the handler writes a value with a space, a quote or an equals sign in it
// (log/slog's needsQuoting).
func textFields(line string) (map[string]string, error) {
	fields := map[string]string{}
	rest := strings.TrimSpace(line)
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || strings.ContainsAny(rest[:eq], " \"") {
			return nil, fmt.Errorf("no key=value at %q", trunc([]byte(rest)))
		}
		key := rest[:eq]
		rest = rest[eq+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, fmt.Errorf("the value of %s is an unclosed quote", key)
			}
			if value, err = strconv.Unquote(quoted); err != nil {
				return nil, fmt.Errorf("the value of %s: %w", key, err)
			}
			rest = rest[len(quoted):]
		} else if end := strings.IndexByte(rest, ' '); end >= 0 {
			value, rest = rest[:end], rest[end:]
		} else {
			value, rest = rest, ""
		}
		fields[key] = value
		rest = strings.TrimLeft(rest, " ")
	}
	return fields, nil
}

// parseAccessLine reads one log line. ok is false for a line that is no request line: another
// message of Dispatch's log, a JSON line (the rate reading's), or a line of another program. A
// request line that lacks a field every request line carries, whose number does not read, or
// whose aborted is no boolean (parseAborted), is an error that names the field: a reader that
// skipped it would count fewer requests than the route served.
func parseAccessLine(line string) (accessLine, bool, error) {
	// A line is matched on the whole message: the previous-shared-token warning's message starts
	// with the same words.
	if !strings.Contains(line, `msg="`+accesslog.Message+`"`) {
		return accessLine{}, false, nil
	}
	fields, err := textFields(line)
	if err != nil {
		return accessLine{}, false, err
	}
	if fields["msg"] != accesslog.Message {
		return accessLine{}, false, nil
	}
	l := accessLine{Method: fields["method"], Route: fields["route"], Path: fields["path"],
		CallerKind: fields["caller_kind"], Caller: fields["caller"], UserAgent: fields["user_agent"], Credential: fields["credential"],
		SearchKey: fields["search_key"], SearchShape: fields["search_shape"], QueryKeys: fields["query_keys"],
		AdvancesForm: fields["advances_form"], Continuation: fields["continuation"], StreamEnd: fields["stream_end"]}
	for _, need := range []string{"time", "method", "route", "status", "elapsed_ms"} {
		if _, ok := fields[need]; !ok {
			return accessLine{}, false, fmt.Errorf("a request line with no %s", need)
		}
	}
	if l.At, err = time.Parse(time.RFC3339Nano, fields["time"]); err != nil {
		return accessLine{}, false, fmt.Errorf("a request line whose time %q does not read: %w", fields["time"], err)
	}
	status, err := strconv.Atoi(fields["status"])
	if err != nil {
		return accessLine{}, false, fmt.Errorf("a request line whose status %q does not read", fields["status"])
	}
	l.Status = status
	for key, into := range map[string]*int64{"elapsed_ms": &l.ElapsedMs, "bytes": &l.Bytes, "db_ms": &l.DBMs,
		"db_calls": &l.DBCalls, "db_wait_ms": &l.DBWaitMs, "roster_wait_ms": &l.RosterWaitMs,
		"stream_fetches": &l.StreamFetches, "stream_hold_start_ms": &l.StreamHoldStartMs,
		"stream_hold_ms": &l.StreamHoldMs, "first_byte_ms": &l.FirstByteMs} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		if *into, err = strconv.ParseInt(value, 10, 64); err != nil {
			return accessLine{}, false, fmt.Errorf("a request line whose %s %q does not read", key, value)
		}
	}
	if value, ok := fields["aborted"]; ok {
		if l.Aborted, err = parseAborted(value); err != nil {
			return accessLine{}, false, fmt.Errorf("a request line whose aborted %q does not read", value)
		}
	}
	_, l.Streamed = fields["stream_fetches"]
	_, l.FirstByte = fields["first_byte_ms"]
	_, holdStart := fields["stream_hold_start_ms"]
	_, hold := fields["stream_hold_ms"]
	l.Held = holdStart && hold
	return l, true, nil
}

// readAccessLog reads every request line of r whose time is in [from, to]; a zero bound is no
// bound. It refuses the log at the first request line it cannot read, naming the line's number.
func readAccessLog(r io.Reader, from, to time.Time) ([]accessLine, error) {
	var lines []accessLine
	scanner := bufio.NewScanner(r)
	// A request line is a few hundred bytes; other lines of Dispatch's log (a panic's stack, a
	// long refusal) can be far longer, and must not end the read.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for n := 1; scanner.Scan(); n++ {
		l, ok, err := parseAccessLine(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if !ok || (!from.IsZero() && l.At.Before(from)) || (!to.IsZero() && l.At.After(to)) {
			continue
		}
		lines = append(lines, l)
	}
	return lines, scanner.Err()
}

// routeReport is one route's row of the report: what the generator offered it (-1 when no
// summary.json says), what Dispatch served, and its verdict when the report judges. Its
// percentiles and Slow are of each line's judged time (accessLine.judgedMs), and Faults counts the
// lines that are a 5xx by accessLine.fault.
type routeReport struct {
	Route     string   `json:"route"`
	Offered   int      `json:"offered"`
	Completed int      `json:"completed"`
	P50Ms     int64    `json:"p50_ms"`
	P95Ms     int64    `json:"p95_ms"`
	P99Ms     int64    `json:"p99_ms"`
	Slow      int      `json:"slow"`
	Faults    int      `json:"faults_5xx"`
	Refused   int      `json:"refused_4xx"`
	Left      int      `json:"client_left_499"`
	Failures  []string `json:"failures,omitempty"`
}

// reportRoute is the row of route from its lines, every one of which is the route's.
func reportRoute(route string, lines []accessLine, offered int) routeReport {
	r := routeReport{Route: route, Offered: offered, Completed: len(lines)}
	judged := make([]int64, len(lines))
	for i, l := range lines {
		judged[i] = l.judgedMs()
		if judged[i] >= slowRequestMs {
			r.Slow++
		}
		switch {
		case l.fault():
			r.Faults++
		case l.Status == accesslog.StatusClientClosed:
			r.Left++
		case l.Status >= 400:
			r.Refused++
		}
	}
	p := percentilesOf(judged)
	r.P50Ms, r.P95Ms, r.P99Ms = p.P50, p.P95, p.P99
	return r
}

// judge sets the route's failures against the read limits: its p95 and p99, its 5xx answers, a
// route that served less than limitServedShare of what it was offered (an offer of -1 is not
// known and not judged), a route that served nothing, and a route that refused requests (4xx),
// which then measured a refusal rather than the read it was to serve.
func (r *routeReport) judge() {
	r.Failures = nil
	if r.Completed == 0 {
		r.Failures = append(r.Failures, "no request of the route was served")
		return
	}
	if r.P95Ms > limitP95Ms {
		r.Failures = append(r.Failures, fmt.Sprintf("p95 %d ms is over %d ms", r.P95Ms, limitP95Ms))
	}
	if r.P99Ms > limitP99Ms {
		r.Failures = append(r.Failures, fmt.Sprintf("p99 %d ms is over %d ms", r.P99Ms, limitP99Ms))
	}
	if r.Faults*limitFaultsPer > r.Completed {
		r.Failures = append(r.Failures, fmt.Sprintf("%d 5xx in %d is over 1 in %d", r.Faults, r.Completed, limitFaultsPer))
	}
	if r.Offered >= 0 && float64(r.Completed) < limitServedShare*float64(r.Offered) {
		r.Failures = append(r.Failures, fmt.Sprintf("served %d of %d offered, under %.0f%%: the route was not driven at its rate", r.Completed, r.Offered, limitServedShare*100))
	}
	if r.Refused > 0 {
		r.Failures = append(r.Failures, fmt.Sprintf("%d requests were refused (4xx), which measure a refusal and not the route", r.Refused))
	}
}

// offeredCell is the row's offered count as a cell of the report, "-" when not known.
func (r *routeReport) offeredCell() string {
	if r.Offered < 0 {
		return "-"
	}
	return strconv.Itoa(r.Offered)
}

// verdict is the row's verdict as a cell of the report: pass, or each failure after FAIL.
func (r *routeReport) verdict() string {
	if len(r.Failures) == 0 {
		return "pass"
	}
	return "FAIL: " + strings.Join(r.Failures, "; ")
}

// dispatchRoute is the route pattern among patterns that serves a request of the route-mix path
// template: the pattern with as many segments as the template's path (its query left out), each of
// its literal segments equal to the template's, and each wildcard ({name}) standing for whatever
// the template has there, a placeholder of the mix or a literal key such as the list seed's issue.
// Of several, the one with the most literal segments serves it, as Go's ServeMux takes the most
// specific pattern. A template whose segment is a placeholder matches no literal segment: the
// placeholder can be any value.
func dispatchRoute(template string, patterns []string) (string, bool) {
	path, _, _ := strings.Cut(template, "?")
	segments := strings.Split(path, "/")
	best, bestLiterals := "", -1
	for _, pattern := range patterns {
		parts := strings.Split(pattern, "/")
		if len(parts) != len(segments) {
			continue
		}
		literals := 0
		matched := true
		for i, part := range parts {
			if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
				matched = segments[i] != ""
			} else {
				matched = part == segments[i]
				literals++
			}
			if !matched {
				break
			}
		}
		if matched && (literals > bestLiterals || (literals == bestLiterals && pattern < best)) {
			best, bestLiterals = pattern, literals
		}
	}
	return best, bestLiterals >= 0
}

// summaryOffered reads from a step's summary.json what the generator sent on each route in the
// window, requests.routes.<route name>.count, and what a paging or changed_after line's answers did
// to its pager or its cursor there, requests.routes.<route name>.cursor (cursorSummary), which a
// route with neither does not hold; the route name is the route mix's "<caller> GET <template>".
func summaryOffered(path string) (offered map[string]int, pagers map[string]*cursorSummary, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var summary struct {
		Requests struct {
			Routes map[string]struct {
				Count  int            `json:"count"`
				Cursor *cursorSummary `json:"cursor"`
				Values map[string]struct {
					Count  int            `json:"count"`
					Cursor *cursorSummary `json:"cursor"`
				} `json:"values"`
			} `json:"routes"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(b, &summary); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	offered = make(map[string]int, len(summary.Requests.Routes))
	pagers = map[string]*cursorSummary{}
	for name, r := range summary.Requests.Routes {
		offered[name] = r.Count
		if r.Cursor != nil {
			pagers[name] = r.Cursor
		}
		for value, row := range r.Values {
			key := name + "/" + value
			offered[key] = row.Count
			if row.Cursor != nil {
				pagers[key] = row.Cursor
			}
		}
	}
	return offered, pagers, nil
}

// accessReport is the report of a log: one row for each Dispatch route the mix names, in the
// mix's order, each with the offers of every mix route it serves; without a mix, one row for every
// route of the log, in name order, none of them offered. A mix route that no logged pattern serves
// is a row of its own under its path, served nothing. offered is nil when no summary.json was read.
func accessReport(lines []accessLine, mix *routeMix, offered map[string]int) []routeReport {
	byRoute := map[string][]accessLine{}
	for _, l := range lines {
		byRoute[l.routeKey()] = append(byRoute[l.routeKey()], l)
	}
	var order []string
	offers := map[string]int{}
	if mix == nil {
		for route := range byRoute {
			order = append(order, route)
		}
		slices.Sort(order)
	} else {
		patterns := map[string][]string{}
		for route := range byRoute {
			method, pattern, _ := strings.Cut(route, " ")
			patterns[method] = append(patterns[method], pattern)
		}
		for _, rt := range mix.Routes {
			route := "GET " + strings.SplitN(rt.Template, "?", 2)[0]
			if pattern, ok := dispatchRoute(rt.Template, patterns["GET"]); ok {
				route = "GET " + pattern
			}
			if !slices.Contains(order, route) {
				order = append(order, route)
			}
			offers[route] += offered[rt.Name]
		}
	}
	rows := make([]routeReport, 0, len(order))
	for _, route := range order {
		known := -1
		if offered != nil {
			known = offers[route]
		}
		rows = append(rows, reportRoute(route, byRoute[route], known))
	}
	return rows
}

// writeAccessReport prints the rows as a Markdown table, with each row's verdict when judged, and
// answers the error of the write to w.
func writeAccessReport(w io.Writer, rows []routeReport, judged bool) error {
	head := []string{"route", "offered", "completed", "p50 ms", "p95 ms", "p99 ms", "≥ 1 s", "5xx", "4xx", "499"}
	rule := []string{"---", "---:", "---:", "---:", "---:", "---:", "---:", "---:", "---:", "---:"}
	if judged {
		head, rule = append(head, "verdict"), append(rule, "---")
	}
	var md markdown
	md.row(head...)
	md.row(rule...)
	for _, r := range rows {
		cells := []string{"`" + r.Route + "`", r.offeredCell(), strconv.Itoa(r.Completed),
			strconv.FormatInt(r.P50Ms, 10), strconv.FormatInt(r.P95Ms, 10), strconv.FormatInt(r.P99Ms, 10),
			strconv.Itoa(r.Slow), strconv.Itoa(r.Faults), strconv.Itoa(r.Refused), strconv.Itoa(r.Left)}
		if judged {
			cells = append(cells, r.verdict())
		}
		md.row(cells...)
	}
	_, err := io.WriteString(w, md.String())
	return err
}

// runAccessLog is `loadgen accesslog`: the report of Dispatch's access log over a window, for
// each route of a route mix (README.md, "The access-log report"), and the issue list's report for
// a mix that names its forms or under -issue-list (issueListVerdict).
func runAccessLog(args []string) error {
	fs := flag.NewFlagSet("accesslog", flag.ExitOnError)
	logPath := fs.String("log", "", "Dispatch's log: a step's dispatch.log, or production's textPayload lines (required)")
	fromFlag := fs.String("from", "", "the window's start, RFC 3339 (a step's meta.json window_start); default: the log's first line")
	toFlag := fs.String("to", "", "the window's end, RFC 3339 (a step's meta.json window_end); default: the log's last line")
	mixPath := fs.String("mix", "", "the route mix whose routes the report gives, each Dispatch route once (default: every route of the log); a mix that names a form of the issue list (a line with an encoding, routes-INFRA-7548.txt) gives the issue list's report")
	summaryPath := fs.String("summary", "", "the step's summary.json, whose requests.routes.<route name>.count, every request the generator sent on a line of the mix in the window, is what that line offered its Dispatch route and, in the issue list's report, its form, its filter, the list of one priority and the size classes of its form's answers; with -v2-forms, its requests.routes.<route name>.cursor is what each form's answers did to its pager over the window (default: offers and pagers not known)")
	samplesPath := fs.String("samples", "", "the step's samples.json, whose in-window CPU ticks of Postgres give the issue list's report the stack's Postgres cores: their mean over the window and their highest mean over a whole minute (default: not known); the issue list's report alone reads it")
	issueList := fs.Bool("issue-list", false, "give the issue list's report (dispatch://INFRA-7548) with no mix of its forms, as over production's log: its routes, the list of one priority by advances_form, the /api/v2 filters by query_keys, the size classes of GET /api/v1/issues and the streams")
	expectHead := fs.Bool("expect-head", false, "judge the issue list's run as the head's: a form whose answers streamed (stream_fetches) fails on any 499, since no client of the run closes a request (default: the base's, whose 499 answers are counted and not judged)")
	v2Forms := fs.Bool("v2-forms", false, "give the issue list's report of a -mix of /api/v2 forms alone (routes-INFRA-7548-v2-tenfold.txt, c-v2-tenfold): the /api/v2 routes, the filters and the forms, with no size class and no list of one priority, each row over the whole window and, beside it, over the window's last 5 minutes alone (to -to, or to the log's last line), with -summary each form's pages, last pages and pager faults over the whole window, and under -judge each form judged on the read limits as a route is over both, but for the served share over the last 5 minutes, whose offers summary.json does not count, and with -summary failed where its pager reached no last page in the window; a mix with a line of GET /api/v1/issues is refused")
	visibilityPath := fs.String("visibility", "", "with -v2-forms, the readings of the all-visible share of issues right after the start state's updates (or where the base side skipped them: the reading \""+visibilitySkipped+"\"), at the window's start and at its end, one JSON line each (job/issue-list-run.sh's visibility/readings.jsonl: reading, at, relpages, relallvisible, autovacuum_count and tries, the tries its analyze of issues took), which the report gives with the autovacuum runs on issues from the first reading to the window's start and in the window, and under -judge the visibility recovery of issues as a verdict of its own: at least 50% of its heap pages not all-visible at the reading after the updates, at least one autovacuum of issues from that reading to the window's start, and at least 90% of its heap pages all-visible at the window's start, which a skipped start state is not judged on. Under -judge it refuses a reading at the window's start whose analyze took more than one try, since it waited for an autovacuum, or that gives no tries, and, under -expect-head, a skipped start state (default: none)")
	judge := fs.Bool("judge", false, "judge each route on the read limits (p95 at most 300 ms and p99 at most 1,000 ms of each line's first_byte_ms where it carries one, else its elapsed_ms; at most one 5xx in 1,000, a line with aborted=true counted a 5xx; and served at least 95% of what was offered) and exit 1 when one fails. The issue list's report judges its routes, the list of one priority and the filters so, fails a route, filter, size class or form with no line (unmeasured), and fails a run whose share of requests in a size class of GET /api/v1/issues is off production's by more than the smaller of 1 point and a fifth of production's share, of which it then reports the shares and no latency; the /api/v2 forms' report judges too each form's pager (-summary) and the visibility recovery of issues (-visibility), each a verdict of its own")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *logPath == "" {
		return errors.New("-log is required")
	}
	var from, to time.Time
	var err error
	if *fromFlag != "" {
		if from, err = time.Parse(time.RFC3339Nano, *fromFlag); err != nil {
			return fmt.Errorf("-from: %w", err)
		}
	}
	if *toFlag != "" {
		if to, err = time.Parse(time.RFC3339Nano, *toFlag); err != nil {
			return fmt.Errorf("-to: %w", err)
		}
	}
	var mix *routeMix
	if *mixPath != "" {
		m, err := loadRouteMix(*mixPath)
		if err != nil {
			return err
		}
		mix = &m
	}
	listReport := *issueList || mixNamesAForm(mix)
	if !listReport && (*samplesPath != "" || *expectHead || *v2Forms) {
		return errors.New("-samples, -expect-head and -v2-forms are read by the issue list's report alone: give -issue-list, or a -mix that names a form of the issue list")
	}
	if *visibilityPath != "" && !*v2Forms {
		return errors.New("-visibility is read by the /api/v2 forms' report alone: give -v2-forms")
	}
	var offered map[string]int
	var pagers map[string]*cursorSummary
	if *summaryPath != "" {
		if offered, pagers, err = summaryOffered(*summaryPath); err != nil {
			return err
		}
	}
	var samples []sample
	if *samplesPath != "" {
		if samples, err = readSamples(*samplesPath); err != nil {
			return err
		}
	}
	f, err := os.Open(*logPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines, err := readAccessLog(f, from, to)
	if err != nil {
		return fmt.Errorf("%s: %w", *logPath, err)
	}
	window := "the whole log"
	if !from.IsZero() || !to.IsZero() {
		window = fmt.Sprintf("%s to %s", *fromFlag, *toFlag)
	}
	if listReport {
		rep, err := issueListReportOf(lines, mix, offered)
		if err != nil {
			return err
		}
		if *v2Forms {
			if err := rep.keepV2Forms(mix); err != nil {
				return err
			}
			if err := rep.withLastSpan(lines, mix, to); err != nil {
				return err
			}
			if offered != nil {
				rep.withPagers(mix, pagers)
			}
			if *visibilityPath != "" {
				if err := rep.withVisibility(*visibilityPath); err != nil {
					return err
				}
				if *judge {
					if err := rep.refuseVisibility(*expectHead); err != nil {
						return err
					}
				}
			}
		}
		rep.coresFrom(samples, *samplesPath != "")
		fmt.Printf("Dispatch's access log %s, %s: %d request lines\n\n", *logPath, window, len(lines))
		return issueListVerdict(os.Stdout, &rep, *judge, *expectHead, offered != nil)
	}
	rows := accessReport(lines, mix, offered)
	failed := 0
	if *judge {
		for i := range rows {
			rows[i].judge()
			if len(rows[i].Failures) > 0 {
				failed++
			}
		}
	}
	fmt.Printf("Dispatch's access log %s, %s: %d request lines\n\n", *logPath, window, len(lines))
	if err := writeAccessReport(os.Stdout, rows, *judge); err != nil {
		return err
	}
	if !*judge {
		return nil
	}
	if offered == nil {
		fmt.Println("\nNo summary.json was given, so no route's offered count is known and none is judged on it.")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d routes fail the read limits", failed, len(rows))
	}
	fmt.Printf("\nPASS: every one of %d routes meets the read limits\n", len(rows))
	return nil
}
