package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// stops are the census's stops resolved over the program: walk stops at a function, which the walk
// does not enter; site stops at the refusals of one code one function or function literal makes,
// keyed by its name and the code, past which the walk goes on; route stops at a (route, function)
// pair; and writers, the error and fixed writers the walk does not enter. Each walk, route and
// writer stop holds only what Census.Held pins for it (holdings). dropped names each Drops walk
// stop.
type stops struct {
	walk    map[string]string
	site    map[string]map[string]string
	route   map[string]map[string]RouteStop
	writers []string
	dropped map[string]bool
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
	beneath map[*node][]beneathRead
	walks   map[string]*walk
	layers  *walk
	atCalls []string
	// startup is each function no route walks (readStartup), whose calls and conversions count
	// for every route; nil while it is read, where every one counts. startupRuns is each function
	// a path from one of them runs that enters no route's handler, routeLayers, judgeStep or judge
	// (readStartupRuns). startupTypes is each module type such a function, or a package-level
	// declaration, converts to an interface; routeTypes is each a route's walk or routeLayers'
	// admits, which a stop's holdings admit (heldBy).
	startup        map[*node]bool
	startupRuns    map[*node]bool
	startupTypes   map[string]bool
	routeTypes     map[string]bool
	convertedStops map[*node][]string
	// readFirst is the read check the READ-FIRST rule finds first on each route that sets
	// HidesRow and in the keyed layer (checker.readFirst), which Census.Held pins.
	readFirst map[string]string
	// unread is what the walks find of the calls they cannot follow (unread.go).
	unread *unreading
	// rows is what every walk reads rows by (rowreads.go), once.
	rows *rowFacts
	// carry is the carry rule's state (carry.go).
	carry *carrying
}

// beneathRead is the makers beneath an entry for the walks that admit, of the types its calls of
// methods of interfaces declared outside the module are for, each that admits holds true
// (makersBeneath).
type beneathRead struct {
	admits map[string]bool
	makers []maker
}

// maker is a function of another package that makes a refusal under an entry: codes, the codes
// of its refusals that no site stop names, each of which refusals holds.
type maker struct {
	node     *node
	codes    []code
	refusals []made
}

// walk is the walk from one origin, under one route's stops. callersByName and into index it
// (index): the functions it ran by the name of each function a call of theirs can run, and the
// functions that call or declare each function it ran. dropped is each function of a Drops stop
// it met, whose own sinks are its rules all the same (rules). answers marks the walk of a write
// (a route's handler or routeLayers), which counts a read's not-found only where it runs the
// function that hands the writer its error (made.by).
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
	// judging marks a judge's walk and pinning a stop's pin walk, which follow a func value only
	// where they can name it (unread.go); args is what the walk keeps to follow func parameters.
	judging, pinning bool
	args             *walkArgs
	// values is each function the walk did not run as a whole whose field write's value it ran
	// (enterValue), with those values: its refusals inside them are all the walk counts of it.
	values map[*node][]fieldValue
	// origins are the functions the walk starts from; reach is what it reaches along edges that
	// carry, once read (carried), and cut marks a walk whose origin is reached through an edge
	// that does not carry, which reaches nothing (judgeStep's call of its judge).
	origins []*node
	reach   *carryReach
	cut     bool
	// rowWatches is, by function, each parameter whose readings a rowHold waits on (rowreads.go).
	rowWatches map[*node][]rowWatch
	// storedFor is, by function, each call through a variable or a field that can hold it which
	// the walk met before it walked the function (walk.callees): the walk enters it there once it
	// walks it.
	storedFor map[*node][]edge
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
	w := &walk{run: r, route: route, visited: map[*node]bool{}, dropped: map[*node]bool{}, typeGate: newTypeGate[edge](r),
		values: map[*node][]fieldValue{}, origins: origins, storedFor: map[*node][]edge{}}
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

