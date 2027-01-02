package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	measureLoadPlan          = "load.plan"
	measureLoadPeakHour      = "load.peak_hour"
	measureLoadRouteFormat   = "load.route.%s %s"
	measureLoadOpensFormat   = "load.socket_opens.%s %s"
	measureLoadSocketsFormat = "load.open_sockets.%s %s"
	unitSockets              = "sockets"
	unitDatabaseMs           = "ms"
	unitWrites               = "writes"
	unitSearches             = "searches"
	notPartOfThisStep        = "not part of this step"
)

const (
	plannedCountDeviations = 4
	requiredRateTolerance  = 1e-9
	openSocketsTolerance   = 0.05
)

type mixPlanFile struct {
	Name   string
	SHA256 string
	Unread string
	Doc    mixDocument
}

// judgedMixFile is the run's mix as the Job's log carries it to the judge, without its routes' keys: the judge reads
// none, and only the mix's maker can say what they name.
const judgedMixFile = "judged-mix.json"

func writeJudgedMix(dir string, doc mixDocument, sha string) error {
	doc.JudgedFrom, doc.Routes = cmp.Or(doc.JudgedFrom, sha), slices.Clone(doc.Routes)
	for i := range doc.Routes {
		doc.Routes[i].Keys = []mixKeySpread{}
	}
	text, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, judgedMixFile), append(text, '\n'), 0o644)
}

func readMixPlan(step, mixFlag string) (*mixPlanFile, error) {
	path, err := findMixFile(step, mixFlag)
	if err != nil {
		return &mixPlanFile{Unread: err.Error()}, nil
	}
	doc, sha, err := readMixDocument(path)
	if err != nil {
		return nil, err
	}
	return &mixPlanFile{Name: filepath.Base(path), SHA256: cmp.Or(doc.JudgedFrom, sha), Doc: doc}, nil
}

func (d mixDocument) routesPerDay() map[string]float64 {
	perDay := map[string]float64{}
	for _, r := range d.Routes {
		perDay[mixEntryName(r.Method, r.Route, "")] += r.RequestsPerDay
	}
	return perDay
}

func (in judgeInput) planUnread() string {
	p := in.Plan
	switch {
	case in.Load == nil:
		return "the run drove no saved mix"
	case p == nil:
		return "the judge was given no mix file; name the one that the run drove with -mix"
	case p.Unread != "":
		return p.Unread
	case p.SHA256 != in.Load.MixSHA256:
		return fmt.Sprintf("the SHA-256 of %s is %s and the run's record names %s, so the run drove another file", p.Name, p.SHA256, cmp.Or(in.Load.MixSHA256, "none"))
	}
	return ""
}

type sentMount struct {
	mount string
	share float64
}

func sentAs(moved []mixAddressMoved, inMix string) []sentMount {
	var out []sentMount
	ended := false
	for _, m := range moved {
		if m.From != inMix {
			continue
		}
		if m.To == "" {
			ended = true
			continue
		}
		mount := mountPattern(mountOf(m.To))
		i := slices.IndexFunc(out, func(s sentMount) bool { return s.mount == mount })
		if i < 0 {
			i, out = len(out), append(out, sentMount{mount: mount})
		}
		out[i].share += cmp.Or(m.Share, 1)
	}
	if len(out) == 0 && !ended {
		return []sentMount{{mount: inMix, share: 1}}
	}
	return out
}

func (rec *mixRecord) sentAs(e mixEntryRecord) []sentMount {
	if e.MovedFrom == "" {
		return []sentMount{{mount: e.Method + " " + e.Route, share: 1}}
	}
	return sentAs(rec.Differences.movedAddresses(), e.MovedFrom)
}

