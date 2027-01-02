package main

import (
	"cmp"
	"fmt"
	"log"
	"slices"
	"strings"
)

const (
	lighterUnder       = 0.8
	comparedRouteShare = 0.01
)

const (
	measureLoadRouteCalls = "load.route_calls"
	lighterHeading        = "lighter than production: "
	notComparedHeading    = "not compared with production: "
)

const measureLighter measureState = "pass, not yet explained: lighter than production"

type explainedRoutes map[string]string

func (e explainedRoutes) String() string { return strings.Join(sortedKeys(e), ", ") }

func (e explainedRoutes) Set(v string) error {
	route, reason, _ := strings.Cut(v, "=")
	method, pattern, _ := strings.Cut(route, " ")
	reason = strings.TrimSpace(reason)
	switch {
	case method == "" || !strings.HasPrefix(pattern, "/"):
		return fmt.Errorf("%q is not a method and a pattern, as the report names a route (POST /api/v1/issues)", route)
	case reason == "" || strings.ContainsAny(reason, "\r\n"):
		return fmt.Errorf("%s needs one line of text after its =, which says why the run is lighter", route)
	case e[route] != "":
		return fmt.Errorf("%s is explained twice", route)
	}
	e[route] = reason
	return nil
}

type runRouteCalls struct {
	Method   string `json:"method"`
	Route    string `json:"route"`
	Requests int64  `json:"requests"`
	mixRouteCalls
}

func (c callTallies) runRoutes() []runRouteCalls {
	out := make([]runRouteCalls, 0, len(c))
	for key, t := range c {
		out = append(out, runRouteCalls{Method: key.method, Route: key.route, Requests: t.requests, mixRouteCalls: *t.calls()})
	}
	slices.SortFunc(out, func(a, b runRouteCalls) int {
		return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Method, b.Method))
	})
	return out
}

type reportRouteCalls struct {
	NotCompared string          `json:"not_compared,omitempty"`
	Lighter     []lighterCalls  `json:"lighter"`
	Routes      []comparedRoute `json:"routes"`
}

type lighterCalls struct {
	Route     string   `json:"route"`
	What      string   `json:"what"`
	Ratio     *float64 `json:"ratio,omitempty"`
	Why       string   `json:"why,omitempty"`
	Explained string   `json:"explained,omitempty"`
}

type comparedRoute struct {
	Route     string          `json:"route"`
	Kind      routeKind       `json:"kind"`
	Share     float64         `json:"share_of_its_kind"`
	Requests  int64           `json:"requests"`
	Succeeded int64           `json:"succeeded"`
	Numbers   []comparedCalls `json:"numbers"`
	Explained string          `json:"explained,omitempty"`
}

type comparedCalls struct {
	What       string     `json:"what"`
	Production callNumber `json:"production"`
	Run        callNumber `json:"run"`
	Ratio      *float64   `json:"ratio,omitempty"`
}

type callNumber struct {
	Value *int64 `json:"value,omitempty"`
	Lines int64  `json:"lines"`
	Why   string `json:"why,omitempty"`
}

func (n comparedNumber) of(calls *mixRouteCalls) callNumber {
	switch {
	case calls == nil:
		return callNumber{Why: "not in the mix file"}
	case calls.Succeeded == 0:
		return callNumber{Why: "no request with success"}
	}
	s := n.spreadIn(calls)
	if s == nil {
		return callNumber{Why: "not logged"}
	}
	out := callNumber{Value: n.valueIn(s), Lines: s.Lines}
	if out.Value == nil {
		out.Why = fmt.Sprintf("too few lines for a p95 (%d)", s.Lines)
	}
	return out
}

type comparedNumber struct {
	what     string
	spreadIn func(*mixRouteCalls) *mixSpread
	valueIn  func(*mixSpread) *int64
}

func comparedNumbers() []comparedNumber {
	dbCalls := func(c *mixRouteCalls) *mixSpread { return c.DBCalls }
	answerBytes := func(c *mixRouteCalls) *mixSpread { return c.AnswerBytes }
	median := func(s *mixSpread) *int64 { return &s.P50 }
	p95 := func(s *mixSpread) *int64 { return s.P95 }
	return []comparedNumber{
		{"median db_calls", dbCalls, median}, {"p95 db_calls", dbCalls, p95},
		{"median answer bytes", answerBytes, median}, {"p95 answer bytes", answerBytes, p95},
	}
}

func compareCalls(production, run *mixRouteCalls) []comparedCalls {
	var out []comparedCalls
	for _, n := range comparedNumbers() {
		c := comparedCalls{What: n.what, Production: n.of(production), Run: n.of(run)}
		if c.Production.Value != nil && c.Run.Value != nil && *c.Production.Value > 0 {
			c.Ratio = new(float64(*c.Run.Value) / float64(*c.Production.Value))
		}
		out = append(out, c)
	}
	return out
}

