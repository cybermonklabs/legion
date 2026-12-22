package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// holdings is what each stop holds, by its stop ("walk <name>", "route <route> <name>", "returns
// <name>", "notfound <name>", "writer <name>", "atcall <name>", or "unread <kind>" for the origin
// pins) and item, with each item's count (Census.Held).
type holdings map[string]map[string]int

// text is h as Census.Held writes it: one line per item, sorted.
func (h holdings) text() string {
	var lines []string
	for stop, items := range h {
		for item, count := range items {
			lines = append(lines, stop+"\t"+item+"\t"+strconv.Itoa(count)+"\n")
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "")
}

// heldStop is one stop whose holdings Census.Held pins: its line's stop, how a finding names it,
// the functions it names, the route its walk runs under ("" for a walk or a writer stop), the
// caller of each call that enters it (none for a writer), the functions whose tests of an error it
// holds (testers; none for a writer or an at-call rule), and whether it is a Drops stop, which
// holds besides each panic and send of its own body (leaves), or the returns of a function of a
// Holds walk or route stop, which hold each unread origin of an error it returns (stopReturns),
// once for the function whatever routes stop at it. reads marks a stop that holds the reads'
// not-founds beneath it: a walk and a writer stop, and, in place of a route stop and an at-call,
// which hold none, the not-found stop of their function (notFound), once for it whatever routes
// stop at it or name it at-call, which holds nothing else.
type heldStop struct {
	key, named, route               string
	nodes                           []*node
	callers                         []*node
	testers                         map[*node]bool
	drops, returns, notFound, reads bool
}

// heldStops is every stop whose holdings Census.Held pins: each walk and route stop of table that
// names a function the program holds, the returns of each function of a Holds one, each writer,
// and each rule a judge or judgeStep names at-call, which holds what its at-call answers for. A
// walk stop holds the tests of the functions that a route's walk or routeLayers' reaches it from,
// a route stop those that its route's walk reaches it from.
func (r *run) heldStops(table Census) []heldStop {
	var held []heldStop
	mapped := slices.Collect(maps.Values(r.walks))
	if r.layers != nil {
		mapped = append(mapped, r.layers)
	}
	holding := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(table.Walk)) {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "walk " + name, named: "the walk stop of " + name, nodes: nodes, callers: r.callersOf(name), testers: reaching(name, mapped),
				drops: table.Walk[name].Kind == Drops, reads: true})
			holding[name] = holding[name] || table.Walk[name].Kind == Holds
		}
	}
	readers := map[string]bool{}
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		var walks []*walk
		if w := r.walks[route]; w != nil {
			walks = []*walk{w}
		}
		for _, name := range slices.Sorted(maps.Keys(table.Routes[route])) {
			if nodes := r.c.named[name]; len(nodes) > 0 {
				held = append(held, heldStop{key: "route " + route + " " + name, named: route + ": the route stop of " + name, route: route, nodes: nodes,
					callers: r.routeCallersOf(route, name), testers: reaching(name, walks), drops: table.Routes[route][name].Kind == Drops})
				holding[name] = holding[name] || table.Routes[route][name].Kind == Holds
				readers[name] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(holding)) {
		if holding[name] {
			held = append(held, heldStop{key: "returns " + name, named: "the returns of the stop of " + name, nodes: r.c.named[name], returns: true})
		}
	}
	for _, name := range r.stops.writers {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "writer " + name, named: "the writer stop of " + name, nodes: nodes, reads: true})
		}
	}
	for _, name := range slices.Sorted(slices.Values(r.atCalls)) {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "atcall " + name, named: "the at-call of " + name, nodes: nodes})
			readers[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(readers)) {
		held = append(held, heldStop{key: "notfound " + name, named: "the not-founds beneath the stop of " + name, nodes: r.c.named[name], notFound: true, reads: true})
	}
	return held
}

// reaching is each function a walk of walks ran from which that walk reaches a function named
// name: one with a call that can run it, and each that calls or declares one of those in the walk.
func reaching(name string, walks []*walk) map[*node]bool {
	found := map[*node]bool{}
	for _, w := range walks {
		w.index()
		reached := map[*node]bool{}
		queue := slices.Clone(w.callersByName[name])
		for _, n := range queue {
			reached[n] = true
		}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			for _, caller := range w.into[n] {
				if !reached[caller] {
					reached[caller] = true
					queue = append(queue, caller)
				}
			}
		}
		maps.Copy(found, reached)
	}
	return found
}

