package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The entries of the census table's carry part past their sites. An entry's reason holds only for
// the code it was read against, so each entry of Translations, Results, Joins, Contexts, Rewrites
// and CarryHelpers pins its function's code (Translation.Code, ResultCarry.Code, CarryEntry.Code),
// and a function whose code hashes otherwise fails each entry of it until the entry is read again.
// A translation whose reason leaves the error its site drops to a later call names that call's
// function (Translation.Later), and holds only where the call is made: in each function on a
// judge's walk, each call that carries of the entry's function is followed by a call of the later
// function in the statement list that holds it or one that holds that list, in a statement after
// the call's and outside any branch of that statement, so on every path to the function's return;
// with the same receiver and arguments, as the source writes them and naming the same variables,
// none of which, nor what they reach, the function changes between the two calls (laterChanged);
// with no return of no error and no jump past the later call between them; and with its result
// carried. The census reads that in package api's syntax alone, and what a call between does with
// what it is handed in the program's summary (program.ThroughOf); a call whose code the summary
// does not read changes what it is handed only where a type of value it can write is one the
// later call's memory holds (carry_reach.go), and then is judged by what Census.LaterOutside says
// its callee writes through and runs, by Census.LaterInterfaces, or, for a method of an interface,
// by the method of each type of the module a conversion gives the interface; with none of these it
// changes what it is handed (laterOpen). The same reading proves a drop beneath a dropped call the
// same call as one the dropping function carries (sameCarried).

