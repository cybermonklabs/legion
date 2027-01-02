package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

const (
	limitP95Ms        = 300
	limitP99Ms        = 1000
	limitFaultsPer    = 1000
	limitServedShare  = 0.95
	statusFaultLowest = 500
)

type accessLine struct {
	At                time.Time
	Method            string
	Route             string
	Path              string
	CallerKind        string
	Caller            string
	UserAgent         string
	Status            int
	ElapsedMs         int64
	Bytes             int64
	DBMs              int64
	DBCalls           int64
	DBWaitMs          int64
	RosterWaitMs      int64
	Credential        string
	SearchKey         string
	SearchShape       string
	QueryKeys         string
	AdvancesForm      string
	Streamed          bool
	StreamFetches     int64
	Held              bool
	StreamHoldStartMs int64
	StreamHoldMs      int64
	FirstByte         bool
	FirstByteMs       int64
	ToLastByte        bool
	StreamEnd         string
	Aborted           bool
	PageKnown         bool
	PageOffset        int64
	PageTotal         int64
	PageLimit         int64
}

func (l accessLine) routeKey() string { return l.Method + " " + l.Route }

func (l accessLine) toFirstByte() bool { return l.FirstByte && !l.ToLastByte }

func (l accessLine) started() time.Time {
	return l.At.Add(-time.Duration(l.ElapsedMs) * time.Millisecond)
}

func (l accessLine) judgedMs() int64 {
	if l.toFirstByte() {
		return l.FirstByteMs
	}
	return l.ElapsedMs
}

func (l accessLine) fault() bool { return l.Status >= statusFaultLowest || l.Aborted }

func parseAborted(value string) (bool, error) { return strconv.ParseBool(value) }

func isJSONLine(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "{") }

func jsonFields(line, message string) (map[string]string, error) {
	read, err := dispatchlog.CloudLineOrPayload(line)
	if err != nil {
		if older, olderErr := dispatchlog.SlogJSONLine(line); olderErr == nil {
			return fieldsOf(older), nil
		}
		if whole := read.Raw != ""; !whole || read.Message == message {
			return nil, err
		}
	}
	return fieldsOf(read), nil
}

// fieldsOf leaves out an object, a list and a null: no reader here takes one, and a refusal that
// quoted it could name a person.
func fieldsOf(read dispatchlog.Line) map[string]string {
	fields := make(map[string]string, len(read.Attrs)+1)
	for name, value := range read.Attrs {
		switch value.(type) {
		case map[string]any, []any, nil:
			continue
		}
		fields[name], _ = read.Field(name)
	}
	if read.Message != "" {
		fields["msg"] = read.Message
	}
	return fields
}

func looseLineFields(line string) (map[string]string, error) {
	if isJSONLine(line) {
		return jsonFields(strings.TrimSpace(line), accesslog.Message)
	}
	fields := openDocsParseLogfmt(line)
	if fields["msg"] != accesslog.Message && dispatchlog.HasRawMessage(line, accesslog.Message) {
		return nil, errors.New("a request line that lost its front, or that lies behind another writer's text")
	}
	return fields, nil
}

func lineFields(line, message string) (map[string]string, error) {
	line = strings.TrimSpace(line)
	if isJSONLine(line) {
		return jsonFields(line, message)
	}
	read, err := dispatchlog.TextLine(line)
	if err != nil {
		return nil, err
	}
	return fieldsOf(read), nil
}