func (c comparedCalls) lighter() bool { return c.Ratio != nil && *c.Ratio < lighterUnder }

func (c comparedCalls) missing() bool {
	return strings.HasPrefix(c.What, "median ") && c.Production.Value != nil && c.Run.Value == nil
}

func (r *mixRoute) replayedInHour() float64 {
	if r.Basis == mixBasisAverage || r.Family == familyNone || r.Family == familyWebsockets {
		return 0
	}
	return r.InHour.sum()
}

func sentAs(moved []mixAddressMoved, inMix string) []string {
	var out []string
	for _, m := range moved {
		if m.From == inMix {
			mount, _, _ := strings.Cut(m.To, "?")
			out = append(out, mount)
		}
	}
	if len(out) == 0 {
		return []string{inMix}
	}
	return out
}

func (in judgeInput) comparedRoutes() *reportRouteCalls {
	out := &reportRouteCalls{Lighter: []lighterCalls{}, Routes: []comparedRoute{}}
	_, _, why := in.agentsPlan()
	switch {
	case why != "":
		out.NotCompared = why
	case !slices.ContainsFunc(in.Plan.Doc.Routes, func(r mixRoute) bool { return r.Calls != nil }):
		out.NotCompared = in.Plan.Name + " holds no db_calls and no answer bytes of production's hour, which loadgen mix-fetch -whole-hour reads and loadgen mix-agents carries into the file"
	case len(in.RouteCalls) == 0:
		out.NotCompared = "the step's Dispatch logs hold no request of the window with the replay's User-Agent, " + mixReplayAgent
	}
	if out.NotCompared != "" {
		return out
	}
	total := map[routeKind]float64{}
	for i := range in.Plan.Doc.Routes {
		r := &in.Plan.Doc.Routes[i]
		total[r.Kind] += r.replayedInHour()
	}
	for i := range in.Plan.Doc.Routes {
		r := &in.Plan.Doc.Routes[i]
		n := r.replayedInHour()
		if n == 0 || n/total[r.Kind] < comparedRouteShare {
			continue
		}
		for _, name := range sentAs(in.Load.Addresses, r.Method+" "+r.Route) {
			var run runRouteCalls
			if j := slices.IndexFunc(in.RouteCalls, func(c runRouteCalls) bool { return c.Method+" "+c.Route == name }); j >= 0 {
				run = in.RouteCalls[j]
			}
			out.Routes = append(out.Routes, comparedRoute{Route: name, Kind: r.Kind, Share: n / total[r.Kind], Requests: run.Requests, Succeeded: run.Succeeded,
				Numbers: compareCalls(r.Calls, &run.mixRouteCalls), Explained: in.Explained[name]})
		}
	}
	slices.SortFunc(out.Routes, func(a, b comparedRoute) int {
		return cmp.Or(cmp.Compare(b.Kind, a.Kind), cmp.Compare(b.Share, a.Share), cmp.Compare(a.Route, b.Route))
	})
	for _, r := range out.Routes {
		for _, n := range r.Numbers {
			if n.lighter() || n.missing() {
				out.Lighter = append(out.Lighter, lighterCalls{Route: r.Route, What: n.What, Ratio: n.Ratio, Why: n.Run.Why, Explained: r.Explained})
			}
		}
	}
	return out
}

func (in judgeInput) routeCallsMeasures(line loadLine) []measure {
	if in.Plan == nil || in.Plan.Doc.Agents == nil {
		return nil
	}
	c := in.comparedRoutes()
	compared := 0
	for _, r := range c.Routes {
		if slices.ContainsFunc(r.Numbers, func(n comparedCalls) bool { return n.Ratio != nil }) {
			compared++
		}
	}
	if compared == 0 {
		return []measure{line(measureLoadRouteCalls, unitCount, compareAtLeast, 1, nil,
			cmp.Or(c.NotCompared, "no route of the table has a number of production's and one of the run's"))}
	}
	return []measure{line(measureLoadRouteCalls, unitCount, compareAtLeast, 1, new(float64(compared)),
		fmt.Sprintf("%s compared, of the %d in the table", plural(compared, "route"), len(c.Routes)))}
}

func (c *reportRouteCalls) checkExplained(explained explainedRoutes) error {
	for _, route := range sortedKeys(explained) {
		if !slices.ContainsFunc(c.Routes, func(r comparedRoute) bool { return r.Route == route }) {
			return fmt.Errorf("-explained: %s", joinReasons(route+" is no route that the report compares with production's", c.NotCompared))
		}
	}
	return nil
}

func routeOfLine(id string) string {
	if route, ok := strings.CutPrefix(id, "load.route."); ok {
		return route
	}
	for _, prefix := range []string{"route.", "results.route."} {
		if rest, ok := strings.CutPrefix(id, prefix); ok {
			return rest[:max(0, strings.LastIndex(rest, "."))]
		}
	}
	return ""
}