// laterFaults keeps, for each call that carries of a function walked reaches, and that runs the
// function of a translation naming a later call, the fault of a caller that makes no call after it
// that answers for it (laterAnswers), at the entry's function, and marks the entry promised.
// walked is the walk's spread from its origins.
func (r *run) laterFaults(walked spread) {
	var keys []SiteKey
	for key, entry := range r.carry.translations {
		if entry.Later != "" && len(r.c.named[entry.Later]) > 0 {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return
	}
	slices.SortFunc(keys, compareSites)
	for _, n := range slices.SortedFunc(maps.Keys(walked.reached), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		for _, c := range n.calls {
			targets, carried := walked.runs[c]
			if !carried {
				continue
			}
			for _, key := range keys {
				at := slices.IndexFunc(targets, func(callee *node) bool { return callee.name == key.Function })
				if at < 0 {
					continue
				}
				r.carry.promised[key] = true
				later := r.carry.translations[key].Later
				if why := r.laterAnswers(n, c, later); why != "" {
					r.carry.faults = append(r.carry.faults, r.c.findingAt(targets[at], checkCarry, fmt.Sprintf("Census.Translations leaves the error its site "+
						"%q #%d drops to a later call of %s (Translation.Later), and no call of %s answers for the call of it that %s carries at %s, since %s: "+
						"call %s after that call, in the block that holds it or one that holds that block and outside any branch, with the same arguments, and "+
						"carry its result, or answer the error at the site", key.Form, key.Ordinal, later, later, n.name, r.callPlace(n, c), why, later)))
				}
			}
		}
	}
}

// laterAnswers is "" where n, which makes c on a judge's walk, makes after it a call of later that
// answers for the error c's callee drops (laterMeets); otherwise it says why none does.
func (r *run) laterAnswers(n *node, c *call, later string) string {
	if !n.api || c.expr == nil {
		return "it is of another package than api, in whose syntax alone the census reads a later call"
	}
	first := pathTo(n.body, c.expr)
	var whys []string
	for _, each := range n.calls {
		if each.expr == nil || each.expr.Pos() < c.expr.End() || r.c.calledName(each.expr) != later {
			continue
		}
		why := r.laterMeets(n, c, each, later, first)
		if why == "" {
			return ""
		}
		whys = append(whys, why)
	}
	if len(whys) == 0 {
		return "it makes no call of " + later + " after that call"
	}
	return strings.Join(whys, "; and ")
}

// laterMeets is "" where each, a call of later of n's after c, answers for the error c's callee
// drops: it is in a later statement of a statement list that holds c (first, the nodes from n's
// body down to c), outside any branch of that statement (laterBlock); it passes the same receiver
// and arguments, naming the same variables, none of which, nor what they reach, n changes between
// the two calls (laterChanged); no return of no error and no jump past it lies between them
// (laterSkip); and n carries its result. Otherwise it says why each does not.
func (r *run) laterMeets(n *node, c, each *call, later string, first []ast.Node) string {
	info := r.c.pass.TypesInfo
	place := later + " at " + r.callPlace(n, each)
	second := pathTo(n.body, each.expr)
	list, ok := laterBlock(second)
	if !ok || list+1 >= len(first) || first[list] != second[list] || second[list+1].Pos() < first[list+1].End() {
		return "its call of " + place + " is not in a later statement of a block that holds that call, outside any branch of that statement"
	}
	was, now := operands(info, c.expr), operands(info, each.expr)
	if !sameOperands(info, was, now) || c.expr.Ellipsis.IsValid() != each.expr.Ellipsis.IsValid() {
		return fmt.Sprintf("its call of %s passes (%s), not (%s) as that call does", place, exprsText(now), exprsText(was))
	}
	if changed := r.laterChanged(n, operandsVars(info, was), c.expr.End(), each.expr.Pos()); changed != "" {
		return fmt.Sprintf("%s, between that call and its call of %s", changed, place)
	}
	if skip := laterSkip(info, n.body, c.expr.End(), each.expr); skip != nil {
		return fmt.Sprintf("at %s, between that call and its call of %s, it can return no error or jump past that call", r.c.place(skip.Pos()), place)
	}
	if carries, why := r.carries(n, each); !carries {
		return "it does not carry the result of its call of " + place + ": " + why
	}
	return ""
}

// pathTo is the nodes from root down to target, root first; nil where root does not hold target.
func pathTo(root, target ast.Node) []ast.Node {
	var path, found []ast.Node
	ast.Inspect(root, func(visited ast.Node) bool {
		if visited == nil {
			path = path[:len(path)-1]
			return true
		}
		if found != nil || visited.Pos() > target.Pos() || visited.End() < target.End() {
			return false
		}
		path = append(path, visited)
		if visited == target {
			found = slices.Clone(path)
		}
		return true
	})
	return found
}

// laterBlock is the index in path, the nodes from a function's body down to a call, of the
// innermost statement list (a block, or a case's or a select case's statements) that holds the
// call; ok is false where the list's statement holds the call only in a branch of its own: an
// else, a case's list, a select case's communication, a loop's condition, post statement or
// range clause's assignment, the right operand of && or ||, a defer or a go statement, or a
// function literal.
func laterBlock(path []ast.Node) (list int, ok bool) {
	for index := len(path) - 2; index >= 0; index-- {
		child := path[index+1]
		switch parent := path[index].(type) {
		case *ast.BlockStmt:
			return index, true
		case *ast.CaseClause:
			return index, slices.ContainsFunc(parent.Body, func(stmt ast.Stmt) bool { return stmt == child })
		case *ast.CommClause:
			return index, slices.ContainsFunc(parent.Body, func(stmt ast.Stmt) bool { return stmt == child })
		case *ast.IfStmt:
			if child != parent.Init && child != parent.Cond {
				return index, false
			}
		case *ast.ForStmt:
			if child != parent.Init {
				return index, false
			}
		case *ast.RangeStmt:
			if child != parent.X {
				return index, false
			}
		case *ast.SwitchStmt:
			if child != parent.Init && child != parent.Tag {
				return index, false
			}
		case *ast.TypeSwitchStmt:
			if child != parent.Init && child != parent.Assign {
				return index, false
			}
		case *ast.BinaryExpr:
			if (parent.Op == token.LAND || parent.Op == token.LOR) && child == parent.Y {
				return index, false
			}
		case *ast.FuncLit, *ast.DeferStmt, *ast.GoStmt:
			return index, false
		}
	}
	return 0, false
}

// operands is a call's receiver, where it calls a method of a value, and its arguments.
func operands(info *types.Info, call *ast.CallExpr) []ast.Expr {
	var listed []ast.Expr
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			listed = append(listed, selector.X)
		}
	}
	return append(listed, call.Args...)
}

// sameOperands reports whether was and now are the same expressions as the source writes them,
// naming the same variables. An operand that holds a literal of a function or a composite type is
// never the same: types.ExprString leaves out its body or its elements.
func sameOperands(info *types.Info, was, now []ast.Expr) bool {
	return slices.EqualFunc(was, now, func(x, y ast.Expr) bool {
		return types.ExprString(x) == types.ExprString(y) && !holdsLiteral(x) && slices.Equal(operandVars(info, x), operandVars(info, y))
	})
}

