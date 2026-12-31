package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const readLimitsWindowS = 30 * 60

const readLimitsVerdictHelp = `The step ran the mix's rate, the seed's readers file and one 30-minute segment (1x:30m). The mix
gives each line's share of the baseline day in a "# requests_per_day=<decimal>" comment before it.
A "# route=<METHOD> <pattern>" comment starts a block of that route's lines. A block is driven at ten
times its baseline, each line's weight its requests_per_day, or at 1 request a second where that gives
fewer than 1,000 requests in 30 minutes: its lines' weights then sum to 8640, split by their
requests_per_day (equally where they are 0), to six decimal places. A route's rate is the sum of its
blocks', and the verdict judges the route once.
read-limits.sh --rate FILE prints the --requests of such a mix, and a wrong rate where a line has no
"# route=" comment before it.

-routes-v1 and -routes-v2 hold what the tested build's "envoy-dispatch routes" and "envoy-dispatch
routes --version 2" print. The command matches each line's sent, scheduled and dropped counts to
the request lines of the report that server-latency --window wrote. A 5xx, a 429 and a transport
failure each count against a route's error limit; -subscribers reported shows the three subscriber
routes without judging them.

Exit 0 is a pass, 1 a judged route over a limit or with no request line, and 2 no verdict, since the
load cannot be judged: a step set aside, counts that do not reconcile or a refused log.`

func runReadLimitsVerdict(args []string, stdout, stderr io.Writer) error {
	fs := newCommandFlagSet("read-limits-verdict", flag.ExitOnError)
	fs.SetOutput(stderr)
	summaryPath := fs.String("summary", "", "the step's summary.json")
	latency := fs.String("latency", "", "the server-latency report of the same step")
	mix := fs.String("mix", "", "the judged route mix with baseline requests_per_day comments")
	readers := fs.String("readers", "", "the seed's readers file")
	v1 := fs.String("routes-v1", "", "envoy-dispatch routes JSON")
	v2 := fs.String("routes-v2", "", "envoy-dispatch routes --version 2 JSON")
	mode := fs.String("subscribers", "judged", "judge subscriber routes or report them only (judged|reported)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	noVerdict := func(err error) error {
		_, _ = fmt.Fprintf(stdout, "Verdict: no verdict: %v\n", err)
		return commandExit(2)
	}
	if fs.NArg() != 0 || *summaryPath == "" || *latency == "" || *mix == "" || *readers == "" || *v1 == "" || *v2 == "" || !validSubscriberMode(*mode) {
		return noVerdict(errors.New("give -summary, -latency, -mix, -readers, -routes-v1 and -routes-v2; -subscribers takes judged or reported"))
	}
	var sum summary
	if err := readJSONFile(*summaryPath, &sum); err != nil {
		return noVerdict(err)
	}
	if sum.SetAside != nil {
		if sum.SetAside.Why != "" {
			return noVerdict(fmt.Errorf("summary.json holds set_aside: %s", sum.SetAside.Why))
		}
		return noVerdict(errors.New("summary.json holds set_aside: the generator did not deliver its schedule"))
	}
	mux, err := readVerdictMux(*v1, *v2)
	if err != nil {
		return noVerdict(err)
	}
	expected, err := readVerdictMix(*mix, mux)
	if err != nil {
		return noVerdict(err)
	}
	if err := checkReadLimitsConfig(sum.Config, *mix, *readers, expected.rate()); err != nil {
		return noVerdict(err)
	}
	report, err := readLatencyReport(*latency)
	if err != nil {
		return noVerdict(err)
	}
	reconcileErr := reconcileReadLimits(sum, report, expected, *mode)
	failed := printReadLimitsRoutes(stdout, expected, report.Routes, *mode, reconcileErr == nil)
	_, _ = fmt.Fprintf(stdout, "\n%s\n", report.PoolWaits)
	missing := expected.missing()
	switch {
	case reconcileErr != nil:
		return noVerdict(reconcileErr)
	case failed:
		_, _ = fmt.Fprintln(stdout, "\nVerdict: fail")
		return commandExit(1)
	case missing != "":
		return noVerdict(errors.New(missing))
	case len(report.Refused) > 0:
		return noVerdict(fmt.Errorf("server-latency refused the log: %s", strings.Join(report.Refused, "; ")))
	}
	_, _ = fmt.Fprintln(stdout, "\nVerdict: pass")
	return nil
}