func (in judgeInput) agentsPlan() (*mixAgents, []mixPlannedRoute, string) {
	p, why := in.Plan, in.planUnread()
	switch {
	case why != "":
		return nil, nil, why
	case p.Doc.Agents == nil:
		return nil, nil, fmt.Sprintf("%s is a capture of schema %d, which plans no rate for a route; the planned load is in a file with an agents block", p.Name, p.Doc.Schema)
	}
	routes, err := p.Doc.plannedRoutes(in.Load.MixChanges, cmp.Or(in.Load.Share, 1))
	if err != nil {
		return nil, nil, fmt.Sprintf("%s gives no planned rates: %v", p.Name, err)
	}
	return p.Doc.Agents, movePlanned(routes, in.Load.Addresses), ""
}

func planMeasures(in judgeInput, line loadLine) []measure {
	if in.Floors != floorsTenfold && (in.Plan == nil || in.Plan.Doc.Agents == nil) {
		return nil
	}
	agents, routes, why := in.agentsPlan()
	if why != "" {
		m := line(measureLoadPlan, "", "", 0, nil, why)
		m.Limit, m.State = nil, measureFail
		return []measure{m}
	}
	f := in.Load
	plan := line(measureLoadPlan, "", "", 0, nil, in.planText(agents))
	plan.Limit, plan.State = nil, measurePass
	multiple := line(measureLoadRateMultiple, unitMultiple, compareEqual, agents.Multiple, new(f.RateMultiple),
		fmt.Sprintf("the run's rate multiple is %g and its session multiple %g; the mix file's own multiple is %g", f.RateMultiple, f.SessionMultiple, agents.Multiple))
	if f.SessionMultiple != agents.Multiple {
		multiple.State = measureFail
	}
	out := []measure{plan, multiple, peakHourMeasure(agents, line)}
	var opens []measure
	for _, r := range routes {
		switch {
		case r.PerSecond == 0 && r.RequiredPerSecond == 0:
		case r.Route == accesslog.LiveSocketRoute, r.Route == mixDocSocketRoute:
			m := in.plannedRouteMeasure(measureLoadOpensFormat, r, line)
			m.Gated, m.Reason = false, joinReasons("reported; the route is held to its open sockets", m.Reason)
			opens = append(opens, m)
		default:
			out = append(out, in.plannedRouteMeasure(measureLoadRouteFormat, r, line))
		}
	}
	for _, route := range []string{accesslog.LiveSocketRoute, mixDocSocketRoute} {
		out = append(out, in.openSocketsMeasure(agents, route, line))
	}
	return append(out, opens...)
}

type hourChoice struct {
	unit, what string
	perAgent   func(*mixWeekHour) float64
}

func hourChosenBy(by string) hourChoice {
	switch by {
	case mixChosenByWrites:
		return hourChoice{unitWrites, "writes", func(h *mixWeekHour) float64 { return h.WritesPerAgent }}
	case mixChosenBySearches:
		return hourChoice{unitSearches, "searches", func(h *mixWeekHour) float64 { return h.SearchesPerAgent }}
	}
	return hourChoice{unitDatabaseMs, "database time", func(h *mixWeekHour) float64 { return h.DBMsPerAgent }}
}

func peakHourMeasure(agents *mixAgents, line loadLine) measure {
	chosen := hourChosenBy(agents.chosenBy())
	var peak, highest *mixWeekHour
	for i := range agents.Hours {
		switch h := &agents.Hours[i]; {
		case h.Hour.Equal(agents.Hour):
			peak = h
		case h.Counted && (highest == nil || chosen.perAgent(h) > chosen.perAgent(highest)):
			highest = h
		}
	}
	at := func(h time.Time) string { return h.UTC().Format(time.RFC3339) }
	failed := func(why string) measure {
		m := line(measureLoadPeakHour, chosen.unit, "", 0, nil, why)
		m.Limit, m.State = nil, measureFail
		return m
	}
	switch {
	case peak == nil:
		return failed(fmt.Sprintf("the mix file's table of hours lacks %s, the one from %s", agents.hourName(), at(agents.Hour)))
	case !peak.Counted:
		return failed(fmt.Sprintf("%s, from %s, is no hour that counts: %s", agents.hourName(), at(peak.Hour), strings.Join(peak.Why, "; ")))
	case chosen.perAgent(peak) <= 0:
		return failed(fmt.Sprintf("the mix file's table of hours gives no %s for each connected agent in the hour from %s", chosen.what, at(peak.Hour)))
	case highest == nil:
		return line(measureLoadPeakHour, chosen.unit, compareAtLeast, 0, new(chosen.perAgent(peak)),
			fmt.Sprintf("%s for each connected agent in the hour from %s, the one hour that counts", chosen.what, at(peak.Hour)))
	}
	return line(measureLoadPeakHour, chosen.unit, compareAtLeast, chosen.perAgent(highest), new(chosen.perAgent(peak)),
		fmt.Sprintf("%s for each connected agent in the hour from %s; the highest of the other hours that count is that from %s", chosen.what, at(peak.Hour), at(highest.Hour)))
}