// holdsLiteral reports whether expression holds a function literal or a composite literal.
func holdsLiteral(expression ast.Expr) bool {
	held := false
	ast.Inspect(expression, func(visited ast.Node) bool {
		switch visited.(type) {
		case *ast.FuncLit, *ast.CompositeLit:
			held = true
		}
		return !held
	})
	return held
}

// operandVars is each variable, other than a field, that expression names, in its order.
func operandVars(info *types.Info, expression ast.Expr) []*types.Var {
	var named []*types.Var
	ast.Inspect(expression, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok {
			if variable, ok := info.Uses[ident].(*types.Var); ok && !variable.IsField() {
				named = append(named, variable)
			}
		}
		return true
	})
	return named
}

// exprsText is expressions as the source writes them, joined by ", ".
func exprsText(expressions []ast.Expr) string {
	texts := make([]string, len(expressions))
	for index, expression := range expressions {
		texts[index] = types.ExprString(expression)
	}
	return strings.Join(texts, ", ")
}

// operandsVars is each variable, other than a field, that one of operands names, once each.
func operandsVars(info *types.Info, operands []ast.Expr) []*types.Var {
	var named []*types.Var
	for _, operand := range operands {
		for _, variable := range operandVars(info, operand) {
			if !slices.Contains(named, variable) {
				named = append(named, variable)
			}
		}
	}
	return named
}

// throughOf is n's body as program.ReadThrough reads what its variables reach, read once.
func (r *run) throughOf(n *node) *program.ThroughRead {
	if held, ok := r.carry.throughs[n]; ok {
		return held
	}
	held := program.ReadThrough(r.c.pass.TypesInfo, n.body)
	r.carry.throughs[n] = held
	return held
}

// unchangedKey is a parameter of a function and a call of its body, at which boundExpr reads
// whether the function changes nothing the parameter reaches before the call.
type unchangedKey struct {
	n        *node
	variable *types.Var
	c        *call
}

// laterChanged is "" where nothing n does between from and to can change what vars reach;
// otherwise it says each place that can. What the later call reads is each of vars' own storage
// and the memory it reaches (program.ThroughRead.Depths, each var at depth 0, and laterMemory, by
// type): a write of one of vars or of that memory (program.VarWrite.Changes); a store before to of
// a value that holds that memory where no variable of n holds it; or a call handed such a value
// whose callee can write it (laterHanded); each only where the memory lies no further below the
// value than its type lets a write reach (program.VarFlow.Reaching). A value of an interface
// Census.LaterInterfaces names is changed only by a write of its variable.
func (r *run) laterChanged(n *node, vars []*types.Var, from, to token.Pos) string {
	info := r.c.pass.TypesInfo
	read := r.throughOf(n)
	tracked := map[*types.Var]bool{}
	roots := map[*types.Var]int{}
	var reaching []*types.Var
	for _, variable := range vars {
		tracked[variable] = true
		if !r.laterUnchanging(variable.Type()) {
			roots[variable] = 0
			reaching = append(reaching, variable)
		}
	}
	memory := r.laterMemory(reaching)
	depths := read.Depths(roots, r.laterReturns)
	var whys []string
	for _, write := range read.Writes {
		if write.At < from || write.At >= to {
			continue
		}
		if tracked[write.Var] || write.Changes(depths) {
			whys = append(whys, fmt.Sprintf("it writes %s at %s", types.ExprString(write.Target), r.c.place(write.At)))
		}
	}
	for _, flow := range read.Flows {
		if flow.Kind != program.FlowStore && flow.Kind != program.FlowHand || flow.At >= to {
			continue
		}
		carried, below, reaching := flow.Reaching(depths, r.laterReturns)
		if !reaching {
			continue
		}
		name := carried.Var.Name()
		switch {
		case flow.Kind == program.FlowStore:
			whys = append(whys, fmt.Sprintf("it stores what %s reaches at %s, where the census cannot follow what writes it", name, r.c.place(flow.At)))
		case flow.At >= from && !r.laterUnchanging(info.TypeOf(flow.Arg)):
			if why := r.laterHanded(flow, below, memory); why != "" {
				whys = append(whys, fmt.Sprintf("it hands what %s reaches to the call at %s, %s", name, r.c.place(flow.At), why))
			}
		}
	}
	return strings.Join(whys, "; and ")
}

