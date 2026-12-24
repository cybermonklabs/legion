package capabilitycensus

import (
	"cmp"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (r *reader) readFuncCallees() {
	for _, n := range r.all {
		for _, c := range n.calls {
			if _, settled := r.layerTable.calls[c]; settled {
				c.walk = c.callees
				continue
			}
			through, ok := r.throughValue(n, c)
			c.walk = make([]*node, 0, len(c.callees))
			if !ok {
				c.walk = append(c.walk, c.callees...)
			}
			unread := false
			if ok {
				for _, fn := range r.funcsOf(n, through, false, false, map[any]bool{}).fns {
					if !fn.renders && r.inProduction(fn) && !slices.Contains(c.callees, fn) {
						c.callees = append(c.callees, fn)
					}
				}
				unread = r.walkFuncs(c, r.funcsOf(n, through, false, true, map[any]bool{}))
			}
			for _, index := range r.funcArguments(n, c) {
				unread = r.walkFuncs(c, r.funcsOf(n, r.funcArgument(n, c, index), false, true, map[any]bool{})) || unread
			}
			if unread {
				for _, fn := range c.callees {
					if !slices.Contains(c.walk, fn) {
						c.walk = append(c.walk, fn)
					}
				}
			}
		}
	}
}

func (r *reader) walkFuncs(c *call, got funcs) bool {
	add := func(fns []*node) []*node {
		var added []*node
		for _, fn := range fns {
			if fn != nil && !fn.renders && r.inProduction(fn) && !slices.Contains(added, fn) {
				added = append(added, fn)
			}
		}
		return added
	}
	for _, fn := range add(got.fns) {
		if !slices.Contains(c.walk, fn) {
			c.walk = append(c.walk, fn)
		}
	}
	unread := got.unread
	for _, key := range append(slices.Clone(got.held), got.captured...) {
		if r.attributable(key, map[paramKey]bool{}) {
			continue
		}
		wide := r.paramFuncs(key.fn, key.param, map[any]bool{})
		unread = unread || wide.unread
		for _, fn := range add(wide.fns) {
			if !slices.Contains(c.walk, fn) {
				c.walk = append(c.walk, fn)
			}
		}
	}
	for _, key := range got.held {
		if !r.attributable(key, map[paramKey]bool{}) {
			continue
		}
		scoped := r.requestScoped(key)
		for _, each := range r.callersOf(key.fn) {
			passed := r.funcsOf(each.fn, r.paramArgument(each.fn, each.call, key.fn, key.param, key.param), false, true, map[any]bool{})
			fns := passed.fns
			for _, param := range passed.params {
				fns = append(fns, r.paramFuncs(each.fn, param, map[any]bool{}).fns...)
			}
			for _, held := range append(slices.Clone(passed.held), passed.captured...) {
				fns = append(fns, r.paramFuncs(held.fn, held.param, map[any]bool{}).fns...)
			}
			c.startup = append(c.startup, passedAt{caller: each.fn, fns: add(fns), scoped: scoped})
		}
	}
	return unread
}

func (r *reader) requestScoped(key paramKey) bool {
	stores := r.readParamStores()[key]
	return len(stores) > 0 && !slices.ContainsFunc(stores, func(store string) bool {
		_, ok := r.requestScopedTypes[r.scopedOwner(store)]
		return !ok
	})
}

func (r *reader) scopedOwner(store string) string {
	name := r.storedName(store)
	if key, ok := strings.CutSuffix(name, program.ContextKeySuffix); ok {
		return key
	}
	return fieldOwner(name)
}

func (r *reader) scopedContextKey(store string) bool {
	if !strings.HasSuffix(store, program.ContextKeySuffix) {
		return false
	}
	_, ok := r.requestScopedTypes[r.scopedOwner(store)]
	return ok
}

func (r *reader) readParamStores() map[paramKey][]string {
	if r.paramStores != nil {
		return r.paramStores
	}
	r.paramStores = map[paramKey][]string{}
	add := func(param paramKey, key string) {
		if !slices.Contains(r.paramStores[param], key) {
			r.paramStores[param] = append(r.paramStores[param], key)
		}
	}
	for _, pkg := range r.prog.Packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			_, params, _, _ := r.prog.StoredIn(key)
			for _, each := range params {
				if holder := r.nodes[each.Func]; holder != nil {
					add(paramKey{holder, each.Param}, key)
				}
			}
			if r.scopedContextKey(key) {
				for _, param := range r.resultParams(key) {
					add(param, key)
				}
			}
		}
	}
	return r.paramStores
}