func readVerdictMux(v1, v2 string) (*http.ServeMux, error) {
	type row struct{ Method, Path string }
	var old struct{ Routes []row }
	if err := readJSONFile(v1, &old); err != nil {
		return nil, err
	}
	if len(old.Routes) == 0 {
		return nil, fmt.Errorf("%s has no routes in its v1 route index", v1)
	}
	var current struct {
		Items         []row
		Total, Offset int
	}
	if err := readJSONFile(v2, &current); err != nil {
		return nil, err
	}
	if len(current.Items) == 0 || current.Offset != 0 || current.Total != len(current.Items) {
		return nil, fmt.Errorf("%s does not hold the whole v2 route index", v2)
	}
	mux := http.NewServeMux()
	for _, rows := range [][]row{old.Routes, current.Items} {
		for _, r := range rows {
			if r.Method == http.MethodGet {
				if err := registerVerdictPattern(mux, r.Method+" "+r.Path); err != nil {
					return nil, err
				}
			}
		}
	}
	return mux, nil
}

func registerVerdictPattern(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("route index pattern %q: %v", pattern, p)
		}
	}()
	mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	return nil
}

var verdictHole = regexp.MustCompile(`\{[^{}]+\}`)

func routeTemplatePath(template string) string {
	path, _, _ := strings.Cut(template, "?")
	return path
}

func verdictRoutePattern(mux *http.ServeMux, template string) (string, error) {
	path := routeTemplatePath(template)
	u, err := url.ParseRequestURI(verdictHole.ReplaceAllString(path, "loadgen-placeholder"))
	if err != nil || !strings.HasPrefix(u.Path, "/") {
		return "", fmt.Errorf("invalid GET template %q", template)
	}
	_, pattern := mux.Handler(&http.Request{Method: http.MethodGet, URL: u})
	if !strings.HasPrefix(pattern, "GET /") {
		return "", fmt.Errorf("no GET route matches template %q", template)
	}
	return pattern, nil
}

type readLimitsPattern struct {
	Rate, TenTimes                 float64
	Floor                          bool
	Scheduled, Transport, Failures int
	Missing                        string
}

type readLimitsMix struct {
	Lines    map[string]string
	Patterns map[string]readLimitsPattern
	Baseline float64
	Floor    int
}

func (m readLimitsMix) rate() float64 { return m.Baseline + float64(m.Floor) }

func (m readLimitsMix) missing() string {
	for _, pattern := range slices.Sorted(maps.Keys(m.Patterns)) {
		if missing := m.Patterns[pattern].Missing; missing != "" {
			return missing
		}
	}
	return ""
}

const (
	dailyRatePrefix  = "# requests_per_day="
	routeBlockPrefix = "# route="
)

const (
	tenTimesDay        = 8640
	floorRequests      = 1000
	mixWeightTolerance = 1e-6
)

func readVerdictMix(path string, mux *http.ServeMux) (readLimitsMix, error) {
	out := readLimitsMix{Lines: make(map[string]string), Patterns: make(map[string]readLimitsPattern)}
	b, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	text := string(b)
	mix, err := parseRouteMix(path, text)
	if err != nil {
		return out, err
	}
	type mixLine struct {
		name          string
		at            int
		daily, weight float64
	}
	type mixBlock struct {
		n       int
		pattern string
	}
	block := 0
	var blocks []mixBlock
	byBlock := make(map[mixBlock][]mixLine)
	var daily float64
	hasDaily := false
	n := 0
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, routeBlockPrefix) {
			block++
			continue
		}
		if value, ok := strings.CutPrefix(line, dailyRatePrefix); ok {
			if hasDaily {
				return out, fmt.Errorf("%s line %d: previous requests_per_day has no mix line", path, i+1)
			}
			daily, err = strconv.ParseFloat(value, 64)
			if err != nil || !finite(daily) || daily < 0 {
				return out, fmt.Errorf("%s line %d: invalid requests_per_day %q", path, i+1, value)
			}
			hasDaily = true
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		route := mix.Routes[n]
		n++
		if !hasDaily {
			return out, fmt.Errorf("%s line %d: %s has no requests_per_day comment", path, i+1, route.Name)
		}
		hasDaily = false
		pattern, err := verdictRoutePattern(mux, route.Template)
		if err != nil {
			return out, err
		}
		out.Lines[route.Name] = pattern
		in := mixBlock{block, pattern}
		if byBlock[in] == nil {
			blocks = append(blocks, in)
		}
		byBlock[in] = append(byBlock[in], mixLine{name: route.Name, at: i + 1, daily: daily, weight: route.Weight})
	}
	if hasDaily {
		return out, fmt.Errorf("%s: last requests_per_day comment has no mix line", path)
	}
	for _, in := range blocks {
		lines := byBlock[in]
		var baseline float64
		for _, l := range lines {
			baseline += l.daily
		}
		windowRequests := baseline * readLimitsWindowS / tenTimesDay
		rate, floor := baseline/tenTimesDay, windowRequests < floorRequests
		p := out.Patterns[in.pattern]
		p.TenTimes += rate
		if floor {
			p.Floor = true
			p.Rate++
			out.Floor++
		} else {
			p.Rate += rate
			out.Baseline += rate
		}
		out.Patterns[in.pattern] = p
		for _, l := range lines {
			want := l.daily
			switch {
			case floor && baseline == 0:
				want = tenTimesDay / float64(len(lines))
			case floor:
				want = tenTimesDay * l.daily / baseline
			}
			switch {
			case math.Abs(l.weight-want) <= mixWeightTolerance:
			case floor:
				return out, fmt.Errorf("%s line %d: %s has weight %g, want %.6f: ten times the baseline of %s gives %.2f requests in 30 minutes, fewer than %d, so its lines' weights sum to %d (1 request/s) in proportion to their requests_per_day",
					path, l.at, l.name, l.weight, want, in.pattern, windowRequests, floorRequests, tenTimesDay)
			default:
				return out, fmt.Errorf("%s line %d: %s has weight %g, want its requests_per_day %g: ten times the baseline of %s gives %.2f requests in 30 minutes, at least %d",
					path, l.at, l.name, l.weight, want, in.pattern, windowRequests, floorRequests)
			}
		}
	}
	return out, nil
}