func (a *mixAgents) stepVerdict() string {
	if !a.afterJudgedHour() {
		return ""
	}
	return fmt.Sprintf("the hour from %s, chosen by %s, in a step after the judged hour from %s: its lines have the same limits and change nothing of the judged hour's result",
		a.Hour.UTC().Format(time.RFC3339), a.ChosenBy, a.JudgedHour.UTC().Format(time.RFC3339))
}

func (in judgeInput) openSocketsMeasure(agents *mixAgents, route string, line loadLine) measure {
	id := fmt.Sprintf(measureLoadSocketsFormat, "GET", route)
	i := slices.IndexFunc(agents.Sockets, func(s mixAgentSocket) bool { return s.Route == route })
	if i < 0 {
		m := line(id, unitSockets, "", 0, nil, "the mix file names no number of open sockets for this route")
		m.Limit, m.State = nil, measureFail
		return m
	}
	s := agents.Sockets[i]
	mean := in.Load.SocketsMean[route]
	return line(id, unitSockets, compareWithin, s.MustHave, &mean,
		fmt.Sprintf("the mean number open in the window; %.6g must be open, from the %.6g of agents, %.6g of browsers and %.6g of the client counted once in production's hour",
			s.MustHave, s.InHour.Agents, s.InHour.Browsers, s.InHour.Once))
}

func (in judgeInput) planText(agents *mixAgents) string {
	changes := "no mix change of the run added to them"
	if len(in.Load.MixChanges) > 0 {
		changes = "with the run's mix changes applied: `" + strings.Join(in.Load.MixChanges, "`, `") + "`"
	}
	return joinReasons(agents.stepVerdict(), fmt.Sprintf("the planned rates are those of %s (SHA-256 %s), at a share of %g, for %d agents in the hour from %s, chosen by %s, by the rules of version %s of the measurement page, %s; "+
		"a route passes where its planned rate is at least its required rate and its sent count at least its planned count less %d times the square root of that count",
		in.Plan.Name, in.Plan.SHA256, cmp.Or(in.Load.Share, 1), agents.Target, agents.Hour.UTC().Format(time.RFC3339), agents.chosenBy(), agents.Page.Rules, changes, plannedCountDeviations))
}

func plannedRateFault(required, planned, count float64, sent int64) (fewest float64, fault string) {
	fewest = count - plannedCountDeviations*math.Sqrt(count)
	if required-planned > requiredRateTolerance*required {
		fault = "the planned rate is under the required rate"
	}
	if float64(sent) < fewest {
		fault = joinReasons(fault, "the sent count is under the fewest that the planned count allows")
	}
	return fewest, fault
}

