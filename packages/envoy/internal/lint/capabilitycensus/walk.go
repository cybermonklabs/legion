package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type stops struct {
	walk    map[string]string
	site    map[string]map[string]string
	route   map[string]map[string]RouteStop
	writers []string
	dropped map[string]bool
}

type rule struct {
	node    *node
	codes   []code
	origin  string
	inline  bool
	beneath []string
}

type reach struct {
	judge, layers          map[string]bool
	atCall                 map[string][]code
	judgeDrops, layerDrops map[string][]string
	bindings               []binding
}

type run struct {
	c              *checker
	stops          stops
	beneath        map[*node][]beneathRead
	walks          map[string]*walk
	layers         *walk
	atCalls        []string
	startup        map[*node]bool
	startupTypes   map[string]bool
	routeTypes     map[string]bool
	convertedStops map[*node][]string
	readFirst      map[string]string
	unread         *unreading
	rows           *rowFacts
	carry          *carrying
}

type beneathRead struct {
	admits map[string]bool
	makers []maker
}

type maker struct {
	node     *node
	codes    []code
	refusals []made
}

type walk struct {
	run           *run
	route         string
	answers       bool
	visited       map[*node]bool
	dropped       map[*node]bool
	edges         []edge
	atCalls       []atCall
	callersByName map[string][]*node
	into          map[*node][]*node
	typeGate[edge]
	judging, pinning bool
	args             *walkArgs
	values           map[*node][]fieldValue
	origins          []*node
	reach            *carryReach
	cut              bool
	rowWatches       map[*node][]rowWatch
	storedFor        map[*node][]edge
	stopsAt          map[*node]bool
	skips            map[*node][]span
}

type edge struct {
	caller *node
	call   *call
	callee *node
}

type atCall struct {
	in       *node
	expr     *ast.CallExpr
	rules    []*node
	code     code
	readable bool
}