// readStartup reads which functions no route walks (run.startup): those the walks of the routes'
// handlers and of routeLayers do not run, read again while what such a function calls or converts
// narrows the walks. A function once read as one stays one, so the set only grows and the reading
// ends; a function it holds that some route does walk counts for every route all the same. What
// such functions run besides (run.startupRuns) is read with it: requests are the functions a
// request runs from (every declared route's handler, covered or not, routeLayers, judgeStep and
// the judges), whose paths are no wiring's.
func (r *run) readStartup(rows []row, layers, step *node, judges map[string]judge) {
	requests := map[*node]bool{layers: true, step: true}
	for _, each := range rows {
		requests[each.handler] = true
	}
	for _, declared := range r.c.read.Declared {
		if declared.Handler != nil {
			requests[r.c.nodeOf(declared.Handler)] = true
		}
	}
	for _, each := range judges {
		requests[each.node] = true
	}
	r.startup, r.startupRuns, r.startupTypes = nil, nil, nil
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
		r.readStartupRuns(requests)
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

// readStartupRuns reads each function a path from the server's wiring runs (run.startupRuns): from
// each function no route walks and no call of the program runs (main's calls of package api's
// program, the packages' initialization), through what a walk enters at each call (run.callees)
// and the literals each function holds, entering none of requests. A function no run of the
// program reaches (neverRuns: a test's setter) is no wiring, so what it stores adds nothing. A
// call whose setter's caller turns out to run there passes on more, so the calls that hand a
// setter a value are read again until nothing more is run.
func (r *run) readStartupRuns(requests map[*node]bool) {
	r.startupRuns = map[*node]bool{}
	var next []*node
	parent := map[*node]*node{}
	add := func(fn, from *node) {
		if fn != nil && !requests[fn] && !r.startupRuns[fn] {
			r.startupRuns[fn] = true
			parent[fn] = from
			next = append(next, fn)
		}
	}
	for n := range r.startup {
		if len(r.c.callersOf(n)) == 0 && !r.c.neverRuns(n) {
			add(n, nil)
		}
	}
	queue := next
	next = nil
	for len(queue) > 0 {
		for _, n := range queue {
			for _, c := range n.calls {
				for _, fn := range r.callees(c) {
					add(fn, n)
				}
			}
			for _, literal := range n.literals {
				add(literal, n)
			}
		}
		if len(next) == 0 {
			for _, n := range slices.Collect(maps.Keys(r.startupRuns)) {
				for _, c := range n.calls {
					if len(c.startup) > 0 {
						for _, fn := range r.callees(c) {
							add(fn, n)
						}
					}
				}
			}
		}
		queue, next = next, nil
	}
	seen := map[string]bool{}
	for _, n := range r.c.all {
		for _, c := range n.calls {
			for _, each := range c.startup {
				if !each.scoped || seen[each.caller.name] {
					continue
				}
				seen[each.caller.name] = true
				switch {
				case r.startupRuns[each.caller]:
					chain := each.caller.name
					for p := parent[each.caller]; p != nil; p = parent[p] {
						chain += " <- " + p.name
					}
					fmt.Fprintln(os.Stderr, "ZZSTARTUP", chain)
				case r.startup[each.caller]:
					fmt.Fprintln(os.Stderr, "ZZMOVED", each.caller.name)
				}
			}
		}
	}
}

// storedAtStartup reports whether caller runs in the server's wiring (run.startupRuns), whatever
// routes also run it; every function counts while run.startup is read. One only a request start
// reaches, or none of the program's runs, is not.
func (r *run) storedAtStartup(caller *node) bool {
	return r.startup == nil || r.startupRuns[caller]
}

// requestStore reports whether each, a call of a setter whose parameter a variable or a field
// holds, is a store made on a request path into a value that request alone holds: the value is
// one Census.RequestScoped names a type of (passedAt.scoped), and the call's function is no
// wiring's (storedAtStartup). Only the walk that runs the call enters what it passes; any other
// store is entered at every call through what holds it, on every walk.
func (r *run) requestStore(each passedAt) bool {
	return each.scoped && !r.storedAtStartup(each.caller)
}

// callees is what a walk enters at c: its walk callees (call.walk), and what each call c.startup
// names passes where it is no store a request makes for itself (requestStore).
func (r *run) callees(c *call) []*node {
	callees := c.walk
	for _, each := range c.startup {
		if !r.requestStore(each) {
			for _, fn := range each.fns {
				if !slices.Contains(callees, fn) {
					callees = append(slices.Clip(callees), fn)
				}
			}
		}
	}
	return callees
}

// typeGate admits a callee implementing a method of an interface declared outside the module for
// one of its types only once the walk it gates admits one: a type that a function the walk ran, or
// one no route walks, or a package-level declaration converts to an interface, implicitly or not
// (program.Converted); every type while run.startup is read. converted is each module type a
// function the walk ran converts, and pending each such call the walk met, by each type of its
// callee not admitted yet.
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

// hold keeps held, a call of a callee implementing a method for types, until one is admitted.
func (g *typeGate[E]) hold(types []string, held E) {
	for _, key := range types {
		g.pending[key] = append(g.pending[key], held)
	}
}

// convert admits each of types, and enters through enter each call held for one of them.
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

// admits is the gate's admits, and true for no walk (w nil).
func (w *walk) admits(types []string) bool {
	if w == nil {
		return true
	}
	return w.typeGate.admits(types)
}

// convert admits each type n converts (reader.convertedBy), and enters each call the walk held for
// one of them.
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

// dropsAt reports whether n is the function of a Drops stop on route.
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
	if w.run.stopped(w.route, n) {
		if w.run.dropsAt(w.route, n) {
			w.dropped[n] = true
		}
		w.convert(w.run.convertedBeneath(n))
		return
	}
	w.enter(n)
}

