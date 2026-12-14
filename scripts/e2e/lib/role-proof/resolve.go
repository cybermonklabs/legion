//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"math"
	"slices"
	"strconv"
	"strings"
)

// natsPath is the NATS client's import path.
const natsPath = "github.com/nats-io/nats.go"

// env is the context a body is walked or a value is resolved in: the values its function-typed
// and *nats.Conn parameters are bound to, the context a literal was made in, and whether code
// outside the repository supplies its unbound parameters.
type env struct {
	id     int
	node   *funcNode
	bind   map[*types.Var]resolved
	parent *env
	open   bool
}

// value is what a function-typed or *nats.Conn expression can hold: a function or method, a
// literal with the context it was made in, a value a call of a function outside the repository
// made, or a value outside code made that names no function.
type value struct {
	fn      *types.Func
	lit     *funcNode
	env     *env
	made    *types.Func
	call    *ast.CallExpr
	pkg     *typedPkg
	outside bool
}

// resolved is every value an expression can hold, and why it cannot be resolved, if it cannot.
type resolved struct {
	vals []value
	why  string
}

func unresolvedBecause(format string, args ...any) resolved {
	return resolved{why: fmt.Sprintf(format, args...)}
}

// walker resolves and walks the repository packages of one listing.
type walker struct {
	l       *listing
	repo    map[*types.Package]*typedPkg
	decls   map[*types.Func]*funcNode
	lits    map[litKey]*funcNode
	declOf  map[*types.Var]*funcNode
	assigns map[*types.Var][]assignment
	addr    map[*types.Var]bool
	named   []*types.Named
	impls   map[*types.Func][]*types.Func
	nodes   int
	envs    map[string]*env
	walks   map[walkKey]*walkNode
	onStack map[*funcNode]int
	memo    map[resKey]resolved
	active  map[resKey]int
	cut     int
	funcIDs map[*types.Func]int
	starts  []*types.Func
}

// litKey names a function literal in one package: the variants of a package a listing holds share
// the parsed files of their common sources.
type litKey struct {
	pkg *typedPkg
	lit *ast.FuncLit
}

type resKey struct {
	kind byte
	v    *types.Var
	node *funcNode
	pkg  *typedPkg
	expr ast.Expr
	env  *env
	idx  int
}

// Guards for values that recurse through ever new contexts: deeper than these, the walk and the
// resolver stop and say so, which fails the row that needs the answer.
const (
	maxReentry      = 4
	maxResolveDepth = 200
)

func (w *walker) funcID(fn *types.Func) int {
	id, ok := w.funcIDs[fn]
	if !ok {
		id = len(w.funcIDs) + 1
		w.funcIDs[fn] = id
	}
	return id
}

func envID(e *env) int {
	if e == nil {
		return 0
	}
	return e.id
}

func (w *walker) valueKey(v value) string {
	switch {
	case v.fn != nil:
		return "F" + strconv.Itoa(w.funcID(v.fn))
	case v.lit != nil:
		return fmt.Sprintf("L%d@%d", v.lit.id, envID(v.env))
	case v.made != nil:
		return fmt.Sprintf("M%d@%d@%d", w.funcID(v.made), v.call.Pos(), envID(v.env))
	}
	return "O"
}

// merge adds from's values that into lacks, and keeps into's first reason.
func (w *walker) merge(into *resolved, from resolved) {
	for _, v := range from.vals {
		key := w.valueKey(v)
		if !slices.ContainsFunc(into.vals, func(have value) bool { return w.valueKey(have) == key }) {
			into.vals = append(into.vals, v)
		}
	}
	if into.why == "" {
		into.why = from.why
	}
}

