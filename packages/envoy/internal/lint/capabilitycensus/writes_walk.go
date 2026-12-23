package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// How the walk of the capability route's writes runs a function: the calls its syntax makes and
// the arguments they hand each parameter, a row's read held until every caller of its function is
// met (settleRowReads), and a call through a func value or of a method of an interface of the
// module, read as the census's walks read it.

// visit runs n and walks what it runs, once the types n converts are admitted.
func (w *writesWalk) visit(n *node) {
	if n == nil || w.reached[n] {
		return
	}
	w.reached[n] = true
	if w.judging {
		w.judged[n] = true
	}
	w.gate.convert(w.c.convertedBy(n), w.release)
	switch {
	case n.api:
		w.readSyntax(n)
	case n.fn != nil:
		w.readSummary(n)
	}
}

// release enters held, a call the gate held, as the walk that met it.
func (w *writesWalk) release(held heldCall) {
	judging := w.judging
	w.judging = held.judging
	w.edge(held.callee, held.site)
	w.judging = judging
}

// edge records site, a reached call of callee, and walks callee: but a function Census.OutboundReads
// or Census.AtCut names, which the walk passes, one Census.ResolutionCalls names, which it passes
// only on the walk from the handler, however the call reaches it, and a method Census.ValueMethods
// names, which it passes where it reaches it through a value (writeSite.byValue), and beneath
// another entry (valueWalk) wherever it is called, with an item of the call, since the entry's own
// pins hold what lies beneath it. Each call outside the module callee hands a parameter of its own
// runs what site passes there (forward).
func (w *writesWalk) edge(callee *node, site writeSite) {
	if callee == nil {
		return
	}
	if _, entry := w.table.ValueMethods[callee.name]; entry && (site.byValue || w.mode == valueWalk) {
		if w.mode == valueWalk {
			w.items[site.caller.name+" runs "+callee.name]++
		} else {
			w.valueMet[callee.name] = true
		}
		return
	}
	if _, resolution := w.table.ResolutionCalls[callee.name]; resolution {
		if w.judging || w.judged[site.caller] {
			w.report(site.caller, site.at, "it calls "+callee.name+", which Census.ResolutionCalls admits only on the walk from the capability route's handler, the caller "+
				"resolution's own", "a judge reaches it here, so move the call out of the judge's path")
		}
		return
	}
	if _, read := w.table.OutboundReads[callee.name]; read {
		return
	}
	if _, cut := w.table.AtCut[callee.name]; cut {
		return
	}
	w.sites[callee] = append(w.sites[callee], site)
	for _, use := range slices.Clone(w.forwards[callee]) {
		w.runForward(use, site)
	}
	if !site.passed {
		w.arrive(callee, site)
	}
	w.visit(callee)
}

// arrive keeps site, a reached call that runs callee with its arguments, as an edge the walk came
// into callee through, where a call through a parameter of callee runs what site passes there
// (walk.argumentAt), and enters that at each such call the walk met before.
func (w *writesWalk) arrive(callee *node, site writeSite) {
	c := writeCall(site)
	if c == nil {
		return
	}
	e := edge{caller: site.caller, call: c, callee: callee}
	args := w.reach.arguments()
	if slices.Contains(args.incoming[callee], e) {
		return
	}
	args.incoming[callee] = append(args.incoming[callee], e)
	for _, use := range slices.Clone(w.uses[callee]) {
		for _, fn := range w.reach.argumentAt(use.n, use.c, e, use.index, map[argued]bool{}) {
			w.edge(fn, shifted(fn, use.site, use.arity))
		}
	}
}

// report is a finding of the walk at where in n, whose message is fault, what the walk meets there,
// and then advice, what to change, after ": ", where it gives any; the tables walk reads the fault
// alone (tablesOf). Only a walk that reports (walkMode.reports) makes one.
func (w *writesWalk) report(n *node, where place, fault, advice string) {
	if !w.mode.reports() {
		return
	}
	message := fault
	if advice != "" {
		message += ": " + advice
	}
	w.findings = append(w.findings, writeFinding{finding: finding{at: where.at, site: where.site, check: checkWrites, subject: n.function(), message: message}, fault: fault})
}