// laterUnchanging reports whether t is an interface Census.LaterInterfaces names, which it marks
// read.
func (r *run) laterUnchanging(t types.Type) bool {
	if t == nil || !types.IsInterface(t) {
		return false
	}
	return r.laterInterface(namedKey(t))
}

// laterInterface reports whether Census.LaterInterfaces names iface, which it marks read.
func (r *run) laterInterface(iface string) bool {
	if _, named := r.carry.laterInterfaces[iface]; !named {
		return false
	}
	r.carry.laterRead[iface] = true
	return true
}

// laterHanded is "" where the callee of flow, a call handed a value whose memory below depth below
// is what the later call reads, memory, changes none of it: a function of the module whose writes
// through it, as the program's summary reads them (program.ThroughOf), stop above that depth, and
// that hands it to no call that changes it (laterOpen); or a call whose code the summary does not
// read that changes none of it (laterOpen). Otherwise it says why it can.
func (r *run) laterHanded(flow program.VarFlow, below int, memory *laterReach) string {
	info := r.c.pass.TypesInfo
	if open, ok := program.OpeningOf(info, r.carry.describe, flow.Call, flow.Param, flow.Arg); ok {
		if open.Calls {
			return "to " + open.Callee + ", which can run with it a func value it is handed besides, whose code the census does not read"
		}
		if why := r.laterOpen(open.Read().At(below, flow.Bound), memory); why != "" {
			return "to " + why
		}
		return ""
	}
	fn, _ := program.ThroughCallee(info, flow.Call)
	if fn == nil || fn.Pkg() == nil {
		return "a call of a func value, of a type parameter's method or of a method of an interface no name names, whose callees the census cannot read"
	}
	record, pkg := r.c.prog.ThroughOf(fn, flow.Param)
	var whys []string
	if record.Writes && record.Depth >= below {
		whys = append(whys, "whose callee "+funcName(fn)+" writes through it"+recordPlace(pkg, record))
	}
	if pkg != nil {
		for _, open := range pkg.OpenReads(record.Opens) {
			reached, reaches := open.Below(below)
			if !reaches {
				continue
			}
			if why := r.laterOpen(reached, memory); why != "" {
				whys = append(whys, "whose callee "+funcName(fn)+" hands it on to "+why)
			}
		}
	}
	return strings.Join(whys, ", and ")
}

// recordPlace is " (at <path>:<line>)", the place of the write record answers in pkg, where it
// names one.
func recordPlace(pkg *program.Package, record program.ThroughParam) string {
	if pkg == nil || record.At.File < 0 {
		return ""
	}
	site := pkg.Site(record.At)
	return fmt.Sprintf(" (at %s:%d)", site.Path, site.Line)
}

// laterOpenKey is an open judged for the memory a later call reads (laterOpen).
type laterOpenKey struct {
	open   program.OpenKey
	memory *laterReach
}

// laterOpen is "" where open, a call whose code the summary does not read handed what the later
// call reads, memory, open.Depth below the value it is handed, changes none of it (judgeOpen);
// otherwise it says why it can, starting with the callee's name. A call a judgment of open leads
// back to reads as changing nothing there, since the census judges it where it is met first.
func (r *run) laterOpen(open program.OpenRead, memory *laterReach) string {
	key := laterOpenKey{open.Key(), memory}
	if why, held := r.carry.opens[key]; held {
		return why
	}
	r.carry.opens[key] = ""
	why := r.judgeOpen(open, memory)
	r.carry.opens[key] = why
	return why
}