func (r *reader) resultParams(key string) []paramKey {
	var params []paramKey
	for _, each := range r.prog.StoredResults(key) {
		holder, held := r.storedResultCall(each)
		if held == nil {
			continue
		}
		got := r.resultFuncs(holder, value{kind: program.ReadResult, call: held, number: each.Result}, false, true, map[any]bool{})
		for _, param := range got.params {
			params = append(params, paramKey{holder, param})
		}
	}
	return params
}

func (r *reader) storedResultCall(each program.StoredResultOf) (*node, *call) {
	holder := r.nodes[each.Func]
	if holder == nil {
		return nil, nil
	}
	for _, c := range holder.calls {
		if c.site == each.Func.Calls[each.Call] {
			return holder, c
		}
	}
	return holder, nil
}

// scopedRead is, for a value fn reads that holds a step a key of Census.RequestScoped stores (a
// load of the key, or the parameter of a setter that stores it there), the funcs it holds with
// each such step held.
func (r *reader) scopedRead(fn *node, v value) (funcs, bool) {
	if !r.readsScopedKey(fn, v) {
		return funcs{}, false
	}
	got := r.funcsOf(fn, v, false, true, map[any]bool{})
	params := got.params
	got.params = nil
	for _, param := range params {
		if key := (paramKey{fn, param}); r.requestScoped(key) {
			got.held = append(got.held, key)
		} else {
			got.params = append(got.params, param)
		}
	}
	return got, true
}

func (r *reader) readsScopedKey(fn *node, v value) bool {
	switch v.kind {
	case program.ReadStored:
		return r.scopedContextKey(v.name)
	case program.ReadParam, program.ReadVariadic:
		return r.requestScoped(paramKey{fn, v.number})
	case program.ReadEither:
		return slices.ContainsFunc(v.of, func(each value) bool { return r.readsScopedKey(fn, each) })
	}
	return false
}

// heldArgument is what an argument that reads a key of Census.RequestScoped runs on this walk: a
// step a setter's parameter stores there only where the walk has entered that step on its own
// path, as walk.callees enters a held call's steps.
func (w *walk) heldArgument(n *node, c *call, got funcs) funcs {
	r := w.run.c
	held := funcs{fns: slices.Clone(got.fns), params: got.params, seams: got.seams, unkept: got.unkept, reasons: got.reasons, inert: got.inert,
		unread: got.unread}
	for _, key := range append(slices.Clone(got.held), got.captured...) {
		wide := r.paramFuncs(key.fn, key.param, map[any]bool{})
		held.unread = held.unread || wide.unread
		held.seams = append(held.seams, wide.seams...)
		held.inert = held.inert || wide.inert
		if !slices.Contains(got.held, key) || !r.requestScoped(key) || !r.attributable(key, map[paramKey]bool{}) {
			held.fns = append(held.fns, wide.fns...)
			continue
		}
		held.inert = true
		for _, fn := range wide.fns {
			switch {
			case slices.Contains(held.fns, fn):
			case w.judging || w.visited[fn]:
				held.fns = append(held.fns, fn)
			default:
				w.storedFor[fn] = append(w.storedFor[fn], edge{caller: n, call: c, callee: fn})
			}
		}
	}
	return held
}