func parseAccessLine(line string) (accessLine, bool, error) {
	if !strings.Contains(line, `"`+accesslog.Message+`"`) {
		return accessLine{}, false, nil
	}
	fields, err := lineFields(line, accesslog.Message)
	if err != nil {
		return accessLine{}, false, err
	}
	if fields["msg"] != accesslog.Message {
		return accessLine{}, false, nil
	}
	l := accessLine{Method: fields["method"], Route: fields["route"], Path: fields["path"],
		CallerKind: fields["caller_kind"], Caller: fields["caller"], UserAgent: fields["user_agent"], Credential: fields["credential"],
		SearchKey: fields["search_key"], SearchShape: fields["search_shape"], QueryKeys: fields["query_keys"],
		AdvancesForm: fields["advances_form"], StreamEnd: fields["stream_end"]}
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
	for _, number := range accessLineNumbers {
		value, ok := fields[number.key]
		if !ok {
			continue
		}
		if *number.at(&l), err = strconv.ParseInt(value, 10, 64); err != nil {
			return accessLine{}, false, fmt.Errorf("a request line whose %s %q does not read", number.key, value)
		}
	}
	if value, ok := fields["aborted"]; ok {
		if l.Aborted, err = parseAborted(value); err != nil {
			return accessLine{}, false, fmt.Errorf("a request line whose aborted %q does not read", value)
		}
	}
	_, l.Streamed = fields["stream_fetches"]
	_, l.FirstByte = fields["first_byte_ms"]
	l.ToLastByte = l.routeKey() == "GET /api/v1/projects/{key}/artifacts"
	_, holdStart := fields["stream_hold_start_ms"]
	_, hold := fields["stream_hold_ms"]
	l.Held = holdStart && hold
	return l, true, nil
}

var accessLineNumbers = []struct {
	key string
	at  func(*accessLine) *int64
}{
	{"elapsed_ms", func(l *accessLine) *int64 { return &l.ElapsedMs }},
	{"bytes", func(l *accessLine) *int64 { return &l.Bytes }},
	{"db_ms", func(l *accessLine) *int64 { return &l.DBMs }},
	{"db_calls", func(l *accessLine) *int64 { return &l.DBCalls }},
	{"db_wait_ms", func(l *accessLine) *int64 { return &l.DBWaitMs }},
	{"roster_wait_ms", func(l *accessLine) *int64 { return &l.RosterWaitMs }},
	{"stream_fetches", func(l *accessLine) *int64 { return &l.StreamFetches }},
	{"stream_hold_start_ms", func(l *accessLine) *int64 { return &l.StreamHoldStartMs }},
	{"stream_hold_ms", func(l *accessLine) *int64 { return &l.StreamHoldMs }},
	{"first_byte_ms", func(l *accessLine) *int64 { return &l.FirstByteMs }},
}

func logScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	return scanner
}