// judgeOpen is laterOpen's judgment: open changes none of memory where Census.LaterInterfaces
// names its interface, or where no type of value the handed value reaches is one memory holds
// (laterShares); otherwise where Census.LaterOutside names its callee, it writes through no
// parameter it is handed it at and runs no method that changes it (laterRuns); and a method of
// an interface it names neither changes it where no method of that name of the interface's
// implementers does and no value of a type outside the module can be memory's (laterDynamic).
func (r *run) judgeOpen(open program.OpenRead, memory *laterReach) string {
	if open.Interface != "" && r.laterInterface(open.Interface) {
		return ""
	}
	own := r.reachOf(open.Own)
	met, meets := r.laterShares(own, memory)
	if !meets {
		return ""
	}
	entry, named := r.carry.laterOutside[open.Callee]
	switch {
	case named:
		r.carry.laterRead[open.Callee] = true
	case open.Interface != "":
		return r.laterDynamic(open, own, memory)
	default:
		return open.Callee + ", whose code the census does not read and which neither Census.LaterInterfaces nor Census.LaterOutside names, " +
			"handed memory of a type the later call reads (" + met + ")"
	}
	var whys []string
	if slices.Contains(entry.Writes, open.Param) {
		whys = append(whys, "which writes through its "+paramText(open.Param)+" (Census.LaterOutside) memory of a type the later call reads ("+met+")")
	}
	whys = append(whys, r.laterRuns(open, entry, own, memory)...)
	if len(whys) == 0 {
		return ""
	}
	return open.Callee + ", " + strings.Join(whys, ", and ")
}

// laterDynamic is why open, a call of a method of an interface neither Census.LaterInterfaces nor
// Census.LaterOutside names, handed own, can change memory: a method of that name of an
// implementer of the interface that can (laterMethod), or a value of a type outside the module,
// whose code the census does not read, that can be memory's (outsideMeets); "" for neither.
func (r *run) laterDynamic(open program.OpenRead, own, memory *laterReach) string {
	_, _, closed := program.MarkerOf(open.Marker)
	method := open.Callee[strings.LastIndex(open.Callee, ".")+1:]
	var whys []string
	for _, key := range r.laterImplementers(open.Marker) {
		record, _ := r.typeRecord(key)
		for _, each := range record.Methods {
			if each[strings.LastIndex(each, ".")+1:] != method {
				continue
			}
			written := own
			if open.Param < 0 {
				written = r.typeReach(key)
			}
			if why := r.laterMethod(each, open.Param < 0, open.Depth, written, memory); why != "" && !slices.Contains(whys, why) {
				whys = append(whys, why)
			}
		}
	}
	if !closed && r.outsideMeets(open.Marker, memory.closed, memory.markers) {
		whys = append(whys, "whose value can be of a type outside the module that the later call's memory holds, whose code the census does not "+
			"read and which Census.LaterInterfaces does not name")
	}
	if len(whys) == 0 {
		return ""
	}
	return "a method of " + open.Interface + ", " + strings.Join(whys, ", and ")
}

// paramText names a parameter by its index in its function's signature, -1 for the receiver.
func paramText(param int) string {
	if param < 0 {
		return "receiver"
	}
	return fmt.Sprintf("parameter %d", param)
}

// laterRuns is why each method that open's callee runs (LaterCallee.Runs) can change memory: a
// method of the module of a type own holds, the value handed, whose receiver it can be, and of a
// type the call's other operands hold, which it can be handed as an argument, as the method's own
// record reads it (laterMethod); and a method of a value of a type outside the module, whose code
// the census does not read, that an interface own reaches can hold where that value can be
// memory's (outsideMeets).
func (r *run) laterRuns(open program.OpenRead, entry LaterCallee, own, memory *laterReach) []string {
	if len(entry.Runs) == 0 {
		return nil
	}
	var whys []string
	add := func(why string) {
		if why != "" && !slices.Contains(whys, why) {
			whys = append(whys, why)
		}
	}
	run := func(held map[string]bool, receiver bool, written func(string) *laterReach) {
		for _, key := range slices.Sorted(maps.Keys(held)) {
			record, _ := r.typeRecord(key)
			for _, method := range record.Methods {
				if slices.Contains(entry.Runs, method[strings.LastIndex(method, ".")+1:]) {
					add(r.laterMethod(method, receiver, open.Depth, written(key), memory))
				}
			}
		}
	}
	run(own.types, true, r.typeReach)
	run(r.reachOf(open.Others).types, false, func(string) *laterReach { return own })
	for _, set := range []map[string]bool{own.markers, own.returns} {
		for _, marker := range slices.Sorted(maps.Keys(set)) {
			if r.outsideMeets(marker, memory.closed, memory.markers) {
				add("which can run " + strings.Join(entry.Runs, ", ") + " of a value of " + marker + " of a type outside the module that the " +
					"later call's memory holds, whose code the census does not read")
			}
		}
	}
	return whys
}