func withLighterRoutes(measures []measure, c *reportRouteCalls) []measure {
	for i := range measures {
		m := &measures[i]
		var lighter, missing []string
		explained := ""
		for _, l := range c.Lighter {
			if l.Route != routeOfLine(m.ID) {
				continue
			}
			explained = l.Explained
			if l.Ratio == nil {
				missing = append(missing, fmt.Sprintf("%s (%s)", l.What, l.Why))
			} else {
				lighter = append(lighter, fmt.Sprintf("%s %.3f", l.What, *l.Ratio))
			}
		}
		if len(lighter)+len(missing) == 0 || m.State != measurePass {
			continue
		}
		found := joinReasons(headed(lighterHeading, lighter), headed(notComparedHeading, missing))
		if explained != "" {
			m.Reason = joinReasons(found+", explained: "+explained, m.Reason)
			continue
		}
		m.State = measureLighter
		m.Reason = joinReasons(found+"; the pass counts once loadgen judge -explained gives the reason", m.Reason)
	}
	return measures
}

func headed(heading string, items []string) string {
	if len(items) == 0 {
		return ""
	}
	return heading + strings.Join(items, ", ")
}

func (l lighterCalls) String() string {
	s := fmt.Sprintf("%s%s, %s, %s", notComparedHeading, l.Route, l.What, l.Why)
	if l.Ratio != nil {
		s = fmt.Sprintf("%s%s, %s, %.3f", lighterHeading, l.Route, l.What, *l.Ratio)
	}
	if l.Explained != "" {
		s += ", explained: " + l.Explained
	}
	return s
}

func notPassedWord(measures []measure, id string) string {
	if slices.ContainsFunc(measures, func(m measure) bool { return m.ID == id && m.State == measureLighter }) {
		return "NOT YET EXPLAINED"
	}
	return "UNMEASURED"
}

func logLighterRoutes(logger *log.Logger, c *reportRouteCalls) {
	for _, l := range c.Lighter {
		logger.Printf("%s", l)
	}
}

func renderRouteCallsMarkdown(b *strings.Builder, c *reportRouteCalls) {
	if c == nil {
		return
	}
	fmt.Fprint(b, "\n## Database statements and answer bytes beside production's\n\n")
	if c.NotCompared != "" {
		fmt.Fprintf(b, "No route's requests are compared with production's, so no pass is known to be met on requests as heavy as production's: %s.\n", c.NotCompared)
		return
	}
	if len(c.Lighter) == 0 {
		compared := 0
		for _, r := range c.Routes {
			for _, n := range r.Numbers {
				if n.Ratio != nil {
					compared++
				}
			}
		}
		fmt.Fprintf(b, "None of the %d ratios of the table is under %g.\n", compared, lighterUnder)
	}
	for _, l := range c.Lighter {
		fmt.Fprintf(b, "- %s\n", mdEscape(l.String()))
	}
	fmt.Fprintf(b, "\nThe table holds each write route with at least %g%% of the writes of the hour that the run sent, as production answered it, and each read route with at least %g%% of its reads. "+
		"The numbers are of requests answered with success, 304 among them, from Dispatch's request lines: production's of that hour, and the run's of its replayed requests in the measured window. "+
		"A cell gives production's number, the run's and the run's over production's. "+
		"A route is lighter where that ratio is under %g. Its pass counts once `loadgen judge -explained` gives the reason, "+
		"and so does that of a route where production has a median and the run has none. A p95 needs %d lines.\n\n",
		100*comparedRouteShare, 100*comparedRouteShare, lighterUnder, mixCallsP95Lines)
	fmt.Fprint(b, "| route | requests in the run | with success |")
	rule := "\n| --- | --- | --- |"
	for _, n := range comparedNumbers() {
		fmt.Fprintf(b, " %s: production / run / ratio |", n.what)
		rule += " --- |"
	}
	fmt.Fprint(b, " explanation |"+rule+" --- |\n")
	for _, r := range c.Routes {
		fmt.Fprintf(b, "| %s | %d | %d |", mdCell(r.Route), r.Requests, r.Succeeded)
		explanation := r.Explained
		for _, n := range r.Numbers {
			ratio := "—"
			if n.Ratio != nil {
				ratio = fmt.Sprintf("%.3f", *n.Ratio)
			}
			if n.lighter() {
				ratio = "**" + ratio + "**"
			}
			if n.lighter() || n.missing() {
				explanation = cmp.Or(explanation, "not yet explained")
			}
			fmt.Fprintf(b, " %s / %s / %s |", n.Production, n.Run, ratio)
		}
		fmt.Fprintf(b, " %s |\n", mdEscape(explanation))
	}
}

func (n callNumber) String() string {
	if n.Value == nil {
		return n.Why
	}
	return fmt.Sprint(*n.Value)
}
