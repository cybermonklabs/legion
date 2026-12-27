package main

import (
	"bufio"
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

const (
	latencyP95LimitMs = 300
	latencyP99LimitMs = 1000
	slowRequestMs     = 1000
)

const requestLineMarker = `msg="dispatch: request"`

type routeKey struct{ method, route string }

func (k routeKey) String() string { return k.method + " " + k.route }

func compareRouteKeys(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }

type requestLine struct {
	at time.Time
	routeKey
	status     int
	elapsedMs  int64
	dbMs       int64
	dbWaitMs   int64
	callerKind string
	caller     string
	userAgent  string
	aborted    bool
}

func (r requestLine) answered2xx() bool { return r.status/100 == 2 && !r.aborted }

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

var requestLineFields = [...]string{"time", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms",
	"caller_kind", "caller", "user_agent", "aborted"}

type requestFields uint16

func fieldsOf(names ...string) requestFields {
	var f requestFields
	for _, name := range names {
		i := slices.Index(requestLineFields[:], name)
		if i < 0 {
			panic("no request line field " + name)
		}
		f |= 1 << i
	}
	return f
}

var (
	latencyFields  = fieldsOf("time", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms", "user_agent")
	identityFields = fieldsOf("time", "method", "route", "status", "caller_kind", "caller", "user_agent")
)

func parseRequestLine(line string, need requestFields) (requestLine, error) {
	var r requestLine
	var have requestFields
	err := eachField(line, func(key, value string, quoted bool) error {
		field := slices.Index(requestLineFields[:], key)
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
		case "db_wait_ms":
			r.dbWaitMs, err = strconv.ParseInt(value, 10, 64)
		case "caller_kind":
			r.callerKind = value
		case "caller":
			r.caller = value
		case "user_agent":
			r.userAgent = value
		case "aborted":
			r.aborted, err = parseAborted(value)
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
	for field, key := range requestLineFields {
		if need&(1<<field) != 0 && have&(1<<field) == 0 {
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

var (
	questionMapPollRoute = routeKey{method: "GET", route: pageQuestionMapPath}
	answersPollRoute     = routeKey{method: "GET", route: "/api/v1/agents/{session_id}/answers"}
)

type routeLatency struct {
	elapsed   []int64
	dbSum     int64
	dbWaitSum int64
	status    map[int]int
	twoXX     int
	fourXX    int
	four99    int
	fiveXX    int
	five03    int
	slow      int
}

func (rl *routeLatency) add(r requestLine) {
	rl.elapsed = append(rl.elapsed, r.elapsedMs)
	rl.dbSum += r.dbMs
	rl.dbWaitSum += r.dbWaitMs
	if rl.status == nil {
		rl.status = map[int]int{}
	}
	if !r.aborted {
		rl.status[r.status]++
	}
	switch {
	case r.answered2xx():
		rl.twoXX++
	case r.status/100 == 4:
		rl.fourXX++
	}
	if r.status/100 == 5 || r.aborted {
		rl.fiveXX++
	}
	if r.status == 499 {
		rl.four99++
	}
	if r.status == 503 {
		rl.five03++
	}
	if r.elapsedMs >= slowRequestMs {
		rl.slow++
	}
}

func (rl *routeLatency) count() int {
	if rl == nil {
		return 0
	}
	return len(rl.elapsed)
}

func (rl *routeLatency) cells() []string {
	count := rl.count()
	if count == 0 {
		return []string{"0", "-", "-", "-", "-", "-", "-", "-", "-", "-", "-", "-"}
	}
	n := func(v int) string { return num(float64(v), 0) }
	ms := func(v int64) string { return num(float64(v), 0) }
	sorted := rl.elapsed
	return []string{n(count), ms(nearestRank(sorted, 50)), ms(nearestRank(sorted, 95)), ms(nearestRank(sorted, 99)),
		ms(sorted[count-1]), n(rl.slow), n(rl.fourXX), n(rl.four99), n(rl.fiveXX), n(rl.five03),
		num(float64(rl.dbSum)/float64(count), 1), num(float64(rl.dbWaitSum)/float64(count), 1)}
}

func mergeLatency(rls []*routeLatency) *routeLatency {
	out := &routeLatency{status: map[int]int{}}
	for _, rl := range rls {
		if rl == nil {
			continue
		}
		out.elapsed = append(out.elapsed, rl.elapsed...)
		out.dbSum += rl.dbSum
		out.dbWaitSum += rl.dbWaitSum
		for status, n := range rl.status {
			out.status[status] += n
		}
		out.twoXX += rl.twoXX
		out.fourXX += rl.fourXX
		out.four99 += rl.four99
		out.fiveXX += rl.fiveXX
		out.five03 += rl.five03
		out.slow += rl.slow
	}
	slices.Sort(out.elapsed)
	return out
}

func nearestRank(sorted []int64, p int) int64 {
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

type malformedLine struct {
	line   int
	reason string
}

type latencyLog struct {
	routes        map[routeKey]*routeLatency
	scenario      map[routeKey]*routeLatency
	scenarioLines []scenarioLine
	inWindow      int
	outside       int
	other         int
	malformed     []malformedLine
}

func readLatencyLog(r io.Reader, from, to time.Time) (latencyLog, error) {
	out := latencyLog{routes: map[routeKey]*routeLatency{}, scenario: map[routeKey]*routeLatency{}}
	agents := pageScenarioAgents()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if !isRequestLine(line) {
			out.other++
			continue
		}
		req, err := parseRequestLine(line, latencyFields)
		if !req.at.IsZero() && (req.at.Before(from) || (!to.IsZero() && req.at.After(to))) {
			out.outside++
			continue
		}
		if err != nil {
			out.malformed = append(out.malformed, malformedLine{line: n, reason: err.Error()})
			continue
		}
		out.inWindow++
		routes := out.routes
		if agents[req.userAgent] {
			routes = out.scenario
			out.scenarioLines = append(out.scenarioLines, scenarioLine{at: req.at, agent: req.userAgent, key: req.routeKey, answered: req.answered2xx()})
		}
		rl := routes[req.routeKey]
		if rl == nil {
			rl = &routeLatency{}
			routes[req.routeKey] = rl
		}
		rl.add(req)
	}
	for _, rl := range out.routes {
		slices.Sort(rl.elapsed)
	}
	for _, rl := range out.scenario {
		slices.Sort(rl.elapsed)
	}
	return out, sc.Err()
}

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

type scheduledCounts struct {
	lines, scheduled, dropped, sent, answered, failed int
}

func (c *scheduledCounts) unscheduled() string {
	if c.lines == 0 {
		return "nothing was scheduled for it (no mix line is credited to it)"
	}
	return fmt.Sprintf("nothing was scheduled for it (the %s credited to it scheduled no arrival)", plural(c.lines, "mix line"))
}

type latencySummary struct {
	Requests struct {
		Routes map[string]routeSummary `json:"routes"`
	} `json:"requests"`
	SetAside *setAsideSummary `json:"set_aside"`
}

func mixLineRoute(name string) (routeKey, bool) {
	f := strings.Fields(name)
	if len(f) != 3 {
		return routeKey{}, false
	}
	path, _, _ := strings.Cut(f[2], "?")
	return routeKey{method: f[1], route: path}, strings.HasPrefix(path, "/")
}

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
			c.failed += line.Failures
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

type latencyRow struct {
	key       routeKey
	rl        *routeLatency
	judged    bool
	sched     *scheduledCounts
	scenario  bool
	credit    *scenarioCredit
	aside     *setAsideSummary
	reasons   []string
	p95Breach string
	p99Breach string
}

func (row *latencyRow) label() string {
	if row.scenario {
		return "scenario " + row.key.String()
	}
	return row.key.String()
}

func (row *latencyRow) lines() int { return row.rl.count() }

func (row *latencyRow) judge() {
	if !row.judged || row.aside != nil {
		return
	}
	if row.scenario {
		row.judgeScenario()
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
	row.judgeLimits()
	if row.sched == nil {
		return
	}
	if ok := row.rl.status[200]; 100*ok < 95*row.sched.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%s answered 200 of %s scheduled, more than 5%% below the schedule",
			num(float64(ok), 0), num(float64(row.sched.scheduled), 0)))
	}
	if 100*row.sched.answered < 95*row.sched.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%s client-answered of %s scheduled, more than 5%% below the schedule",
			num(float64(row.sched.answered), 0), num(float64(row.sched.scheduled), 0)))
	}
	if n := row.rl.status[304]; n > 0 {
		row.reasons = append(row.reasons, plural(n, "unexpected 304")+" (the run sends no If-None-Match)")
	}
	row.judgeSentLines(row.sched.sent)
}

func (row *latencyRow) judgeLimits() {
	count, sorted := row.lines(), row.rl.elapsed
	if p95 := nearestRank(sorted, 95); p95 > latencyP95LimitMs {
		row.p95Breach = fmt.Sprintf("p95 %d ms > %d ms", p95, latencyP95LimitMs)
		row.reasons = append(row.reasons, row.p95Breach)
	}
	if p99 := nearestRank(sorted, 99); p99 > latencyP99LimitMs {
		row.p99Breach = fmt.Sprintf("p99 %d ms > %s ms", p99, num(latencyP99LimitMs, 0))
		row.reasons = append(row.reasons, row.p99Breach)
	}
	if 1000*row.rl.fiveXX > count {
		row.reasons = append(row.reasons, fmt.Sprintf("%s of %s answers are 5xx, over 1 in 1,000", num(float64(row.rl.fiveXX), 0), num(float64(count), 0)))
	}
}

func (row *latencyRow) judgeSentLines(sent int) {
	if missing := sent - row.lines(); missing == 1 {
		row.reasons = append(row.reasons, "1 sent request has no request line")
	} else if missing > 1 {
		row.reasons = append(row.reasons, num(float64(missing), 0)+" sent requests have no request line")
	}
}

func (row *latencyRow) verdict() string {
	switch {
	case !row.judged && !row.scenario:
		return "not listed"
	case row.aside != nil:
		return "no verdict: the step is set aside: " + mdEscape(row.aside.Why)
	case !row.judged:
		return "not judged"
	case len(row.reasons) == 0:
		return "pass"
	default:
		return "FAIL: " + mdEscape(strings.Join(row.reasons, "; "))
	}
}

func (row *latencyRow) cells(withSchedule bool) []string {
	out := row.rl.cells()
	if !withSchedule {
		return out
	}
	n := func(v int) string { return num(float64(v), 0) }
	var ok, notModified int
	if row.rl != nil {
		ok, notModified = row.rl.status[200], row.rl.status[304]
	}
	switch {
	case row.credit != nil:
		return append(out, n(row.credit.scheduled), "-", n(row.credit.sent), n(row.credit.answered), n(ok), n(notModified))
	case row.sched != nil:
		return append(out, n(row.sched.scheduled), n(row.sched.dropped), n(row.sched.sent), n(row.sched.answered), n(ok), n(notModified))
	default:
		return append(out, "-", "-", "-", "-", "-", "-")
	}
}

func runServerLatency(args []string) error {
	return serverLatency(args, os.Stdout, os.Stderr)
}

func serverLatency(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("server-latency", flag.ContinueOnError)
	fs.SetOutput(stderr)
	logPath := fs.String("log", "", "the step's dispatch.log (required)")
	fromText := fs.String("from", "", "the window's start, RFC 3339 (required): meta.json's window_start")
	toText := fs.String("to", "", "the window's end, RFC 3339 (default: the log's end)")
	routesPath := fs.String("routes", "", "the routes the run must cover, one `<METHOD> <route pattern>` a line; a route it does not list is not judged")
	scheduledPath := fs.String("scheduled", "", "the step's summary.json: each listed route's schedule, summed over the mix lines whose path matches it, and set_aside (needs --routes)")
	scenarioPath := fs.String("scenario", "", "a scenario step's scenario-summary.json: the routes, clients and openings its page scenario rows are credited and accounted against, and set_aside")
	control := fs.Bool("control", false, "judge the step as the delayed question-map negative control: its bare map row and, with --scenario, scenario map row must fail p95; the answers poll must pass and only those map rows' p95/p99 breaches are expected failures")
	if err := fs.Parse(args); err != nil {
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
	var (
		sched             map[routeKey]*scheduledCounts
		aside             *setAsideSummary
		asideFile         string
		credited, refused []string
	)
	if *scheduledPath != "" {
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
		aside, asideFile = sum.SetAside, *scheduledPath
		sched, credited, refused = creditMixLines(sum, listed)
	}
	var scen *pageScenarioSummary
	if *scenarioPath != "" {
		scen = &pageScenarioSummary{}
		if err := readJSONFile(*scenarioPath, scen); err != nil {
			return err
		}
		if !scen.WindowStart.Equal(from) {
			return fmt.Errorf("--from %s is not %s's window_start %s: the scenario's openings are timed from the step's window start, meta.json's window_start",
				from.Format(time.RFC3339Nano), *scenarioPath, scen.WindowStart.Format(time.RFC3339Nano))
		}
		if aside == nil && scen.SetAside != nil {
			aside, asideFile = &setAsideSummary{Why: scen.SetAside.Why}, *scenarioPath
		}
	}
	withSchedule := sched != nil || scen != nil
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
	slices.SortFunc(rest, compareRouteKeys)
	for _, key := range rest {
		rows = append(rows, &latencyRow{key: key, rl: lg.routes[key], judged: listed == nil, aside: aside})
	}
	bareRows := len(rows)
	var credits map[routeKey]*scenarioCredit
	var scenCredited, scenRefused []string
	if scen != nil {
		credits, scenCredited, scenRefused = creditScenarioRoutes(scen, lg.scenario)
	}
	scenKeys := slices.Collect(maps.Keys(lg.scenario))
	for key := range credits {
		if lg.scenario[key] == nil {
			scenKeys = append(scenKeys, key)
		}
	}
	if (scen != nil || len(lg.scenario) > 0) && !slices.Contains(scenKeys, scenarioJudgedRoute) {
		scenKeys = append(scenKeys, scenarioJudgedRoute)
		if scen != nil {
			credits[scenarioJudgedRoute] = &scenarioCredit{}
		}
	}
	slices.SortFunc(scenKeys, compareRouteKeys)
	for _, key := range scenKeys {
		rows = append(rows, &latencyRow{key: key, rl: lg.scenario[key], judged: key == scenarioJudgedRoute, scenario: true,
			credit: credits[key], aside: aside})
	}
	var clients []*scenarioClient
	var clientFailures []string
	if scen != nil {
		clients, clientFailures = accountScenarioClients(scen, lg.scenarioLines)
	}

	var failures []string
	externalFailures := slices.Clone(refused)
	for _, row := range rows {
		row.judge()
		if len(row.reasons) > 0 {
			failures = append(failures, row.label()+": "+strings.Join(row.reasons, "; "))
		}
		if row.scenario && !row.judged && row.credit != nil && len(row.credit.routes) == 0 && row.lines() > 0 {
			externalFailures = append(externalFailures, fmt.Sprintf("page scenario: attribution failure: %s of %s, a row no route of scenario-summary.json is credited to",
				plural(row.lines(), "request line"), row.label()))
		}
	}
	externalFailures = append(externalFailures, scenRefused...)
	externalFailures = append(externalFailures, clientFailures...)
	for _, c := range clients {
		if len(c.reasons) > 0 {
			externalFailures = append(externalFailures, c.id+": "+strings.Join(c.reasons, "; "))
		}
	}
	if n := len(lg.malformed); n > 0 {
		externalFailures = append(externalFailures, plural(n, "malformed request line"))
	}
	failures = append(failures, externalFailures...)

	var md markdown
	window := "the log's end"
	if !to.IsZero() {
		window = to.Format(time.RFC3339Nano)
	}
	md.line("server-latency: %s, request lines from %s to %s: %s in the window, %s outside it, %s malformed; %s that are no request line.\n",
		*logPath, from.Format(time.RFC3339Nano), window, num(float64(lg.inWindow), 0), num(float64(lg.outside), 0),
		num(float64(len(lg.malformed)), 0), plural(lg.other, "line"))
	if aside != nil {
		md.line("The step is set aside (%s set_aside), so no route takes a verdict: %s\n", asideFile, aside.Why)
	}
	if scen != nil {
		writeScenarioPreface(&md, *scenarioPath, scen)
	}
	header := []string{"route", "count", "p50 ms", "p95 ms", "p99 ms", "max ms", "≥ 1 s", "4xx", "499", "5xx", "503", "mean db_ms", "mean db_wait_ms"}
	if withSchedule {
		header = append(header, "scheduled", "dropped", "sent", "answered", "200s", "304s")
	}
	md.header(append(header, "verdict")...)
	for _, row := range rows {
		md.row(append(append([]string{mdEscape(row.label())}, row.cells(withSchedule)...), row.verdict())...)
	}
	md.line("")
	if sched != nil {
		md.line("Mix lines of %s, each credited to the listed route its path matches:", *scheduledPath)
		for _, line := range append(credited, refused...) {
			md.line("- %s", line)
		}
		md.line("")
	}
	if scen != nil {
		scenarioReport{path: *scenarioPath, failures: clientFailures, polls: rows[:bareRows], scenario: rows[bareRows:],
			sched: sched, mixRefused: len(refused), clients: clients, credited: scenCredited, refused: scenRefused, aside: aside}.write(&md)
	}
	for _, m := range lg.malformed {
		md.line("malformed request line %d: %s", m.line, m.reason)
	}
	stepVerdict := "verdict: "
	if *control {
		stepVerdict = "as a step: "
	}
	var verdict error
	switch {
	case aside != nil:
		verdict = fmt.Errorf("no verdict: the step is set aside (%s set_aside): %s", asideFile, aside.Why)
		md.line("%snone: the step is set aside: %s", stepVerdict, aside.Why)
	case len(failures) > 0:
		verdict = fmt.Errorf("the run fails: %s", strings.Join(failures, "; "))
		md.line("%sFAIL: %s", stepVerdict, strings.Join(failures, "; "))
	default:
		md.line("%spass", stepVerdict)
	}
	if *control {
		why, err := controlVerdict(rows[:bareRows], rows[bareRows:], scen != nil, aside)
		if len(externalFailures) > 0 {
			detail := strings.Join(externalFailures, "; ")
			if err != nil {
				detail = err.Error() + "; " + detail
			}
			err = errors.New(detail)
		}
		if err != nil {
			verdict = fmt.Errorf("no control pass: %w", err)
			md.line("verdict: no control pass: %v", err)
		} else {
			verdict = nil
			md.line("verdict: control passes: %s", why)
		}
	}
	if _, err := io.WriteString(stdout, md.String()); err != nil {
		return err
	}
	return verdict
}

func controlVerdict(bare, scenario []*latencyRow, withScenario bool, aside *setAsideSummary) (string, error) {
	if aside != nil {
		return "", fmt.Errorf("the step is set aside, so it is no control: %s", aside.Why)
	}
	find := func(rows []*latencyRow, key routeKey, label string) (*latencyRow, error) {
		for _, row := range rows {
			if row.key == key {
				return row, nil
			}
		}
		return nil, fmt.Errorf("the report has no %s row", label)
	}
	var reasons []string
	checkMapRow := func(rows []*latencyRow, key routeKey, label string) string {
		row, err := find(rows, key, label)
		if err != nil {
			reasons = append(reasons, err.Error())
			return ""
		}
		if row.p95Breach == "" {
			reasons = append(reasons, fmt.Sprintf("%s does not fail p95 (its verdict: %s)", label, row.verdict()))
		}
		for _, reason := range row.reasons {
			if reason != row.p95Breach && reason != row.p99Breach {
				reasons = append(reasons, label+": "+reason)
			}
		}
		return row.p95Breach
	}
	mapLabel := questionMapPollRoute.String()
	mapBreach := checkMapRow(bare, questionMapPollRoute, mapLabel)
	var scenarioLabel, scenarioBreach string
	if withScenario {
		scenarioLabel = "scenario " + scenarioJudgedRoute.String()
		scenarioBreach = checkMapRow(scenario, scenarioJudgedRoute, scenarioLabel)
	}
	answersLabel := answersPollRoute.String()
	if answers, err := find(bare, answersPollRoute, answersLabel); err != nil {
		reasons = append(reasons, err.Error())
	} else if v := answers.verdict(); v != "pass" {
		reasons = append(reasons, fmt.Sprintf("%s does not pass (its verdict: %s), so the step fails beyond the delayed question map", answersLabel, v))
	}
	for _, rows := range [][]*latencyRow{bare, scenario} {
		for _, row := range rows {
			if (row.key == questionMapPollRoute && (!row.scenario || withScenario)) ||
				(!row.scenario && row.key == answersPollRoute) || len(row.reasons) == 0 {
				continue
			}
			reasons = append(reasons, row.label()+": "+strings.Join(row.reasons, "; "))
		}
	}
	if len(reasons) > 0 {
		return "", errors.New(strings.Join(reasons, "; "))
	}
	if withScenario {
		return fmt.Sprintf("%s fails p95 (%s), %s fails p95 (%s) and %s passes, as both question-map rows must fail alone on the delayed build",
			mapLabel, mapBreach, scenarioLabel, scenarioBreach, answersLabel), nil
	}
	return fmt.Sprintf("%s fails p95 (%s) and %s passes, as the delayed build's question map must fail alone", mapLabel, mapBreach, answersLabel), nil
}