// laterMethod is "" where the method of the module name names changes nothing of memory that a
// value it is handed as its receiver (receiver), or as an argument, reaches depth below it, as its
// own record reads it; otherwise why it can. A write counts only where a type of value written,
// what that value reaches, writes is one memory holds (laterShares), or where written holds a func
// value, whose code can write anything.
func (r *run) laterMethod(name string, receiver bool, depth int, written, memory *laterReach) string {
	records, pkg := r.c.prog.ThroughNamed(name)
	var whys []string
	for _, record := range records {
		if (record.Param < 0) != receiver {
			continue
		}
		if record.Writes && record.Depth >= depth {
			if met, meets := r.laterShares(written, memory); meets {
				whys = append(whys, "which writes through its "+paramText(record.Param)+recordPlace(pkg, record)+" memory of a type the later call reads ("+met+")")
			} else if written.funcs {
				whys = append(whys, "which writes through its "+paramText(record.Param)+recordPlace(pkg, record)+", which holds a func value")
			}
		}
		for _, open := range pkg.OpenReads(record.Opens) {
			reached, reaches := open.Below(depth)
			if !reaches {
				continue
			}
			if why := r.laterOpen(reached, memory); why != "" {
				whys = append(whys, "which hands its "+paramText(record.Param)+" on to "+why)
			}
		}
	}
	if len(whys) == 0 {
		return ""
	}
	return "which runs " + name + ", " + strings.Join(whys, ", and ")
}

// laterReturns reports whether the callee of arg's call can answer what the parameter it is
// handed there reaches: as the program's summary reads a function of the module, as its result's
// type can hold the operand's for a function or a method outside it (program.OutsideHolds), and
// for any other call, whose callee the census cannot tell, always.
func (r *run) laterReturns(arg program.CallArg) bool {
	info := r.c.pass.TypesInfo
	fn, _ := program.ThroughCallee(info, arg.Call)
	switch {
	case fn == nil:
		return true
	case fn.Pkg() != nil && report.InModule(fn.Pkg().Path()):
		record, pkg := r.c.prog.ThroughOf(fn, arg.Param)
		return pkg == nil || record.Returns
	}
	return program.OutsideHolds(info, arg)
}

// bindings is, for each function beneath reaches, the expression of top's function each of its
// parameters holds: where each call beneath reaches the function through hands that parameter
// that expression (boundArgs). each is the call beneath starts at, the seeds' caller: top itself,
// whose arguments are those expressions, or a drop beneath top, whose arguments bound reads.
func (r *run) bindings(top, each uncarriedCall, bound map[*node][]ast.Expr, seeds []*node, beneath spread) map[*node][]ast.Expr {
	held := map[*node][]ast.Expr{}
	var queue []*node
	merge := func(n *node, args []ast.Expr) {
		if len(args) != len(n.params) {
			args = make([]ast.Expr, len(n.params))
		}
		old, set := held[n]
		if !set {
			held[n] = slices.Clone(args)
			queue = append(queue, n)
			return
		}
		changed := false
		for index := range old {
			if old[index] != nil && old[index] != args[index] {
				old[index], changed = nil, true
			}
		}
		if changed {
			queue = append(queue, n)
		}
	}
	first := r.boundArgs(top, each.n, each.c, bound)
	for _, seed := range seeds {
		merge(seed, first)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, c := range n.calls {
			targets, carried := beneath.runs[c]
			if !carried {
				continue
			}
			args := r.boundArgs(top, n, c, held)
			for _, target := range targets {
				if beneath.reached[target] {
					merge(target, args)
				}
			}
		}
	}
	return held
}

// boundArgs is the expression of top's function each argument of c, a call of n's, holds: top's
// own arguments as the source writes them, and for any other call boundExpr's; none where n is
// of another package than api.
func (r *run) boundArgs(top uncarriedCall, n *node, c *call, bound map[*node][]ast.Expr) []ast.Expr {
	if !n.api || c.expr == nil {
		return nil
	}
	args := make([]ast.Expr, len(c.expr.Args))
	for index, argument := range c.expr.Args {
		if c == top.c {
			args[index] = argument
			continue
		}
		args[index] = r.boundExpr(n, c, argument, bound)
	}
	return args
}

