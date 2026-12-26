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

const (
	limitFaultsPer    = 1000
	limitServedShare  = 0.95
	statusFaultLowest = 500
)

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

func (l accessLine) routeKey() string { return l.Method + " " + l.Route }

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

func parseAccessLine(line string) (accessLine, bool, error) {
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

func readAccessLog(r io.Reader, from, to time.Time) ([]accessLine, error) {
	var lines []accessLine
	scanner := bufio.NewScanner(r)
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
	if len(elapsed) > 0 {
		slices.Sort(elapsed)
		r.P50Ms, r.P95Ms, r.P99Ms = nearestRank(elapsed, 50), nearestRank(elapsed, 95), nearestRank(elapsed, 99)
	}
	return r
}

func (r *routeReport) judge() {
	r.Failures = nil
	if r.Completed == 0 {
		r.Failures = append(r.Failures, "no request of the route was served")
		return
	}
	if r.P95Ms > latencyP95LimitMs {
		r.Failures = append(r.Failures, fmt.Sprintf("p95 %d ms is over %d ms", r.P95Ms, latencyP95LimitMs))
	}
	if r.P99Ms > latencyP99LimitMs {
		r.Failures = append(r.Failures, fmt.Sprintf("p99 %d ms is over %d ms", r.P99Ms, latencyP99LimitMs))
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

func summaryOffered(path string) (map[string]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var summary struct {
		Requests struct {
			Routes map[string]struct {
				Count *int `json:"count"`
			} `json:"routes"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(b, &summary); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	offered := make(map[string]int, len(summary.Requests.Routes))
	for name, r := range summary.Requests.Routes {
		if r.Count != nil {
			offered[name] = *r.Count
		}
	}
	return offered, nil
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
	if *judge && *summaryPath != "" && *mixPath == "" {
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
	var offered map[string]int
	if *summaryPath != "" {
		if offered, err = summaryOffered(*summaryPath); err != nil {
			return err
		}
	}
	if *judge && offered != nil {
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