// placeOf is where pos of n's summary is.
func placeOf(n *node, pos program.Pos) place {
	return place{site: n.fn.Package.Site(pos)}
}

// readSyntax reads an api function from its syntax: each call its own body makes, a go and a
// deferred one among them, a range statement's call of the func value it ranges over (rangeCall),
// and each literal it declares; of the windowed function's body, only those between the window's
// ends.
func (w *writesWalk) readSyntax(n *node) {
	sites := map[report.Site][]*program.CallSite{}
	if n.fn != nil {
		for _, site := range n.fn.Calls {
			sites[site.Site()] = append(sites[site.Site()], site)
		}
	}
	within := func(x ast.Node) bool {
		return n != w.windowed || x.Pos() >= w.from && x.End() <= w.to
	}
	forms := map[string]int{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			if within(x) {
				w.edge(w.c.byLit[x], writeSite{caller: n, at: place{at: x.Pos()}, passed: true})
			}
			return false
		case *ast.CallExpr:
			if within(x) {
				w.readCall(n, x, w.siteAt(x, sites), forms)
			}
		case *ast.RangeStmt:
			if made := w.c.rangeCall(x); made != nil && within(made) {
				w.readCall(n, made, w.siteAt(made, sites), forms)
			}
		}
		return true
	})
}

// siteAt is the call the summary keeps at x's place, nil where it keeps none.
func (w *writesWalk) siteAt(x *ast.CallExpr, sites map[report.Site][]*program.CallSite) *program.CallSite {
	at, arity, ok := w.c.callPlace(x)
	if !ok {
		return nil
	}
	name := ""
	if fn := w.c.calledFunc(x); fn != nil {
		name = w.c.siteName(fn)
	}
	for _, held := range sites[at] {
		if held.Name == name && held.Call.Arity == arity {
			return held
		}
	}
	return nil
}

// readCall reads one call of an api function's body.
func (w *writesWalk) readCall(n *node, x *ast.CallExpr, site *program.CallSite, forms map[string]int) {
	info := w.c.pass.TypesInfo
	if value, ok := info.Types[x.Fun]; ok && (value.IsType() || value.IsBuiltin()) {
		return
	}
	at := place{at: x.Pos()}
	fn := w.c.calledFunc(x)
	// ruleAtCallOf stores its rule in the answer for the write to call; the check never runs it.
	// A function handed to any other call runs where the callee calls it, so one the census holds
	// none of is judged here, as the summary of another package keeps it at the call
	// (program.Function.Outside).
	if fn == nil || funcName(fn) != ruleAtCallOfName {
		passed := writeSite{caller: n, at: at, expr: x, site: site, passed: true}
		for _, argument := range x.Args {
			value := w.c.functionValue(argument)
			if value == nil || value.lit != nil {
				continue
			}
			if handed := w.c.valueFunc(argument); !value.api && value.fn == nil {
				w.unkeptValue(n, place{at: argument.Pos()}, refName(handed))
				continue
			}
			w.edge(value, passed)
		}
		if site != nil {
			for _, handed := range site.Handed {
				w.edge(w.c.nodes[handed], passed)
			}
		}
	}
	if field, form, ok := w.depsCall(x); ok && w.mode == routeWalk {
		forms["deps "+form]++
		w.depsRule(n, x, field, SiteKey{Function: n.name, Form: form, Ordinal: forms["deps "+form]})
		return
	}
	if fn == nil {
		w.valueCall(n, x, site, at)
		return
	}
	if kind, sql, ok := statementCall(fn, x); ok {
		forms[fn.Name()]++
		w.syntaxStatement(n, x, fn, kind, sql, SiteKey{Function: n.name, Form: fn.Name(), Ordinal: forms[fn.Name()]})
		return
	}
	recv := fn.Signature().Recv()
	call := writeSite{caller: n, at: at, expr: x, site: site}
	switch {
	case !report.InModule(fn.Pkg().Path()):
		outside := w.handing(n, outsideOf(fn), x, fn.Origin().Signature())
		if len(x.Args) > 0 {
			if value := info.Types[x.Args[0]].Value; value != nil {
				outside.arg = value.ExactString()
			}
		}
		if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && outside.iface {
			if selection, ok := info.Selections[selector]; ok {
				if named, ok := types.Unalias(selection.Recv()).(*types.Named); ok && named.Obj().Pkg() != nil && types.IsInterface(named) &&
					named.Obj().Pkg().Path()+"."+named.Obj().Name() != outside.path+"."+outside.recv {
					outside.within = named.Obj().Pkg().Path() + "." + named.Obj().Name()
				}
			}
		}
		w.outside(n, at, outside, "")
		if site != nil {
			w.implementations(site, call)
		}
	case recv != nil && types.IsInterface(recv.Type()):
		w.moduleInterface(n, at, site, call, funcName(fn))
	case w.nonSQLWrite(n, at, funcName(fn), fn.Pkg().Path(), methodType(fn), fn.Name()):
	case w.outboundRead(funcName(fn)):
	default:
		callee := w.c.nodeOf(fn)
		if !callee.api && callee.fn == nil {
			name := funcName(fn)
			w.unkeptCalls(n, at, program.Ref{Path: fn.Pkg().Path(), Name: name[strings.Index(name, ".")+1:]}, name)
		}
		w.edge(callee, call)
	}
}