func checkReadLimitsConfig(s summaryConfig, mix, readers string, rate float64) error {
	if math.Abs(s.RequestsPerS-rate) > 0.00005+1e-12 || s.RequestsPerS <= 0 {
		return fmt.Errorf("config requests_per_s is %g, want %.6f from the mix", s.RequestsPerS, rate)
	}
	if s.DurationS != readLimitsWindowS {
		return fmt.Errorf("config duration_s is %g, want a 30-minute window", s.DurationS)
	}
	if len(s.Schedule) != 1 || s.Schedule[0].Factor != 1 || s.Schedule[0].DurationS != readLimitsWindowS {
		return errors.New("config schedule must be 1x:30m (one segment covering the window)")
	}
	if !sameReadLimitsFile(s.RouteMix, mix) {
		return fmt.Errorf("config route_mix %q is not -mix %q", s.RouteMix, mix)
	}
	if !sameReadLimitsFile(s.Readers, readers) {
		return fmt.Errorf("config readers %q is not -readers %q", s.Readers, readers)
	}
	logins, err := readReaders(readers)
	if err != nil {
		return err
	}
	if s.ReaderCount != len(logins) {
		return fmt.Errorf("config reader_count is %d, -readers has %d logins", s.ReaderCount, len(logins))
	}
	return nil
}

func sameReadLimitsFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func reconcileReadLimits(sum summary, report latencyReport, mix readLimitsMix, mode string) error {
	if report.Window == nil {
		return errors.New("latency report was not reduced with a request window")
	}
	if report.Step != "" && report.Step != sum.Config.Step {
		return fmt.Errorf("latency report is for step %q, summary is for %q", report.Step, sum.Config.Step)
	}
	for _, name := range slices.Sorted(maps.Keys(sum.Requests.Routes)) {
		if _, ok := mix.Lines[name]; !ok {
			return fmt.Errorf("summary route %s is not in the mix", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(report.Window)) {
		if _, ok := mix.Lines[name]; !ok {
			return fmt.Errorf("window route %s is not in the mix", name)
		}
	}
	matched := make(map[string]int, len(mix.Patterns))
	for _, name := range slices.Sorted(maps.Keys(mix.Lines)) {
		pattern := mix.Lines[name]
		r := sum.Requests.Routes[name]
		w := report.Window[name]
		if r.DroppedInflightCap != 0 {
			return fmt.Errorf("%s dropped %d requests", name, r.DroppedInflightCap)
		}
		if r.Count < 0 || r.Count != r.Scheduled {
			return fmt.Errorf("%s sent %d of %d scheduled requests", name, r.Count, r.Scheduled)
		}
		if w.Sent != r.Count {
			return fmt.Errorf("%s sent %d requests but the window lists %d", name, r.Count, w.Sent)
		}
		for _, observed := range slices.Sorted(maps.Keys(w.Matched)) {
			if observed != pattern {
				return fmt.Errorf("%s routed to %s, want %s", name, observed, pattern)
			}
		}
		n := w.Matched[pattern]
		p := mix.Patterns[pattern]
		switch {
		case w.MissingAnswered != 0:
			if p.Missing == "" {
				p.Missing = fmt.Sprintf("%s: request %d was answered but has no request line (%d answered, %d request lines)", name, w.MissingAnswered, r.Answered, n)
			}
		case n != r.Answered:
			return fmt.Errorf("%s answered %d but has %d request lines", name, r.Answered, n)
		case n < 0 || n > w.Sent || r.TransportErrors < w.Sent-n || r.TransportErrors > w.Sent || (w.Missing != 0) != (n < w.Sent):
			return fmt.Errorf("%s: %d in-window requests, %d matched lines, %d transport failures; first unmatched request %d", name, w.Sent, n, r.TransportErrors, w.Missing)
		}
		matched[pattern] += n
		p.Scheduled += r.Scheduled
		p.Transport += r.TransportErrors
		p.Failures += r.Failures
		mix.Patterns[pattern] = p
		if !reportOnly(pattern, mode) {
			for _, code := range slices.Sorted(maps.Keys(r.Status)) {
				count := r.Status[code]
				status, err := strconv.Atoi(code)
				if err == nil && status/100 == 4 && status != 429 && count > 0 {
					return fmt.Errorf("%s answered a non-429 4xx (%d)", pattern, status)
				}
			}
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(report.Routes)) {
		s := report.Routes[pattern]
		if s.Count != matched[pattern] {
			return fmt.Errorf("%s has %d request lines but %d matched requests", pattern, s.Count, matched[pattern])
		}
		if s.ClientErrors > 0 && !reportOnly(pattern, mode) {
			return fmt.Errorf("%s answered %d non-429 4xx", pattern, s.ClientErrors)
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(matched)) {
		if report.Routes[pattern].Count != matched[pattern] {
			return fmt.Errorf("%s is missing from the latency report", pattern)
		}
	}
	return nil
}

func printReadLimitsRoutes(w io.Writer, mix readLimitsMix, routes map[string]latencyStats, mode string, reconciled bool) (failed bool) {
	_, _ = fmt.Fprintf(w, "\nMix: %.6f requests/s (%.6f at ten times the baseline", mix.rate(), mix.Baseline)
	if mix.Floor > 0 {
		_, _ = fmt.Fprintf(w, "; %s at 1 request/s each because ten times their baseline gives fewer than %s requests in 30 minutes",
			plural(mix.Floor, "route block"), num(floorRequests, 0))
	}
	_, _ = fmt.Fprint(w, ").\n\n| Route | Count | p50 ms | p95 ms | p99 ms | Max ms | ≥1 s | 5xx | 503 | 429 | Other 4xx | Transport | Scheduled/s | Mix/s | Verdict |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, pattern := range slices.Sorted(maps.Keys(mix.Patterns)) {
		p, s := mix.Patterns[pattern], routes[pattern]
		decision := "not judged"
		onlyReport := reportOnly(pattern, mode)
		if reconciled || onlyReport {
			decision = deliveredLatencyDecision(pattern, s, onlyReport, p)
		}
		failed = failed || strings.HasPrefix(decision, "fail:")
		writeLatencyCells(w, pattern, s)
		rate := fmt.Sprintf("%.6f", p.Rate)
		if p.Floor {
			rate += fmt.Sprintf(" (floor; %.6f at ten times)", p.TenTimes)
		}
		if reconciled {
			_, _ = fmt.Fprintf(w, " %d | %d | %d | %.6f | %s | %s |\n", s.Throttled, s.ClientErrors, p.Transport, float64(p.Scheduled)/readLimitsWindowS, rate, decision)
		} else {
			_, _ = fmt.Fprintf(w, " %d | %d | — | — | %s | %s |\n", s.Throttled, s.ClientErrors, rate, decision)
		}
	}
	return failed
}

func deliveredLatencyDecision(route string, s latencyStats, onlyReport bool, p readLimitsPattern) string {
	tooManyErrors := p.Failures > p.Scheduled/1000
	switch {
	case onlyReport:
		return "report-only"
	case strings.HasSuffix(route, " "+unmatchedRoute):
		return "not judged"
	case p.Missing != "" && tooManyErrors:
		return "fail: errors"
	case p.Missing != "":
		return "not judged"
	case s.Count == 0:
		return "fail: no request lines"
	}
	var missed []string
	if s.P95 > latencyP95LimitMs {
		missed = append(missed, "p95")
	}
	if s.P99 > latencyP99LimitMs {
		missed = append(missed, "p99")
	}
	if tooManyErrors {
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
