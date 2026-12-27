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

type holdings map[string]map[string]int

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

func heldGoFile(text string) string {
	return "//go:build ignore\n\npackage api\n\nvar stopsHeld = `" + strings.ReplaceAll(text, "`", "` + \"`\" + `") + "`\n"
}

type heldStop struct {
	key, named, route               string
	nodes                           []*node
	callers                         []*node
	testers                         map[*node]bool
	drops, returns, notFound, reads bool
	unreadWrites                    map[string]string
	stopsAt                         map[*node]bool
}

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
				drops: table.Walk[name].Kind == Drops, reads: true, unreadWrites: table.Walk[name].UnreadWrites})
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
					callers: r.routeCallersOf(route, name), testers: reaching(name, walks), drops: table.Routes[route][name].Kind == Drops,
					unreadWrites: table.Routes[route][name].UnreadWrites})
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
	writerReads := map[*node]bool{}
	for name := range table.WriterReads {
		for _, n := range r.c.named[name] {
			writerReads[n] = true
		}
	}
	for _, name := range r.stops.writers {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "writer " + name, named: "the writer stop of " + name, nodes: nodes, reads: true, stopsAt: writerReads})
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

func (c *call) runs(name string) bool {
	if c.called != nil && funcName(c.called.Origin()) == name {
		return true
	}
	return slices.ContainsFunc(c.callees, func(callee *node) bool { return callee.name == name })
}

func (r *run) holdings(table Census) (holdings, []finding) {
	pinned, faults := pinnedHoldings(table.Held)
	held := holdings{}
	for _, stop := range r.heldStops(table) {
		items := r.heldBy(stop)
		held[stop.key] = items
		faults = append(faults, r.unreadWriteFaults(stop, items)...)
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

const originKey = "unread "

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
					kinds[leaf.in.name+" "+unreadText(leaf)] = originKind(leaf)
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

func originKind(leaf value) string {
	text := unreadText(leaf)
	if at := strings.Index(text, " ("); at >= 0 {
		text = text[:at]
	}
	return strings.TrimSuffix(text, " error")
}

const heldAdvice = "A stop holds only what Census.Held pins for it (internal/dispatch/api/capability_census_held.go): make each refusal it does not pin a rule the route's judge reaches " +
	"(call the predicate that decides it from the judge, or name it at-call with ruleAtCallOf), and pin a line, a caller or a caller's test of an error among them, " +
	"only where the stop's reason holds for it; " + heldOutVar + "=<path> writes the file the census finds"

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
	w.stopsAt = stop.stopsAt
	maps.Copy(w.converted, r.routeTypes)
	w.cameFrom(r.walks[stop.route], stop.nodes)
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
				items[n.name+" "+each.code.String()]++
			}
		}
	}
	for _, caller := range stop.callers {
		items["caller "+caller.name]++
	}
	for tester := range stop.testers {
		for _, test := range r.c.callerTests(tester) {
			if carried[unreadable.key()] || slices.ContainsFunc(test.codes, func(each code) bool { return carried[each.key()] }) {
				items[tester.name+" tests "+test.what]++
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

type callerTest struct {
	what  string
	codes []code
}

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

type heldRefusal struct {
	code code
	read bool
}

type readPlace struct {
	in *node
	at token.Pos
}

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
