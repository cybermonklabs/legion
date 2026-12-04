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
)

const latencyDataBlock = "\n```json\n"

type latencyStats struct {
	Count, P50, P95, P99, Max, Slow                    int
	ServerErrors, Unavailable, Throttled, ClientErrors int
}

// The window file has the sent requests, including those that got no HTTP answer. Keep the
// match counts by mix line as well as the timings by server pattern: two lines that use the
// same pattern must not be able to hide a missing or misrouted request in either line.
type latencyWindowRoute struct {
	Sent    int
	Matched map[string]int
	Missing uint64 // first unmatched sequence, or zero if every sent request had a line
}

type latencyReport struct {
	Step   string
	Routes map[string]latencyStats
	Window map[string]latencyWindowRoute // nil only for a reduction without a window
}

func runServerLatency(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("server-latency", flag.ContinueOnError)
	fs.SetOutput(stderr)
	log := fs.String("log", "", "Dispatch's text access log")
	window := fs.String("window", "", "the step's window-requests.txt")
	routes := fs.String("routes", "", "file of required routes, one METHOD /pattern per line")
	mode := fs.String("subscribers", "judged", "judge subscriber routes or report them only (judged|reported)")
	out := fs.String("out", "", "write the Markdown report to this file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	noVerdict := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "server-latency: no verdict: %v\n", err)
		return 2
	}
	if fs.NArg() != 0 || *log == "" || *window == "" || *out == "" || !validSubscriberMode(*mode) {
		return noVerdict(errors.New("give -log, -window and -out; -subscribers takes judged or reported"))
	}
	required, err := requiredLatencyRoutes(*routes)
	if err != nil {
		return noVerdict(err)
	}
	seq, err := readLatencyWindow(*window)
	if err != nil {
		return noVerdict(err)
	}
	f, err := os.Open(*log)
	if err != nil {
		return noVerdict(err)
	}
	defer func() { _ = f.Close() }()
	report, err := reduceServerLatency(f, seq)
	if err != nil {
		return noVerdict(fmt.Errorf("%s: %w", *log, err))
	}
	for route := range required {
		if _, ok := report.Routes[route]; !ok {
			report.Routes[route] = latencyStats{}
		}
	}
	code := 0
	var md strings.Builder
	md.WriteString("# Dispatch server latency\n\n| Route | Count | p50 ms | p95 ms | p99 ms | Max ms | ≥1 s | 5xx | 503 | Verdict |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, route := range slices.Sorted(maps.Keys(report.Routes)) {
		s := report.Routes[route]
		decision := latencyDecision(route, s, reportOnly(route, *mode))
		writeLatencyCells(&md, route, s)
		fmt.Fprintf(&md, " %s |\n", decision)
		if strings.HasPrefix(decision, "fail:") {
			code = 1
		}
	}
	var missing error
	for _, name := range slices.Sorted(maps.Keys(report.Window)) {
		if n := report.Window[name].Missing; n != 0 {
			missing = fmt.Errorf("request %d (%s) has no request line", n, name)
			fmt.Fprintf(&md, "\nNo verdict for the window: %s.\n", missing)
			break
		}
	}
	md.WriteString(latencyDataBlock)
	if err := json.NewEncoder(&md).Encode(report); err != nil {
		return noVerdict(err)
	}
	md.WriteString("```\n")
	if err := os.WriteFile(*out, []byte(md.String()), 0o644); err != nil {
		return noVerdict(err)
	}
	if missing != nil {
		return noVerdict(missing)
	}
	return code
}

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

func validSubscriberMode(mode string) bool { return mode == "judged" || mode == "reported" }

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

func latencyDecision(route string, s latencyStats, onlyReport bool) string {
	return deliveredLatencyDecision(route, s, onlyReport, s.ServerErrors+s.Throttled, s.Count)
}

func deliveredLatencyDecision(route string, s latencyStats, onlyReport bool, failures, attempts int) string {
	switch {
	case onlyReport:
		return "report-only"
	case strings.HasSuffix(route, " unmatched"):
		return "not judged"
	case s.Count == 0:
		return "fail: no request lines"
	}
	var missed []string
	if s.P95 > 300 {
		missed = append(missed, "p95")
	}
	if s.P99 > 1000 {
		missed = append(missed, "p99")
	}
	if failures > attempts/1000 {
		missed = append(missed, "errors")
	}
	decision := "pass"
	if len(missed) > 0 {
		decision = "fail: " + strings.Join(missed, ", ")
	}
	if s.Count < 100 {
		decision += fmt.Sprintf(" (n=%d)", s.Count)
	}
	return decision
}

func writeLatencyCells(w io.Writer, route string, s latencyStats) {
	_, _ = fmt.Fprintf(w, "| `%s` | %d |", route, s.Count)
	if s.Count == 0 {
		_, _ = fmt.Fprint(w, " — | — | — | — |")
	} else {
		_, _ = fmt.Fprintf(w, " %d | %d | %d | %d |", s.P50, s.P95, s.P99, s.Max)
	}
	_, _ = fmt.Fprintf(w, " %d | %d | %d |", s.Slow, s.ServerErrors, s.Unavailable)
}

func requiredLatencyRoutes(path string) (map[string]bool, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	required := map[string]bool{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 || !strings.HasPrefix(f[1], "/") || strings.Contains(f[1], "?") {
			return nil, fmt.Errorf("%s line %d: want METHOD /pattern", path, i+1)
		}
		required[f[0]+" "+f[1]] = true
	}
	return required, nil
}

type latencyWindowRequest struct {
	name string
	seen bool
}