// methodType is the name of the named type fn is a method of, "" for a function.
func methodType(fn *types.Func) string {
	if recv := fn.Signature().Recv(); recv != nil {
		if named := namedOf(recv.Type()); named != nil {
			return named.Obj().Name()
		}
	}
	return ""
}

// arg is what site hands the parameter index of the function it runs, and false where the call
// places no argument there.
func (w *writesWalk) arg(site writeSite, index int) (writeArg, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.argOf(site.caller, site.expr.Args[at]), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		arg := writeArg{param: -1}
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				arg.param = held.Param
				return arg, true
			}
		}
		for _, each := range site.site.Call.Args {
			if each.Index == at {
				arg.text, arg.known, arg.texts, arg.param = each.Text, each.Known, w.constants(each.Texts, each.TextVars), each.Param
			}
		}
		return arg, true
	}
	return writeArg{}, false
}

// argOf is what argument, an argument of a call n makes, hands its parameter.
func (w *writesWalk) argOf(n *node, argument ast.Expr) writeArg {
	arg := writeArg{param: -1}
	if ident, ok := ast.Unparen(argument).(*ast.Ident); ok && w.tx != nil && w.c.pass.TypesInfo.Uses[ident] == w.tx {
		arg.tx = true
		return arg
	}
	if arg.param = w.paramOf(n, argument); arg.param >= 0 {
		return arg
	}
	text, known := w.sql.Text(argument)
	arg.text, arg.known = sqltext.Collapse(text), known
	if !known && isStringType(w.c.pass.TypesInfo.TypeOf(argument)) {
		if texts, vars, ok := w.c.sinkOf(n).ConstantTexts(w.sql, argument); ok {
			for _, each := range texts {
				arg.texts = append(arg.texts, sqltext.Collapse(each))
			}
			arg.texts = w.constants(arg.texts, vars)
		}
	}
	return arg
}

// paramOf is the index of the parameter of n that argument names, where n's body never assigns
// it, -1 for any other argument.
func (w *writesWalk) paramOf(n *node, argument ast.Expr) int {
	ident, ok := ast.Unparen(argument).(*ast.Ident)
	if !ok {
		return -1
	}
	if variable, ok := w.c.pass.TypesInfo.Uses[ident].(*types.Var); ok {
		if index := slices.Index(n.params, variable); index >= 0 && !assigned(w.c.pass.TypesInfo, n.body, variable) {
			return index
		}
	}
	return -1
}

