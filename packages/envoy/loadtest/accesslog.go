package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The read limits of c-limits (dispatch://INFRA-7293, R3): a route's p95 of elapsed_ms at most
// 300 ms and its p99 at most 1,000 ms, at most one 5xx answer in 1,000, and a route that served
// fewer than 95% of the requests the generator offered it was not driven at its rate.
const (
	limitP95Ms        = 300
	limitP99Ms        = 1000
	limitFaultsPer    = 1000
	limitServedShare  = 0.95
	slowRequestMs     = 1000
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
	Aborted      bool
}

// routeKey is the line's route as the report keys it: its method and its route pattern.
func (l accessLine) routeKey() string { return l.Method + " " + l.Route }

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
// request line that lacks a field every request line carries, or whose number does not read, is
// an error that names the field: a reader that skipped it would count fewer requests than the
// route served.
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
		CallerKind: fields["caller_kind"], Caller: fields["caller"], Credential: fields["credential"],
		SearchKey: fields["search_key"], SearchShape: fields["search_shape"], Aborted: fields["aborted"] == "true"}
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
	return l, true, nil
}

// accessLineNumbers are the whole-number fields of a request line, in the order Dispatch's access
// log writes them, each with where parseAccessLine stores it: one list for every line, read in
// order, so a line with two fields that do not read is refused naming the first.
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
// summary.json says), what Dispatch served, and its verdict when the report judges.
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

// nearestRank is the q quantile of sorted by nearest rank: the value at rank ceil(q·n), counted
// from one. Zero for no value.
func nearestRank(sorted []int64, q float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(q * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// reportRoute is the row of route from its lines, every one of which is the route's.
func reportRoute(route string, lines []accessLine, offered int) routeReport {
	r := routeReport{Route: route, Offered: offered, Completed: len(lines)}
	elapsed := make([]int64, len(lines))
	for i, l := range lines {
		elapsed[i] = l.ElapsedMs
		if l.ElapsedMs >= slowRequestMs {
			r.Slow++
		}
		switch {
		case l.Status >= statusFaultLowest:
			r.Faults++
		case l.Status == accesslog.StatusClientClosed:
			r.Left++
		case l.Status >= 400:
			r.Refused++
		}
	}
	slices.Sort(elapsed)
	r.P50Ms, r.P95Ms, r.P99Ms = nearestRank(elapsed, 0.50), nearestRank(elapsed, 0.95), nearestRank(elapsed, 0.99)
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

// summaryOffered reads what the generator sent on each route in the window from a step's
// summary.json: requests.routes.<route name>.count, the route name being the route mix's
// "<caller> GET <template>".
func summaryOffered(path string) (map[string]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var summary struct {
		Requests struct {
			Routes map[string]struct {
				Count int `json:"count"`
			} `json:"routes"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(b, &summary); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	offered := make(map[string]int, len(summary.Requests.Routes))
	for name, r := range summary.Requests.Routes {
		offered[name] = r.Count
	}
	return offered, nil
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

// writeAccessReport prints the rows as a Markdown table, with each row's verdict when judged, in
// one write, and answers that write's error.
func writeAccessReport(w io.Writer, rows []routeReport, judged bool) error {
	head := "| route | offered | completed | p50 ms | p95 ms | p99 ms | ≥ 1 s | 5xx | 4xx | 499 |"
	rule := "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |"
	if judged {
		head, rule = head+" verdict |", rule+" --- |"
	}
	var b strings.Builder
	b.WriteString(head + "\n" + rule + "\n")
	for _, r := range rows {
		offered := "-"
		if r.Offered >= 0 {
			offered = strconv.Itoa(r.Offered)
		}
		fmt.Fprintf(&b, "| `%s` | %s | %d | %d | %d | %d | %d | %d | %d | %d |", r.Route, offered, r.Completed,
			r.P50Ms, r.P95Ms, r.P99Ms, r.Slow, r.Faults, r.Refused, r.Left)
		if judged {
			verdict := "pass"
			if len(r.Failures) > 0 {
				verdict = "FAIL: " + strings.Join(r.Failures, "; ")
			}
			fmt.Fprintf(&b, " %s |", verdict)
		}
		b.WriteString("\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// runAccessLog is `loadgen accesslog`: the report of Dispatch's access log over a window, for
// each route of a route mix (README.md, "The access-log report").
func runAccessLog(args []string) error {
	fs := flag.NewFlagSet("accesslog", flag.ExitOnError)
	logPath := fs.String("log", "", "Dispatch's log: a step's dispatch.log, or production's textPayload lines (required)")
	fromFlag := fs.String("from", "", "the window's start, RFC 3339 (a step's meta.json window_start); default: the log's first line")
	toFlag := fs.String("to", "", "the window's end, RFC 3339 (a step's meta.json window_end); default: the log's last line")
	mixPath := fs.String("mix", "", "the route mix whose routes the report gives, each Dispatch route once (default: every route of the log)")
	summaryPath := fs.String("summary", "", "the step's summary.json, whose requests.routes counts are what the generator offered each route (default: offers not known)")
	judge := fs.Bool("judge", false, "judge each route on the read limits (p95 at most 300 ms, p99 at most 1,000 ms, at most one 5xx in 1,000, and served at least 95% of what was offered) and exit 1 when one fails")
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
	var offered map[string]int
	if *summaryPath != "" {
		if offered, err = summaryOffered(*summaryPath); err != nil {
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
	window := "the whole log"
	if !from.IsZero() || !to.IsZero() {
		window = fmt.Sprintf("%s to %s", *fromFlag, *toFlag)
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