// enter runs n, stopped or not, and walks what it calls (walk.callees), the literals it holds and
// the value of each write of an error field it reads (node.values). A call of a method of an
// interface declared outside the module enters a callee only once the walk admits a type it
// implements the method for (admits), and holds it until then; a call through a variable or a
// field enters n there now if it met n before (storedFor).
func (w *walk) enter(n *node) {
	w.visited[n] = true
	for _, held := range w.storedFor[n] {
		w.enterEdge(held.caller, held.call, n)
	}
	delete(w.storedFor, n)
	w.convert(w.run.c.convertedBy(n))
	for _, c := range n.calls {
		if c.atCall {
			w.atCalls = append(w.atCalls, w.run.atCallOf(n, c.expr))
		}
		w.enterCall(n, c)
	}
	for _, literal := range n.literals {
		if !w.judging || !w.run.handed(n, literal) {
			w.walk(literal)
		}
	}
	for _, value := range n.values {
		w.enterValue(value)
	}
}

// enterCall walks what c, a call of n's, runs; a row's Scan, a batch's method or a statement only
// what the check's transaction can answer or be where it is sent on it (txCallees).
func (w *walk) enterCall(n *node, c *call) {
	callees := w.callees(n, c)
	if rowReadCall(c.site) || statementSite(c.site) {
		callees = w.txCallees(n, c, callees)
	}
	for _, callee := range callees {
		w.enterEdge(n, c, callee)
	}
}

// enterEdge walks callee, which c, a call of n's, runs, once the walk admits a type it implements
// a method of an interface declared outside the module for.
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

// enterValue runs the value of a field write in a function the walk does not run as a whole: the
// refusals made inside the value count as that function's (rules), and each call inside it is
// walked. The rest of the function's body is no origin of the field and is not run.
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

// convertedBeneath is each module type n, a stopped function that runs all the same, and every
// function it can reach converts to an interface, read once for every walk.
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
		for _, c := range each.calls {
			for _, callee := range r.callees(c) {
				visit(callee)
			}
		}
		for _, literal := range each.literals {
			visit(literal)
		}
	}
	visit(n)
	types := slices.Sorted(maps.Keys(held))
	r.convertedStops[n] = types
	return types
}

