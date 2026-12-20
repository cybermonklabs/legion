package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// holdings is what each walk, route and writer stop holds, by its stop ("walk <name>", "route
// <route> <name>", "writer <name>") and item, with each item's count (Census.Held).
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
// the functions it names, the route its walk runs under ("" for a walk or a writer stop), and the
// calls that enter it (none for a writer).
type heldStop struct {
	key, named, route string
	nodes             []*node
	callers           []callSite
}

// callSite is one call a caller makes.
type callSite struct {
	caller *node
	call   *call
}

// heldStops is every stop whose holdings Census.Held pins: each walk and route stop of table that
// names a function the program holds, each writer, and each rule a judge or judgeStep names
// at-call, which holds what its at-call answers for.
func (r *run) heldStops(table Census) []heldStop {
	var held []heldStop
	for _, name := range slices.Sorted(maps.Keys(table.Walk)) {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "walk " + name, named: "the walk stop of " + name, nodes: nodes, callers: r.callersOf(name)})
		}
	}
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		for _, name := range slices.Sorted(maps.Keys(table.Routes[route])) {
			if nodes := r.c.named[name]; len(nodes) > 0 {
				held = append(held, heldStop{key: "route " + route + " " + name, named: route + ": the route stop of " + name, route: route, nodes: nodes,
					callers: r.routeCallersOf(route, name)})
			}
		}
	}
	for _, name := range r.stops.writers {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "writer " + name, named: "the writer stop of " + name, nodes: nodes})
		}
	}
	for _, name := range slices.Sorted(slices.Values(r.atCalls)) {
		if nodes := r.c.named[name]; len(nodes) > 0 {
			held = append(held, heldStop{key: "atcall " + name, named: "the at-call of " + name, nodes: nodes})
		}
	}
	return held
}

// callersOf is each call of a function named name that a function of the program makes.
func (r *run) callersOf(name string) []callSite {
	var callers []callSite
	for _, n := range r.c.all {
		for _, c := range n.calls {
			if c.runs(name) {
				callers = append(callers, callSite{caller: n, call: c})
			}
		}
	}
	return callers
}