// scopedParam is, where a caller of key's function hands it a value that reads a key of
// Census.RequestScoped, what the parameter runs on this walk with no call of it entered yet: each
// caller's argument as paramFuncs reads it, but such a value as heldArgument does.
func (w *walk) scopedParam(n *node, c *call, key paramKey) (funcs, bool) {
	r := w.run.c
	callers := r.callersOf(key.fn)
	if key.fn.literal() || !slices.ContainsFunc(callers, func(each caller) bool {
		return r.readsScopedKey(each.fn, r.paramArgument(each.fn, each.call, key.fn, key.param, key.param))
	}) {
		return funcs{}, false
	}
	var all funcs
	for _, each := range callers {
		argument := r.paramArgument(each.fn, each.call, key.fn, key.param, key.param)
		scoped, ok := r.scopedRead(each.fn, argument)
		if !ok {
			all.add(r.funcsOf(each.fn, argument, true, false, map[any]bool{}))
			continue
		}
		held := w.heldArgument(n, c, scoped)
		for _, param := range held.params {
			all.add(r.paramFuncs(each.fn, param, map[any]bool{}))
		}
		held.params = nil
		all.add(held)
	}
	return all, true
}

// scopedSetterFaults holds each call of a setter whose parameter a key of Census.RequestScoped
// stores to a route's request path, and the context it answers to its run.
func (r *run) scopedSetterFaults() []finding {
	c := r.c
	stores := c.readParamStores()
	keys := slices.SortedFunc(maps.Keys(stores), func(x, y paramKey) int {
		return cmp.Or(strings.Compare(x.fn.name, y.fn.name), cmp.Compare(x.param, y.param))
	})
	var path map[*node]bool
	var faults []finding
	for _, key := range keys {
		at := slices.IndexFunc(stores[key], c.scopedContextKey)
		if at < 0 {
			continue
		}
		if path == nil {
			path = c.requestPath()
		}
		entry := c.scopedOwner(stores[key][at])
		for _, each := range c.callersOf(key.fn) {
			fault := finding{check: checkStop, subject: entry}
			switch {
			case each.fn.api && each.call.expr != nil:
				fault.at = each.call.expr.Pos()
			case each.fn.fn != nil && each.call.site != nil:
				fault.site = each.fn.fn.Package.Site(each.call.site.Call.At)
			}
			if !path[each.fn] {
				fault.message = "it stores a value under it in " + each.fn.function() + ", which no route's handler or route layer reaches on its " +
					"request path, so the value can reach requests whose own path never stores it, and Census.RequestScoped names it a key only a " +
					"request's own path stores under: store it on a route's request path, or take the entry off"
			} else if how := c.contextEscape(each); how != "" {
				fault.message = "a context " + key.fn.function() + " stores a value under it on can outlive the run that makes it here, " + how +
					", and Census.RequestScoped names it a key only that run's context holds: keep the context in its run, or take the entry off"
			} else {
				continue
			}
			faults = append(faults, fault)
		}
	}
	return faults
}