// boundExpr is the expression of top's function that expression, an operand of c, a call of n's,
// holds: the one bound holds of the parameter of n it names, where n changes nothing that
// parameter reaches before c (laterChanged); nil for any other.
func (r *run) boundExpr(n *node, c *call, expression ast.Expr, bound map[*node][]ast.Expr) ast.Expr {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, _ := r.c.pass.TypesInfo.Uses[ident].(*types.Var)
	index := slices.Index(n.params, variable)
	if variable == nil || index < 0 || index >= len(bound[n]) || bound[n][index] == nil {
		return nil
	}
	key := unchangedKey{n: n, variable: variable, c: c}
	unchanged, read := r.carry.unchanged[key]
	if !read {
		unchanged = r.laterChanged(n, []*types.Var{variable}, n.body.Pos(), c.expr.Pos()) == ""
		r.carry.unchanged[key] = unchanged
	}
	if !unchanged {
		return nil
	}
	return bound[n][index]
}

// sameCarried reports whether nested, a drop beneath top, is the same call as one top's function
// carries, as Later's rule reads two calls the same: nested is a call of package api's syntax of
// the same function, whose receiver and arguments hold (boundExpr) expressions of top's function
// that a call there that carries passes, as the source writes them and naming the same variables,
// none of which, nor what they reach, top's function changes between top and that call.
func (r *run) sameCarried(top, nested uncarriedCall, bound map[*node][]ast.Expr) bool {
	m := top.n
	if !m.api || top.c.expr == nil || !nested.n.api || nested.c.expr == nil || nested.c.called == nil {
		return false
	}
	info := r.c.pass.TypesInfo
	var held []ast.Expr
	for _, operand := range operands(info, nested.c.expr) {
		expression := r.boundExpr(nested.n, nested.c, operand, bound)
		if expression == nil {
			return false
		}
		held = append(held, expression)
	}
	for _, c := range m.calls {
		if c == top.c || c.expr == nil || c.called != nested.c.called || c.expr.Ellipsis.IsValid() != nested.c.expr.Ellipsis.IsValid() {
			continue
		}
		if !sameOperands(info, held, operands(info, c.expr)) {
			continue
		}
		if carries, _ := r.carries(m, c); !carries {
			continue
		}
		from, to := top.c.expr.End(), c.expr.Pos()
		if c.expr.Pos() < top.c.expr.Pos() {
			from, to = c.expr.End(), top.c.expr.Pos()
		}
		if r.laterChanged(m, operandsVars(info, held), from, to) == "" {
			return true
		}
	}
	return false
}

// laterSkip is the first statement of body between from and later, outside a function literal,
// that can leave the function or go on past later: a return whose last result is nil, or that
// names none, a goto, and a break or a continue whose statement holds later (jumpsPast); nil for
// none.
func laterSkip(info *types.Info, body *ast.BlockStmt, from token.Pos, later *ast.CallExpr) ast.Stmt {
	var found ast.Stmt
	var held []ast.Node
	ast.Inspect(body, func(visited ast.Node) bool {
		if visited == nil {
			held = held[:len(held)-1]
			return true
		}
		if found != nil || visited.End() <= from || visited.Pos() >= later.Pos() {
			return false
		}
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if x.Pos() >= from && (len(x.Results) == 0 || info.Types[x.Results[len(x.Results)-1]].IsNil()) {
				found = x
			}
			return false
		case *ast.BranchStmt:
			if x.Pos() >= from && jumpsPast(x, held, later) {
				found = x
			}
			return false
		}
		held = append(held, visited)
		return true
	})
	return found
}