// routeCallersOf is each call of a function named name that a function the walk from route's
// handler ran makes.
func (r *run) routeCallersOf(route, name string) []callSite {
	var callers []callSite
	if w := r.walks[route]; w != nil {
		for n := range w.visited {
			for _, c := range n.calls {
				if c.runs(name) {
					callers = append(callers, callSite{caller: n, call: c})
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

// holdings is what each stop holds now, and the faults of each stop whose holdings are not those
// table.Held pins for it, and of each line of table.Held that the census cannot read or that pins
// what no stop holds.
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
	for _, key := range slices.Sorted(maps.Keys(pinned)) {
		faults = append(faults, finding{check: checkHeld, subject: key[strings.LastIndex(key, " ")+1:],
			message: "Census.Held pins what " + key + " holds, and the census has no such stop over a function the program holds: take its lines out"})
	}
	return held, faults
}

const heldAdvice = "A stop holds only what Census.Held pins for it (capabilitycensus's stops_held.txt): make each refusal it does not pin a rule the route's judge reaches " +
	"(call the predicate that decides it from the judge, or name it at-call with ruleAtCallOf), and pin a line only where the stop's reason holds for it; " +
	heldOutVar + "=<path> writes the lines the census finds"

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
// walk reaches beneath them under every other stop, by function and code, and each call that enters
// it, by caller.
func (r *run) heldBy(stop heldStop) map[string]int {
	w := &walk{run: r, route: stop.route, visited: map[*node]bool{}}
	for _, n := range stop.nodes {
		if !w.visited[n] {
			w.enter(n)
		}
	}
	items := map[string]int{}
	for n := range w.visited {
		for _, each := range w.refusalsOf(n, slices.Contains(stop.nodes, n)) {
			items[heldName(n)+" "+each.String()]++
		}
	}
	for _, each := range stop.callers {
		items["caller "+heldName(each.caller)]++
	}
	return items
}

// refusalsOf is each code of each refusal n's own body makes, once per place and code, as the
// inventory counts a rule's: w.made for a function of package api, and for one of another package
// its refusals less the site stops. A constructor's or a writer's are its caller's, so they count
// only where n is the stopped function itself.
func (w *walk) refusalsOf(n *node, stopped bool) []code {
	type place struct {
		at   token.Pos
		code code
	}
	var codes []code
	seen := map[place]bool{}
	add := func(at token.Pos, each code) {
		if at.IsValid() {
			if seen[place{at, each}] {
				return
			}
			seen[place{at, each}] = true
		}
		codes = append(codes, each)
	}
	if !n.api {
		for _, refusal := range n.refusals {
			for _, each := range refusal.codes {
				if _, stop := w.run.stops.site[n.name][each.key()]; !stop {
					add(refusal.at, each)
				}
			}
		}
		return codes
	}
	if _, writes := codeWriters[n.name]; (n.inherits || writes) && !stopped {
		return nil
	}
	for _, refusal := range w.made(n) {
		for _, each := range refusal.codes {
			add(refusal.at, each)
		}
	}
	return codes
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

// drops is the fault of each stop whose reason is that an error is dropped (Drops) where one is
// carried out. A stop that drops the errors of what it calls (DropsOwn) answers no error at any of
// its own returns but nil or a context's Err(). A stop whose callers drop its error
// (DroppedByCallers) has no caller that carries it out: returns it, wraps it (fmt.Errorf's %w, or
// a format the census cannot read, errors.Join), keeps it in a field or a value it builds, hands
// it to an error writer, or hands it to any other call whose results hold an error (handedTo); a
// call whose results hold none, a log line's, drops it. A walk stop's every caller in the program
// is read, a route stop's in the route's walk; one of another package, read from its summary
// alone, is a fault too, since the census cannot follow it, and so is a DropsOwn stop of another
// package.
func (r *run) drops(table Census) []finding {
	var faults []finding
	check := func(name, named string, drops Drop, callers []callSite) {
		if drops == DropsOwn {
			for _, n := range r.c.named[name] {
				faults = append(faults, r.c.ownReturns(n, named)...)
			}
			return
		}
		for _, each := range callers {
			if !each.caller.api || each.call.expr == nil {
				faults = append(faults, r.c.findingAt(each.caller, checkDrops, fmt.Sprintf("%s calls %s, whose %s says its callers drop its error, and the census cannot read "+
					"what a function of another package does with it: %s", each.caller.name, name, named, dropAdvice)))
				continue
			}
			if how := r.c.carried(each.caller, each.call.expr, name); how != "" {
				faults = append(faults, finding{at: each.call.expr.Pos(), check: checkDrops, subject: each.caller.function(), message: fmt.Sprintf("%s calls %s, whose %s says its callers drop its error, and %s: %s",
					each.caller.name, name, named, how, dropAdvice)})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.Walk)) {
		if drops := table.Walk[name].Drops; drops != 0 {
			check(name, "walk stop", drops, r.callersOf(name))
		}
	}
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		for _, name := range slices.Sorted(maps.Keys(table.Routes[route])) {
			if drops := table.Routes[route][name].Drops; drops != 0 {
				before := len(faults)
				check(name, "route stop", drops, r.routeCallersOf(route, name))
				for index := before; index < len(faults); index++ {
					faults[index].message = route + ": " + faults[index].message
				}
			}
		}
	}
	return faults
}

const dropAdvice = "log the error and go on, or take Drops off the stop (capabilitycensus.Stops) and judge the refusals beneath it as rules"

// ownReturns is the fault of each return of n's own body, a stopped function whose stop says it
// drops the errors of what it calls, that answers an error other than nil or a context's Err().
func (c *checker) ownReturns(n *node, named string) []finding {
	if !n.api || n.object == nil {
		return []finding{c.findingAt(n, checkDrops, fmt.Sprintf("%s's %s says it drops the errors of what it calls, and the census cannot read the returns of a function of "+
			"another package: %s", n.name, named, dropAdvice))}
	}
	results := n.object.Signature().Results()
	index := errorResult(results)
	if index < 0 {
		return nil
	}
	var faults []finding
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(x.Results) == results.Len() && c.dropped(x.Results[index]) {
				return true
			}
			faults = append(faults, finding{at: x.Pos(), check: checkDrops, subject: n.function(), message: fmt.Sprintf("%s's %s says it drops the errors of what it calls, and this return answers an error "+
				"other than nil or its context's Err(): return nil or ctx.Err() here, or take Drops off the stop (capabilitycensus.Stops) and judge the refusals "+
				"beneath it as rules", n.name, named)})
		}
		return true
	})
	return faults
}

// dropped reports whether expression, an error a function returns, is nil or a context's Err().
func (c *checker) dropped(expression ast.Expr) bool {
	if c.pass.TypesInfo.Types[expression].IsNil() {
		return true
	}
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Err" && types.TypeString(c.pass.TypesInfo.TypeOf(selector.X), nil) == "context.Context"
}

// carried is how caller carries out the error of the call expr, a call of name, of an interface
// method name implements, or a call that is handed name: "" where it drops it, or where the call
// answers no error. The error is followed through the locals it is assigned to, and each use of
// one is read by its parent alone (carriedBy, handedTo), so a call that may carry it on counts as
// carrying it.
func (c *checker) carried(caller *node, expr *ast.CallExpr, name string) string {
	called := c.calledFunc(expr)
	if called == nil {
		return "hands it to a function value, which the census cannot follow"
	}
	if recv := called.Signature().Recv(); funcName(called) != name && (recv == nil || !types.IsInterface(recv.Type())) {
		return "hands it to " + funcName(called) + ", which the census cannot follow"
	}
	index := errorResult(c.pass.TypesInfo.TypeOf(expr))
	if index < 0 {
		return ""
	}
	tracked := map[types.Object]token.Pos{}
	how := ""
	withParents(caller.body, func(visited, parent ast.Node) {
		if how == "" && visited == expr {
			how = c.carriedBy(expr, parent, index, tracked)
		}
	})
	assigned := c.assignments(caller.body)
	for seen := 0; how == "" && len(tracked) > seen; {
		seen = len(tracked)
		withParents(caller.body, func(visited, parent ast.Node) {
			ident, ok := visited.(*ast.Ident)
			if !ok || how != "" {
				return
			}
			object := c.pass.TypesInfo.Uses[ident]
			if from, held := tracked[object]; held && ident.Pos() > from && !slices.ContainsFunc(assigned[object], func(at token.Pos) bool { return at > from && at < ident.Pos() }) {
				how = c.carriedBy(ident, parent, 0, tracked)
			}
		})
	}
	return how
}

// assignments is where body assigns each local, by the position of the name it assigns.
func (c *checker) assignments(body ast.Node) map[types.Object][]token.Pos {
	assigned := map[types.Object][]token.Pos{}
	ast.Inspect(body, func(visited ast.Node) bool {
		if assign, ok := visited.(*ast.AssignStmt); ok {
			for _, target := range assign.Lhs {
				if ident, ok := target.(*ast.Ident); ok {
					if object := c.pass.TypesInfo.ObjectOf(ident); object != nil {
						assigned[object] = append(assigned[object], ident.Pos())
					}
				}
			}
		}
		return true
	})
	return assigned
}

// carriedBy is how parent carries out value, an error or the call whose result index is one; a
// local it is assigned to joins tracked, whose uses carriedBy reads in turn until the local is
// assigned again.
func (c *checker) carriedBy(value ast.Expr, parent ast.Node, index int, tracked map[types.Object]token.Pos) string {
	switch p := parent.(type) {
	case *ast.ReturnStmt:
		return "returns it"
	case *ast.CompositeLit, *ast.KeyValueExpr:
		return "keeps it in a value it builds"
	case *ast.CallExpr:
		return c.handedTo(p, value)
	case *ast.AssignStmt:
		return c.into(assignedTo(p.Lhs, p.Rhs, value, index), tracked)
	case *ast.ValueSpec:
		names := make([]ast.Expr, len(p.Names))
		for each, ident := range p.Names {
			names[each] = ident
		}
		return c.into(assignedTo(names, p.Values, value, index), tracked)
	}
	return ""
}

// assignedTo is the expression of lhs that value of rhs is assigned to, the result index of a
// call assigned to several; nil where value is none of rhs.
func assignedTo(lhs, rhs []ast.Expr, value ast.Expr, index int) ast.Expr {
	if len(rhs) == 1 && len(lhs) > 1 && rhs[0] == value && index < len(lhs) {
		return lhs[index]
	}
	if at := slices.Index(rhs, value); at >= 0 && len(lhs) == len(rhs) {
		return lhs[at]
	}
	return nil
}

// into is how an assignment to target carries out the error it is given: a field or an element
// keeps it, and a local joins tracked from there.
func (c *checker) into(target ast.Expr, tracked map[types.Object]token.Pos) string {
	switch x := target.(type) {
	case *ast.Ident:
		if object := c.pass.TypesInfo.ObjectOf(x); object != nil && x.Name != "_" {
			tracked[object] = x.Pos()
		}
	case *ast.SelectorExpr, *ast.IndexExpr, *ast.StarExpr:
		return "keeps it in a field"
	}
	return ""
}

// handedTo is how call carries out value, one of its arguments: fmt.Errorf wraps it where its
// format holds %w or is no constant the census can read, and drops its code otherwise;
// errors.Join wraps it; an error writer answers it; and any other call whose results hold an
// error may carry it in that error. A call whose results hold none, a log line's, drops it.
func (c *checker) handedTo(call *ast.CallExpr, value ast.Expr) string {
	if !slices.Contains(call.Args, value) {
		return ""
	}
	fn := c.calledFunc(call)
	if fn == nil {
		if errorResult(c.pass.TypesInfo.TypeOf(call)) >= 0 {
			return "hands it to a function value, whose error result may carry it"
		}
		return ""
	}
	name := funcName(fn)
	switch {
	case fn.Pkg().Path() == "fmt" && fn.Name() == "Errorf" && len(call.Args) > 0:
		format := c.pass.TypesInfo.Types[call.Args[0]].Value
		switch {
		case format == nil || format.Kind() != constant.String:
			return "wraps it (fmt.Errorf, a format the census cannot read)"
		case strings.Contains(constant.StringVal(format), "%w"):
			return "wraps it (fmt.Errorf)"
		}
		return ""
	case fn.Pkg().Path() == "errors" && fn.Name() == "Join":
		return "wraps it (errors.Join)"
	case slices.Contains(c.errorWriters, name):
		return "hands it to " + name
	case errorResult(c.pass.TypesInfo.TypeOf(call)) >= 0:
		return "hands it to " + name + ", whose error result may carry it"
	}
	return ""
}

// errorResult is the index of the last result of t, a call's type, that is an error; -1 for none.
func errorResult(t types.Type) int {
	results := []types.Type{t}
	if tuple, ok := t.(*types.Tuple); ok {
		results = results[:0]
		for each := range tuple.Variables() {
			results = append(results, each.Type())
		}
	}
	for index := len(results) - 1; index >= 0; index-- {
		if results[index] != nil && types.Identical(results[index], errorInterfaceType) {
			return index
		}
	}
	return -1
}

var errorInterfaceType = types.Universe.Lookup("error").Type()

// withParents visits each node of root with its parent.
func withParents(root ast.Node, visit func(visited, parent ast.Node)) {
	var stack []ast.Node
	ast.Inspect(root, func(visited ast.Node) bool {
		if visited == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		visit(visited, parent)
		stack = append(stack, visited)
		return true
	})
}