func sharedPoolOf(logPath string, to time.Time) (connections int, err error) {
	f, err := os.Open(logPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var newest time.Time
	scanner := logScanner(f)
	for n := 1; scanner.Scan(); n++ {
		if !strings.Contains(scanner.Text(), `"`+accesslog.RolesMessage+`"`) {
			continue
		}
		fields, err := lineFields(scanner.Text(), accesslog.RolesMessage)
		if err != nil {
			return 0, fmt.Errorf("%s: line %d: %w", logPath, n, err)
		}
		if fields["msg"] != accesslog.RolesMessage {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			return 0, fmt.Errorf("%s: line %d: a process's start whose time %q does not read: %w", logPath, n, fields["time"], err)
		}
		if at.Before(newest) || (!to.IsZero() && at.After(to)) {
			continue
		}
		started, err := roles.Parse(fields["roles"])
		if err != nil {
			return 0, fmt.Errorf("%s: line %d: a process's start whose roles do not read: %w", logPath, n, err)
		}
		if !started.Has(roles.API) {
			continue
		}
		newest = at
		if connections, err = strconv.Atoi(fields["shared"]); err != nil {
			return 0, fmt.Errorf("%s: line %d: a process's start whose shared pool %q does not read", logPath, n, fields["shared"])
		}
		if started.Has(roles.Worker) {
			connections -= dispatchIndexBuildConnections
		}
	}
	return connections, scanner.Err()
}

func sharedPoolText(connections int) string {
	if connections == 0 {
		return fmt.Sprintf("%d connections by default: the log names no size", dispatchSharedPool)
	}
	return fmt.Sprintf("%d connections", connections)
}

func readAccessLog(r io.Reader, from, to time.Time) ([]accessLine, error) {
	var lines []accessLine
	scanner := logScanner(r)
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

func (r *routeReport) offeredCell() string {
	if r.Offered < 0 {
		return "-"
	}
	return strconv.Itoa(r.Offered)
}

func (r *routeReport) verdict() string {
	if len(r.Failures) == 0 {
		return "pass"
	}
	return "FAIL: " + strings.Join(r.Failures, "; ")
}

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

func summaryOffered(path string) (offered map[string]int, pagers map[string]*cursorSummary, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var summary struct {
		Requests struct {
			Routes map[string]struct {
				Count  *int           `json:"count"`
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
		if r.Count != nil {
			offered[name] = *r.Count
		}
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
			if count, ok := offered[rt.Name]; !ok {
				offers[route] = -1
			} else if offers[route] >= 0 {
				offers[route] += count
			}
		}
	}
	rows := make([]routeReport, 0, len(order))
	for _, route := range order {
		known := -1
		if mix != nil && offered != nil {
			known = offers[route]
		}
		rows = append(rows, reportRoute(route, byRoute[route], known))
	}
	return rows
}

func unreadRoutes(lines []accessLine, rows []routeReport) string {
	counts := map[string]int{}
	for _, l := range lines {
		counts[l.routeKey()]++
	}
	for _, r := range rows {
		delete(counts, r.Route)
	}
	var unread []string
	for _, route := range slices.Sorted(maps.Keys(counts)) {
		unread = append(unread, fmt.Sprintf("`%s` %d", route, counts[route]))
	}
	return strings.Join(unread, ", ")
}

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

func runV1Forms(logPath string, mix *routeMix, summaryPath, countsPath, samplesPath string, from, to time.Time) error {
	if mix == nil || summaryPath == "" || countsPath == "" || from.IsZero() || !to.After(from) {
		return errors.New("-v1-forms needs -mix, -summary, -counts, and a window from -from to a later -to")
	}
	sent, err := readSummaryReads(summaryPath)
	if err != nil {
		return err
	}
	counts, err := readFormCounts(countsPath)
	if err != nil {
		return err
	}
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines, err := readAccessLog(f, from, time.Time{})
	if err != nil {
		return fmt.Errorf("%s: %w", logPath, err)
	}
	rep, err := v1FormsReportOf(lines, mix, sent, counts, from, to)
	if err != nil {
		return err
	}
	if rep.sharedPool, err = sharedPoolOf(logPath, to); err != nil {
		return err
	}
	rep.coresWhy = "no samples.json was given"
	if samplesPath != "" {
		samples, err := readSamples(samplesPath)
		if err != nil {
			return err
		}
		rep.coresWhy = ""
		if rep.cores, err = postgresCoresOf(samples); err != nil {
			rep.coresWhy = err.Error()
		}
	}
	return rep.write(os.Stdout)
}

func runAccessLog(args []string) error {
	fs := newCommandFlagSet("accesslog", "-log <path> [flags]",
		"Reports each route's offered and completed counts, the p50, p95 and p99 of its judged times, its answers of 1 s or more and its 5xx count from Dispatch's access log.\nWith -issue-list, or a mix of the issue list's forms, it writes the issue list's report. -judge holds each route to the read limits and exits 1 on one that fails.")
	logPath := fs.String("log", "", "Dispatch's log: a step's dispatch.log, or production's jsonPayload or textPayload lines, one to a line (required)")
	fromFlag := fs.String("from", "", "the window's start, RFC 3339 (a step's meta.json window_start); default: the log's first line")
	toFlag := fs.String("to", "", "the window's end, RFC 3339 (a step's meta.json window_end); default: the log's last line")
	mixPath := fs.String("mix", "", "the route mix whose routes the report gives, each Dispatch route once, with the log's other routes named and counted under it (default: every route of the log); a mix that names a form of the issue list (a line with an encoding, routes-INFRA-7548.txt) gives the issue list's report")
	summaryPath := fs.String("summary", "", "the step's summary.json, whose requests.routes.<route name>.count, every request the generator sent on a line of the mix in the window, is what that line offered its Dispatch route and, in the issue list's report, its form, its filter, the list of one priority and the size classes of its form's answers; with -v2-forms, its requests.routes.<route name>.cursor is what each form's answers did to its pager over the window (default: offers and pagers not known)")
	samplesPath := fs.String("samples", "", "the step's samples.json, whose in-window CPU ticks of Postgres give the issue list's report the stack's Postgres cores: their mean over the window and their highest mean over a whole minute (default: not known); the issue list's report alone reads it")
	issueList := fs.Bool("issue-list", false, "give the issue list's report (dispatch://INFRA-7548) with no mix of its forms, as over production's log: its routes, the list of one priority by advances_form, the /api/v2 filters by query_keys, the size classes of GET /api/v1/issues and the streams")
	expectHead := fs.Bool("expect-head", false, "judge the issue list's run as the head's: a form whose answers streamed (stream_fetches) fails on any 499, since no client of the run closes a request (default: the base's, whose 499 answers are counted and not judged)")
	v2Forms := fs.Bool("v2-forms", false, "give the issue list's report of a -mix of /api/v2 forms alone (routes-INFRA-7548-v2-tenfold.txt, c-v2-tenfold): the /api/v2 routes, the filters and the forms, with no size class and no list of one priority, each row over the whole window and, beside it, over the window's last 5 minutes alone (to -to, or to the log's last line), with -summary each form's pages, last pages and pager faults over the whole window, and under -judge each form judged on the read limits as a route is over both, but for the served share over the last 5 minutes, whose offers summary.json does not count, and with -summary failed where its pager reached no last page in the window; a mix with a line of GET /api/v1/issues is refused")
	groupWarmup := fs.Duration("group-warmup", 0, "with -v2-forms and a -mix whose rows run in groups (a row's group=<n>), each group's warm-up, as loadgen run -group-warmup ran it: -from and -to are the measured window, from group 1's judged start to the last group's judged end, and each group's judged minutes are the window less the later groups' warm-ups, over the groups, each after its warm-up; no line of a warm-up counts on any row, each route, filter and form with no group is judged over the groups' judged minutes together and over the window's last 5 minutes, and each form of a group over its group's judged minutes and their last 5 minutes, in a table of its own (default 0)")
	visibilityPath := fs.String("visibility", "", "with -v2-forms, the readings of the all-visible share of issues right after the start state's updates (or where the base side skipped them: the reading \""+visibilitySkipped+"\"), at the window's start and at its end, one JSON line each (job/issue-list-run.sh's visibility/readings.jsonl: reading, at, relpages, relallvisible, autovacuum_count and tries, the tries its analyze of issues took), which the report gives with the autovacuum runs on issues from the first reading to the window's start and in the window, and under -judge the visibility recovery of issues as a verdict of its own: at least 50% of its heap pages not all-visible at the reading after the updates, at least one autovacuum of issues from that reading to the window's start, and at least 90% of its heap pages all-visible at the window's start, which a skipped start state is not judged on. Under -judge it refuses a reading at the window's start whose analyze took more than one try, since it waited for an autovacuum, or that gives no tries, and, under -expect-head, a skipped start state (default: none)")
	v1Forms := fs.Bool("v1-forms", false, "give the report of a -mix whose every row names "+wholeWord+" (routes-INFRA-7548-v1-tenfold.txt, c-v1-tenfold): each form of GET /api/v1/issues over the reads that started in the window, each to its end, the route over the window and over its last 5 minutes, the readers of those 5 minutes apart, their waits for a connection, the streams' cost, and one verdict line for each rule, exiting 1 when one fails; it takes -from, -to, -mix, -summary and -counts, and reads no -judge")
	countsPath := fs.String("counts", "", "with -v1-forms, each form's issues as SQL counts them for its filters, one line each: the form, a tab and the count")
	judge := fs.Bool("judge", false, "judge each route on the read limits (p95 at most 300 ms and p99 at most 1,000 ms of each line's first_byte_ms where it carries one, else its elapsed_ms, with GET /api/v1/projects/{key}/artifacts always using elapsed_ms; at most one 5xx in 1,000, a line with aborted=true counted a 5xx; and served at least 95% of what was offered) and exit 1 when one fails. The issue list's report judges its routes, the list of one priority and the filters so, fails a route, filter, size class or form with no line (unmeasured), and fails a run whose share of requests in a size class of GET /api/v1/issues is off production's by more than the smaller of 1 point and a fifth of production's share, of which it then reports the shares and no latency; the /api/v2 forms' report judges too each form's pager (-summary) and the visibility recovery of issues (-visibility), each a verdict of its own")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *logPath == "" {
		return errors.New("-log is required")
	}
	if *judge && !*issueList && *summaryPath != "" && *mixPath == "" {
		return errors.New("-judge with -summary requires -mix to map the offered counts to Dispatch routes")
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
	if *v1Forms {
		return runV1Forms(*logPath, mix, *summaryPath, *countsPath, *samplesPath, from, to)
	}
	if *countsPath != "" {
		return errors.New("-counts is read by the /api/v1 forms' report alone: give -v1-forms")
	}
	listReport := *issueList || mixNamesAForm(mix)
	if !listReport && (*samplesPath != "" || *expectHead || *v2Forms) {
		return errors.New("-samples, -expect-head and -v2-forms are read by the issue list's report alone: give -issue-list, or a -mix that names a form of the issue list")
	}
	if *visibilityPath != "" && !*v2Forms {
		return errors.New("-visibility is read by the /api/v2 forms' report alone: give -v2-forms")
	}
	if *groupWarmup != 0 && (!*v2Forms || mix == nil || mix.groupCount() == 0) {
		return errors.New("-group-warmup is read by the /api/v2 forms' report of a -mix whose rows run in groups alone: give -v2-forms and such a -mix")
	}
	if *groupWarmup < 0 {
		return errors.New("-group-warmup must be 0 or more")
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
	if *judge && !listReport && offered != nil {
		for _, rt := range mix.Routes {
			if _, ok := offered[rt.Name]; !ok {
				return fmt.Errorf("-summary holds no offered count for mix route %q", rt.Name)
			}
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
		report := issueListReportOf
		if *v2Forms {
			report = func(lines []accessLine, mix *routeMix, offered map[string]int) (issueListReport, error) {
				return v2FormsReportOf(lines, mix, offered, from, to, *groupWarmup)
			}
		}
		rep, err := report(lines, mix, offered)
		if err != nil {
			return err
		}
		if *v2Forms {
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
		if rep.SharedPool, err = sharedPoolOf(*logPath, to); err != nil {
			return err
		}
		rep.coresFrom(samples, *samplesPath != "")
		fmt.Printf("Dispatch's access log %s, %s: %d request lines\n\n", *logPath, window, len(lines))
		return issueListVerdict(os.Stdout, &rep, *judge, *expectHead, offered != nil)
	}
	rows := accessReport(lines, mix, offered)
	if *judge && (len(rows) == 0 || len(lines) == 0) {
		return errors.New("cannot judge an empty route set: no request lines fall in the selected window")
	}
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
	if unread := unreadRoutes(lines, rows); unread != "" {
		fmt.Printf("\nNot read, as no line of the mix names the route: %s\n", unread)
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
