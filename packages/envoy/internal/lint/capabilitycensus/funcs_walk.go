package capabilitycensus

import (
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What a walk enters at a call through a func value (readFuncCallees, walkFuncs): what the value
// can be on the route's own path, a parameter left to the calls that pass it where each of them
// passes a value the census follows (attributable), and only functions of the production closure
// (inProduction, readImplements).

// readFuncCallees adds to each call through a func value each function the value can be (funcsOf),
// for the follow, and reads what a walk enters at each call (call.walk). A walk enters, through a
// func value, what the value can be on the route's own path: a parameter of the calling function,
// of the function that declares a capture, or written into a variable or a field (held) is left
// to the calls that pass it, where the walk enters what they pass, wherever each call of that
// function passes a value the census follows (attributable); a call that stores into no value of
// a type Census.RequestScoped names (passedAt.scoped) is entered here too, and so is everything at
// every call where some call is not attributable. Each function a call passes as an argument is entered at
// the call. Where the value or an argument is one the census cannot read, the walk enters all the
// call's callees, its site's targets among them. A call routeLayerTable's rows settle
// (readLayers) runs what they name there, for the walk and the follow alike.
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

// walkFuncs adds what got can be to what a walk enters at c (call.walk, call.startup), and reports
// whether got, or a parameter it holds that no call attributes, is one the census cannot read. A
// parameter written into a variable or a field is entered as each call of its writer passes it,
// at this call where the writer stores into no value of a type Census.RequestScoped names
// (call.startup, passedAt.scoped); a captured one only as the walk's own call of the function that
// declares it passes it, which the walk enters at that call.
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

// requestScoped reports whether every variable or field key's parameter is stored into is a field
// of a type Census.RequestScoped names, whose values only the request that makes one holds.
func (r *reader) requestScoped(key paramKey) bool {
	stores := r.readParamStores()[key]
	return len(stores) > 0 && !slices.ContainsFunc(stores, func(store string) bool {
		_, ok := r.requestScopedTypes[fieldOwner(r.storedName(store))]
		return !ok
	})
}

// readParamStores is each variable or field key a parameter of the program is stored into
// (program.Program.StoredIn), by the parameter, read once.
func (r *reader) readParamStores() map[paramKey][]string {
	if r.paramStores != nil {
		return r.paramStores
	}
	r.paramStores = map[paramKey][]string{}
	for _, pkg := range r.prog.Packages {
		for _, store := range pkg.Stores {
			key := pkg.Strings[store.Var]
			_, params, _, _ := r.prog.StoredIn(key)
			for _, each := range params {
				holder := r.nodes[each.Func]
				if holder == nil {
					continue
				}
				param := paramKey{holder, each.Param}
				if !slices.Contains(r.paramStores[param], key) {
					r.paramStores[param] = append(r.paramStores[param], key)
				}
			}
		}
	}
	return r.paramStores
}

// fieldOwner is the type whose field name is, as the census names a field ("<package
// name>.<type>.<field>" to "<package name>.<type>"), and "" for a variable's name.
func fieldOwner(name string) string {
	pkg, rest, _ := strings.Cut(name, ".")
	owner, _, ok := strings.Cut(rest, ".")
	if !ok {
		return ""
	}
	return pkg + "." + owner
}

// attributable reports whether every call of key's function passes key's parameter a value the
// census follows: functions, or a parameter of the calling function or of another that holds one,
// each attributable in turn. A function a call runs through a value the census cannot list
// (takenAsValue), and one no call runs, is not.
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
			held = held && r.attributable(paramKey{each.fn, param}, seen)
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

// funcArguments is the index of each argument of c, a call of n's, that is a func value or a
// spread slice of them, and of none for an at-call, which names its rule and does not run it, and
// for a call of a function declared outside the module, whose callbacks the walk enters only as the
// call's site lists them (CallSite.Passed).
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

// outsideCall reports whether c, a call of n's, calls a function or a method declared outside the
// module.
func (r *reader) outsideCall(n *node, c *call) bool {
	if n.api && c.called != nil {
		return c.called.Pkg() == nil || !report.InModule(c.called.Pkg().Path())
	}
	return c.site != nil && c.site.Callee.Path != "" && !report.InModule(c.site.Callee.Path)
}

// inProduction reports whether n is a function of a package the production closure holds
// (productionPath). A function of a package only test files import runs on no route.
func (r *reader) inProduction(n *node) bool {
	return n.api || n.fn == nil || r.productionPath(n.fn.Package.Path)
}

// productionPath reports whether the package at path is one the pass's package, or a package it
// imports from its non-test files in turn, is.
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

// declaringOf is each function whose body holds n, a function literal, innermost first: a walk stop
// of one covers n, which a walk can reach through a func value without running the stopped
// function itself.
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

// convertedBy is each module type the declared function that holds n converts to an interface
// (program.Converted), where that function is of the production closure.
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

// readImplements keeps, of c's callees, those of a package of the production closure, and, for a
// call of a method of an interface declared outside the module, the production types each callee
// implements it for (call.implements); a callee no such type implements it for is dropped.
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

// outsideInterfaceCall reports whether site is a call of a method of an interface declared outside
// the module that types of the closure implement.
func outsideInterfaceCall(site *program.CallSite) bool {
	return site != nil && len(site.Implementers) > 0 && site.Callee.Path != "" && !report.InModule(site.Callee.Path)
}

// implementing is, for site, an outsideInterfaceCall, the production types fn implements its method
// for, and false where fn is no method that implements it.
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

// throughValue is the func value c, a call of n's, runs through, read from n's syntax in package
// api and from the call's summary (program.Call.Through) in any other; ok is false for a call of
// a function or a method.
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
