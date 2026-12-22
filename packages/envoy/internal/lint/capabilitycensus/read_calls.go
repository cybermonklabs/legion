package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The calls each function's own body makes and what each may run (readCalls, callOf): package
// api's from its syntax, any other's from its summary; which functions reach a read of the stored
// rows through them (readReads); and the shape of each function of package api (readShape).

// readCalls reads the calls each function's own body makes and the literals the walk enters with
// it, a go statement's and an asynchronous call's among them, which the walk reads as the caller's
// own work: an api function's from its syntax, any other's from its summary.
func (r *reader) readCalls(n *node) {
	if n.api {
		r.readOwnCalls(n)
		return
	}
	if n.fn == nil {
		return
	}
	for _, site := range n.fn.Calls {
		c := &call{site: site, goes: site.Call.Flags&program.InGo != 0}
		for callee := range site.Targets() {
			if each := r.nodes[callee]; each != nil && !each.renders && r.rowCallee(site, each) {
				c.callees = append(c.callees, each)
			}
		}
		r.hookCallees(c)
		r.readImplements(c)
		n.calls = append(n.calls, c)
	}
	for _, fn := range r.held[n.fn] {
		n.literals = append(n.literals, r.nodes[fn])
	}
}

// hookCallees adds to c's callees each function the hooks of a call of a method that
// program's hookErrors names run (CallSite.Hooks), which the call runs inside the method.
func (r *reader) hookCallees(c *call) {
	for _, hook := range c.site.Hooks {
		for _, fn := range hook.Funcs {
			if each := r.nodes[fn]; each != nil && !each.renders && !slices.Contains(c.callees, each) {
				c.callees = append(c.callees, each)
			}
		}
	}
}

// rowCallee reports whether callee is a function a call site may run: any, but for a call of
// pgx.Row's or pgx.CollectableRow's Scan through the interface, which runs only the Scan of a type
// a function of the program hands on as one of those (rowTypes), the only types a row the call
// reads can be.
func (r *reader) rowCallee(site *program.CallSite, callee *node) bool {
	if site.Callee.Path != pgxPath || (site.Callee.Name != "Row.Scan" && site.Callee.Name != "CollectableRow.Scan") {
		return true
	}
	var receiver string
	switch {
	case callee.object != nil:
		if recv := callee.object.Signature().Recv(); recv != nil {
			if named := namedOf(recv.Type()); named != nil {
				receiver = objectKey(named.Obj())
			}
		}
	case callee.fn != nil:
		receiver = callee.fn.Package.Path + "." + strings.TrimPrefix(callee.fn.Function.Receiver, "*")
	}
	return r.rowTypes[receiver]
}

// readOwnCalls reads an api function's calls from its syntax, a range statement's call of the
// func value it ranges over among them (rangeCall), each matched to the call the summary keeps at
// its place, and the literals its body declares that the walk enters with it.
func (r *reader) readOwnCalls(n *node) {
	var sites map[report.Site][]*program.CallSite
	if n.fn != nil {
		sites = map[report.Site][]*program.CallSite{}
		for _, site := range n.fn.Calls {
			sites[site.Site()] = append(sites[site.Site()], site)
		}
	}
	goes := map[*ast.CallExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			if lit := r.byLit[x]; lit != nil {
				n.literals = append(n.literals, lit)
			}
			return false
		case *ast.GoStmt:
			goes[x.Call] = true
		case *ast.CallExpr:
			c := r.callOf(x, sites)
			c.goes = goes[x]
			n.calls = append(n.calls, c)
		case *ast.RangeStmt:
			if made := r.rangeCall(x); made != nil {
				n.calls = append(n.calls, r.callOf(made, sites))
			}
		}
		return true
	})
}

// callOf is c with the functions it may run: those of the call the summary keeps at its place, but
// a method that renders or unwraps a value, which answers for no refusal, and a function a call of
// pgx is passed, which the sink follows into its returns where a collector calls it back
// (calledBack) and no walk enters. A call of ruleAtCallOf runs ruleAtCallOf alone.
func (r *reader) callOf(c *ast.CallExpr, sites map[report.Site][]*program.CallSite) *call {
	fn := r.calledFunc(c)
	each := &call{expr: c, called: fn}
	if site, arity, ok := r.callPlace(c); ok {
		name := ""
		if fn != nil {
			name = r.siteName(fn)
		}
		for _, held := range sites[site] {
			if held.Name == name && held.Call.Arity == arity {
				each.site = held
				break
			}
		}
	}
	if fn != nil && program.Rendering(fn) {
		return each
	}
	if each.site == nil {
		return each
	}
	if fn != nil && funcName(fn) == ruleAtCallOfName {
		each.atCall = true
		for _, callee := range each.site.Named {
			each.callees = append(each.callees, r.nodes[callee])
		}
		return each
	}
	targets := each.site.Targets()
	if each.collects() {
		targets = each.site.Runs()
	}
	for callee := range targets {
		if node := r.nodes[callee]; node != nil && !node.renders && r.rowCallee(each.site, node) {
			each.callees = append(each.callees, node)
		}
	}
	r.hookCallees(each)
	r.readImplements(each)
	return each
}

// rangeCall is the call x, a range statement of package api's syntax over a func value, makes of
// that value (program.RangeCall), made once; nil for a range over any other value.
func (r *reader) rangeCall(x *ast.RangeStmt) *ast.CallExpr {
	if made, ok := r.ranged[x]; ok {
		return made
	}
	made := program.RangeCall(r.pass.TypesInfo, x)
	r.ranged[x] = made
	if made != nil {
		r.rangeOf[made] = x
	}
	return made
}

