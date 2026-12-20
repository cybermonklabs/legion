package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// stops are the census's stops resolved over the program: walk stops at a function, which the walk
// does not enter; site stops at the refusals of one code one function or function literal makes,
// keyed by its name and the code, past which the walk goes on; route stops at a (route, function)
// pair; and writers, the writers the walk does not enter and refusalPair, which no rule is. Each
// walk, route and writer stop holds only what Census.Held pins for it (holdings).
type stops struct {
	walk    map[string]string
	site    map[string]map[string]string
	route   map[string]map[string]RouteStop
	writers []string
}

// rule is one rule a route runs: the function that decides it, the codes it makes and where the
// walk met it. For an entry of another package, beneath names each refusal under it.
type rule struct {
	node   *node
	codes  []code
	origin string
	// inline marks a rule the route's handler makes in its own body.
	inline  bool
	beneath []string
}

// reach is what one route's capability check reaches: judge from the judge declareCapabilityJudge
// names for it, layers from judgeStep, each with every rule named at-call (atCall, each with every
// code the judge gives it), which counts as reached; Census.Held pins what each such rule holds.
type reach struct {
	judge, layers map[string]bool
	atCall        map[string][]code
}

// run is one reading of the program under one set of stops; walks is the walk from each route's
// handler, layers the walk from routeLayers, and atCalls each rule a judge or judgeStep names
// at-call.
type run struct {
	c       *checker
	stops   stops
	beneath map[*node][]maker
	walks   map[string]*walk
	layers  *walk
	atCalls []string
}

// maker is a function of another package that makes a refusal under an entry.
type maker struct {
	node  *node
	codes []code
}

// walk is the walk from one origin, under one route's stops. callersByName and into index it
// (index): the functions it ran by the name of each function a call of theirs can run, and the
// functions that call or declare each function it ran.
type walk struct {
	run           *run
	route         string
	visited       map[*node]bool
	edges         []edge
	atCalls       []atCall
	callersByName map[string][]*node
	into          map[*node][]*node
}

type edge struct {
	caller *node
	call   *call
	callee *node
}

// atCall is one ruleAtCallOf call a walk met: the rules it names and the code it gives them.
type atCall struct {
	in       *node
	expr     *ast.CallExpr
	rules    []*node
	code     code
	readable bool
}

func (r *run) walkFrom(route string, origins ...*node) *walk {
	w := &walk{run: r, route: route, visited: map[*node]bool{}}
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

func (r *run) stopped(route string, n *node) bool {
	if _, stop := r.stops.walk[n.name]; stop {
		return true
	}
	_, stop := r.stops.route[route][n.name]
	return route != "" && stop
}

func (w *walk) walk(n *node) {
	if n == nil || w.visited[n] || w.run.stopped(w.route, n) {
		return
	}
	w.enter(n)
}

// enter runs n, stopped or not, and walks what it calls.
func (w *walk) enter(n *node) {
	w.visited[n] = true
	for _, c := range n.calls {
		if c.atCall {
			w.atCalls = append(w.atCalls, w.run.atCallOf(n, c.expr))
		}
		for _, callee := range c.callees {
			w.edges = append(w.edges, edge{caller: n, call: c, callee: callee})
			w.walk(callee)
		}
	}
	for _, literal := range n.literals {
		w.walk(literal)
	}
}

func (r *run) atCallOf(in *node, expr *ast.CallExpr) atCall {
	at := atCall{in: in, expr: expr}
	if len(expr.Args) != 3 {
		return at
	}
	if rule := r.c.functionValue(expr.Args[2]); rule != nil {
		at.rules = []*node{rule}
	}
	if each, ok := r.c.codeOf(r.c.objectVar(expr.Args[0])); ok {
		at.code, at.readable = each, true
	}
	return at
}

// reached is every function the walk ran and every rule it named at-call.
func (w *walk) reached() map[string]bool {
	reached := map[string]bool{}
	for n := range w.visited {
		reached[n.name] = true
	}
	for _, at := range w.atCalls {
		for _, named := range at.rules {
			reached[named.name] = true
		}
	}
	return reached
}

func (w *walk) atCallCodes() map[string][]code {
	codes := map[string][]code{}
	for _, at := range w.atCalls {
		for _, named := range at.rules {
			if !slices.Contains(codes[named.name], at.code) {
				codes[named.name] = append(codes[named.name], at.code)
			}
		}
	}
	return codes
}

// rules is every rule the walk reached: each function of package api it ran that makes a refusal
// that is a rule, and each entry of another package it called from package api with a refusal
// beneath it.
func (w *walk) rules(origin string, handlers []*node) []rule {
	tainted := map[*node]bool{}
	for _, each := range w.edges {
		if each.caller.api && each.callee.api && each.call.expr != nil && w.run.c.rowDerived(each.caller, each.call.expr) {
			tainted[each.callee] = true
		}
	}
	var rules []rule
	for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if !n.api || n.inherits {
			continue
		}
		if _, writes := codeWriters[n.name]; writes {
			continue
		}
		var codes []code
		for _, refusal := range w.made(n) {
			for _, each := range refusal.codes {
				if !slices.Contains(codes, each) && w.run.qualifies(n, each, refusal.at, tainted[n]) {
					codes = append(codes, each)
				}
			}
		}
		if len(codes) > 0 {
			rules = append(rules, rule{node: n, codes: sortedCodes(codes), origin: origin, inline: slices.Contains(handlers, n)})
		}
	}
	entered := map[*node]bool{}
	for _, each := range w.edges {
		if !each.caller.api || each.callee.api || !w.visited[each.callee] || entered[each.callee] {
			continue
		}
		entered[each.callee] = true
		if found, ok := w.run.entryRule(each.callee, origin); ok {
			rules = append(rules, found)
		}
	}
	return rules
}