// intern gives the one env of a node with these bindings, parent and openness.
func (w *walker) intern(node *funcNode, bind map[*types.Var]resolved, parent *env, open bool) *env {
	var key strings.Builder
	fmt.Fprintf(&key, "%d|%d|%t", node.id, envID(parent), open)
	if node.sig != nil && len(bind) > 0 {
		vars := []*types.Var{node.sig.Recv()}
		for i := range node.sig.Params().Len() {
			vars = append(vars, node.sig.Params().At(i))
		}
		for i, v := range vars {
			b, ok := bind[v]
			if v == nil || !ok {
				continue
			}
			keys := make([]string, 0, len(b.vals))
			for _, value := range b.vals {
				keys = append(keys, w.valueKey(value))
			}
			slices.Sort(keys)
			fmt.Fprintf(&key, "|%d=%s!%s", i, strings.Join(keys, ","), b.why)
		}
	}
	if e := w.envs[key.String()]; e != nil {
		return e
	}
	e := &env{id: len(w.envs) + 1, node: node, bind: bind, parent: parent, open: open}
	w.envs[key.String()] = e
	return e
}

// envFor is the env of node n in the chain of base, or, where the chain does not hold it, an env
// with no bindings whose parents are found the same way.
func (w *walker) envFor(n *funcNode, base *env) *env {
	if n == nil {
		return nil
	}
	for e := base; e != nil; e = e.parent {
		if e.node == n {
			return e
		}
	}
	return w.intern(n, nil, w.envFor(n.outer, base), false)
}

// memoized computes a resolution once for its key. A key met again while it is being computed is
// a cycle, which adds nothing; a result that a cycle through an outer key cut short is not kept.
func (w *walker) memoized(key resKey, compute func() resolved) resolved {
	if r, ok := w.memo[key]; ok {
		return r
	}
	if depth, ok := w.active[key]; ok {
		w.cut = min(w.cut, depth)
		return resolved{}
	}
	if len(w.active) >= maxResolveDepth {
		return unresolvedBecause("its value is built through more steps than the resolver follows")
	}
	depth := len(w.active)
	w.active[key] = depth
	outer := w.cut
	w.cut = math.MaxInt
	r := compute()
	delete(w.active, key)
	if w.cut >= depth {
		w.memo[key] = r
	}
	w.cut = min(outer, w.cut)
	return r
}

// resolve gives every value a function-typed or *nats.Conn expression can hold, by the rules of
// scripts/e2e/docs/envoy-role-proof.md's clock section, in the context en of the body that holds
// it, of package p.
func (w *walker) resolve(e ast.Expr, en *env, p *typedPkg) resolved {
	info := p.info
	switch x := ast.Unparen(e).(type) {
	case *ast.FuncLit:
		node := w.lits[litKey{p, x}]
		if node == nil {
			return unresolvedBecause("a function literal the type checker did not read")
		}
		return resolved{vals: []value{{lit: node, env: w.envFor(node.outer, en)}}}
	case *ast.Ident:
		return w.resolveObject(info.Uses[x], x.Name, en)
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			switch sel.Kind() {
			case types.FieldVal:
				return w.resolveVar(sel.Obj().(*types.Var), en)
			default:
				return w.methodValues(sel.Obj().(*types.Func), types.IsInterface(sel.Recv()))
			}
		}
		return w.resolveObject(info.Uses[x.Sel], types.ExprString(x), en)
	case *ast.IndexExpr, *ast.IndexListExpr:
		var base ast.Expr
		if ix, ok := x.(*ast.IndexExpr); ok {
			base = ix.X
		} else {
			base = x.(*ast.IndexListExpr).X
		}
		if id := funcIdent(base); id != nil {
			if _, instance := info.Instances[id]; instance {
				return w.resolve(base, en, p)
			}
		}
		return unresolvedBecause("an index expression into a slice or map of functions")
	case *ast.CallExpr:
		return w.resolveResult(x, 0, en, p)
	case *ast.TypeAssertExpr:
		return unresolvedBecause("a type assertion")
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return unresolvedBecause("a value received from a channel")
		}
	case *ast.StarExpr:
		return unresolvedBecause("a value read through a pointer")
	}
	return unresolvedBecause("%s, which no rule of the resolver reads", types.ExprString(e))
}