// callPlace is where the summary keeps c, a call of package api's syntax, and how many arguments
// it passes there: a range statement's call (rangeCall) at its range keyword, with the loop body
// as its one argument.
func (r *reader) callPlace(c *ast.CallExpr) (report.Site, int, bool) {
	at, arity := c.Pos(), len(c.Args)
	if ranged := r.rangeOf[c]; ranged != nil {
		at, arity = ranged.Range, 1
	}
	site, ok := report.SiteOf(r.pass, at)
	return site, arity, ok
}

// collects reports whether c is a call of pgx, whose callees are the functions it runs, and none it
// is passed, which its collector calls back and no walk enters (calledBack).
func (c *call) collects() bool {
	return c != nil && c.site != nil && c.site.Callee.Path == pgxPath
}

// siteName is fn as a call site of the summary names what it calls (program.CallSite.Name):
// funcName, but for a function or a concrete method of a package outside the program, which no
// summary carries the name of, by its package's path, and for a method an interface literal
// declares, which no type names, by its own name alone.
func (r *reader) siteName(fn *types.Func) string {
	name := funcName(fn)
	if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
		if namedOf(recv.Type()) == nil {
			return fn.Name()
		}
		return name
	}
	if r.prog.Package(fn.Pkg().Path()) != nil {
		return name
	}
	return fn.Pkg().Path() + strings.TrimPrefix(name, fn.Pkg().Name())
}

// readReads marks each function that reaches a read of the stored rows, through the program, and
// where each api body calls one.
func (r *reader) readReads() {
	callers := map[*node][]*node{}
	var queue []*node
	for _, n := range r.all {
		for _, c := range n.calls {
			for _, callee := range c.callees {
				callers[callee] = append(callers[callee], n)
			}
		}
		if r.readsItself(n) {
			n.reads = true
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		reached := queue[0]
		queue = queue[1:]
		for _, caller := range callers[reached] {
			if !caller.reads {
				caller.reads = true
				queue = append(queue, caller)
			}
		}
	}
	for _, n := range r.all {
		if !n.api {
			continue
		}
		n.readLocals = map[*types.Var]token.Pos{}
		for _, c := range n.calls {
			if r.reaches(c) {
				n.readAt = append(n.readAt, c.expr.Pos())
			}
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			var targets, values []ast.Expr
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				targets, values = x.Lhs, x.Rhs
			case *ast.ValueSpec:
				for _, name := range x.Names {
					targets = append(targets, name)
				}
				values = x.Values
			default:
				return true
			}
			if !slices.ContainsFunc(values, func(value ast.Expr) bool { return r.readsIn(n, value) }) {
				return true
			}
			for _, target := range targets {
				ident, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				variable, _ := r.pass.TypesInfo.Defs[ident].(*types.Var)
				if variable == nil {
					variable, _ = r.pass.TypesInfo.Uses[ident].(*types.Var)
				}
				if variable == nil || packageLevel(variable) || isErrorType(variable.Type()) {
					continue
				}
				if at, seen := n.readLocals[variable]; !seen || ident.Pos() < at {
					n.readLocals[variable] = ident.Pos()
				}
			}
			return true
		})
	}
}

// readsItself reports whether n's own body reads the stored rows.
func (r *reader) readsItself(n *node) bool {
	if n.api {
		return slices.ContainsFunc(n.calls, func(c *call) bool { return r.readCall(c.expr) })
	}
	if n.fn == nil {
		return false
	}
	return slices.ContainsFunc(n.fn.Function.Census, func(site program.CensusSite) bool {
		return site.Kind == program.ReadsRows && slices.Contains(readReceivers, n.fn.Package.Strings[site.Name])
	})
}

// readCall reports whether c reads the stored rows itself.
func (r *reader) readCall(c *ast.CallExpr) bool {
	fn := r.calledFunc(c)
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	switch fn.Name() {
	case "Query", "QueryRow", "SendBatch":
		return slices.Contains(readReceivers, namedKey(fn.Signature().Recv().Type()))
	}
	return false
}

func (r *reader) reaches(c *call) bool {
	if c.expr != nil && r.readCall(c.expr) {
		return true
	}
	return slices.ContainsFunc(c.callees, func(callee *node) bool { return callee.reads })
}

// readsIn reports whether expression, of n's body, holds a call that reaches a read of the
// stored rows.
func (r *reader) readsIn(n *node, expression ast.Expr) bool {
	found := false
	ast.Inspect(expression, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if c := n.callAt(x); c != nil && r.reaches(c) {
				found = true
			}
		}
		return !found
	})
	return found
}

// callAt is n's call of expression.
func (n *node) callAt(expression *ast.CallExpr) *call {
	for _, c := range n.calls {
		if c.expr == expression {
			return c
		}
	}
	return nil
}

func (r *reader) readShape(n *node) {
	if !n.api {
		return
	}
	for _, kind := range n.paramTypes {
		if kind == nil {
			continue
		}
		key := namedKey(kind)
		n.takesStore = n.takesStore || slices.Contains(storeParameters, key)
		n.takesWriter = n.takesWriter || key == "net/http.ResponseWriter"
		n.takesRow = n.takesRow || isRowType(kind)
	}
	for _, c := range n.calls {
		n.callsAccess = n.callsAccess || r.accessPredicate(c.expr) != ""
	}
	if n.object != nil {
		n.renders = program.Rendering(n.object)
		if n.renders && n.object.Name() == "Unwrap" {
			n.unwraps = namedKey(n.object.Signature().Recv().Type())
		}
	}
}

func (r *reader) accessPredicate(c *ast.CallExpr) string {
	fn := r.calledFunc(c)
	if fn == nil {
		return ""
	}
	if name := funcName(fn); slices.Contains(program.AccessPredicates, name) {
		return name
	}
	return ""
}