// entryRule is the rule an entry of another package counts as: the refusals beneath it.
func (r *run) entryRule(entry *node, origin string) (rule, bool) {
	makers := r.makersBeneath(entry)
	if len(makers) == 0 {
		return rule{}, false
	}
	found := rule{node: entry, origin: origin}
	for _, each := range makers {
		found.codes = unionCodes(found.codes, each.codes)
		codes := make([]string, 0, len(each.codes))
		for _, held := range sortedCodes(each.codes) {
			codes = append(codes, held.String())
		}
		found.beneath = append(found.beneath, fmt.Sprintf("%s (%s) %s", each.node.name, r.c.line(each.node), strings.Join(codes, ", ")))
	}
	found.codes = sortedCodes(found.codes)
	return found, true
}

// makersBeneath is every function outside package api that the walk reaches from entry without
// coming back into package api, and that makes a refusal no site stop names.
func (r *run) makersBeneath(entry *node) []maker {
	if makers, ok := r.beneath[entry]; ok {
		return makers
	}
	var makers []maker
	seen := map[*node]bool{}
	var visit func(n *node)
	visit = func(n *node) {
		if seen[n] || n.api {
			return
		}
		if _, stop := r.stops.walk[n.name]; stop {
			return
		}
		seen[n] = true
		var codes []code
		for _, refusal := range n.refusals {
			for _, each := range refusal.codes {
				if _, stop := r.stops.site[n.name][each.key()]; !stop {
					codes = unionCodes(codes, []code{each})
				}
			}
		}
		if len(codes) > 0 {
			makers = append(makers, maker{node: n, codes: codes})
		}
		for _, c := range n.calls {
			for _, callee := range c.callees {
				visit(callee)
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	visit(entry)
	slices.SortFunc(makers, func(x, y maker) int { return strings.Compare(x.node.name, y.node.name) })
	r.beneath[entry] = makers
	return makers
}

// made is n's refusals with each code a parameter holds read at the call sites the walk reached,
// less those a site stop names, and each code n passes, at a call, to the parameter a stopped
// function makes a refusal of (passed). A site stop holds only refusals whose code n's own body
// names, the ones its count counts (madeOf), so a code a parameter brings is never held.
func (w *walk) made(n *node) []made {
	var refusals []made
	for _, refusal := range n.refusals {
		codes, held := refusal.codes, w.run.stops.site[n.name]
		if refusal.param >= 0 {
			codes, held = w.parameterCodes(n, refusal.param, map[*node]bool{}), nil
		}
		var kept []code
		for _, each := range codes {
			if _, stop := held[each.key()]; !stop && each.refuses() {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{at: refusal.at, codes: kept, param: -1})
		}
	}
	return append(refusals, w.passed(n)...)
}

// passed is each refusal a stopped function of package api makes of a code its caller n passes
// it, at n's call: the walk does not enter the stopped function, so the code is n's refusal, as a
// writer's code is its caller's. A writer's and a constructor's are n's already (madeIn).
func (w *walk) passed(n *node) []made {
	var refusals []made
	for _, c := range n.calls {
		if c.expr == nil || c.called == nil {
			continue
		}
		callee := w.run.c.byObject[c.called.Origin()]
		if callee == nil || callee.inherits || !w.run.stopped(w.route, callee) || slices.Contains(w.run.stops.writers, callee.name) {
			continue
		}
		var codes []code
		for _, refusal := range callee.refusals {
			if refusal.param < 0 || refusal.param >= len(c.expr.Args) {
				continue
			}
			ref := w.run.c.classify(n, c.expr.Args[refusal.param])
			switch {
			case ref.skip:
			case ref.param >= 0:
				codes = unionCodes(codes, w.parameterCodes(n, ref.param, map[*node]bool{}))
			default:
				codes = unionCodes(codes, ref.codes)
			}
		}
		var kept []code
		for _, each := range codes {
			if each.refuses() {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{at: c.expr.Pos(), codes: kept, param: -1})
		}
	}
	return refusals
}

// parameterCodes is the codes n's parameter index holds at each call of n the walk reached.
func (w *walk) parameterCodes(n *node, index int, seen map[*node]bool) []code {
	if seen[n] {
		return nil
	}
	seen[n] = true
	var codes []code
	called := false
	for _, each := range w.edges {
		if each.callee != n {
			continue
		}
		if each.call.expr == nil {
			called = true
			codes = unionCodes(codes, []code{unreadable})
			continue
		}
		if index >= len(each.call.expr.Args) {
			continue
		}
		called = true
		ref := w.run.c.classify(each.caller, each.call.expr.Args[index])
		switch {
		case ref.skip:
		case ref.param >= 0:
			codes = unionCodes(codes, w.parameterCodes(each.caller, ref.param, seen))
		default:
			codes = unionCodes(codes, ref.codes)
		}
	}
	if !called {
		return []code{unreadable}
	}
	return codes
}

// qualifies reports whether a refusal n makes at at with each makes n a rule.
func (r *run) qualifies(n *node, each code, at token.Pos, tainted bool) bool {
	switch {
	case each.key() == "" || each.status == 0:
		return true
	case each.status == http.StatusForbidden || each.status == http.StatusConflict || each.status == http.StatusGone:
		return true
	}
	return n.takesStore || n.callsAccess || n.takesRow || tainted || n.readBefore(at)
}

// rowDerived reports whether a call of caller's passes an argument built from a field of a row of
// package model, or from a local that a call reaching a read assigned earlier in caller's body.
func (r *reader) rowDerived(caller *node, expr *ast.CallExpr) bool {
	derived := false
	for _, argument := range expr.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.SelectorExpr:
				if selection, ok := r.pass.TypesInfo.Selections[x]; ok && selection.Kind() == types.FieldVal && isRowType(selection.Recv()) {
					derived = true
				}
			case *ast.Ident:
				if variable, ok := r.pass.TypesInfo.Uses[x].(*types.Var); ok {
					if at, read := caller.readLocals[variable]; read && at < expr.Pos() {
						derived = true
					}
				}
			}
			return !derived
		})
	}
	return derived
}

