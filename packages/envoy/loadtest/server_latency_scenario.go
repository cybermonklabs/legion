package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	pageScenarioSHA256         = "4a5df254519d659362658119993de1f7c1fe0873593409753350f6dc490be88a"
	scenarioRequestsPerOpening = 40
	scenarioMapsPerOpening     = 2
)

func pageScenarioAgents() map[string]bool {
	agents := map[string]bool{}
	for _, c := range pageScenarioClients() {
		agents[c.UserAgent] = true
	}
	return agents
}

var scenarioJudgedRoute = questionMapPollRoute

type scenarioLine struct {
	at       time.Time
	agent    string
	key      routeKey
	answered bool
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

func (row *latencyRow) judgeScenario() {
	if row.credit == nil {
		row.reasons = append(row.reasons, "no --scenario names the scenario-summary.json that accounts for the page scenario's requests")
		return
	}
	if len(row.credit.routes) == 0 {
		row.reasons = append(row.reasons, "no route of scenario-summary.json is credited to it, so no request the scenario sent accounts for its request lines")
	}
	expected := pageScenarioClientCount * pageScenarioOpeningCount * scenarioMapsPerOpening
	if row.credit.scheduled != expected {
		row.reasons = append(row.reasons, fmt.Sprintf("%d scheduled, want %d for the frozen scenario's map requests", row.credit.scheduled, expected))
	}
	if row.credit.sent != row.credit.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%d sent of %d scheduled", row.credit.sent, row.credit.scheduled))
	}
	if row.credit.answered != row.credit.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%d client-answered of %d scheduled", row.credit.answered, row.credit.scheduled))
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
	if rl.twoXX != row.credit.scheduled {
		row.reasons = append(row.reasons, fmt.Sprintf("%s answered 2xx of %s scheduled", num(float64(rl.twoXX), 0), num(float64(row.credit.scheduled), 0)))
	}
}

type scenarioClient struct {
	id, agent, login string
	rec              *pageScenarioClientSummary
	lines            int
	early            int
	byOpening        map[int]int
	mapsByOpening    map[int]int
	reasons          []string
}