// atCallOf is the at-call of expr, a ruleAtCallOf call of in's: the rules its entry of
// Census.AtCalls names (readAtCalls), and the code it passes.
func (r *run) atCallOf(in *node, expr *ast.CallExpr) atCall {
	at := atCall{in: in, expr: expr, rules: r.c.atCallRules[expr]}
	if each, ok := r.c.codeOf(r.c.objectVar(expr.Args[0])); ok {
		at.code, at.readable = each, true
	}
	return at
}

// reached is every function the walk reaches along edges that carry, and every rule it names in an
// at-call whose result it carries (carry.go).
func (w *walk) reached() map[string]bool {
	return w.carried().names
}

// atCallCodes is every rule the walk names in an at-call it reaches and whose result it carries,
// with each code the at-calls give it (carry.go).
func (w *walk) atCallCodes() map[string][]code {
	return w.carried().atCalls
}

// rules is every rule the walk reached: each function of package api it ran that makes a refusal
// that is a rule (a constructor's is its caller's, but where the walk reached it through a call
// that does not name it, an interface's or a func value's, dispatchedTo), or that makes one inside
// a field write's value the walk ran (values), each function of a Drops stop it met whose own body
// makes one at a sink (a Drops stop's reason is that a refusal beneath it never reaches the
// answer, and a status it writes is the answer), and each entry of another package it called from
// package api with a refusal beneath it.
func (w *walk) rules(origin string, handlers []*node) []rule {
	tainted := map[*node]bool{}
	for _, each := range w.edges {
		if each.caller.api && each.callee.api && each.call.expr != nil && w.run.c.rowDerived(each.caller, each.call.expr) {
			tainted[each.callee] = true
		}
	}
	var rules []rule
	ruleOf := func(n *node, refusals []made) {
		var codes []code
		for _, refusal := range refusals {
			for _, each := range refusal.codes {
				if !slices.Contains(codes, each) && (refusal.read || w.run.qualifies(n, each, refusal.at, tainted[n])) {
					codes = append(codes, each)
				}
			}
		}
		if len(codes) > 0 {
			rules = append(rules, rule{node: n, codes: sortedCodes(codes), origin: origin, inline: slices.Contains(handlers, n)})
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api && (!n.inherits || w.dispatchedTo(n)) {
			ruleOf(n, w.made(n))
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.values), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api && !n.inherits && !w.visited[n] {
			ruleOf(n, slices.DeleteFunc(w.made(n), func(refusal made) bool {
				return !slices.ContainsFunc(w.values[n], func(value fieldValue) bool { return value.holds(refusal.at) })
			}))
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.dropped), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api {
			ruleOf(n, slices.DeleteFunc(w.made(n), func(refusal made) bool { return !refusal.sink }))
		}
	}
	entered := map[*node]bool{}
	for _, each := range w.edges {
		if !each.caller.api || each.callee.api || !w.visited[each.callee] || entered[each.callee] {
			continue
		}
		entered[each.callee] = true
		if found, ok := w.entryRule(each.callee, origin); ok {
			rules = append(rules, found)
		}
	}
	return rules
}

// entryRule is the rule an entry of another package counts as: the refusals beneath it that the
// walk counts (counts), so a read's not-found beneath it is a rule only where the walk runs the
// function that hands the writer its error, as it is in package api.
func (w *walk) entryRule(entry *node, origin string) (rule, bool) {
	found := rule{node: entry, origin: origin}
	for _, each := range w.run.makersBeneath(w, entry) {
		var codes []code
		for _, refusal := range each.refusals {
			if w.counts(refusal) {
				codes = unionCodes(codes, refusal.codes)
			}
		}
		if len(codes) == 0 {
			continue
		}
		found.codes = unionCodes(found.codes, codes)
		names := make([]string, 0, len(codes))
		for _, held := range sortedCodes(codes) {
			names = append(names, held.String())
		}
		found.beneath = append(found.beneath, fmt.Sprintf("%s (%s) %s", each.node.name, w.run.c.line(each.node), strings.Join(names, ", ")))
	}
	if len(found.beneath) == 0 {
		return rule{}, false
	}
	found.codes = sortedCodes(found.codes)
	return found, true
}

// makersBeneath is every function outside package api that the walk reaches from entry without
// coming back into package api, and that makes a refusal no site stop names.
func (r *run) makersBeneath(w *walk, entry *node) []maker {
	for _, read := range r.beneath[entry] {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(read.admits)), func(key string) bool { return w.admits([]string{key}) != read.admits[key] }) {
			return read.makers
		}
	}
	admits := map[string]bool{}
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
		held := maker{node: n}
		for _, refusal := range n.refusals {
			var codes []code
			for _, each := range refusal.codes {
				if _, stop := r.stops.site[n.name][each.key()]; !stop {
					codes = unionCodes(codes, []code{each})
				}
			}
			if len(codes) > 0 {
				refusal.codes = codes
				held.refusals = append(held.refusals, refusal)
				held.codes = unionCodes(held.codes, codes)
			}
		}
		if len(held.codes) > 0 {
			makers = append(makers, held)
		}
		for _, c := range n.calls {
			for _, callee := range r.callees(c) {
				if types, ok := c.implements[callee]; ok {
					admitted := w.admits(types)
					for _, key := range types {
						admits[key] = w.admits([]string{key})
					}
					if !admitted {
						continue
					}
				}
				visit(callee)
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	visit(entry)
	slices.SortFunc(makers, func(x, y maker) int { return strings.Compare(x.node.name, y.node.name) })
	r.beneath[entry] = append(r.beneath[entry], beneathRead{admits: admits, makers: makers})
	return makers
}

// counts reports whether the walk counts refusal: not where a route stop of its route holds it
// (made.cut), nor, on a write's walk, a read's not-found whose writer it does not run (made.by).
func (w *walk) counts(refusal made) bool {
	return !slices.Contains(refusal.cut, w.route) && (!w.answers || refusal.by == nil || w.visited[refusal.by] || w.dropped[refusal.by])
}

// made is n's refusals with each code a parameter holds read at the call sites the walk reached,
// less those a site stop names, those a route stop of the walk's route holds (made.cut), and on a
// write's walk a read's not-found whose writer it does not run (made.by); and each code n passes,
// at a call, to the parameter a stopped function makes a refusal of (passed). A site stop holds
// only refusals whose code n's own body names, the ones its count counts (madeOf), so a code a
// parameter brings is never held.
func (w *walk) made(n *node) []made {
	var refusals []made
	for _, refusal := range n.refusals {
		if !w.counts(refusal) {
			continue
		}
		codes, held := refusal.codes, w.run.stops.site[n.name]
		if refusal.param >= 0 {
			codes, held = w.parameterCodes(n, refusal.param, map[*node]bool{}), nil
		}
		var kept []code
		for _, each := range codes {
			if _, stop := held[each.key()]; !stop && w.refusing(each) {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{at: refusal.at, codes: kept, param: -1, sink: refusal.sink, read: refusal.read, by: refusal.by})
		}
	}
	return append(refusals, w.passed(n)...)
}

// refusing reports whether each refuses on the walk's route: a 4xx or a code whose status the
// census cannot read, and a 3xx on any route but a GET.
func (w *walk) refusing(each code) bool {
	return each.refuses() || each.redirects() && !strings.HasPrefix(w.route, http.MethodGet+" ")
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
		for _, each := range r.makersBeneath(w, visited) {
			codes = unionCodes(codes, each.codes)
		}
	}
	return codes
}