// index reads, once, each function w ran by the name of each function a call of its can run
// (runs), and the functions that call or declare each function it ran.
func (w *walk) index() {
	if w.into != nil {
		return
	}
	w.into = map[*node][]*node{}
	w.callersByName = map[string][]*node{}
	for n := range w.visited {
		names := map[string]bool{}
		for _, c := range n.calls {
			if c.called != nil {
				names[funcName(c.called.Origin())] = true
			}
			for _, callee := range c.callees {
				names[callee.name] = true
			}
		}
		for name := range names {
			w.callersByName[name] = append(w.callersByName[name], n)
		}
		for _, literal := range n.literals {
			if w.visited[literal] {
				w.into[literal] = append(w.into[literal], n)
			}
		}
	}
	for _, each := range w.edges {
		w.into[each.callee] = append(w.into[each.callee], each.caller)
	}
}

// callersOf is the caller of each call of a function named name that a function of the program
// makes.
func (r *run) callersOf(name string) []*node {
	var callers []*node
	for _, n := range r.c.all {
		for _, c := range n.calls {
			if c.runs(name) {
				callers = append(callers, n)
			}
		}
	}
	return callers
}

// routeCallersOf is the caller of each call of a function named name that a function the walk
// from route's handler ran makes.
func (r *run) routeCallersOf(route, name string) []*node {
	var callers []*node
	if w := r.walks[route]; w != nil {
		for n := range w.visited {
			for _, c := range n.calls {
				if c.runs(name) {
					callers = append(callers, n)
				}
			}
		}
	}
	return callers
}

// runs reports whether c can run a function named name: one the program resolves it to, or the
// one its syntax names, which is all a call the summary keeps nothing of has.
func (c *call) runs(name string) bool {
	if c.called != nil && funcName(c.called.Origin()) == name {
		return true
	}
	return slices.ContainsFunc(c.callees, func(callee *node) bool { return callee.name == name })
}

