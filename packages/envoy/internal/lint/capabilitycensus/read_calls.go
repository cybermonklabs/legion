package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (r *reader) readCalls(n *node) {
	if n.api {
		r.readOwnCalls(n)
		return
	}
	if n.fn == nil {
		return
	}
	for _, site := range n.fn.Calls {
		c := &call{site: site, goes: site.Call.Flags&program.InGo != 0, named: site.Call.Names.Interface == 0}
		for callee := range site.Targets() {
			if each := r.nodes[callee]; each != nil && (each.rendering() || r.rowCallee(site, each)) {
				c.add(each)
			}
		}
		r.hookCallees(c)
		r.readImplements(c)
		n.calls = append(n.calls, c)
	}
	for _, fn := range r.held[n.fn] {
		n.literals = append(n.literals, r.nodes[fn])
	}
	n.handedRenders = r.outsideRenders(n.fn)
}

func (c *call) add(callee *node) {
	switch {
	case callee.rendering():
		if !slices.Contains(c.renders, callee) {
			c.renders = append(c.renders, callee)
		}
	case !slices.Contains(c.callees, callee):
		c.callees = append(c.callees, callee)
	}
}

func (n *node) rendering() bool {
	return n.renders || n.object != nil && program.Rendering(n.object)
}

func (r *reader) hookCallees(c *call) {
	for _, hook := range c.site.Hooks {
		for _, fn := range hook.Funcs {
			if each := r.nodes[fn]; each != nil {
				c.add(each)
			}
		}
	}
}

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
			c.goes = goes[x] || program.Runner(calledIn(r.pass.TypesInfo, x)) == program.GoRunner
			n.calls = append(n.calls, c)
		case *ast.RangeStmt:
			if made := r.rangeCall(x); made != nil {
				n.calls = append(n.calls, r.callOf(made, sites))
			}
		}
		return true
	})
}

func (r *reader) callOf(c *ast.CallExpr, sites map[report.Site][]*program.CallSite) *call {
	fn := r.calledFunc(c)
	each := &call{expr: c, called: fn}
	method := fn
	if method == nil {
		method = universeMethod(r.pass.TypesInfo, c)
	}
	if site, arity, ok := r.callPlace(c); ok {
		name := ""
		switch {
		case fn != nil:
			name = r.siteName(fn)
		case method != nil:
			name = method.Name()
		}
		for _, held := range sites[site] {
			if held.Name == name && held.Call.Arity == arity {
				each.site = held
				break
			}
		}
	}
	if fn != nil && !report.InModule(fn.Pkg().Path()) {
		r.argumentRenders(each, fn)
	}
	if method != nil && program.Rendering(method) {
		each.named = fn != nil && !types.IsInterface(fn.Signature().Recv().Type())
		switch {
		case each.site != nil:
			for callee := range each.site.Targets() {
				if node := r.nodes[callee]; node != nil {
					each.add(node)
				}
			}
		case fn != nil:
			if node := r.byObject[fn.Origin()]; node != nil {
				each.renders = append(each.renders, node)
			}
		}
		each.callees = nil
		r.readImplements(each)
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
		if node := r.nodes[callee]; node != nil && (node.rendering() || r.rowCallee(each.site, node)) {
			each.add(node)
		}
	}
	r.hookCallees(each)
	r.readImplements(each)
	return each
}

func universeMethod(info *types.Info, c *ast.CallExpr) *types.Func {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := info.Selections[selector]
	if !ok {
		return nil
	}
	fn, _ := selection.Obj().(*types.Func)
	if fn == nil || fn.Pkg() != nil {
		return nil
	}
	return fn
}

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

func (r *reader) callPlace(c *ast.CallExpr) (report.Site, int, bool) {
	at, arity := c.Pos(), len(c.Args)
	if ranged := r.rangeOf[c]; ranged != nil {
		at, arity = ranged.Range, 1
	}
	site, ok := report.SiteOf(r.pass, at)
	return site, arity, ok
}

func (c *call) collects() bool {
	return c != nil && c.site != nil && c.site.Callee.Path == pgxPath
}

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

func (r *reader) readReads() {
	for n := range r.readsBeneath(r.successors(everyView), func(*node) bool { return true }) {
		n.reads = true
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

func (r *reader) readsBeneath(edges func(*node) iter.Seq[*node], passes func(*node) bool) map[*node]bool {
	callers := map[*node][]*node{}
	reads := map[*node]bool{}
	var queue []*node
	for _, n := range r.all {
		for callee := range edges(n) {
			callers[callee] = append(callers[callee], n)
		}
		if r.readsItself(n) {
			reads[n] = true
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		reached := queue[0]
		queue = queue[1:]
		if !passes(reached) {
			continue
		}
		for _, caller := range callers[reached] {
			if !reads[caller] {
				reads[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return reads
}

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
	return slices.ContainsFunc(r.callEdges(c, everyView), func(callee *node) bool { return callee.reads })
}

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