// constants is texts, each constant a statement's SQL may hold (program.SQL.Texts), where each
// package-level variable of vars, which some of them come from, still holds its declared value,
// built of constants alone; nil where one does not: a function of the module assigns it or takes
// its address, init included, or a declaration takes its address (program.Package.AssignedVars),
// or its value takes what is no constant.
func (w *writesWalk) constants(texts, vars []string) []string {
	if len(vars) == 0 {
		return texts
	}
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	if w.assignedVars == nil {
		w.assignedVars = map[string]bool{}
		for _, pkg := range w.c.prog.Packages {
			for _, name := range pkg.AssignedVars {
				w.assignedVars[name] = true
			}
		}
	}
	for _, name := range vars {
		declared := w.c.code.decls[name]
		if declared == nil || w.assignedVars[name] || !constantText(w.c.code, declared.Value, map[string]bool{}) {
			return nil
		}
	}
	return texts
}

// constantText reports whether text, a declaration's value, is built of constants alone: literals,
// constants and package-level declarations whose own values are.
func constantText(code *builtCode, text program.Text, seen map[string]bool) bool {
	switch text.Kind {
	case program.TextConst:
		return true
	case program.TextAll, program.TextJoin:
		for _, each := range text.Of {
			if !constantText(code, each, seen) {
				return false
			}
		}
		return true
	case program.TextDecl:
		if seen[text.Name] {
			return true
		}
		seen[text.Name] = true
		declared := code.decls[text.Name]
		return declared != nil && constantText(code, declared.Value, seen)
	}
	return false
}

// assigned reports whether body assigns variable, or takes its address, anywhere.
func assigned(info *types.Info, body *ast.BlockStmt, variable *types.Var) bool {
	is := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	found := false
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(x.Lhs, is)
		case *ast.IncDecStmt:
			found = found || is(x.X)
		case *ast.UnaryExpr:
			found = found || x.Op == token.AND && is(x.X)
		case *ast.RangeStmt:
			found = found || x.Tok == token.ASSIGN && (x.Key != nil && is(x.Key) || x.Value != nil && is(x.Value))
		}
		return !found
	})
	return found
}

// implementations walks each function site runs: what it names, what its variable or field holds,
// but a Scan of a row no function hands on as a pgx.Row (rowCallee), and, for a call of an
// interface method, the method of a type the gate has not admitted; the method a call of an
// interface method runs it reaches through a value (writeSite.byValue).
func (w *writesWalk) implementations(site *program.CallSite, call writeSite) {
	if rowReadCall(site) {
		if method, recv, ok := w.c.rowOrigin(call.caller, call.expr, call.site, w.tx); ok {
			w.rowReads = append(w.rowReads, &rowRead{site: site, call: call, method: method, recv: recv, judging: w.judging, entered: map[*node]bool{}})
			return
		}
	}
	gated := len(site.Implementers) > 0
	for callee := range site.Runs() {
		node := w.c.nodes[callee]
		if node == nil || !w.c.rowCallee(site, node) {
			continue
		}
		held := heldCall{callee: node, site: shifted(node, call, site.Call.Arity), judging: w.judging}
		if gated {
			if types, ok := w.c.implementing(site, callee); ok {
				held.site.byValue = true
				if !w.gate.admits(types) {
					w.gate.hold(types, held)
					continue
				}
			}
		}
		w.edge(held.callee, held.site)
	}
}