// holdings is what each stop holds now, with the origin pins where the table names the origins'
// kinds (originHoldings) and the entries of Census.ValueMethods (valueHoldings), and the faults
// of each stop whose holdings are not those table.Held pins for it, of each origin kind with no
// reason or each reason of a kind held nowhere, and of each line of table.Held that the census
// cannot read or that pins what no stop holds.
func (r *run) holdings(table Census) (holdings, []finding) {
	pinned, faults := pinnedHoldings(table.Held)
	held := holdings{}
	for _, stop := range r.heldStops(table) {
		items := r.heldBy(stop)
		held[stop.key] = items
		was := pinned[stop.key]
		delete(pinned, stop.key)
		if maps.Equal(items, was) {
			continue
		}
		faults = append(faults, r.c.findingAt(stop.nodes[0], checkHeld, stop.named+" holds "+differing(was, items)+"; beneath it now "+differing(items, was)+". "+heldAdvice))
	}
	faults = append(faults, r.valueHoldings(table, pinned, held)...)
	if table.Origins != nil {
		origins := r.originHoldings()
		for _, key := range slices.Sorted(maps.Keys(origins)) {
			kind := strings.TrimPrefix(key, originKey)
			held[key] = origins[key]
			was := pinned[key]
			delete(pinned, key)
			if table.Origins[kind] == "" {
				faults = append(faults, finding{check: checkStop, subject: kind, message: "a site stop of a code the census cannot read holds origins of this kind, " +
					"which Census.Origins gives no reason: write why such an origin carries no error a writer maps, or the refusal the judge reaches for it, " +
					"where that holds for every origin of the kind, or make each one a rule the judge reaches"})
			}
			if !maps.Equal(origins[key], was) {
				faults = append(faults, finding{check: checkHeld, subject: kind, message: "the origin pins of " + kind + " hold " + differing(was, origins[key]) +
					"; the site stops now reach " + differing(origins[key], was) + ". " + heldAdvice})
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(table.Origins)) {
			if _, holds := origins[originKey+kind]; !holds {
				faults = append(faults, finding{check: checkStop, subject: kind, message: "Census.Origins gives a reason for origins of this kind, and no site stop of a " +
					"code the census cannot read holds one: take it out"})
			}
		}
	}
	for _, route := range slices.Sorted(maps.Keys(r.readFirst)) {
		key := readFirstKey + route
		items := map[string]int{r.readFirst[route]: 1}
		held[key] = items
		was := pinned[key]
		delete(pinned, key)
		if !maps.Equal(items, was) {
			faults = append(faults, finding{check: checkHeld, subject: route, message: "the read check that comes first on it is " + differing(items, was) +
				", where Census.Held pins " + differing(was, items) + ". " + heldAdvice})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(pinned)) {
		faults = append(faults, finding{check: checkHeld, subject: key[strings.LastIndex(key, " ")+1:],
			message: "Census.Held pins what " + key + " holds, and the census has no such stop over a function the program holds: take its lines out"})
	}
	return held, faults
}

// originKey begins the stop of an origin pin's line (Census.Held).
const originKey = "unread "

// originHoldings is what the origin pins hold: under "unread <kind>" (originKind), each origin
// that a function of a site stop of the code the census cannot read hands a writer and that the
// census reads as an unread code, as "<holder> <origin>" by the function whose own body holds it,
// with the number of those site stops whose function hands it on. A pair is pinned once whatever
// stops reach it, since an origin is a fact of the function that holds it, so a new pair, or one
// that newly reaches a stop, differs from its pin.
func (r *run) originHoldings() holdings {
	held := holdings{}
	for _, name := range slices.Sorted(maps.Keys(r.stops.site)) {
		if _, unread := r.stops.site[name][""]; !unread {
			continue
		}
		kinds := map[string]string{}
		for _, n := range r.c.named[name] {
			for _, c := range n.calls {
				for _, leaf := range r.c.leavesAt(n, c) {
					if leaf.in == nil || leaf.forwarding() || !slices.Contains(r.c.errorCodes(leaf), unreadable) {
						continue
					}
					kinds[heldName(leaf.in)+" "+unreadText(leaf)] = originKind(leaf)
				}
			}
		}
		for item, kind := range kinds {
			if held[originKey+kind] == nil {
				held[originKey+kind] = map[string]int{}
			}
			held[originKey+kind][item]++
		}
	}
	return held
}

// originKind is the kind of an unread origin: the text unreadText names it by, without its result
// types, so the origins of one function outside the module, one type, one variable or one form
// of the census's reading are one kind, whose reason Census.Origins gives once.
func originKind(leaf value) string {
	text := unreadText(leaf)
	if at := strings.Index(text, " ("); at >= 0 {
		text = text[:at]
	}
	return strings.TrimSuffix(text, " error")
}

const heldAdvice = "A stop holds only what Census.Held pins for it (capabilitycensus's stops_held.txt): make each refusal it does not pin a rule the route's judge reaches " +
	"(call the predicate that decides it from the judge, or name it at-call with ruleAtCallOf), and pin a line, a caller or a caller's test of an error among them, " +
	"only where the stop's reason holds for it; " + heldOutVar + "=<path> writes the lines the census finds"

// differing is each item of from whose count other does not hold, with its count.
func differing(from, other map[string]int) string {
	var texts []string
	for _, item := range slices.Sorted(maps.Keys(from)) {
		if other[item] != from[item] {
			texts = append(texts, item+" ("+strconv.Itoa(from[item])+")")
		}
	}
	if len(texts) == 0 {
		return "none of these"
	}
	return strings.Join(texts, ", ")
}

// pinnedHoldings reads held, Census.Held's lines, and the fault of each line it cannot read.
func pinnedHoldings(held string) (holdings, []finding) {
	pinned := holdings{}
	var faults []finding
	for index, line := range strings.Split(held, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		count, err := 0, error(nil)
		if len(fields) == 3 {
			count, err = strconv.Atoi(fields[2])
		}
		if len(fields) != 3 || err != nil || count <= 0 || pinned[fields[0]][fields[1]] > 0 {
			faults = append(faults, finding{check: checkInput, subject: "Census.Held",
				message: fmt.Sprintf("line %d of Census.Held, %q, is not one \"<stop>\\t<item>\\t<count>\" line of its item", index+1, line)})
			continue
		}
		if pinned[fields[0]] == nil {
			pinned[fields[0]] = map[string]int{}
		}
		pinned[fields[0]][fields[1]] = count
	}
	return pinned, faults
}

// heldBy is what stop holds: each refusal made in the functions it names and in every function the
// walk reaches beneath them under every other stop, where the walk admits each type some route
// admits (run.routeTypes), by function and code, a read's not-found only where it reaches a writer
// through the stop: a function the walk reached beneath it hands the writer the read's error, or
// the stop's own function returns it (returnedNotFounds); each call that enters it, by caller;
// each test of an error its testers make (callerTests) whose sentinel or type maps to a code one of
// those refusals carries, or each where one of them has a code the census cannot read, by
// function, form and sentinel or type; and for a Drops stop, each panic and send of its function's
// own body (leaves). The returns of a Holds stop's function hold each unread origin of an error it
// returns (stopReturns), and nothing else. A route stop's walks read a parameter of its functions
// at the calls its route's walk makes into them (cameFrom), not at every call of the program.
func (r *run) heldBy(stop heldStop) map[string]int {
	items := map[string]int{}
	if stop.returns {
		for _, n := range stop.nodes {
			for item, count := range r.c.stopReturns(n) {
				items[item] += count
			}
		}
		return items
	}
	w := r.walkFrom(stop.route)
	w.pinning = true
	maps.Copy(w.converted, r.routeTypes)
	w.cameFrom(r.walks[stop.route], stop.nodes)
	// The walk stops at a literal a walk stop's function declares (run.stopped), and such a literal,
	// a wrapper the function returns among them, is beneath the stop all the same.
	var enter func(n *node)
	enter = func(n *node) {
		if !w.visited[n] {
			w.enter(n)
		}
		for _, literal := range n.literals {
			enter(literal)
		}
	}
	for _, n := range stop.nodes {
		enter(n)
	}
	var reaches func(*node, made) bool
	if stop.reads {
		returned := map[readPlace]bool{}
		for _, n := range stop.nodes {
			maps.Copy(returned, r.c.returnedNotFounds(n))
		}
		reaches = func(n *node, read made) bool {
			return read.by == nil || w.visited[read.by] || w.dropped[read.by] || returned[readPlace{n, read.at}]
		}
	}
	carried := map[string]bool{}
	for n := range w.visited {
		for _, each := range w.refusalsOf(n, slices.Contains(stop.nodes, n), reaches) {
			carried[each.code.key()] = true
			if each.read && stop.reads || !each.read && !stop.notFound {
				items[heldName(n)+" "+each.code.String()]++
			}
		}
	}
	for _, caller := range stop.callers {
		items["caller "+heldName(caller)]++
	}
	for tester := range stop.testers {
		for _, test := range r.c.callerTests(tester) {
			if carried[unreadable.key()] || slices.ContainsFunc(test.codes, func(each code) bool { return carried[each.key()] }) {
				items[heldName(tester)+" tests "+test.what]++
			}
		}
	}
	if stop.drops {
		for item, count := range r.leaves(stop) {
			items[item] += count
		}
		for item, count := range r.c.dropWrites(r, stop.nodes, r.walks[stop.route]) {
			items[item] += count
		}
	}
	return items
}

// cameFrom gives w, the walk beneath a route stop, the calls route, the walk from that route's
// handler, made into each function of nodes, so a call through one of their parameters reads what
// those calls pass (paramCallees) and not what every call of the program passes: another route's
// call of a shared function hands it what this route never does. A function route entered by a
// call whose arguments it does not read there (one through a stored or a startup value, which
// runs it with no argument the walk names), or by none, keeps no calls, so its parameters are still
// read at every call of the program. A nil route, a walk or a writer stop's, gives none.
func (w *walk) cameFrom(route *walk, nodes []*node) {
	if route == nil {
		return
	}
	took := route.arguments().incoming
	for _, n := range nodes {
		unread := slices.ContainsFunc(route.edges, func(e edge) bool { return e.callee == n && !slices.Contains(took[n], e) })
		if len(took[n]) > 0 && !unread {
			w.arguments().incoming[n] = slices.Clone(took[n])
		}
	}
}

// callerTest is one test of an error a function's own body makes against a package-level error
// or a type an error writer maps to a refusal (readMappings): "<form> <sentinel or type>", and the
// codes what it tests maps to.
type callerTest struct {
	what  string
	codes []code
}

// callerTests is each test of an error n's own body makes against a package-level error or a type
// an error writer maps to a refusal: errors.Is, errors.As, == and !=, a case of a switch on a value
// (as ==), a type switch's case and a type assertion. A function of another package, read from its
// summary alone, holds none the census can tell by its form.
func (r *reader) callerTests(n *node) []callerTest {
	if tests, read := r.tests[n]; read {
		return tests
	}
	var tests []callerTest
	sentinel := func(form string, expression ast.Expr) {
		if variable := r.objectVar(expression); packageLevel(variable) {
			if codes, mapped := r.mappedVars[objectKey(variable)]; mapped {
				tests = append(tests, callerTest{what: form + " " + variable.Pkg().Name() + "." + variable.Name(), codes: codes})
			}
		}
	}
	errorType := func(form string, t types.Type) {
		if named := namedOf(t); named != nil && named.Obj().Pkg() != nil {
			if codes, mapped := r.mappedTypes[objectKey(named.Obj())]; mapped {
				tests = append(tests, callerTest{what: form + " " + named.Obj().Pkg().Name() + "." + named.Obj().Name(), codes: codes})
			}
		}
	}
	if n.api {
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if fn := r.calledFunc(x); fn != nil && fn.Pkg().Path() == "errors" && len(x.Args) == 2 {
					switch fn.Name() {
					case "Is":
						sentinel("errors.Is", x.Args[1])
					case "As":
						if target, ok := r.pass.TypesInfo.TypeOf(x.Args[1]).(*types.Pointer); ok {
							errorType("errors.As", target.Elem())
						}
					}
				}
			case *ast.BinaryExpr:
				if x.Op == token.EQL || x.Op == token.NEQ {
					sentinel(x.Op.String(), x.X)
					sentinel(x.Op.String(), x.Y)
				}
			case *ast.SwitchStmt:
				if x.Tag != nil {
					for _, clause := range x.Body.List {
						for _, expression := range clause.(*ast.CaseClause).List {
							sentinel(token.EQL.String(), expression)
						}
					}
				}
			case *ast.TypeSwitchStmt:
				for _, clause := range x.Body.List {
					for _, expression := range clause.(*ast.CaseClause).List {
						if value := r.pass.TypesInfo.Types[expression]; value.IsType() {
							errorType("type switch", value.Type)
						}
					}
				}
			case *ast.TypeAssertExpr:
				if x.Type != nil {
					errorType("type assertion", r.pass.TypesInfo.TypeOf(x.Type))
				}
			}
			return true
		})
	}
	r.tests[n] = tests
	return tests
}