func (r *run) walkFrom(route string, origins ...*node) *walk {
	w := &walk{run: r, route: route, visited: map[*node]bool{}, dropped: map[*node]bool{}, typeGate: newTypeGate[edge](r),
		values: map[*node][]fieldValue{}, origins: origins, storedFor: map[*node][]edge{}}
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

func (r *run) readStartup(rows []row, layers *node) {
	r.startup, r.startupTypes = nil, nil
	for {
		r.convertedStops = map[*node][]string{}
		walked := map[*node]bool{}
		admitted := map[string]bool{}
		mark := func(w *walk) {
			for n := range w.visited {
				walked[n] = true
			}
			for n := range w.dropped {
				walked[n] = true
			}
			maps.Copy(admitted, w.converted)
		}
		if layers != nil {
			mark(r.walkFrom("", layers))
		}
		for _, each := range rows {
			if each.handler != nil {
				mark(r.walkFrom(each.name, each.handler))
			}
		}
		next := maps.Clone(r.startup)
		if next == nil {
			next = map[*node]bool{}
		}
		for _, n := range r.c.all {
			if !walked[n] {
				next[n] = true
			}
		}
		if r.startup != nil && len(next) == len(r.startup) {
			r.routeTypes = admitted
			maps.Copy(r.routeTypes, r.startupTypes)
			return
		}
		r.startup = next
		r.startupTypes = map[string]bool{}
		for path, types := range r.c.declared {
			if r.c.productionPath(path) {
				for _, key := range types {
					r.startupTypes[key] = true
				}
			}
		}
		for fn, types := range r.c.converted {
			if n := r.c.nodes[fn]; n == nil && r.c.productionPath(fn.Package.Path) || n != nil && r.startup[n] && r.c.inProduction(n) {
				for _, key := range types {
					r.startupTypes[key] = true
				}
			}
		}
	}
}

func (r *run) callees(c *call) []*node {
	return r.c.callEdges(c, ruleView)
}

type typeGate[E any] struct {
	run       *run
	converted map[string]bool
	pending   map[string][]E
}

func newTypeGate[E any](r *run) typeGate[E] {
	return typeGate[E]{run: r, converted: map[string]bool{}, pending: map[string][]E{}}
}

func (g *typeGate[E]) admits(types []string) bool {
	if g.run.startupTypes == nil {
		return true
	}
	return slices.ContainsFunc(types, func(key string) bool { return g.run.startupTypes[key] || g.converted[key] })
}

func (g *typeGate[E]) hold(types []string, held E) {
	for _, key := range types {
		g.pending[key] = append(g.pending[key], held)
	}
}

func (g *typeGate[E]) convert(types []string, enter func(E)) {
	for _, key := range types {
		if g.converted[key] {
			continue
		}
		g.converted[key] = true
		pending := g.pending[key]
		delete(g.pending, key)
		for _, held := range pending {
			enter(held)
		}
	}
}

func (w *walk) admits(types []string) bool {
	if w == nil {
		return true
	}
	return w.typeGate.admits(types)
}

func (w *walk) convert(types []string) {
	w.typeGate.convert(types, func(held edge) {
		if !slices.Contains(w.edges, held) {
			w.edges = append(w.edges, held)
			w.argue(held)
			w.walk(held.callee)
		}
	})
}

func (r *run) stopped(route string, n *node) bool {
	for _, each := range r.c.declaringOf(n) {
		if _, stop := r.stops.walk[each.name]; stop {
			return true
		}
	}
	if _, stop := r.stops.walk[n.name]; stop {
		return true
	}
	_, stop := r.stops.route[route][n.name]
	return route != "" && stop
}

func (r *run) dropsAt(route string, n *node) bool {
	if r.stops.dropped[n.name] {
		return true
	}
	stop, held := r.stops.route[route][n.name]
	return route != "" && held && stop.Kind == Drops
}

func (w *walk) walk(n *node) {
	if n == nil || w.visited[n] {
		return
	}
	if w.stopsAt[n] || w.run.stopped(w.route, n) {
		if w.run.dropsAt(w.route, n) {
			w.dropped[n] = true
		}
		w.convert(w.run.convertedBeneath(n))
		return
	}
	w.enter(n)
}

func (w *walk) enter(n *node) {
	w.visited[n] = true
	for _, held := range w.storedFor[n] {
		w.enterEdge(held.caller, held.call, n)
	}
	delete(w.storedFor, n)
	w.convert(w.run.c.convertedBy(n))
	for _, c := range n.calls {
		if c.expr != nil && w.skippedAt(n, c.expr.Pos()) {
			continue
		}
		if c.atCall {
			w.atCalls = append(w.atCalls, w.run.atCallOf(n, c.expr))
		}
		w.enterCall(n, c)
	}
	for _, literal := range n.literals {
		if w.skippedAt(n, literal.at) {
			continue
		}
		if !w.judging || !w.run.handed(n, literal) {
			w.walk(literal)
		}
	}
	for _, value := range n.values {
		w.enterValue(value)
	}
}

func (w *walk) enterCall(n *node, c *call) {
	callees := w.callees(n, c)
	if rowReadCall(c.site) || statementSite(c.site) {
		callees = w.txCallees(n, c, callees)
	}
	for _, callee := range callees {
		w.enterEdge(n, c, callee)
	}
}

func (w *walk) enterEdge(n *node, c *call, callee *node) {
	held := edge{caller: n, call: c, callee: callee}
	if types, ok := c.implements[callee]; ok && !w.admits(types) {
		w.hold(types, held)
		return
	}
	w.edges = append(w.edges, held)
	w.argue(held)
	w.walk(callee)
}

func (w *walk) enterValue(value fieldValue) {
	if w.visited[value.in] || slices.Contains(w.values[value.in], value) {
		return
	}
	w.values[value.in] = append(w.values[value.in], value)
	for _, c := range value.in.calls {
		if c.expr != nil && value.holds(c.expr.Pos()) {
			w.enterCall(value.in, c)
		}
	}
}

func (r *run) convertedBeneath(n *node) []string {
	if r.startupTypes == nil {
		return nil
	}
	if types, ok := r.convertedStops[n]; ok {
		return types
	}
	held := map[string]bool{}
	seen := map[*node]bool{}
	var visit func(each *node)
	visit = func(each *node) {
		if seen[each] {
			return
		}
		seen[each] = true
		for _, key := range r.c.convertedBy(each) {
			held[key] = true
		}
		for edge := range r.c.edges(each, ruleView) {
			visit(edge.callee)
		}
	}
	visit(n)
	types := slices.Sorted(maps.Keys(held))
	r.convertedStops[n] = types
	return types
}

func (r *run) atCallOf(in *node, expr *ast.CallExpr) atCall {
	at := atCall{in: in, expr: expr, rules: r.c.atCallRules[expr]}
	if each, ok := r.c.codeOf(r.c.objectVar(expr.Args[0])); ok {
		at.code, at.readable = each, true
	}
	return at
}

func (r *run) atCallFaults(w *walk) []finding {
	var faults []finding
	for _, at := range w.atCalls {
		if len(at.rules) == 0 {
			continue
		}
		lead := ""
		if at.in.lit != nil {
			lead = at.in.name + " "
		}
		fault := func(format string, args ...any) {
			faults = append(faults, finding{at: at.expr.Pos(), check: checkAtCall, subject: at.in.function(), message: lead + fmt.Sprintf(format, args...)})
		}
		if !at.readable {
			fault("names at-call a code the census cannot read: give the apicode code the rule answers")
		}
		for index, named := range at.rules {
			switch {
			case named.takesWriter:
				fault("names at-call %s, which takes an http.ResponseWriter: name the predicate that decides the rule, which the write and the judge both call", named.name)
				continue
			case named.api && (named.inherits || len(w.made(named)) == 0):
				fault("names at-call %s, a function of package api that makes no refusal: name the function whose own body makes it", named.name)
				continue
			case !named.api && !named.exported():
				fault("names at-call %s, an unexported function of another package: name the exported entry through which the write reaches it", named.name)
				continue
			case !named.api && len(r.makersBeneath(nil, named)) == 0:
				fault("names at-call %s, an entry of another package whose walk reaches no rule", named.name)
				continue
			}
			if index == 0 && at.readable && !slices.Contains(r.codesBeneath(named), at.code) {
				fault("names at-call %s with %s, which the census finds nowhere beneath it", named.name, at.code)
			}
		}
	}
	return faults
}

func (r rule) String(c *checker) string {
	var text strings.Builder
	text.WriteString(r.node.name + " (" + c.line(r.node) + ")")
	codes := make([]string, 0, len(r.codes))
	for _, each := range r.codes {
		codes = append(codes, each.String())
	}
	if len(codes) > 0 {
		text.WriteString(" " + strings.Join(codes, ", "))
	}
	if len(r.beneath) > 0 {
		text.WriteString("; beneath it " + strings.Join(r.beneath, "; "))
	}
	return text.String()
}

func (r *run) inventory(rows []row, layers *node, admission Admission) map[string][]rule {
	var layerRules, uninstalled []rule
	if layers != nil {
		r.layers = r.walkFrom("", layers)
		r.layers.answers = true
		layerRules = r.layers.rules(fromLayers, nil)
		uninstalled = layerRules
		if w := r.uninstalledLayers(layers, admission); w != nil {
			uninstalled = w.rules(fromLayers, nil)
		}
	}
	admitting := r.c.admittingRoutes()
	inventory := map[string][]rule{}
	for _, each := range rows {
		var handlers []*node
		if each.handler != nil {
			handlers = []*node{each.handler}
		}
		w := r.walkFrom(each.name, handlers...)
		w.answers = true
		r.walks[each.name] = w
		applied := uninstalled
		if admitting[each.name] {
			applied = layerRules
		}
		inventory[each.name] = append(w.rules(fromHandler, handlers), applied...)
	}
	return inventory
}

func (r *run) judgeReach(judges map[string]judge, judgeStep *node, handlers map[string]*node) (map[string]reach, []finding) {
	var faults []finding
	reaches := map[string]reach{}
	step := r.judgeWalkFrom(judgeStep)
	cut := !r.stepCarries(step)
	layers := step.reached()
	layerDrops := step.carried().dropped
	reaches[""] = reach{layers: layers, atCall: step.atCallCodes(), layerDrops: layerDrops}
	faults = append(faults, r.atCallFaults(step)...)
	r.atCalled(step)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w := r.judgeWalkFrom(judges[route].node)
		w.cut = cut
		bindings, unpaired := r.bindings(judges[route].node, handlers[route], cut)
		reaches[route] = reach{judge: w.reached(), layers: layers, atCall: w.atCallCodes(), judgeDrops: w.carried().dropped, layerDrops: layerDrops,
			bindings: bindings}
		if unpaired != "" {
			faults = append(faults, r.c.findingAt(judges[route].node, checkRoute, route+": the declared judge calls more than one judge, and "+unpaired+
				", so the census cannot hold each to the branch of the write it answers for: return each judge from a branch that tests what the "+
				"write's branch tests (an if on the same method, or on the same field against nil, or a type switch with the same cases)"))
		}
		faults = append(faults, r.atCallFaults(w)...)
		r.atCalled(w)
	}
	return reaches, faults
}