func funcIdent(expr ast.Expr) *ast.Ident {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

func (w *walker) resolveObject(obj types.Object, name string, en *env) resolved {
	switch obj := obj.(type) {
	case *types.Func:
		return w.methodValues(obj, false)
	case *types.Var:
		return w.resolveVar(obj, en)
	case *types.Nil:
		return resolved{}
	}
	return unresolvedBecause("%s names no function or variable the type checker read", name)
}

// methodValues is a function or method, or, for a method of an interface the repository declares,
// each method of the loaded packages' types that implement it.
func (w *walker) methodValues(m *types.Func, viaInterface bool) resolved {
	m = m.Origin()
	if !viaInterface || !w.inRepo(m.Pkg()) {
		return resolved{vals: []value{{fn: m}}}
	}
	impls := w.implementations(m)
	if len(impls) == 0 {
		return unresolvedBecause("no type of the loaded packages implements %s", funcLabel(m))
	}
	var out resolved
	for _, impl := range impls {
		out.vals = append(out.vals, value{fn: impl})
	}
	return out
}

// implementations are the methods of each repository named type T or *T of the loaded packages
// that implements the interface m belongs to; a generic type counts where it has a method of m's
// name, since an instance of it may implement the interface.
func (w *walker) implementations(m *types.Func) []*types.Func {
	if impls, ok := w.impls[m]; ok {
		return impls
	}
	var out []*types.Func
	if recv := m.Type().(*types.Signature).Recv(); recv != nil {
		if iface, ok := recv.Type().Underlying().(*types.Interface); ok {
			for _, named := range w.named {
				var obj types.Object
				if named.TypeParams().Len() > 0 {
					obj, _, _ = types.LookupFieldOrMethod(types.NewPointer(named), false, m.Pkg(), m.Name())
				} else {
					for _, t := range []types.Type{named, types.NewPointer(named)} {
						if types.Implements(t, iface) {
							obj, _, _ = types.LookupFieldOrMethod(t, false, m.Pkg(), m.Name())
							break
						}
					}
				}
				if f, ok := obj.(*types.Func); ok && !slices.Contains(out, f.Origin()) {
					out = append(out, f.Origin())
				}
			}
		}
	}
	w.impls[m] = out
	return out
}

func (w *walker) isParam(node *funcNode, v *types.Var) bool {
	if node.sig == nil {
		return false
	}
	if node.sig.Recv() == v {
		return true
	}
	for i := range node.sig.Params().Len() {
		if node.sig.Params().At(i) == v {
			return true
		}
	}
	return false
}

// resolveVar resolves a variable: a field or a package-level variable through every assignment
// to it in the loaded packages, a parameter through its binding, and a local through every
// assignment to it.
func (w *walker) resolveVar(v *types.Var, en *env) resolved {
	if !w.inRepo(v.Pkg()) {
		return resolved{vals: []value{{outside: true}}}
	}
	if v.IsField() || v.Parent() == v.Pkg().Scope() {
		return w.resolveAssigned(v.Origin(), en)
	}
	node := w.declOf[v]
	if node == nil {
		return unresolvedBecause("%s has no declaration the resolver read", v.Name())
	}
	e := w.envFor(node, en)
	var out resolved
	if w.isParam(node, v) {
		switch b, ok := e.bind[v]; {
		case ok:
			out = b
		case e.open:
			out = resolved{vals: []value{{outside: true}}}
		default:
			out = unresolvedBecause("the parameter %s is bound to no argument where its value is read", v.Name())
		}
		if len(w.assigns[v]) == 0 && !w.addr[v] {
			return out
		}
	}
	w.merge(&out, w.resolveAssigned(v, e))
	return out
}

func (w *walker) resolveAssigned(v *types.Var, en *env) resolved {
	return w.memoized(resKey{kind: 'a', v: v, env: en}, func() resolved {
		if w.addr[v] {
			return unresolvedBecause("the address of %s is taken", v.Name())
		}
		var out resolved
		for _, a := range w.assigns[v] {
			ae := w.envFor(a.node, en)
			switch {
			case a.why != "":
				w.merge(&out, resolved{why: a.why})
			case a.rng:
				w.merge(&out, w.elements(a.expr, ae, a.pkg, a.key))
			case a.index >= 0:
				w.merge(&out, w.resolveResult(a.expr.(*ast.CallExpr), a.index, ae, a.pkg))
			case tracked(v.Type()):
				w.merge(&out, w.resolve(a.expr, ae, a.pkg))
			}
		}
		return out
	})
}

// resolveResult resolves result index idx of a call: through each return of a repository
// callee, resolved with its parameters bound to the call's arguments, and as a value made outside
// the repository for a callee outside it.
func (w *walker) resolveResult(call *ast.CallExpr, idx int, en *env, p *typedPkg) resolved {
	return w.memoized(resKey{kind: 'r', pkg: p, expr: call, env: en, idx: idx}, func() resolved {
		tv := p.info.Types[call.Fun]
		switch {
		case tv.IsType():
			if len(call.Args) == 1 && idx == 0 {
				return w.resolve(call.Args[0], en, p)
			}
			return unresolvedBecause("a conversion")
		case tv.IsBuiltin():
			return unresolvedBecause("a result of the builtin %s", types.ExprString(call.Fun))
		}
		callees := w.resolve(call.Fun, en, p)
		out := resolved{why: callees.why}
		for _, v := range callees.vals {
			switch {
			case v.fn != nil && w.decls[v.fn] != nil:
				node := w.decls[v.fn]
				w.merge(&out, w.returns(node, w.bindEnv(node, call, en, p, nil), idx))
			case v.fn != nil:
				w.merge(&out, resolved{vals: []value{{made: v.fn, call: call, env: en, pkg: p}}})
			case v.lit != nil:
				w.merge(&out, w.returns(v.lit, w.bindEnv(v.lit, call, en, p, v.env), idx))
			default:
				w.merge(&out, resolved{vals: []value{{outside: true}}})
			}
		}
		return out
	})
}

// returns resolves result idx of every return of a body's own, closures inside it left out.
func (w *walker) returns(node *funcNode, en *env, idx int) resolved {
	return w.memoized(resKey{kind: 'R', node: node, env: en, idx: idx}, func() resolved {
		var out resolved
		if node.sig == nil || idx >= node.sig.Results().Len() {
			return unresolvedBecause("a result the type checker did not read")
		}
		for _, ret := range node.returns {
			switch {
			case len(ret.Results) == 0:
				w.merge(&out, w.resolveVar(node.sig.Results().At(idx), en))
			case len(ret.Results) == node.sig.Results().Len():
				w.merge(&out, w.resolve(ret.Results[idx], en, node.pkg))
			default:
				if call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
					w.merge(&out, w.resolveResult(call, idx, en, node.pkg))
				}
			}
		}
		return out
	})
}