// jumpsPast reports whether branch, a branch statement within held (its enclosing nodes,
// outermost first), can go on past later: a goto, and a break or a continue whose statement holds
// later.
func jumpsPast(branch *ast.BranchStmt, held []ast.Node, later *ast.CallExpr) bool {
	if branch.Tok == token.GOTO {
		return true
	}
	if branch.Tok != token.BREAK && branch.Tok != token.CONTINUE {
		return false
	}
	var target ast.Node
	for index := len(held) - 1; index >= 0 && target == nil; index-- {
		switch x := held[index].(type) {
		case *ast.LabeledStmt:
			if branch.Label != nil && x.Label.Name == branch.Label.Name {
				target = x.Stmt
			}
		case *ast.ForStmt, *ast.RangeStmt:
			if branch.Label == nil {
				target = x
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if branch.Label == nil && branch.Tok == token.BREAK {
				target = x
			}
		}
	}
	return target == nil || target.Pos() <= later.Pos() && later.End() <= target.End()
}

// laterEntryFaults is the fault of each translation whose later call (Translation.Later) names no
// function of the program, or that no call that carries on a judge's walk runs the function of
// (promised), at the entry's function.
func (r *run) laterEntryFaults() []finding {
	var faults []finding
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		later := r.carry.translations[key].Later
		var message string
		switch {
		case later == "":
			continue
		case len(r.c.named[later]) == 0:
			message = fmt.Sprintf("Census.Translations names %s as the later call that answers the error its site %q #%d drops (Translation.Later), and the "+
				"program holds no such function: point the entry at the function the callers call next, or take its Later out", later, key.Form, key.Ordinal)
		case !r.carry.promised[key]:
			message = fmt.Sprintf("Census.Translations leaves the error its site %q #%d drops to a later call of %s (Translation.Later), and no call that "+
				"carries on a judge's walk runs the function: take its Later out", key.Form, key.Ordinal, later)
		default:
			continue
		}
		if named := r.c.named[key.Function]; len(named) > 0 {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, message))
			continue
		}
		faults = append(faults, r.c.staleAt(key.Function, checkCarry, message))
	}
	return faults
}

// pinFaults is the fault of each entry of Translations, Results, Joins, Contexts, Rewrites and
// CarryHelpers whose code pin is not the hash of its function's code now (entryCode), at the
// function; an entry whose function the program does not hold is its other fault alone
// (carryFaults).
func (r *run) pinFaults() []finding {
	code := newBuiltCode(r.c.prog)
	var faults []finding
	fault := func(table, entry, function string, named []*node, pin string) {
		if len(named) == 0 {
			return
		}
		var now []string
		for _, n := range named {
			if hash := r.entryCode(code, n); hash != "" && !slices.Contains(now, hash) {
				now = append(now, hash)
			}
		}
		if pin != "" && slices.Contains(now, pin) {
			return
		}
		pinned := "pins no code of " + function
		if pin != "" {
			pinned = "pins the code of " + function + " as " + pin
		}
		faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("the entry of Census.%s %s %s, and that code now hashes to %s: "+
			"read the entry's reason again against that code, and pin its hash there (capabilitycensus.Stops) where the reason holds for it, or take the "+
			"entry out", table, entry, pinned, orNone(now))))
	}
	site := func(table string, key SiteKey, pin string) {
		fault(table, fmt.Sprintf("at its site %q #%d", key.Form, key.Ordinal), key.Function, r.c.named[key.Function], pin)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		site("Translations", key, r.carry.translations[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.results), compareSites) {
		site("Results", key, r.carry.results[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.joins), compareSites) {
		site("Joins", key, r.carry.joins[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.rewrites), compareSites) {
		site("Rewrites", key, r.carry.rewrites[key].Code)
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.contexts)) {
		fault("Contexts", "of it", name, r.c.named[name], r.carry.contexts[name].Code)
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.helpers)) {
		if helper := r.helperNode(name); helper != nil {
			fault("CarryHelpers", "of "+name, name, []*node{helper}, r.carry.helpers[name].Code)
		}
	}
	return faults
}

// entryCode is the hash of n's code that an entry of the census table's carry part pins: a
// declared function's declaration printed with no comments, as declarationHash prints one, which
// the program keeps (program.Package.Texts and Hashes); a literal's own code (literalCode).
func (r *run) entryCode(code *builtCode, n *node) string {
	if hash := r.c.literalCode(n); hash != "" {
		return hash
	}
	if fn := code.funcs[textName(n)]; fn != nil {
		return fn.Code
	}
	return code.hashes[textName(n)]
}

// laterTableFaults is the fault of each entry of Census.LaterInterfaces and Census.LaterOutside
// that no check of a later call read.
func (r *run) laterTableFaults() []finding {
	var faults []finding
	for _, table := range []struct {
		name  string
		names []string
	}{{"LaterInterfaces", slices.Sorted(maps.Keys(r.carry.laterInterfaces))}, {"LaterOutside", slices.Sorted(maps.Keys(r.carry.laterOutside))}} {
		for _, name := range table.names {
			if !r.carry.laterRead[name] {
				faults = append(faults, finding{check: checkCarry, subject: name, message: "Census." + table.name + " names it, and no call a judge makes between a " +
					"translation's call and its later call is handed what an operand reaches through it: take the entry out"})
			}
		}
	}
	return faults
}