// codesBeneath is every code a refusal makes in what the walk reaches from n.
func (r *run) codesBeneath(n *node) []code {
	w := r.walkFrom("", n)
	var codes []code
	for visited := range w.visited {
		if visited.api {
			for _, refusal := range w.made(visited) {
				codes = unionCodes(codes, refusal.codes)
			}
			continue
		}
		for _, each := range r.makersBeneath(visited) {
			codes = unionCodes(codes, each.codes)
		}
	}
	return codes
}

// atCallFaults are the faults of each ruleAtCallOf the walk met that names no rule a judge may
// name.
func (r *run) atCallFaults(w *walk) []finding {
	var faults []finding
	for _, at := range w.atCalls {
		lead := ""
		if at.in.lit != nil {
			lead = at.in.name + " "
		}
		fault := func(format string, args ...any) {
			faults = append(faults, finding{at: at.expr.Pos(), check: checkAtCall, subject: at.in.function(), message: lead + fmt.Sprintf(format, args...)})
		}
		if len(at.rules) == 0 {
			fault("names at-call no function the census can read: name the rule's function or method by itself")
			continue
		}
		if !at.readable {
			fault("names at-call a code the census cannot read: give the apicode code the rule answers")
		}
		for _, named := range at.rules {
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
			case !named.api && len(r.makersBeneath(named)) == 0:
				fault("names at-call %s, an entry of another package whose walk reaches no rule", named.name)
				continue
			}
			if at.readable && !slices.Contains(r.codesBeneath(named), at.code) {
				fault("names at-call %s with %s, which the census finds nowhere beneath it", named.name, at.code)
			}
		}
	}
	return faults
}