func (in judgeInput) plannedRouteMeasure(idFormat string, r mixPlannedRoute, line loadLine) measure {
	id := fmt.Sprintf(idFormat, r.Method, r.Route)
	seconds := in.Load.WindowSeconds
	if seconds <= 0 {
		return line(id, unitCount, compareAtLeast, 0, nil, "the run names no measured window")
	}
	var offered, sent int64
	entered := false
	for _, e := range in.Entries {
		if e.MovedFrom == "" && e.Method == r.Method && e.Route == r.Route {
			entered, offered, sent = true, offered+e.Offered, sent+e.Sent
		}
	}
	for _, m := range in.Load.Addresses {
		if mountOf(m.To) == (mountedRoute{Method: r.Method, Pattern: r.Route}) {
			entered, offered, sent = true, offered+m.Offered, sent+m.Sent
		}
	}
	count := r.PerSecond * seconds
	fewest, fault := plannedRateFault(r.RequiredPerSecond, r.PerSecond, count, sent)
	facts := fmt.Sprintf("required %.6g requests/s, planned %.6g requests/s, so %.1f in the window; offered %d, sent %d; the fewest is %.1f - %d × √%.1f = %.1f",
		r.RequiredPerSecond, r.PerSecond, count, offered, sent, count, plannedCountDeviations, count, fewest)
	switch {
	case !r.HighestDay.IsZero():
		facts += fmt.Sprintf("; the route had no request in the hour, so the required rate is that of the mean day and the planned one that of its highest counted day, %s", r.HighestDay.Format(time.DateOnly))
	case r.Average:
		facts += "; the route had no request in the hour, so its rate is that of the mean day"
	}
	if r.Added {
		facts += "; a mix change of the run added requests to it"
	}
	if !entered {
		return in.unsentRouteMeasure(line(id, unitCount, compareAtLeast, max(0, fewest), nil, facts), r)
	}
	m := line(id, unitCount, compareAtLeast, max(0, fewest), new(float64(sent)), joinReasons(fault, facts))
	m.State = measurePass
	if fault != "" {
		m.State = measureFail
	}
	return m
}

func (in judgeInput) unsentRouteMeasure(m measure, r mixPlannedRoute) measure {
	m.State = measureFail
	name := mixEntryName(r.Method, r.Route, "")
	i := slices.IndexFunc(in.Load.LeftOut, func(l mixLeftOut) bool {
		route, _, _ := strings.Cut(l.Name, "?")
		return route == name
	})
	if i < 0 {
		m.Reason = joinReasons("the run never sent this route: its record holds no entry of it", m.Reason)
		return m
	}
	why := in.Load.LeftOut[i].Why
	perDay, inFile := in.Plan.Doc.routesPerDay()[name]
	switch {
	case !inFile || r.Added:
		m.Reason = joinReasons("the replay left this route out, and a mix change of the run added it: "+why, m.Reason)
	case perDay > mixRefuseAbove:
		m.Reason = joinReasons(fmt.Sprintf("the replay left this route out, and the mix file gives it %.1f requests on the mean day, over %d: %s",
			perDay, mixRefuseAbove, why), m.Reason)
	default:
		m.State, m.Gated = measureUnmeasured, false
		m.Reason = joinReasons(fmt.Sprintf("no verdict: the replay left this route out, and the mix file gives it %.1f requests on the mean day, at most %d: %s",
			perDay, mixRefuseAbove, why), m.Reason)
	}
	return m
}

type reportLoadPlan struct {
	File    string       `json:"file"`
	SHA256  string       `json:"sha256"`
	Changes []string     `json:"changes,omitempty"`
	LeftOut []mixLeftOut `json:"left_out,omitempty"`
	Agents  *mixAgents   `json:"agents"`
}

func (in judgeInput) loadPlan() *reportLoadPlan {
	agents, _, why := in.agentsPlan()
	if why != "" {
		return nil
	}
	return &reportLoadPlan{File: in.Plan.Name, SHA256: in.Plan.SHA256, Changes: in.Load.MixChanges, LeftOut: in.Load.LeftOut, Agents: agents}
}

func (p *reportLoadPlan) verdicts() []string {
	if p == nil || !p.Agents.afterJudgedHour() {
		return nil
	}
	return []string{p.Agents.stepVerdict()}
}