func (c *checker) requestPath() map[*node]bool {
	path := map[*node]bool{}
	var queue []*node
	visit := func(n *node) {
		if n != nil && !path[n] {
			path[n] = true
			queue = append(queue, n)
		}
	}
	for _, declared := range c.read.Declared {
		if declared.Handler != nil {
			visit(c.nodeOf(declared.Handler))
		}
	}
	visit(c.apiNode(routeLayersName))
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, each := range n.calls {
			if each.goes {
				continue
			}
			for _, fn := range each.walk {
				visit(fn)
			}
			for _, passed := range each.startup {
				for _, fn := range passed.fns {
					visit(fn)
				}
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	return path
}

// contextEscape is how the context a setter's call answers can outlive the run that makes it, ""
// where its caller only returns it, hands it to calls, reads it or keeps it in its own locals.
func (c *checker) contextEscape(each caller) string {
	if !each.fn.api || each.call.expr == nil || each.fn.body == nil {
		return "in " + each.fn.function() + ", whose code the census reads only in package api"
	}
	info := c.pass.TypesInfo
	if !isContext(info.TypeOf(each.call.expr)) {
		return "in " + each.fn.function() + ", which keeps no context of the call's result the census can follow"
	}
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(each.fn.body, func(visited ast.Node) bool {
		if visited == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			parents[visited] = stack[len(stack)-1]
		}
		stack = append(stack, visited)
		return true
	})
	var queue []*types.Var
	held := map[*types.Var]bool{}
	use := func(expression ast.Expr) string {
		child := ast.Node(expression)
		parent := parents[child]
		for {
			paren, ok := parent.(*ast.ParenExpr)
			if !ok {
				break
			}
			child, parent = paren, parents[paren]
		}
		for at := parent; at != nil; at = parents[at] {
			if goes, ok := at.(*ast.GoStmt); ok {
				return "given to the go statement at " + c.pass.Fset.Position(goes.Pos()).String()
			}
		}
		switch parent := parent.(type) {
		case *ast.ReturnStmt, *ast.ExprStmt, *ast.CallExpr, *ast.SelectorExpr:
			return ""
		case *ast.AssignStmt:
			at := slices.Index(parent.Rhs, child.(ast.Expr))
			if at < 0 || len(parent.Lhs) != len(parent.Rhs) {
				return ""
			}
			target, ok := ast.Unparen(parent.Lhs[at]).(*ast.Ident)
			variable, local := info.ObjectOf(target).(*types.Var)
			if !ok || !local || packageLevel(variable) || variable.IsField() {
				return "assigned to " + types.ExprString(parent.Lhs[at])
			}
			if !held[variable] {
				held[variable] = true
				queue = append(queue, variable)
			}
			return ""
		case *ast.ValueSpec:
			for _, name := range parent.Names {
				if variable, ok := info.Defs[name].(*types.Var); ok && !held[variable] {
					held[variable] = true
					queue = append(queue, variable)
				}
			}
			return ""
		case *ast.SendStmt:
			return "sent on " + types.ExprString(parent.Chan)
		}
		return "kept in an expression the census does not follow"
	}
	if how := use(each.call.expr); how != "" {
		return how
	}
	for len(queue) > 0 {
		variable := queue[0]
		queue = queue[1:]
		var how string
		ast.Inspect(each.fn.body, func(visited ast.Node) bool {
			ident, ok := visited.(*ast.Ident)
			if how != "" || !ok || info.Uses[ident] != variable {
				return how == ""
			}
			if assign, ok := parents[ident].(*ast.AssignStmt); ok && slices.Contains(assign.Lhs, ast.Expr(ident)) {
				return true
			}
			how = use(ident)
			return true
		})
		if how != "" {
			return how
		}
	}
	return ""
}

func isContext(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "context" && named.Obj().Name() == "Context"
}

func fieldOwner(name string) string {
	pkg, rest, _ := strings.Cut(name, ".")
	owner, _, ok := strings.Cut(rest, ".")
	if !ok {
		return ""
	}
	return pkg + "." + owner
}

func (r *reader) attributable(key paramKey, seen map[paramKey]bool) bool {
	if held, ok := r.attributed[key]; ok {
		return held
	}
	if seen[key] {
		return true
	}
	seen[key] = true
	callers := r.callersOf(key.fn)
	held := !r.takenAsValue(key.fn) && len(callers) > 0
	for _, each := range callers {
		if !held {
			break
		}
		passed := r.funcsOf(each.fn, r.paramArgument(each.fn, each.call, key.fn, key.param, key.param), false, true, map[any]bool{})
		held = !passed.unread
		for _, param := range passed.params {
			held = held && (each.fn.literal() || r.attributable(paramKey{each.fn, param}, seen))
		}
		for _, other := range append(slices.Clone(passed.held), passed.captured...) {
			held = held && r.attributable(other, seen)
		}
	}
	if len(seen) == 1 {
		r.attributed[key] = held
	}
	delete(seen, key)
	return held
}

func (r *reader) funcArguments(n *node, c *call) []int {
	var indexes []int
	switch {
	case c.atCall || r.outsideCall(n, c):
		return nil
	case n.api:
		if c.expr == nil {
			return nil
		}
		for index, argument := range c.expr.Args {
			typ := r.pass.TypesInfo.TypeOf(argument).Underlying()
			if slice, ok := typ.(*types.Slice); ok && c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1 {
				typ = slice.Elem().Underlying()
			}
			if _, isFunc := typ.(*types.Signature); isFunc {
				indexes = append(indexes, index)
			}
		}
	case c.site != nil:
		for _, each := range c.site.Call.Funcs {
			indexes = append(indexes, each.Index)
		}
	}
	return indexes
}

func (r *reader) outsideCall(n *node, c *call) bool {
	if n.api && c.called != nil {
		return c.called.Pkg() == nil || !report.InModule(c.called.Pkg().Path())
	}
	return c.site != nil && c.site.Callee.Path != "" && !report.InModule(c.site.Callee.Path)
}

func (r *reader) inProduction(n *node) bool {
	return n.api || n.fn == nil || r.productionPath(n.fn.Package.Path)
}

func (r *reader) productionPath(path string) bool {
	if r.production == nil {
		r.production = map[string]bool{}
		queue := []string{r.pass.Pkg.Path()}
		for len(queue) > 0 {
			path := queue[0]
			queue = queue[1:]
			if r.production[path] {
				continue
			}
			r.production[path] = true
			if pkg := r.prog.Package(path); pkg != nil {
				for _, imported := range pkg.Imports {
					queue = append(queue, imported.Path)
				}
			}
		}
	}
	return r.production[path]
}

func (r *reader) declaringOf(n *node) []*node {
	var held []*node
	switch {
	case n.api:
		for each := n.declaring; each != nil; each = each.declaring {
			held = append(held, each)
		}
	case n.fn != nil:
		for fn := n.fn.Declaring; fn != nil; fn = fn.Declaring {
			if each := r.nodes[fn]; each != nil {
				held = append(held, each)
			}
		}
	}
	return held
}

func (r *reader) convertedBy(n *node) []string {
	top := n
	for top.declaring != nil {
		top = top.declaring
	}
	fn := top.fn
	for fn != nil && fn.Declaring != nil {
		fn = fn.Declaring
	}
	if fn == nil || !r.productionPath(fn.Package.Path) {
		return nil
	}
	return r.converted[fn]
}

func (r *reader) readImplements(c *call) {
	c.callees = slices.DeleteFunc(c.callees, func(callee *node) bool { return !r.inProduction(callee) })
	if !outsideInterfaceCall(c.site) {
		return
	}
	c.implements = map[*node][]string{}
	c.callees = slices.DeleteFunc(c.callees, func(callee *node) bool {
		kept, ok := r.implementing(c.site, callee.fn)
		if !ok {
			return false
		}
		c.implements[callee] = kept
		return len(kept) == 0
	})
}

func outsideInterfaceCall(site *program.CallSite) bool {
	return site != nil && len(site.Implementers) > 0 && site.Callee.Path != "" && !report.InModule(site.Callee.Path)
}

func (r *reader) implementing(site *program.CallSite, fn *program.Func) ([]string, bool) {
	types, ok := site.Implementers[fn]
	if fn == nil || !ok {
		return nil, false
	}
	var kept []string
	for _, key := range types {
		if r.productionPath(key[:strings.LastIndex(key, ".")]) {
			kept = append(kept, key)
		}
	}
	return kept, true
}

func (r *reader) throughValue(n *node, c *call) (value, bool) {
	through := value{kind: program.ReadEither}
	switch {
	case n.api:
		if c.expr == nil || c.called != nil {
			return value{}, false
		}
		fun, ok := r.pass.TypesInfo.Types[c.expr.Fun]
		if !ok || !fun.IsValue() || fun.IsBuiltin() {
			return value{}, false
		}
		if _, isFunc := fun.Type.Underlying().(*types.Signature); !isFunc {
			return value{}, false
		}
		for _, origin := range r.sinkOf(n).FuncOrigins(c.expr.Fun) {
			through.of = append(through.of, r.origin(n, origin))
		}
	case c.site != nil && len(c.site.Call.Through) > 0:
		for _, read := range c.site.Call.Through {
			through.of = append(through.of, r.read(n, read))
		}
	default:
		return value{}, false
	}
	return through, true
}