// elements resolves the elements, or with key the keys, of a ranged expression: a composite
// literal, an append, a bound variadic parameter, or a local whose every assignment is one of
// these.
func (w *walker) elements(x ast.Expr, en *env, p *typedPkg, key bool) resolved {
	x = ast.Unparen(x)
	if t := p.info.TypeOf(x); t != nil {
		switch t.Underlying().(type) {
		case *types.Chan:
			return unresolvedBecause("a value received from a channel")
		case *types.Signature:
			return unresolvedBecause("a value a range over a function yields")
		}
	}
	switch x := x.(type) {
	case *ast.CompositeLit:
		var out resolved
		for _, elt := range x.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
				if key {
					elt = kv.Key
				}
			}
			w.merge(&out, w.resolve(elt, en, p))
		}
		return out
	case *ast.CallExpr:
		if id, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && len(x.Args) > 0 {
			if b, ok := p.info.Uses[id].(*types.Builtin); ok && b.Name() == "append" {
				out := w.elements(x.Args[0], en, p, key)
				for i, arg := range x.Args[1:] {
					if x.Ellipsis.IsValid() && i == len(x.Args)-2 {
						w.merge(&out, w.elements(arg, en, p, key))
					} else {
						w.merge(&out, w.resolve(arg, en, p))
					}
				}
				return out
			}
		}
	case *ast.Ident:
		v, ok := p.info.Uses[x].(*types.Var)
		if !ok || !w.inRepo(v.Pkg()) {
			break
		}
		node := w.declOf[v]
		if node == nil {
			break
		}
		e := w.envFor(node, en)
		if w.isParam(node, v) {
			if node.sig.Variadic() && node.sig.Params().At(node.sig.Params().Len()-1) == v {
				if b, ok := e.bind[v]; ok {
					return b
				}
				if e.open {
					return resolved{vals: []value{{outside: true}}}
				}
				return unresolvedBecause("the parameter %s is bound to no argument where its elements are read", v.Name())
			}
			break
		}
		if w.addr[v] {
			return unresolvedBecause("the address of %s is taken", v.Name())
		}
		return w.memoized(resKey{kind: 'e', v: v, env: e, idx: boolIndex(key)}, func() resolved {
			var out resolved
			for _, a := range w.assigns[v] {
				if a.index >= 0 || a.rng || a.why != "" {
					w.merge(&out, unresolvedBecause("%s gets elements the resolver cannot list", v.Name()))
					continue
				}
				w.merge(&out, w.elements(a.expr, w.envFor(a.node, e), a.pkg, key))
			}
			return out
		})
	}
	return unresolvedBecause("a range over %s, whose elements the resolver cannot list", types.ExprString(x))
}

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// bindEnv binds each function-typed or *nats.Conn parameter of a callee, and a receiver of such a
// type, to the call's argument resolved in the caller's context; a variadic parameter is bound to
// each of its arguments.
func (w *walker) bindEnv(node *funcNode, call *ast.CallExpr, en *env, p *typedPkg, parent *env) *env {
	if node.sig == nil {
		return w.intern(node, nil, parent, false)
	}
	bind := map[*types.Var]resolved{}
	args := call.Args
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s := p.info.Selections[sel]; s != nil {
			recv := node.sig.Recv()
			switch s.Kind() {
			case types.MethodVal:
				if recv != nil && tracked(recv.Type()) && !types.IsInterface(s.Recv()) {
					bind[recv] = w.resolve(sel.X, en, p)
				}
			case types.MethodExpr:
				if len(args) > 0 {
					if recv != nil && tracked(recv.Type()) {
						bind[recv] = w.resolve(args[0], en, p)
					}
					args = args[1:]
				}
			}
		}
	}
	params := node.sig.Params()
	for i := range params.Len() {
		v := params.At(i)
		if node.sig.Variadic() && i == params.Len()-1 {
			slice, ok := v.Type().Underlying().(*types.Slice)
			if !ok || !tracked(slice.Elem()) {
				continue
			}
			var b resolved
			switch {
			case call.Ellipsis.IsValid() && i < len(args):
				b = w.elements(args[i], en, p, false)
			case i < len(args):
				for _, arg := range args[i:] {
					w.merge(&b, w.resolve(arg, en, p))
				}
			}
			bind[v] = b
			continue
		}
		if !tracked(v.Type()) {
			continue
		}
		switch {
		case len(args) == 1 && params.Len() > 1:
			if inner, ok := ast.Unparen(args[0]).(*ast.CallExpr); ok {
				bind[v] = w.resolveResult(inner, i, en, p)
			}
		case i < len(args):
			bind[v] = w.resolve(args[i], en, p)
		}
	}
	return w.intern(node, bind, parent, false)
}