func renderLoadPlanMarkdown(b *strings.Builder, p *reportLoadPlan) {
	if p == nil {
		return
	}
	a := p.Agents
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	yes := map[bool]string{true: "yes", false: "no"}
	heading := "The planned load"
	if a.afterJudgedHour() {
		heading += " of a step after the judged hour"
	}
	fmt.Fprintf(b, "\n## %s, in the hour chosen by %s\n\nThe mix file `%s` (SHA-256 `%s`) plans the requests of %d connected agents, %g times production's mean of %.1f in %s.\n",
		heading, a.chosenBy(), p.File, p.SHA256, a.Target, a.Multiple, a.Connected, a.hourName())
	fmt.Fprintf(b, "The run follows the rules of version %s of the measurement page; its measured rates are %s.\n", a.Page.Rules,
		map[bool]string{true: "those of version " + a.Page.Rates, false: "in no later version that the mix file names"}[a.Page.Rates != ""])
	fmt.Fprintf(b, "The hour is the one from %s, with %.1f ms of database time for each connected agent. The hour with the most requests is the one from %s.\n\n",
		at(a.Hour), a.DBMsPerAgent, at(a.MostRequestsHour))
	if a.afterJudgedHour() {
		fmt.Fprintf(b, "The judged hour is the one from %s. This step's hour is sent at its mean rate, so a schedule of its minutes is %s.\n\n", at(a.JudgedHour), notPartOfThisStep)
	}
	fmt.Fprintf(b, "By the same mix file, %s.\n\n", a.searchErrors())
	fmt.Fprint(b, "| day | counts | connected agents | minutes of the request counter | minutes of the connected agents | minutes down | why |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, d := range a.Days {
		why := slices.Clone(d.Why)
		if d.FewAgents {
			why = append(why, "under half of the connected agents of the mean day of 7 to 11 December, which excludes no day")
		}
		fmt.Fprintf(b, "| %s | %s | %.1f | %d | %d | %d | %s |\n", d.Day.UTC().Format(time.DateOnly), yes[d.Counted], d.Connected,
			d.CounterMinutes, d.ConnectedMinutes, d.DownMinutes, mdEscape(strings.Join(why, "; ")))
	}
	perAgent := func(n float64) string {
		if n == 0 {
			return "-"
		}
		return fmt.Sprintf("%.4g", n)
	}
	fmt.Fprint(b, "\n| hour from | counts | database ms for each agent | writes for each agent | searches for each agent | requests | connected agents | minutes of the request counter | minutes of the connected agents | minutes down | why |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, h := range a.Hours {
		fmt.Fprintf(b, "| %s | %s | %.1f | %s | %s | %.0f | %.1f | %d | %d | %d | %s |\n", at(h.Hour), yes[h.Counted], h.DBMsPerAgent, perAgent(h.WritesPerAgent), perAgent(h.SearchesPerAgent), h.Requests, h.Connected,
			h.CounterMinutes, h.ConnectedMinutes, h.DownMinutes, mdEscape(strings.Join(h.Why, "; ")))
	}
	fmt.Fprint(b, "\n| kind of client | requests in production's hour | planned requests/s | share of the planned requests |\n| --- | --- | --- | --- |\n")
	for _, g := range a.Groups {
		fmt.Fprintf(b, "| %s | %.0f | %.6g | %.1f%% |\n", mdCell(g.Name), g.RequestsInHour, g.PlannedPerSecond, 100*g.PlannedShare)
	}
	for _, left := range a.NoAddress {
		fmt.Fprintf(b, "\nLeft out on purpose, by the measurement page: the requests that production names `%s`, which go to no address of Dispatch, so they are no gap of the replay. "+
			"Production's hour had %.0f, %.4g a second; at this load they would be %.4g a second.\n",
			left.Route, left.InHour.sum(), left.InHour.sum()/time.Hour.Seconds(), left.PerSecond)
	}
	if len(p.LeftOut) > 0 {
		fmt.Fprint(b, "\n| route the run left out | requests on the mean day | why |\n| --- | --- | --- |\n")
		for _, l := range p.LeftOut {
			fmt.Fprintf(b, "| %s | %.1f | %s |\n", mdCell(l.Name), l.RequestsPerDay, mdCell(l.Why))
		}
	}
}