func readLatencyWindow(path string) (map[uint64]latencyWindowRequest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	requests := make(map[uint64]latencyWindowRequest)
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
		if _, exists := requests[n]; exists {
			return nil, fmt.Errorf("%s line %d: duplicate request %d", path, i, n)
		}
		requests[n] = latencyWindowRequest{name: name}
	}
	return requests, s.Err()
}

type latencySamples struct {
	stats latencyStats
	ms    []int
}

func reduceServerLatency(log io.Reader, window map[uint64]latencyWindowRequest) (latencyReport, error) {
	out := latencyReport{Routes: make(map[string]latencyStats)}
	if window != nil {
		out.Window = make(map[string]latencyWindowRoute)
	}
	byRoute := make(map[string]*latencySamples)
	s := bufio.NewScanner(log)
	// The request fields are clipped by accesslog; unrelated slog records may be larger.
	s.Buffer(make([]byte, 64<<10), 4<<20)
	for i := 1; s.Scan(); i++ {
		line := s.Text()
		if !strings.Contains(line, `msg="dispatch: request"`) {
			continue
		}
		r, err := parseLatencyRequest(line)
		if err != nil {
			return out, fmt.Errorf("line %d: %w", i, err)
		}
		if r.route == "" { // a different message containing the same quoted words
			continue
		}
		pattern := r.method + " " + r.route
		if window != nil {
			prefix, nText, _ := strings.Cut(strings.TrimPrefix(r.agent, "loadgen/1 "), " ")
			n, err := strconv.ParseUint(nText, 10, 64)
			request, wanted := window[n]
			if !strings.HasPrefix(r.agent, "loadgen/1 ") || err != nil || !wanted {
				continue
			}
			if request.seen {
				return out, fmt.Errorf("line %d: duplicate request %d (%s)", i, n, request.name)
			}
			if prefix == "" || (out.Step != "" && out.Step != prefix) {
				return out, fmt.Errorf("line %d: request %d (%s) is from step %q, not %q", i, n, request.name, prefix, out.Step)
			}
			out.Step = prefix
			request.seen = true
			window[n] = request
			wr := out.Window[request.name]
			if wr.Matched == nil {
				wr.Matched = make(map[string]int)
			}
			wr.Matched[pattern]++
			out.Window[request.name] = wr
		}
		rows := byRoute[pattern]
		if rows == nil {
			rows = new(latencySamples)
			byRoute[pattern] = rows
		}
		rows.ms = append(rows.ms, r.ms)
		if r.ms >= 1000 {
			rows.stats.Slow++
		}
		switch {
		case r.status >= 500:
			rows.stats.ServerErrors++
			if r.status == 503 {
				rows.stats.Unavailable++
			}
		case r.status == 429:
			rows.stats.Throttled++
		case r.status >= 400:
			rows.stats.ClientErrors++
		}
	}
	if err := s.Err(); err != nil {
		return out, err
	}
	for n, request := range window {
		wr := out.Window[request.name]
		wr.Sent++
		if !request.seen && (wr.Missing == 0 || n < wr.Missing) {
			wr.Missing = n
		}
		out.Window[request.name] = wr
	}
	for pattern, rows := range byRoute {
		slices.Sort(rows.ms)
		n := len(rows.ms)
		rows.stats.Count = n
		rows.stats.P50 = rows.ms[rankAt(50, n)-1]
		rows.stats.P95 = rows.ms[rankAt(95, n)-1]
		rows.stats.P99 = rows.ms[rankAt(99, n)-1]
		rows.stats.Max = rows.ms[n-1]
		out.Routes[pattern] = rows.stats
	}
	return out, nil
}

type latencyRequestLine struct {
	method, route, agent string
	status, ms           int
}

// Dispatch uses slog's TextHandler. It quotes values with spaces or escapes, including
// the User-Agent, so a split on spaces would not preserve sequence numbers.
func parseLatencyRequest(line string) (latencyRequestLine, error) {
	var r latencyRequestLine
	var message string
	r.ms = -1
	var hasTimingTail bool
	for line != "" {
		line = strings.TrimLeft(line, " \t")
		if line == "" {
			break
		}
		end := strings.IndexAny(line, "= \t")
		if end < 1 || line[end] != '=' {
			return r, errors.New("incomplete access log field")
		}
		key, rest := line[:end], line[end+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return r, fmt.Errorf("incomplete %s field", key)
			}
			value = quoted[1 : len(quoted)-1]
			if strings.Contains(value, `\`) {
				value, err = strconv.Unquote(quoted)
				if err != nil {
					return r, err
				}
			}
			line = rest[len(quoted):]
			if line != "" && line[0] != ' ' && line[0] != '\t' {
				return r, fmt.Errorf("invalid %s field", key)
			}
		} else if end := strings.IndexAny(rest, " \t"); end >= 0 {
			value, line = rest[:end], rest[end:]
		} else {
			value, line = rest, ""
		}
		var err error
		switch key {
		case "msg":
			message = value
		case "method":
			r.method = value
		case "route":
			r.route = value
		case "user_agent":
			r.agent = value
		case "status":
			r.status, err = strconv.Atoi(value)
		case "elapsed_ms":
			r.ms, err = strconv.Atoi(value)
		case "roster_wait_ms":
			_, err = strconv.Atoi(value)
			hasTimingTail = true
		}
		if err != nil {
			return r, fmt.Errorf("invalid %s field: %w", key, err)
		}
	}
	if message != "dispatch: request" {
		return latencyRequestLine{}, nil
	}
	switch {
	case r.method == "" || r.route == "":
		return r, errors.New("missing method or route")
	case r.status < 100 || r.status >= 600 || r.ms < 0 || !hasTimingTail:
		return r, errors.New("missing or invalid status or timings")
	}
	return r, nil
}