// settleRowReads enters, for each rowRead, the callees its statement lets it run: each one where
// some reading of the statement's receiver is no transaction of the check's, or the census cannot
// tell; where every reading is the check's transaction, those of a type a statement of that
// method on the transaction can answer (txAnswered). Entering meets more callers and more row
// reads, so it goes on until a pass enters nothing.
func (w *writesWalk) settleRowReads() {
	for changed := true; changed; {
		changed = false
		for _, read := range w.rowReads {
			var allowed map[string]bool
			if w.onTxAlone(read.recv.fn, read.recv.param, map[sentOn]bool{}) {
				allowed = w.gate.run.txAnswered(read.method)
			}
			for callee := range read.site.Runs() {
				node := w.c.nodes[callee]
				if node == nil || read.entered[node] || !w.c.rowCallee(read.site, node) {
					continue
				}
				types, typed := w.c.implementing(read.site, callee)
				if allowed != nil && typed && !slices.ContainsFunc(types, func(key string) bool { return allowed[key] }) {
					continue
				}
				read.entered[node], changed = true, true
				held := heldCall{callee: node, site: shifted(node, read.call, read.site.Call.Arity), judging: read.judging}
				held.site.byValue = typed
				if typed && !w.gate.admits(types) {
					w.gate.hold(types, held)
					continue
				}
				w.release(held)
			}
		}
	}
}

// onTxAlone reports whether every reading of recv, what a statement of fn is sent on, is the
// check's transaction: onTx, or a parameter each reached call of fn hands the transaction, or a
// parameter that is so in turn (sentArg). A passed callback counts only where its receiver's
// summary follows every use through calls or argument forwarding (passedOnTx).
func (w *writesWalk) onTxAlone(fn *node, recv int, seen map[sentOn]bool) bool {
	switch {
	case recv == onTx:
		return true
	case recv < 0:
		return false
	}
	if seen[sentOn{fn, recv}] {
		return true
	}
	seen[sentOn{fn, recv}] = true
	sites := w.sites[fn]
	if len(sites) == 0 {
		return false
	}
	for _, site := range sites {
		if site.passed {
			if !w.passedOnTx(fn, recv, site, seen) {
				return false
			}
			continue
		}
		sent, ok := w.sentArg(site, recv)
		if !ok || !w.onTxAlone(sent.fn, sent.param, seen) {
			return false
		}
	}
	return true
}

// sentArg is what site hands its callee's parameter index, as sentValue reads it in package api's
// syntax, and as the summary's Holds read it in any other; ok is false where the census reads no
// argument there.
func (w *writesWalk) sentArg(site writeSite, index int) (sentOn, bool) {
	at := index + site.shift
	switch {
	case site.passed || at < 0:
	case site.expr != nil:
		if at < len(site.expr.Args) && !(site.expr.Ellipsis.IsValid() && at == len(site.expr.Args)-1) {
			return w.c.sentValue(site.caller, site.expr.Args[at], w.tx), true
		}
	case site.site != nil && at < site.site.Call.Arity:
		for _, held := range site.site.Call.Holds {
			if held.Arg == at {
				return sentOn{site.caller, held.Param}, true
			}
		}
		return sentOn{site.caller, onOther}, true
	}
	return sentOn{}, false
}

// shifted is call for callee, an api function call runs through a value: a method run through a
// method expression's value takes its receiver as the call's first argument.
func shifted(callee *node, call writeSite, arity int) writeSite {
	if callee.object != nil && callee.object.Signature().Recv() != nil && len(callee.params) == arity-1 {
		call.shift = 1
	}
	return call
}

// valueCall reads a call of an api function's body that names no function: a literal called in
// place, a method of the error interface, a call through a value of a judge's or a body-target
// read's type, one through a value of a func type of another module, but a range statement's call
// (rangeCall), which runs what its value holds, and a call through any other func value
// (throughCall).
func (w *writesWalk) valueCall(n *node, x *ast.CallExpr, site *program.CallSite, at place) {
	info := w.c.pass.TypesInfo
	fun := ast.Unparen(x.Fun)
	call := writeSite{caller: n, at: at, expr: x, site: site}
	if lit, ok := fun.(*ast.FuncLit); ok {
		w.edge(w.c.byLit[lit], call)
		return
	}
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection, ok := info.Selections[selector]; ok && selection.Kind() == types.MethodVal && selection.Obj().Pkg() == nil {
			if site != nil {
				w.implementations(site, call)
			}
			return
		}
	}
	value := info.TypeOf(x.Fun)
	switch {
	case value == nil:
	case w.judgeType != nil && types.Identical(value, w.judgeType):
		for _, judge := range w.judges {
			w.edge(judge, shifted(judge, call, len(x.Args)))
		}
		return
	case w.readType != nil && types.Identical(value, w.readType):
		for _, read := range w.reads {
			w.edge(read, shifted(read, call, len(x.Args)))
		}
		return
	}
	_, arity, _ := w.c.callPlace(x)
	if named, ok := types.Unalias(value).(*types.Named); ok && named.Obj().Pkg() != nil && !report.InModule(named.Obj().Pkg().Path()) &&
		w.c.rangeOf[x] == nil {
		sig, _ := named.Origin().Underlying().(*types.Signature)
		w.outside(n, at, w.handing(n, outsideCall{path: named.Obj().Pkg().Path(), recv: named.Obj().Name(), value: true}, x, sig), "")
		return
	}
	w.throughCall(n, at, call, arity)
}