func (c *scenarioClient) judge(openings []pageScenarioOpening) {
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
	if c.rec.Login != c.login {
		c.reasons = append(c.reasons, fmt.Sprintf("scenario-summary.json names its login %q, not %q", c.rec.Login, c.login))
	}
	if c.lines == 0 {
		c.reasons = append(c.reasons, "no request line in the window")
	}
	if len(c.rec.Openings) != len(openings) {
		c.reasons = append(c.reasons, fmt.Sprintf("scenario-summary.json lists %d openings, want %d", len(c.rec.Openings), len(openings)))
	}
	recorded := map[int]bool{}
	var totals pageScenarioOpeningSummary
	for _, o := range c.rec.Openings {
		if recorded[o.K] {
			c.reasons = append(c.reasons, fmt.Sprintf("scenario-summary.json lists opening k=%d twice", o.K))
		}
		recorded[o.K] = true
		if o.K < 0 || o.K >= len(openings) {
			c.reasons = append(c.reasons, fmt.Sprintf("scenario-summary.json lists unknown opening k=%d", o.K))
		} else if want := openings[o.K].OffsetS; o.ScheduledOffsetS != float64(want) {
			c.reasons = append(c.reasons, fmt.Sprintf("opening k=%d has scheduled offset %v s, want %d s", o.K, o.ScheduledOffsetS, want))
		}
		if o.Scheduled != scenarioRequestsPerOpening || o.Sent != scenarioRequestsPerOpening || o.Answered != scenarioRequestsPerOpening ||
			o.Dropped != 0 || o.Failed != 0 || o.NotModified != 0 {
			c.reasons = append(c.reasons, fmt.Sprintf("opening k=%d: scheduled %d, sent %d, answered %d, dropped %d, failed %d, not_modified %d; want 40 scheduled, 40 sent, 40 client-answered, zero dropped, failed and 304",
				o.K, o.Scheduled, o.Sent, o.Answered, o.Dropped, o.Failed, o.NotModified))
		}
		totals.add(o)
	}
	for _, o := range openings {
		if !recorded[o.K] {
			c.reasons = append(c.reasons, fmt.Sprintf("no opening k=%d in scenario-summary.json", o.K))
		}
		if c.lines > 0 && c.byOpening[o.K] == 0 {
			c.reasons = append(c.reasons, fmt.Sprintf("its opening k=%d has no request line between its time and the next opening's", o.K))
		}
	}
	if c.rec.Scheduled != totals.Scheduled || c.rec.Sent != totals.Sent || c.rec.Answered != totals.Answered || c.rec.Dropped != totals.Dropped {
		c.reasons = append(c.reasons, fmt.Sprintf("client totals (scheduled %d, sent %d, answered %d, dropped %d) differ from its openings (scheduled %d, sent %d, answered %d, dropped %d)",
			c.rec.Scheduled, c.rec.Sent, c.rec.Answered, c.rec.Dropped, totals.Scheduled, totals.Sent, totals.Answered, totals.Dropped))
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
	for _, o := range openings {
		if c.byOpening[o.K] > 0 && c.mapsByOpening[o.K] != scenarioMapsPerOpening {
			c.reasons = append(c.reasons, fmt.Sprintf("opening k=%d has %s, want %d",
				o.K, plural(c.mapsByOpening[o.K], "successful question-map request line"), scenarioMapsPerOpening))
		}
	}
}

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

func accountScenarioClients(sum *pageScenarioSummary, lines []scenarioLine) ([]*scenarioClient, []string) {
	fixed := pageScenarioClients()
	var failures []string
	if sum.ScenarioSHA256 != pageScenarioSHA256 {
		failures = append(failures, fmt.Sprintf("scenario-summary.json scenario_sha256 %q, want the frozen %s", sum.ScenarioSHA256, pageScenarioSHA256))
	}
	if len(sum.Clients) != len(fixed) {
		failures = append(failures, fmt.Sprintf("scenario-summary.json lists %d clients, want %d", len(sum.Clients), len(fixed)))
	}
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
	openings := pageScenarioOpenings()
	clients := make([]*scenarioClient, len(fixed))
	byAgent := map[string]*scenarioClient{}
	for i, f := range fixed {
		clients[i] = &scenarioClient{id: f.ID, agent: f.UserAgent, login: signInLogin(f.Name), rec: recs[f.ID],
			byOpening: map[int]int{}, mapsByOpening: map[int]int{}}
		byAgent[f.UserAgent] = clients[i]
	}
	for _, l := range lines {
		c := byAgent[l.agent]
		c.lines++
		k, in := 0, false
		for _, opening := range openings {
			if !l.at.Before(sum.WindowStart.Add(time.Duration(opening.OffsetS) * time.Second)) {
				k, in = opening.K, true
			}
		}
		if in {
			c.byOpening[k]++
			if l.key == scenarioJudgedRoute && l.answered {
				c.mapsByOpening[k]++
			}
		} else {
			c.early++
		}
	}
	for _, c := range clients {
		c.judge(openings)
	}
	var clientTotals, routeTotals pageScenarioRouteSummary
	for _, c := range sum.Clients {
		clientTotals.Scheduled += c.Scheduled
		clientTotals.Sent += c.Sent
		clientTotals.Answered += c.Answered
	}
	for _, r := range sum.Routes {
		routeTotals.Scheduled += r.Scheduled
		routeTotals.Sent += r.Sent
		routeTotals.Answered += r.Answered
	}
	if routeTotals != clientTotals {
		failures = append(failures, fmt.Sprintf("scenario-summary.json route totals (scheduled %d, sent %d, answered %d) differ from client totals (scheduled %d, sent %d, answered %d)",
			routeTotals.Scheduled, routeTotals.Sent, routeTotals.Answered, clientTotals.Scheduled, clientTotals.Sent, clientTotals.Answered))
	}
	return clients, failures
}

func populationCells(name string, counts []string, rl *routeLatency, attribution int) []string {
	cells := append([]string{name}, counts...)
	cells = append(cells, rl.cells()...)
	return append(cells, num(float64(rl.status[200]), 0), num(float64(rl.status[304]), 0), num(float64(attribution), 0))
}

func writeScenarioPreface(md *markdown, path string, sum *pageScenarioSummary) {
	md.line("The page scenario's requests, told by their clients' fixed User-Agents (dispatch-map-scenario/client-00 to client-09), are reported in their own `scenario <METHOD> <route>` rows and in no other row, and credited against %s (scenario_sha256 %q, required frozen digest %s). Of those rows only `scenario %s` takes a verdict; each other one is reported with its numbers and not judged. Each person request of this step uses session-cookie admission: a cache miss reads the session generation and membership, while a warm identity-cache entry sends neither statement. Header steps use header admission instead.\n",
		path, mdEscape(sum.ScenarioSHA256), pageScenarioSHA256, scenarioJudgedRoute)
}

type scenarioReport struct {
	path              string
	failures          []string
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
	for _, failure := range r.failures {
		md.line("Scenario integrity: %s", failure)
	}
	md.line("")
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
	md.line("Opening accounting of %s (actual replay counts, not inferred from server successes):", path)
	md.header("client opening", "scheduled offset s", "actual offset s", "scheduled", "sent", "client-answered", "dropped", "failed", "304s", "server lines")
	for _, c := range clients {
		if c.rec == nil {
			continue
		}
		for _, o := range c.rec.Openings {
			md.row(fmt.Sprintf("%s k=%d", c.id, o.K), fmt.Sprint(o.ScheduledOffsetS), fmt.Sprint(o.ActualOffsetS),
				n(o.Scheduled), n(o.Sent), n(o.Answered), n(o.Dropped), n(o.Failed), n(o.NotModified), n(c.byOpening[o.K]))
		}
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