// atCallFaults are the faults of each ruleAtCallOf the walk met that names a rule no judge may
// name, or whose first rule, the predicate whose code the answer keeps, makes no refusal of the
// code the call passes; a rule named after it keeps its own codes. A call whose entry names no
// rule is readAtCalls' fault.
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
// and the functions over it), writes a status at a sink (sink.go: a WritesStatus site of its own,
// a status or a code it passes a function that writes it, an error it hands a writer that the
// census cannot follow, a pgx read of one row whose error it returns or hands a writer), calls a
// writer of a fixed code (fixedWriters and the writers of handlerErrorWriters that take no
// error), builds a value of a type writeHandlerError or a forwarding writer maps with errors.As,
// calls an access predicate (program.AccessPredicates, answered 404), calls a constructor (a
// function that makes a refusal and returns one on every path, which decides nothing itself), or
// returns, assigns or passes a package-level error whose initializer makes a refusal, or that a
// writer maps with errors.Is. A code an errorf reads off a parameter is read at each call site the
// walk reached; one read off the value a constructor returned in the same function is that
// constructor's refusal; one held in any other local or field has no status the census can read.
//
// A rule is a function of package api, other than a constructor or a writer, that makes a refusal
// of 403, 409 or 410, or whose code it cannot read; a pgx read's not-found; or a refusal of another
// 4xx, or a 3xx on a route but a GET, where it takes a queryer, a store.Queryer or a pgx.Tx, calls
// an access predicate, takes a row type of package model (rowTypes), makes it after a call that
// reaches a read of the rows (readReceivers' Query, QueryRow and SendBatch, reached through the
// program), or is called, at a call site the walk reached, with an argument built from a field of
// such a row or from a local that a call reaching a read assigned earlier in the caller's body. A
// refusal another package of the module makes counts whatever its status, at the entry through
// which the walk left package api: a value of a type a writer maps, a package-level error a writer
// maps that it returns, assigns or wraps, or a status it writes.
//
// The walk follows calls, the functions passed as arguments and the function literals each
// function it reaches declares, across the program, as package program resolves a call: an
// interface call reaches every implementation the closure holds. It enters no function the stops
// name as a walk stop, and from a route's handler no function a route stop names for that route,
// since a route stop is a rule or an entry of the write that the step never meets, which
// routeLayers' rules all come before; a site stop drops the refusals of its code its function
// makes, and the walk goes on. A stop holds only what its count or Census.Held says it does, or is
// reported (miscounted, holdings). It runs the work a go statement or an asynchronous call (a Go
// method, an AfterFunc) hands another goroutine as the caller's own work, and reports each call it
// cannot follow (unread.go).
// routeLayers is read once, since its walk is the same for every route.
func (r *run) inventory(rows []row, layers *node) map[string][]rule {
	var layerRules []rule
	if layers != nil {
		r.layers = r.walkFrom("", layers)
		r.layers.answers = true
		layerRules = r.layers.rules(fromLayers, nil)
	}
	inventory := map[string][]rule{}
	for _, each := range rows {
		var handlers []*node
		if each.handler != nil {
			handlers = []*node{each.handler}
		}
		w := r.walkFrom(each.name, handlers...)
		w.answers = true
		r.walks[each.name] = w
		inventory[each.name] = append(w.rules(fromHandler, handlers), layerRules...)
	}
	return inventory
}

// judgeReach is, for each route a judge names, what its judge reaches, and, under the empty route,
// what judgeStep reaches, with every rule each names at-call, which it keeps for its holdings
// (atCalled); and the faults of those at-call names.
func (r *run) judgeReach(judges map[string]judge, judgeStep *node) (map[string]reach, []finding) {
	var faults []finding
	reaches := map[string]reach{}
	step := r.judgeWalkFrom(judgeStep)
	cut := !r.stepCarries(step)
	layers := step.reached()
	reaches[""] = reach{layers: layers, atCall: step.atCallCodes()}
	faults = append(faults, r.atCallFaults(step)...)
	r.atCalled(step)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		w := r.judgeWalkFrom(judges[route].node)
		w.cut = cut
		reaches[route] = reach{judge: w.reached(), layers: layers, atCall: w.atCallCodes()}
		faults = append(faults, r.atCallFaults(w)...)
		r.atCalled(w)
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