// throughCall reads call, a call of n's through a func value, as the census's walks read it
// (run.shapeOf): it runs each function the value names, and each a variable or a field holds
// that a parameter of another function stored; a parameter it is, of n or of the function that
// declares a capture, runs what each call the walk came into that function through passes there
// (paramUse); a call routeLayerTable's rows or a next-layer parameter settle, and an at-call,
// runs what the census enters there (run.callees); a test seam or a Deps field the census table
// names runs nothing; and each function the value can be that the census holds none of is judged
// by what it runs (unkeptValue). What the census cannot follow reports on this walk too, in the
// census's own words, since this walk enters the stops the reach walks do not.
func (w *writesWalk) throughCall(n *node, at place, call writeSite, arity int) {
	r := w.gate.run
	c := writeCall(call)
	if c == nil {
		w.report(n, at, "it calls a func value at a call the census keeps no reading of, so the walk of the capability route's writes cannot follow it",
			"call the function itself")
		return
	}
	s := r.shapeOf(n, c)
	// The census's walks word these whole, each its fault and its advice in one.
	for _, message := range s.faults {
		w.report(n, at, message, "")
	}
	switch {
	case s.quiet:
		return
	case s.bodyReads:
		for _, read := range w.reads {
			w.edge(read, shifted(read, call, arity))
		}
		return
	case s.settled:
		for _, fn := range r.callees(c) {
			w.edge(fn, shifted(fn, call, arity))
		}
		return
	case !s.through:
		w.report(n, at, "it calls "+callText(n, c)+", a func value that holds no function the program names, so the walk of the capability route's writes "+
			"cannot follow it", "call the function itself, or store only functions the program names in what it calls through")
		return
	}
	for _, fn := range append(slices.Clone(s.fns), s.stored...) {
		w.edge(fn, shifted(fn, call, arity))
	}
	for _, name := range s.unkept {
		w.unkeptValue(n, at, name)
	}
	for _, key := range s.params {
		w.paramUse(n, c, call, key, arity)
	}
}

// paramUse enters what key, a parameter that c, a call of n's at site, runs through, is passed at
// each call the walk came into key's function through (walk.paramCallees), and keeps the use for
// each such call the walk meets later (arrive).
func (w *writesWalk) paramUse(n *node, c *call, site writeSite, key paramKey, arity int) {
	w.uses[key.fn] = append(w.uses[key.fn], writeUse{n: n, c: c, site: site, index: key.param, arity: arity})
	for _, fn := range w.reach.paramCallees(n, c, key) {
		w.edge(fn, shifted(fn, site, arity))
	}
}

// unkeptValue judges, at where in n, a func value that can be name ("<path>.<name>"), a function
// the census holds none of: one outside the module as a call of it, one whose call answers the
// value among them, and one of the module by what its package's summary lists it as running
// (unkeptCalls); one no summary lists reports.
func (w *writesWalk) unkeptValue(n *node, where place, name string) {
	ref := splitRef(name)
	if !report.InModule(ref.Path) {
		call := outsideCall{path: ref.Path, name: ref.Name}
		if recv, method, ok := strings.Cut(ref.Name, "."); ok {
			call.recv, call.name = recv, method
		}
		w.outside(n, where, call, "")
		return
	}
	census := w.packageName(ref.Path) + "." + ref.Name
	if !w.unkeptCalls(n, where, ref, census) {
		w.report(n, where, "it calls a func value that can be "+census+", which no summary keeps or lists as not kept, so the walk of the capability route's writes "+
			"cannot judge what it runs", "call the function itself")
	}
}