func (r rule) String(c *checker) string {
	var text strings.Builder
	text.WriteString(r.node.name)
	if !strings.HasPrefix(r.node.name, "the function literal at ") {
		text.WriteString(" (" + c.line(r.node) + ")")
	}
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

// inventory is, for each route rows names, every rule its write runs: each one the walk reaches
// from the route's handler, and each one it reaches from routeLayers.
//
// A function makes a refusal where its own body builds an *apiError with an apicode code (errorf
// and the functions over it), calls refusalPair or a writer with a 4xx code (one that writes the
// code it is given, codeWriters, or one that writes a fixed one, fixedWriters and the writers of
// handlerErrorWriters that take no error), builds a value of a type writeHandlerError or a
// forwarding writer maps with errors.As, calls an access predicate (program.AccessPredicates,
// answered 404), calls a constructor (a function that makes a refusal and returns one on every
// path, which decides nothing itself), or returns, assigns or passes a package-level error whose
// initializer makes a refusal, or that a writer maps with errors.Is. A code read off a parameter
// is read at each call site the walk reached; one read off the value a constructor returned in the
// same function is that constructor's refusal; one held in any other local or field has no status
// the census can read.
//
// A rule is a function of package api, other than a constructor or a writer, that makes a refusal
// of 403, 409 or 410, or whose code it cannot read; or a refusal of another 4xx where it takes a
// queryer, a store.Queryer or a pgx.Tx, calls an access predicate, takes a row type of package
// model (rowTypes), makes it after a call that reaches a read of the rows (readReceivers' Query,
// QueryRow and SendBatch, reached through the program), or is called, at a call site the walk
// reached, with an argument built from a field of such a row or from a local that a call reaching
// a read assigned earlier in the caller's body. A refusal another package of the module makes
// counts whatever its status, at the entry through which the walk left package api: a value of a
// type a writer maps, or a package-level error a writer maps that it returns, assigns or wraps.
//
// The walk follows calls, the functions passed as arguments and the function literals each
// function it reaches declares, across the program, as package program resolves a call: an
// interface call reaches every implementation the closure holds. It enters no function the stops
// name as a walk stop, and from a route's handler no function a route stop names for that route,
// since a route stop is a rule or an entry of the write that the step never meets, which
// routeLayers' rules all come before; a site stop drops the refusals of its code its function
// makes, and the walk goes on. A stop holds only what its count or Census.Held says it does, or is
// reported (miscounted, holdings). It runs no work handed to another goroutine, but the work an
// errgroup.Group runs, which its caller waits for and whose error the caller can answer with.
// routeLayers is read once, since its walk is the same for every route.
func (r *run) inventory(rows []row, layers *node) map[string][]rule {
	var layerRules []rule
	if layers != nil {
		r.layers = r.walkFrom("", layers)
		layerRules = r.layers.rules(fromLayers, nil)
	}
	inventory := map[string][]rule{}
	for _, each := range rows {
		var handlers []*node
		if each.handler != nil {
			handlers = []*node{each.handler}
		}
		w := r.walkFrom(each.name, handlers...)
		r.walks[each.name] = w
		inventory[each.name] = append(w.rules(fromHandler, handlers), layerRules...)
	}
	return inventory
}

// judgeReach is, for each route a judge names, what its judge reaches, and, under the empty route,
// what judgeStep reaches, with every rule each names at-call, which it keeps for its holdings
// (atCalled); and the faults of those at-call names and of the general route stops, whose at-call
// the route's judge must name.
func (r *run) judgeReach(judges map[string]judge, judgeStep *node) (map[string]reach, []finding) {
	var faults []finding
	reaches := map[string]reach{}
	step := r.walkFrom("", judgeStep)
	layers := step.reached()
	reaches[""] = reach{layers: layers, atCall: step.atCallCodes()}
	faults = append(faults, r.atCallFaults(step)...)
	r.atCalled(step)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w := r.walkFrom("", judges[route].node)
		reaches[route] = reach{judge: w.reached(), layers: layers, atCall: w.atCallCodes()}
		faults = append(faults, r.atCallFaults(w)...)
		r.atCalled(w)
	}
	for _, route := range slices.Sorted(maps.Keys(r.stops.route)) {
		for _, function := range slices.Sorted(maps.Keys(r.stops.route[route])) {
			stop := r.stops.route[route][function]
			if _, named := reaches[route].atCall[stop.AtCall]; stop.AtCall != "" && !named {
				faults = append(faults, finding{at: judges[route].at, check: checkStop, subject: function, message: fmt.Sprintf("%s: the route stop ends the step at %s, "+
					"which the route's judge does not name at-call: name it there, or point the stop (capabilitycensus.Stops) at the at-call the step ends at", route, stop.AtCall)})
			}
		}
	}
	return reaches, faults
}