func (r *run) atCalled(w *walk) {
	for _, at := range w.atCalls {
		for _, named := range at.rules {
			if !slices.Contains(r.atCalls, named.name) {
				r.atCalls = append(r.atCalls, named.name)
			}
		}
	}
}

func (r *run) census(rows []row, inventory map[string][]rule, reaches map[string]reach, judges map[string]judge, stops map[BindingKey]BindingStop) []finding {
	var findings []finding
	declared := map[string]token.Pos{}
	handlers := map[string]*node{}
	for _, each := range rows {
		declared[each.name] = each.at
		handlers[each.name] = each.handler
	}
	unreached := map[*node][]string{}
	layerRules := map[*node]rule{}
	used := map[BindingKey]bool{}
	for _, route := range slices.Sorted(maps.Keys(inventory)) {
		judged, held := reaches[route]
		if !held {
			findings = append(findings, finding{at: declared[route], check: checkRoute, subject: route, message: "no declareCapabilityJudge names this route, which a step can be planned for: " +
				"declare its judge (declareCapabilityJudge), which judges a step of it as its write does"})
		}
		layers := reaches[""].layers
		if held && judged.layers != nil {
			layers = judged.layers
		}
		for _, found := range inventory[route] {
			switch {
			case found.origin == fromHandler && len(judged.bindings) > 0:
			case found.origin == fromHandler && !judged.judge[found.node.name]:
				message := fmt.Sprintf("%s: %s, from its handler, is not reached from its judge", route, found.String(r.c)) + droppedText(judged.judgeDrops[found.node.name])
				if found.inline {
					message += inlineAdvice
				}
				findings = append(findings, r.c.findingAt(found.node, checkRule, message+". "+ruleAdvice))
			case found.origin == fromLayers && !layers[found.node.name]:
				unreached[found.node] = append(unreached[found.node], route)
				layerRules[found.node] = found
			}
		}
		walks, faults := r.bindingWalks(route, handlers[route], judged.bindings, stops, used)
		findings = append(findings, faults...)
		for _, each := range walks {
			bound := each.bound
			each.walk.answers = true
			for _, found := range each.walk.rules(fromHandler, []*node{handlers[route]}) {
				if bound.reached[found.node.name] {
					continue
				}
				message := fmt.Sprintf("%s: %s, from its handler, is not reached from its judge %s", route, found.String(r.c), bound.judge.function()) +
					droppedText(bound.drops[found.node.name])
				if !bound.paired {
					message += "; the census cannot pair this judge with a branch of the write (an if on the same method, or a type switch with the " +
						"same cases, in the declared judge and the handler), so it holds each judge of the route to every rule the write runs"
				}
				if found.inline {
					message += inlineAdvice
				}
				findings = append(findings, r.c.findingAt(found.node, checkRule, message+". "+ruleAdvice))
			}
		}
	}
	for n, routes := range unreached {
		text, drops := layerRules[n].String(r.c), droppedText(reaches[""].layerDrops[n.name])
		if len(routes) == len(inventory) {
			findings = append(findings, r.c.findingAt(n, checkRule, fmt.Sprintf("each covered route: %s, from routeLayers, is not reached from judgeStep%s. %s", text, drops, layerAdvice)))
			continue
		}
		for _, route := range routes {
			findings = append(findings, r.c.findingAt(n, checkRule, fmt.Sprintf("%s: %s, from routeLayers, is not reached from judgeStep%s. %s", route, text, drops, layerAdvice)))
		}
	}
	for route, held := range judges {
		if _, covered := inventory[route]; !covered {
			findings = append(findings, finding{at: held.at, check: checkRoute, subject: route,
				message: "declareCapabilityJudge names this route, which the going catalogue does not map and no mounted non-GET /api/v2 row binds with CLI"})
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(stops), compareBindingKeys) {
		if !used[key] {
			findings = append(findings, r.c.staleAt(key.Judge, checkStop, bindingStopText(key)+"no binding of the route has this judge, so the "+
				"stop holds nothing: take the entry out of Stops in internal/dispatch/api/capability_census*.go (BindingStops)"))
		}
	}
	return findings
}

const (
	ruleAdvice = "Call the predicate that decides the rule from the route's judge (declareCapabilityJudge) as the write calls it, or name it at-call (ruleAtCallOf) " +
		"where only the write itself or an outside read decides it; a stop the walk shows goes into Stops in internal/dispatch/api/capability_census*.go with its reason"
	layerAdvice  = "Call the predicate that decides the rule from judgeStep, in the order routeLayers applies its wrapper; a stop the walk shows goes into Stops in internal/dispatch/api/capability_census*.go with its reason"
	inlineAdvice = "; the handler makes it inline, so it fails until it moves into a predicate that the handler and the judge both call"
)

func (r *run) unknown(inventory map[string][]rule) []finding {
	var findings []finding
	held := func(name string) bool { return len(r.c.named[name]) > 0 }
	for _, name := range slices.Sorted(maps.Keys(r.stops.walk)) {
		if !held(name) {
			findings = append(findings, r.c.staleAt(name, checkStop, "the walk stop names no function: point it at the function it stops at"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.stops.site)) {
		if !held(name) {
			findings = append(findings, r.c.staleAt(name, checkStop, "the site stop names no function: point it at the function that makes the refusal"))
		}
	}
	for _, route := range slices.Sorted(maps.Keys(r.stops.route)) {
		if _, covered := inventory[route]; !covered {
			findings = append(findings, finding{check: checkStop, subject: route, message: "a route stop names this route, which the census does not cover"})
		}
		for _, name := range slices.Sorted(maps.Keys(r.stops.route[route])) {
			if !held(name) {
				findings = append(findings, r.c.staleAt(name, checkStop, route+": the route stop names no function"))
			}
		}
	}
	return findings
}

func (c *checker) line(n *node) string {
	switch {
	case n.api:
		site, _ := report.SiteOf(c.pass, n.at)
		return site.Path + ":" + strconv.Itoa(site.Line)
	case n.fn != nil:
		site := n.fn.Package.Site(n.fn.Function.At)
		return site.Path + ":" + strconv.Itoa(site.Line)
	}
	return "a place no summary keeps"
}