// splitRef is name, "<path>.<name>" as a Ref writes it, at the first dot past the path's last
// slash.
func splitRef(name string) program.Ref {
	slash := strings.LastIndex(name, "/") + 1
	dot := strings.Index(name[slash:], ".")
	if dot < 0 {
		return program.Ref{Name: name}
	}
	return program.Ref{Path: name[:slash+dot], Name: name[slash+dot+1:]}
}

// refName is fn as a Ref writes it, "<path>.<name>", a method by its type.
func refName(fn *types.Func) string {
	if recv := methodType(fn); recv != "" {
		return fn.Pkg().Path() + "." + recv + "." + fn.Name()
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

// packageName is the name of the package of the program at path, path where it holds none.
func (w *writesWalk) packageName(path string) string {
	for _, pkg := range w.c.prog.Packages {
		if pkg.Path == path {
			return pkg.Name
		}
	}
	return path
}

// moduleInterface reads a call of a method name of an interface of the module as the census's
// walks read the interface (reader.unlisted, unexportedMethod, outsideNamed): the walk runs each
// implementation the program lists of a type it admits (implementations), and judges what each
// other value of the interface can run: the method of a type of the module no summary keeps, by
// what its package's summary lists it as running (unkeptCalls), and the method of a named type
// outside the module the program converts to the interface, as a call outside the module, each
// type as interfaceTypes reads it. An interface of an exported method the program makes no value
// of, and the table names no types for, is one only main wires in, which this walk cannot read,
// unlike the reach walks, so it reports; one the table names types for runs each, as main makes
// it, and a type it names that package api's program does not hold reports.
func (w *writesWalk) moduleInterface(n *node, at place, site *program.CallSite, call writeSite, name string) {
	c := writeCall(call)
	if site == nil || c == nil || site.Call.Names.Interface == 0 {
		w.report(n, at, "it calls "+name+", a method of an interface of the module at a call the program summary keeps no site of, so the walk of the "+
			"capability route's writes cannot follow it", "call a function the program holds")
		return
	}
	held := site.Func.Package.Interfaces[site.Call.Names.Interface-1]
	id := held.Methods[site.Call.Names.Method].ID
	method, unexported := id[strings.LastIndex(id, ".")+1:], unexportedMethod(held, site.Call.Names.Method)
	fault := w.c.unlisted(c)
	if fault != "" {
		// unlisted words its fault and its advice in one, as the census's walks report it.
		w.report(n, at, fault, "")
	}
	module, outside := w.interfaceTypes(held, id)
	listed, named := w.c.implementers[held.Name]
	if named {
		w.c.implementersMet[held.Name] = true
	}
	if missing := slices.DeleteFunc(slices.Clone(listed), w.c.holdsType); fault == "" && len(missing) > 0 {
		w.report(n, at, "it calls "+name+", whose implementers in Census.Implementers include "+strings.Join(missing, ", ")+", which package api's program does not "+
			"hold, so the walk cannot follow them", "call a function the program holds, or make package api's program hold the type")
	}
	if len(module)+len(outside) == 0 && !named && !unexported {
		w.report(n, at, "it calls "+name+", a method of an interface of the module the program makes no value of, which only main wires in, so the walk of the "+
			"capability route's writes cannot tell what it runs", "call a function the program holds, or name the interface in Census.Implementers with its types")
	}
	for _, key := range module {
		ref := w.methodRef(key, method)
		if w.c.prog.Func(ref.Path, ref.Name) != nil {
			continue
		}
		census := w.packageName(ref.Path) + "." + ref.Name
		if !w.unkeptCalls(n, at, ref, census) {
			w.report(n, at, "it calls "+name+", which runs "+census+", a method no summary keeps or lists as not kept, so the walk of the capability "+
				"route's writes cannot judge what it runs", "call a function the program holds")
		}
	}
	for _, from := range outside {
		if unexported {
			break
		}
		pointer := strings.HasPrefix(from, "*")
		from = strings.TrimLeft(from, "*")
		dot := strings.LastIndex(from, ".")
		w.outside(n, at, outsideCall{path: from[:dot], recv: from[dot+1:], name: method, pointer: pointer}, "")
	}
	w.implementations(site, call)
}

// interfaceTypes is each type the program makes a value of held of, as program.Conversion keys a
// type: module, each named type of the module, from the conversions to held and to each
// interface of the module whose values held takes, each type Census.Implementers names for it
// that package api's program holds, and, for id, a method of an unexported name (qualified by its
// package), each type a non-test file of that package declares with a method of that name, which
// alone can implement it, but a type of a package only test files import, whose value no route
// makes (reader.productionPath); and outside, each named type outside the module a conversion
// converts (outsideNamed).
func (w *writesWalk) interfaceTypes(held program.Interface, id string) (module, outside []string) {
	if w.c.interfaces == nil {
		w.c.interfaces = newInterfaceValues(w.c.prog.Packages)
	}
	add := func(key string) {
		key, _, _ = strings.Cut(strings.TrimLeft(key, "*"), "[")
		if w.c.productionPath(key[:strings.LastIndex(key, ".")]) && !slices.Contains(module, key) {
			module = append(module, key)
		}
	}
	visited := map[string]bool{}
	var read func(key string)
	read = func(key string) {
		if visited[key] {
			return
		}
		visited[key] = true
		for _, each := range w.c.interfaces.conversions[key] {
			switch {
			case each.via:
				read(each.from)
			case !each.outside:
				add(each.from)
			case outsideNamed(each) && !slices.Contains(outside, each.from):
				outside = append(outside, each.from)
			}
		}
	}
	read(held.Key)
	for _, name := range w.c.implementers[held.Name] {
		if !w.c.holdsType(name) {
			continue
		}
		pkgName, typeName, _ := strings.Cut(name, ".")
		for _, pkg := range w.c.prog.Packages {
			if pkg.Name == pkgName {
				add(pkg.Path + "." + typeName)
			}
		}
	}
	dot := strings.LastIndex(id, ".")
	if dot < 0 {
		return module, outside
	}
	pkg := w.c.typesPackage(id[:dot])
	if pkg == nil {
		return module, outside
	}
	for _, each := range pkg.Scope().Names() {
		typeName, ok := pkg.Scope().Lookup(each).(*types.TypeName)
		if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) || strings.HasSuffix(w.c.pass.Fset.Position(typeName.Pos()).Filename, "_test.go") {
			continue
		}
		if object, _, _ := types.LookupFieldOrMethod(types.NewPointer(typeName.Type()), true, pkg, id[dot+1:]); object != nil {
			if _, isMethod := object.(*types.Func); isMethod {
				add(pkg.Path() + "." + each)
			}
		}
	}
	return module, outside
}

// methodRef is the Ref of the method name a value of the type key ("<path>.<type>") runs: the one
// the type declares or takes from an embedded type, as go/types reads it where the pass's packages
// hold the type, and the type's own otherwise.
func (w *writesWalk) methodRef(key, name string) program.Ref {
	path, typeName := key[:strings.LastIndex(key, ".")], key[strings.LastIndex(key, ".")+1:]
	if pkg := w.c.typesPackage(path); pkg != nil {
		if declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName); ok {
			object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, pkg, name)
			if fn, ok := object.(*types.Func); ok && fn.Pkg() != nil {
				return program.Ref{Path: fn.Pkg().Path(), Name: methodType(fn) + "." + fn.Name()}
			}
		}
	}
	return program.Ref{Path: path, Name: typeName + "." + name}
}