// atCalled keeps each rule w names at-call, whose holdings Census.Held pins.
func (r *run) atCalled(w *walk) {
	for _, at := range w.atCalls {
		for _, named := range at.rules {
			if !slices.Contains(r.atCalls, named.name) {
				r.atCalls = append(r.atCalls, named.name)
			}
		}
	}
}

// census compares, per route and by origin, the rules its write runs with what its capability
// check reaches: each rule from its handler must be reached from its judge, and each rule from
// routeLayers from judgeStep. A layer rule unreached on every route is named once. It adds a route
// no judge names and a judge's route the inventory does not hold.
func (r *run) census(rows []row, inventory map[string][]rule, reaches map[string]reach, judges map[string]judge) []finding {
	var findings []finding
	declared := map[string]token.Pos{}
	for _, each := range rows {
		declared[each.name] = each.at
	}
	unreached := map[*node][]string{}
	layerRules := map[*node]rule{}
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
			case found.origin == fromHandler && !judged.judge[found.node.name]:
				message := fmt.Sprintf("%s: %s, from its handler, is not reached from its judge", route, found.String(r.c))
				if found.inline {
					message += "; the handler makes it inline, so it fails until it moves into a predicate that the handler and the judge both call"
				}
				findings = append(findings, r.c.findingAt(found.node, checkRule, message+". "+ruleAdvice))
			case found.origin == fromLayers && !layers[found.node.name]:
				unreached[found.node] = append(unreached[found.node], route)
				layerRules[found.node] = found
			}
		}
	}
	for n, routes := range unreached {
		text := layerRules[n].String(r.c)
		if len(routes) == len(inventory) {
			findings = append(findings, r.c.findingAt(n, checkRule, fmt.Sprintf("each covered route: %s, from routeLayers, is not reached from judgeStep. %s", text, layerAdvice)))
			continue
		}
		for _, route := range routes {
			findings = append(findings, r.c.findingAt(n, checkRule, fmt.Sprintf("%s: %s, from routeLayers, is not reached from judgeStep. %s", route, text, layerAdvice)))
		}
	}
	for route, held := range judges {
		if _, covered := inventory[route]; !covered {
			findings = append(findings, finding{at: held.at, check: checkRoute, subject: route,
				message: "declareCapabilityJudge names this route, which the going catalogue does not map and no mounted non-GET /api/v2 row binds with CLI"})
		}
	}
	return findings
}

const (
	ruleAdvice = "Call the predicate that decides the rule from the route's judge (declareCapabilityJudge) as the write calls it, or name it at-call (ruleAtCallOf) " +
		"where only the write itself or an outside read decides it; a stop the walk shows goes into capabilitycensus.Stops with its reason"
	layerAdvice = "Call the predicate that decides the rule from judgeStep, in the order routeLayers applies its wrapper; a stop the walk shows goes into capabilitycensus.Stops with its reason"
)

// unknown is each stop that names a function the program does not hold, or a route the inventory
// does not cover, so a rename cannot leave a stop behind that names nothing.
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

// line is where n is, "<path>:<line>".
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
