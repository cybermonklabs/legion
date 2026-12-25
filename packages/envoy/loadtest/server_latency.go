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
}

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
	"caller_kind", "caller", "user_agent"}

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

func pageScenarioAgents() map[string]bool {
	agents := map[string]bool{}
	for _, c := range pageScenarioClients() {
		agents[c.UserAgent] = true
	}
	return agents
}

var (
	questionMapPollRoute = routeKey{method: "GET", route: pageQuestionMapPath}
	answersPollRoute     = routeKey{method: "GET", route: "/api/v1/agents/{session_id}/answers"}
)

var scenarioJudgedRoute = questionMapPollRoute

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
	rl.status[r.status]++
	switch r.status / 100 {
	case 2:
		rl.twoXX++
	case 4:
		rl.fourXX++
	case 5:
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

type scenarioLine struct {
	at    time.Time
	agent string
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
			out.scenarioLines = append(out.scenarioLines, scenarioLine{at: req.at, agent: req.userAgent})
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

type scenarioCredit struct {
	routes                    []string
	scheduled, sent, answered int
}

func creditScenarioRoutes(sum *pageScenarioSummary, rows map[routeKey]*routeLatency) (map[routeKey]*scenarioCredit, []string, []string) {
	credits := map[routeKey]*scenarioCredit{}
	for key := range rows {
		credits[key] = &scenarioCredit{}
	}
	observed := slices.SortedFunc(maps.Keys(rows), compareRouteKeys)
	var credited, refused []string
	for _, name := range slices.Sorted(maps.Keys(sum.Routes)) {
		route := sum.Routes[name]
		method, path, ok := strings.Cut(name, " ")
		if !ok || method == "" || method != strings.ToUpper(method) || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " ?") {
			refused = append(refused, fmt.Sprintf("route %q of scenario-summary.json is not `<METHOD> <path>`", name))
			continue
		}
		var matches []routeKey
		for _, key := range observed {
			if key.method == method && patternsMatch(key.route, path) {
				matches = append(matches, key)
			}
		}
		var to routeKey
		switch len(matches) {
		case 0:
			to = routeKey{method: method, route: path}
			if credits[to] == nil {
				credits[to] = &scenarioCredit{}
			}
		case 1:
			to = matches[0]
		default:
			names := make([]string, len(matches))
			for i, key := range matches {
				names[i] = "scenario " + key.String()
			}
			refused = append(refused, fmt.Sprintf("route %s of scenario-summary.json matches %d scenario rows (%s); it is credited to none",
				name, len(matches), strings.Join(names, ", ")))
			continue
		}
		c := credits[to]
		c.routes = append(c.routes, name)
		c.scheduled += route.Scheduled
		c.sent += route.Sent
		c.answered += route.Answered
		credited = append(credited, fmt.Sprintf("%s: scenario %s (scheduled %s, sent %s, answered %s)", name, to,
			num(float64(route.Scheduled), 0), num(float64(route.Sent), 0), num(float64(route.Answered), 0)))
	}
	return credits, credited, refused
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
	if n := row.rl.status[304]; n > 0 {
		row.reasons = append(row.reasons, plural(n, "unexpected 304")+" (the run sends no If-None-Match)")
	}
	row.judgeSentLines(row.sched.sent)
}

// judgeLimits adds the reasons the row's request lines break the p95, p99 and 5xx limits by.
func (row *latencyRow) judgeLimits() {
	count, sorted := row.lines(), row.rl.elapsed
	if p95 := nearestRank(sorted, 95); p95 > latencyP95LimitMs {
		row.p95Breach = fmt.Sprintf("p95 %d ms > %d ms", p95, latencyP95LimitMs)
		row.reasons = append(row.reasons, row.p95Breach)
	}
	if p99 := nearestRank(sorted, 99); p99 > latencyP99LimitMs {
		row.reasons = append(row.reasons, fmt.Sprintf("p99 %d ms > %s ms", p99, num(latencyP99LimitMs, 0)))
	}
	if 1000*row.rl.fiveXX > count {
		row.reasons = append(row.reasons, fmt.Sprintf("%s of %s answers are 5xx, over 1 in 1,000", num(float64(row.rl.fiveXX), 0), num(float64(count), 0)))
	}
}

// judgeSentLines adds the reason that sent requests have no request line.
func (row *latencyRow) judgeSentLines(sent int) {
	if missing := sent - row.lines(); missing == 1 {
		row.reasons = append(row.reasons, "1 sent request has no request line")
	} else if missing > 1 {
		row.reasons = append(row.reasons, num(float64(missing), 0)+" sent requests have no request line")
	}
}

// judgeScenario judges the scenario's question-map row (scenarioJudgedRoute): against the limits,
// and against the routes of scenario-summary.json credited to it.
func (row *latencyRow) judgeScenario() {
	if row.credit == nil {
		row.reasons = append(row.reasons, "no --scenario names the scenario-summary.json that accounts for the page scenario's requests")
		return
	}
	if len(row.credit.routes) == 0 {
		row.reasons = append(row.reasons, "no route of scenario-summary.json is credited to it, so no request the scenario sent accounts for its request lines")
	}
	count := row.lines()
	if count == 0 {
		row.reasons = append(row.reasons, "no request line in the window")
		return
	}
	row.judgeLimits()
	rl := row.rl
	if refused := rl.fourXX - rl.four99 + rl.fiveXX; refused > 0 {
		row.reasons = append(row.reasons, plural(refused, "refusal")+" (4xx other than 499, or 5xx) that scenario-summary.json counts answered")
	}
	if n := rl.status[304]; n > 0 {
		row.reasons = append(row.reasons, plural(n, "unexpected 304")+" (the replay sends no If-None-Match)")
	}
	row.judgeSentLines(row.credit.sent)
	if extra := count - row.credit.sent; extra > 0 && len(row.credit.routes) > 0 {
		row.reasons = append(row.reasons, plural(extra, "request line")+" more than the scenario sent")
	}
	if rl.twoXX < row.credit.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%s answered 2xx of %s scheduled", num(float64(rl.twoXX), 0), num(float64(row.credit.scheduled), 0)))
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

// scenarioClient is one of the page scenario's clients in the report: its record in
// scenario-summary.json, nil where the file lists none, and its request lines in the window, in
// all, before its first opening's time and in each opening's time, by k.
type scenarioClient struct {
	id, agent string
	rec       *pageScenarioClientSummary
	lines     int
	early     int
	byOpening map[int]int
	reasons   []string
}

// judge accounts for c's request lines against its record; ks are the openings any client records.
func (c *scenarioClient) judge(ks []int) {
	if c.rec == nil {
		c.reasons = append(c.reasons, "scenario-summary.json lists no "+c.id)
		if c.lines > 0 {
			c.reasons = append(c.reasons, plural(c.lines, "request line")+" of its User-Agent that no client of scenario-summary.json accounts for")
		}
		return
	}
	if c.rec.UserAgent != c.agent {
		c.reasons = append(c.reasons, fmt.Sprintf("scenario-summary.json names its User-Agent %q, not %q", c.rec.UserAgent, c.agent))
	}
	if c.lines == 0 {
		c.reasons = append(c.reasons, "no request line in the window")
	}
	recorded := map[int]bool{}
	for _, o := range c.rec.Openings {
		recorded[o.K] = true
	}
	if len(c.rec.Openings) == 0 {
		c.reasons = append(c.reasons, "no opening in scenario-summary.json")
	}
	for _, k := range ks {
		if !recorded[k] {
			c.reasons = append(c.reasons, fmt.Sprintf("no opening k=%d in scenario-summary.json, which another client records", k))
		}
	}
	if c.lines > 0 {
		for _, o := range c.rec.Openings {
			if c.byOpening[o.K] == 0 {
				c.reasons = append(c.reasons, fmt.Sprintf("its opening k=%d has no request line between its time and the next opening's", o.K))
			}
		}
	}
	if c.early > 0 {
		c.reasons = append(c.reasons, plural(c.early, "request line")+" before its first opening's time")
	}
	switch d := c.rec.Sent - c.lines; {
	case d == 1:
		c.reasons = append(c.reasons, "1 sent request has no request line")
	case d > 1:
		c.reasons = append(c.reasons, num(float64(d), 0)+" sent requests have no request line")
	case d < 0:
		c.reasons = append(c.reasons, plural(-d, "request line")+" more than it sent")
	}
}

// failedText is the record's failed requests over its openings, with the 304s among them.
func (c *scenarioClient) failedText() string {
	if c.rec == nil {
		return "-"
	}
	var t pageScenarioOpeningSummary
	for _, o := range c.rec.Openings {
		t.add(o)
	}
	return failedCountText(t)
}

func failedCountText(t pageScenarioOpeningSummary) string {
	text := num(float64(t.Failed), 0)
	if t.NotModified > 0 {
		text += fmt.Sprintf(" (%s 304)", num(float64(t.NotModified), 0))
	}
	return text
}

// accountScenarioClients accounts for each of the scenario's ten clients (pageScenarioClients): its
// record in sum and its request lines in lines, each in the time of the opening it falls in, from
// that opening's scheduled offset to the next one's. It answers the clients, in order, and the
// failures that belong to no one client.
func accountScenarioClients(sum *pageScenarioSummary, lines []scenarioLine) ([]*scenarioClient, []string) {
	fixed := pageScenarioClients()
	var failures []string
	recs := map[string]*pageScenarioClientSummary{}
	for i := range sum.Clients {
		rec := &sum.Clients[i]
		switch {
		case !slices.ContainsFunc(fixed, func(f pageScenarioClient) bool { return f.ID == rec.ID }):
			failures = append(failures, fmt.Sprintf("scenario-summary.json lists a client %q, which is none of the scenario's", rec.ID))
		case recs[rec.ID] != nil:
			failures = append(failures, "scenario-summary.json lists "+rec.ID+" twice")
		default:
			recs[rec.ID] = rec
		}
	}
	offsets := map[int]float64{}
	for _, rec := range recs {
		for _, o := range rec.Openings {
			offsets[o.K] = o.ScheduledOffsetS
		}
	}
	ks := slices.Sorted(maps.Keys(offsets))
	if len(ks) == 0 {
		failures = append(failures, "scenario-summary.json records no opening of any client")
	}
	clients := make([]*scenarioClient, len(fixed))
	byAgent := map[string]*scenarioClient{}
	for i, f := range fixed {
		clients[i] = &scenarioClient{id: f.ID, agent: f.UserAgent, rec: recs[f.ID], byOpening: map[int]int{}}
		byAgent[f.UserAgent] = clients[i]
	}
	for _, l := range lines {
		c := byAgent[l.agent]
		c.lines++
		k, in := 0, false
		for _, at := range ks {
			if !l.at.Before(sum.WindowStart.Add(time.Duration(offsets[at] * float64(time.Second)))) {
				k, in = at, true
			}
		}
		if in {
			c.byOpening[k]++
		} else {
			c.early++
		}
	}
	for _, c := range clients {
		c.judge(ks)
	}
	return clients, failures
}

// populationCells are one population's cells: the counts its requests were scheduled with
// (scheduled, dropped, sent, answered, failed), then rl's cells, its 200s and 304s and how many of
// its requests or schedule entries no row or route could be credited with.
func populationCells(name string, counts []string, rl *routeLatency, attribution int) []string {
	cells := append([]string{name}, counts...)
	cells = append(cells, rl.cells()...)
	return append(cells, num(float64(rl.status[200]), 0), num(float64(rl.status[304]), 0), num(float64(attribution), 0))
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
	control := fs.Bool("control", false, "judge the step as the negative control on a build whose question-map handler is delayed: without --scenario the bare question-map row must fail p95 and the answers poll's pass, with it the bare and the scenario question-map rows must both fail p95")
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
	// The judged row is reported wherever the step has a scenario, with no request line where it has
	// none, so that a scenario that sent no question-map read fails on it rather than passes on no row.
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
	for _, row := range rows[:bareRows] {
		row.judge()
		if len(row.reasons) > 0 {
			failures = append(failures, row.label()+": "+strings.Join(row.reasons, "; "))
		}
	}
	failures = append(failures, refused...)
	for _, row := range rows[bareRows:] {
		row.judge()
		if len(row.reasons) > 0 {
			failures = append(failures, row.label()+": "+strings.Join(row.reasons, "; "))
		}
		// A row that takes no verdict still holds the scenario's population to its account: its
		// request lines that no route of scenario-summary.json is credited with are attribution
		// failures, which the judged row reports as its own reason.
		if !row.judged && row.credit != nil && len(row.credit.routes) == 0 && row.lines() > 0 {
			failures = append(failures, fmt.Sprintf("page scenario: attribution failure: %s of %s, a row no route of scenario-summary.json is credited to",
				plural(row.lines(), "request line"), row.label()))
		}
	}
	failures = append(failures, scenRefused...)
	failures = append(failures, clientFailures...)
	for _, c := range clients {
		if len(c.reasons) > 0 {
			failures = append(failures, c.id+": "+strings.Join(c.reasons, "; "))
		}
	}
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
		md.line("The step is set aside (%s set_aside), so no route takes a verdict: %s\n", asideFile, aside.Why)
	}
	if scen != nil {
		md.line("The page scenario's requests, told by their clients' fixed User-Agents (dispatch-map-scenario/client-00 to client-09), are reported in their own `scenario <METHOD> <route>` rows and in no other row, and credited against %s. Of those rows only `scenario %s` takes a verdict; each other one is reported with its numbers and not judged. Each person request of this step uses session-cookie admission: a cache miss reads the session generation and membership, while a warm identity-cache entry sends neither statement. Header steps use header admission instead.\n",
			*scenarioPath, scenarioJudgedRoute)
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
		scenarioReport{path: *scenarioPath, polls: rows[:bareRows], scenario: rows[bareRows:], sched: sched, mixRefused: len(refused),
			clients: clients, credited: scenCredited, refused: scenRefused, aside: aside}.write(&md)
	}
	for _, m := range lg.malformed {
		md.line("malformed request line %d: %s", m.line, m.reason)
	}
	// With --control the step's own verdict is evidence, and the control's is the last line.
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

// controlVerdict judges a step run on a build whose question-map handler is delayed, from its bare
// rows and its scenario rows, once each row is judged: it answers why the step passes as a control,
// or an error naming why it does not. Without a scenario (withScenario false) the bare question-map
// row must fail p95 and the answers poll's row pass, so that the delay, not the step, failed it;
// with one, the bare and the scenario question-map rows must both fail p95. A step set aside took no
// verdict, so it is no control.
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
	failsP95 := func(rows []*latencyRow, key routeKey, label string) string {
		row, err := find(rows, key, label)
		switch {
		case err != nil:
			reasons = append(reasons, err.Error())
		case row.p95Breach == "":
			reasons = append(reasons, fmt.Sprintf("%s does not fail p95 (its verdict: %s)", label, row.verdict()))
		}
		if row == nil {
			return ""
		}
		return row.p95Breach
	}
	mapLabel := questionMapPollRoute.String()
	mapBreach := failsP95(bare, questionMapPollRoute, mapLabel)
	if withScenario {
		scenarioLabel := "scenario " + scenarioJudgedRoute.String()
		scenarioBreach := failsP95(scenario, scenarioJudgedRoute, scenarioLabel)
		if len(reasons) > 0 {
			return "", errors.New(strings.Join(reasons, "; "))
		}
		return fmt.Sprintf("%s fails p95 (%s) and %s fails p95 (%s), as both question-map rows must on the delayed build",
			mapLabel, mapBreach, scenarioLabel, scenarioBreach), nil
	}
	answersLabel := answersPollRoute.String()
	if answers, err := find(bare, answersPollRoute, answersLabel); err != nil {
		reasons = append(reasons, err.Error())
	} else if v := answers.verdict(); v != "pass" {
		reasons = append(reasons, fmt.Sprintf("%s does not pass (its verdict: %s), so the step fails beyond the delayed question map", answersLabel, v))
	}
	if len(reasons) > 0 {
		return "", errors.New(strings.Join(reasons, "; "))
	}
	return fmt.Sprintf("%s fails p95 (%s) and %s passes, as the delayed build's question map must fail alone", mapLabel, mapBreach, answersLabel), nil
}

// scenarioReport is what a report with --scenario gives beside its rows: the routes of
// scenario-summary.json (path), each with the scenario row it is credited to (credited) or why it
// is credited to none (refused); each client's account; and the two populations' table, the polls'
// rows (polls, those --routes lists counted against the mix of sched, mixRefused the mix lines no
// listed route took) beside the scenario's.
type scenarioReport struct {
	path              string
	polls, scenario   []*latencyRow
	sched             map[routeKey]*scheduledCounts
	mixRefused        int
	clients           []*scenarioClient
	credited, refused []string
	aside             *setAsideSummary
}

func (r scenarioReport) write(md *markdown) {
	path, clients, aside := r.path, r.clients, r.aside
	n := func(v int) string { return num(float64(v), 0) }
	md.line("Routes of %s, each credited to the scenario row its path matches:", path)
	for _, line := range append(r.credited, r.refused...) {
		md.line("- %s", line)
	}
	md.line("")

	md.line("Clients of %s, each with its request lines in the window in each opening's time (k: lines):", path)
	md.header("client", "user_agent", "openings", "scheduled", "dropped", "sent", "answered", "failed", "count", "verdict")
	for _, c := range clients {
		verdict := "pass"
		switch {
		case aside != nil:
			verdict = "no verdict: the step is set aside"
		case len(c.reasons) > 0:
			verdict = "FAIL: " + mdEscape(strings.Join(c.reasons, "; "))
		}
		if c.rec == nil {
			md.row(c.id, c.agent, "-", "-", "-", "-", "-", "-", n(c.lines), verdict)
			continue
		}
		var openings []string
		for _, o := range c.rec.Openings {
			openings = append(openings, fmt.Sprintf("k=%d: %s", o.K, n(c.byOpening[o.K])))
		}
		md.row(c.id, mdEscape(c.rec.UserAgent), strings.Join(openings, ", "), n(c.rec.Scheduled), n(c.rec.Dropped), n(c.rec.Sent),
			n(c.rec.Answered), c.failedText(), n(c.lines), verdict)
	}
	md.line("")

	var pollRLs []*routeLatency
	var pc scheduledCounts
	for _, row := range r.polls {
		if !row.judged {
			continue
		}
		pollRLs = append(pollRLs, row.rl)
		if c := r.sched[row.key]; c != nil {
			pc.scheduled, pc.dropped, pc.sent, pc.answered, pc.failed = pc.scheduled+c.scheduled, pc.dropped+c.dropped, pc.sent+c.sent, pc.answered+c.answered, pc.failed+c.failed
		}
	}
	pollCounts := []string{"-", "-", "-", "-", "-"}
	if r.sched != nil {
		pollCounts = []string{n(pc.scheduled), n(pc.dropped), n(pc.sent), n(pc.answered), n(pc.failed)}
	}
	var scenRLs []*routeLatency
	unattributed := len(r.refused)
	for _, row := range r.scenario {
		scenRLs = append(scenRLs, row.rl)
		if row.credit != nil && len(row.credit.routes) == 0 {
			unattributed += row.lines()
		}
	}
	var sc pageScenarioClientSummary
	var t pageScenarioOpeningSummary
	for _, c := range clients {
		if c.rec == nil {
			unattributed += c.lines
			continue
		}
		sc.Scheduled, sc.Dropped, sc.Sent, sc.Answered = sc.Scheduled+c.rec.Scheduled, sc.Dropped+c.rec.Dropped, sc.Sent+c.rec.Sent, sc.Answered+c.rec.Answered
		for _, o := range c.rec.Openings {
			t.add(o)
		}
	}
	md.line("Each population of the step: the polls' rows (those --routes lists), counted against the mix of --scheduled, and the scenario's rows, counted against %s. Attribution failures are the mix lines no listed route takes, and the scenario's request lines no route or client of %s accounts for and its routes credited to no row:", path, path)
	md.header("population", "scheduled", "dropped", "sent", "answered", "failed", "count", "p50 ms", "p95 ms", "p99 ms", "max ms", "≥ 1 s",
		"4xx", "499", "5xx", "503", "mean db_ms", "mean db_wait_ms", "200s", "304s", "attribution failures")
	md.row(populationCells("polls", pollCounts, mergeLatency(pollRLs), r.mixRefused)...)
	md.row(populationCells("page scenario", []string{n(sc.Scheduled), n(sc.Dropped), n(sc.Sent), n(sc.Answered), failedCountText(t)},
		mergeLatency(scenRLs), unattributed)...)
	md.line("")
}