// heldRefusal is one code of a refusal a function's body makes, and whether it is a read's
// not-found.
type heldRefusal struct {
	code code
	read bool
}

// readPlace is where a read of one row is made: its function, and its place there (NoPos for a
// function read from its summary alone, which keeps none).
type readPlace struct {
	in *node
	at token.Pos
}

// refusalsOf is each code of each refusal n's own body makes, once per place and code, as the
// inventory counts a rule's: w.made for a function of package api, and for one of another package
// its refusals less the site stops. A constructor's or a writer's are its caller's, so they count
// only where n is the stopped function itself, or the walk reached it through a call that does not
// name it (dispatchedTo). Where reaches is given, a read's not-found counts only where reaches
// holds for it, once for each place it is read: a function read from its summary alone keeps no
// place of its reads, so its not-founds of one code count once.
func (w *walk) refusalsOf(n *node, stopped bool, reaches func(n *node, read made) bool) []heldRefusal {
	type place struct {
		at   token.Pos
		code code
	}
	var refusals []heldRefusal
	seen := map[place]bool{}
	add := func(refusal made, each code) {
		if refusal.read && reaches != nil && !reaches(n, refusal) {
			return
		}
		if refusal.at.IsValid() || refusal.read && reaches != nil {
			if seen[place{refusal.at, each}] {
				return
			}
			seen[place{refusal.at, each}] = true
		}
		refusals = append(refusals, heldRefusal{code: each, read: refusal.read})
	}
	if !n.api {
		for _, refusal := range n.refusals {
			for _, each := range refusal.codes {
				if _, stop := w.run.stops.site[n.name][each.key()]; !stop {
					add(refusal, each)
				}
			}
		}
		return refusals
	}
	if n.inherits && !stopped && !w.dispatchedTo(n) {
		return nil
	}
	for _, refusal := range w.made(n) {
		for _, each := range refusal.codes {
			add(refusal, each)
		}
	}
	return refusals
}

// heldName is n's name as Census.Held writes it: a literal's without its line, which an edit
// above it would move, as "a function literal in <function>".
func heldName(n *node) string {
	if rest, ok := strings.CutPrefix(n.name, "the function literal at "); ok {
		if _, where, found := strings.Cut(rest, " in "); found {
			return "a function literal in " + where
		}
	}
	return n.name
}
