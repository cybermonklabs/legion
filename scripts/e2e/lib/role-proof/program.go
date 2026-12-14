//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// natsPath is the NATS client's import path; jetstream and its other packages are below it.
const natsPath = "github.com/nats-io/nats.go"

// funcNode is one function body of a repository package: a declaration, a literal, or the
// package-level variable initializers of one package, which run as one body before main.
type funcNode struct {
	id      int
	pkg     *typedPkg
	decl    *ast.FuncDecl
	lit     *ast.FuncLit
	specs   []*ast.ValueSpec
	body    *ast.BlockStmt
	sig     *types.Signature
	outer   *funcNode
	results []*node
	tmpl    *template
}

// holder is the declaration whose body holds the node, nil for a literal at package level and for
// a package's initializers.
func (n *funcNode) holder() *ast.FuncDecl {
	for n.decl == nil && n.outer != nil {
		n = n.outer
	}
	return n.decl
}

func (n *funcNode) describe(fset *token.FileSet) string {
	switch {
	case n.decl != nil:
		return funcKey(n.decl)
	case n.lit != nil:
		at := fset.Position(n.lit.Pos())
		return fmt.Sprintf("the function literal at %s:%d", at.Filename, at.Line)
	}
	return "the package-level variable initializers of " + n.pkg.id
}

// node is an abstract location: a variable or a field (one for every value of the struct type),
// a function's result, the elements of every slice, array, map or channel of one element type, or
// the result of one call.
type node struct {
	id  int
	typ types.Type
}

type objKind int

const (
	objFunc objKind = iota
	objLit
	objMade
	objConn
	objUnknown
)

// object is a value the analysis follows: a function or method, a function literal, a value code
// outside the repository made (the function that made it, if one did), a NATS connection (its
// Connect call), or a value whose origin the walk cannot see (why).
type object struct {
	kind objKind
	fn   *types.Func
	lit  *funcNode
	site *callSite
	why  string
}

type objKey struct {
	kind objKind
	fn   *types.Func
	lit  *funcNode
	site *callSite
	why  string
}

// source is where a value comes from: a node, or one object.
type source struct {
	node *node
	obj  *object
}

type flow struct {
	from source
	to   *node
}

// conversion is a value of a concrete type that a body converts to an interface.
type conversion struct {
	typ, iface types.Type
}

// methodValue is a method value taken from an interface value: every method of that name of each
// type the reach converts to an interface it implements.
type methodValue struct {
	node   *node
	iface  types.Type
	method *types.Func
}

// template is what one body contributes once it is reached; a body's template is the same in
// every test, since the analysis keeps no calling context.
type template struct {
	flows   []flow
	calls   []*callSite
	convs   []conversion
	mvals   []methodValue
	uses    []*funcNode
	starts  []*types.Func
	escapes []source
	items   []item
}

// callSite is one call: what its callee can be, a call through an interface's method, its
// receiver and arguments, and the nodes that receive its results.
type callSite struct {
	holder   *funcNode
	call     *ast.CallExpr
	callee   []source
	iface    types.Type
	method   *types.Func
	recv     []source
	recvExpr ast.Expr
	argExprs []ast.Expr
	args     [][]source
	argElems []*node
	results  []*node
	resElems []*node
	sig      *types.Signature
}

type litKey struct {
	pkg *typedPkg
	lit *ast.FuncLit
}

// program is what the analysis reads of one listing's repository packages: every function body,
// its template once built, and the nodes and objects they share.
type program struct {
	l       *listing
	fset    *token.FileSet
	repo    map[*types.Package]*typedPkg
	decls   map[*types.Func]*funcNode
	lits    map[litKey]*funcNode
	bodies  map[*typedPkg][]*funcNode
	roots   map[*typedPkg][]*funcNode
	addr    map[*types.Var]bool
	vars    map[*types.Var]*node
	elems   map[string]*node
	objects map[objKey]*object
	sites   map[*ast.CallExpr]*callSite
	reaches map[*funcNode]bool
	nodes   int
	funcs   int
}

// newProgram indexes every repository package the listing type-checked: each function body, the
// package-level initializers of each package, its init functions, and each variable whose address
// is taken.
func newProgram(l *listing) *program {
	p := &program{
		l:       l,
		fset:    l.r.fset,
		repo:    map[*types.Package]*typedPkg{},
		decls:   map[*types.Func]*funcNode{},
		lits:    map[litKey]*funcNode{},
		bodies:  map[*typedPkg][]*funcNode{},
		roots:   map[*typedPkg][]*funcNode{},
		addr:    map[*types.Var]bool{},
		vars:    map[*types.Var]*node{},
		elems:   map[string]*node{},
		objects: map[objKey]*object{},
		sites:   map[*ast.CallExpr]*callSite{},
	}
	ids := slices.Sorted(maps.Keys(l.typed))
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil {
			p.repo[t.types] = t
		}
	}
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil {
			p.index(t)
		}
	}
	return p
}

func (p *program) inRepo(pkg *types.Package) bool { return pkg != nil && p.repo[pkg] != nil }

func (p *program) newFunc(t *typedPkg, outer *funcNode) *funcNode {
	p.funcs++
	return &funcNode{id: p.funcs, pkg: t, outer: outer}
}

func (p *program) index(t *typedPkg) {
	info := t.info
	initializers := p.newFunc(t, nil)
	for _, f := range t.files {
		for _, declared := range f.Decls {
			if gen, ok := declared.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				for _, spec := range gen.Specs {
					initializers.specs = append(initializers.specs, spec.(*ast.ValueSpec))
				}
			}
		}
		var funcs []*funcNode
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				switch stack[len(stack)-1].(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					funcs = funcs[:len(funcs)-1]
				}
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, n)
			var outer *funcNode
			if len(funcs) > 0 {
				outer = funcs[len(funcs)-1]
			}
			switch x := n.(type) {
			case *ast.FuncDecl:
				node := p.newFunc(t, nil)
				node.decl, node.body = x, x.Body
				if fn, ok := info.Defs[x.Name].(*types.Func); ok {
					node.sig, _ = fn.Type().(*types.Signature)
					if x.Body != nil {
						p.decls[fn] = node
						p.bodies[t] = append(p.bodies[t], node)
						if x.Recv == nil && x.Name.Name == "init" {
							p.roots[t] = append(p.roots[t], node)
						}
					}
				}
				p.setResults(node)
				funcs = append(funcs, node)
			case *ast.FuncLit:
				node := p.newFunc(t, outer)
				if outer == nil {
					node.outer = initializers
				}
				node.lit, node.body = x, x.Body
				node.sig, _ = info.TypeOf(x).(*types.Signature)
				p.lits[litKey{t, x}] = node
				p.setResults(node)
				funcs = append(funcs, node)
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					if v := addressed(info, x.X); v != nil {
						p.addr[v] = true
					}
				}
			case *ast.SelectorExpr:
				// A pointer method called on an addressable variable takes its address.
				if sel := info.Selections[x]; sel != nil && sel.Kind() == types.MethodVal {
					if recv := sel.Obj().Type().(*types.Signature).Recv(); recv != nil {
						if _, pointer := recv.Type().(*types.Pointer); pointer {
							if _, already := types.Unalias(info.TypeOf(x.X)).(*types.Pointer); !already {
								if v := addressed(info, x.X); v != nil {
									p.addr[v] = true
								}
							}
						}
					}
				}
			}
			return true
		})
	}
	p.bodies[t] = append(p.bodies[t], initializers)
	p.roots[t] = append(p.roots[t], initializers)
}

// addressed is the variable or field an & or an implicit address names.
func addressed(info *types.Info, expr ast.Expr) *types.Var {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if v, ok := info.Uses[x].(*types.Var); ok {
			return v.Origin()
		}
		if v, ok := info.Defs[x].(*types.Var); ok {
			return v
		}
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			if sel.Kind() == types.FieldVal {
				return sel.Obj().(*types.Var).Origin()
			}
			return nil
		}
		if v, ok := info.Uses[x.Sel].(*types.Var); ok {
			return v.Origin()
		}
	}
	return nil
}

// setResults gives a body one node for each result of a tracked type: its named result variable,
// or a node of its own.
func (p *program) setResults(n *funcNode) {
	if n.sig == nil {
		return
	}
	results := n.sig.Results()
	n.results = make([]*node, results.Len())
	for i := range results.Len() {
		v := results.At(i)
		if !p.tracked(v.Type()) {
			continue
		}
		if v.Name() != "" && v.Name() != "_" {
			n.results[i] = p.varNode(v)
		} else {
			n.results[i] = p.newNode(v.Type())
		}
	}
}

func (p *program) newNode(t types.Type) *node {
	p.nodes++
	return &node{id: p.nodes, typ: t}
}

func (p *program) varNode(v *types.Var) *node {
	n, ok := p.vars[v]
	if !ok {
		n = p.newNode(v.Type())
		p.vars[v] = n
	}
	return n
}

// elemNode is the node of every element of a container whose elements are of type elem, when the
// analysis follows that type.
func (p *program) elemNode(elem types.Type) *node {
	if elem == nil || !p.tracked(elem) {
		return nil
	}
	key := types.TypeString(elem, nil)
	n, ok := p.elems[key]
	if !ok {
		n = p.newNode(elem)
		p.elems[key] = n
	}
	return n
}

// containerElem is the element type of a slice, array, pointer to array, map or channel type.
func containerElem(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return u.Elem()
	case *types.Array:
		return u.Elem()
	case *types.Map:
		return u.Elem()
	case *types.Chan:
		return u.Elem()
	case *types.Pointer:
		if a, ok := u.Elem().Underlying().(*types.Array); ok {
			return a.Elem()
		}
	}
	return nil
}

func (p *program) obj(k objKey) *object {
	o, ok := p.objects[k]
	if !ok {
		o = &object{kind: k.kind, fn: k.fn, lit: k.lit, site: k.site, why: k.why}
		p.objects[k] = o
	}
	return o
}

func (p *program) funcObj(fn *types.Func) *object {
	return p.obj(objKey{kind: objFunc, fn: fn.Origin()})
}
func (p *program) litObj(n *funcNode) *object  { return p.obj(objKey{kind: objLit, lit: n}) }
func (p *program) made(fn *types.Func) *object { return p.obj(objKey{kind: objMade, fn: fn}) }
func (p *program) conn(site *callSite) *object { return p.obj(objKey{kind: objConn, site: site}) }

func (p *program) unknown(pos token.Pos, format string, args ...any) *object {
	why := fmt.Sprintf(format, args...)
	if pos.IsValid() {
		at := p.fset.Position(pos)
		why += fmt.Sprintf(" (%s:%d)", at.Filename, at.Line)
	}
	return p.obj(objKey{kind: objUnknown, why: why})
}

// isFunc reports whether values of the type are functions.
func isFunc(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

// isNATS reports whether the type is one of the NATS client's, a pointer to one included.
func isNATS(t types.Type) bool {
	named, ok := types.Unalias(derefType(t)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	path := named.Obj().Pkg().Path()
	return path == natsPath || strings.HasPrefix(path, natsPath+"/")
}

func isNATSConn(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == natsPath && n.Obj().Name() == "Conn"
}

// repoInterface reports whether the type is an interface the repository declares.
func (p *program) repoInterface(t types.Type) bool {
	if t == nil {
		return false
	}
	if _, param := types.Unalias(t).(*types.TypeParam); param {
		return false
	}
	iface, ok := t.Underlying().(*types.Interface)
	if !ok {
		return false
	}
	if named, ok := types.Unalias(t).(*types.Named); ok {
		return p.inRepo(named.Obj().Pkg())
	}
	for i := range iface.NumMethods() {
		if p.inRepo(iface.Method(i).Pkg()) {
			return true
		}
	}
	return false
}

// tracked reports whether the analysis follows values of the type: functions, the NATS client's
// values, and values of interfaces the repository declares.
func (p *program) tracked(t types.Type) bool {
	return isFunc(t) || isNATS(t) || p.repoInterface(t)
}

func derefType(t types.Type) types.Type {
	if t == nil {
		return types.Typ[types.Invalid]
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

// template builds a body's template once.
func (p *program) template(n *funcNode) *template {
	if n.tmpl != nil {
		return n.tmpl
	}
	g := &generator{p: p, fn: n, info: n.pkg.info, t: &template{}, called: map[ast.Node]bool{}}
	n.tmpl = g.t
	if n.body != nil {
		ast.Inspect(n.body, g.visit)
	}
	for _, spec := range n.specs {
		ast.Inspect(spec, g.visit)
	}
	return g.t
}

type generator struct {
	p      *program
	fn     *funcNode
	info   *types.Info
	t      *template
	called map[ast.Node]bool
}

func (g *generator) flowAll(from []source, to *node) {
	if to == nil {
		return
	}
	for _, src := range from {
		g.t.flows = append(g.t.flows, flow{from: src, to: to})
	}
}

func (g *generator) visit(n ast.Node) bool {
	info := g.info
	switch x := n.(type) {
	case *ast.FuncLit:
		if lit := g.p.lits[litKey{g.fn.pkg, x}]; lit != nil && !g.called[x] {
			g.t.uses = append(g.t.uses, lit)
		}
		return false
	case *ast.CallExpr:
		markCalled(g.called, x.Fun)
		tv := info.Types[x.Fun]
		switch {
		case tv.IsType():
			if len(x.Args) == 1 {
				g.convert(x.Args[0], tv.Type)
			}
		case tv.IsBuiltin():
			g.builtin(x)
		default:
			g.site(x)
		}
	case *ast.Ident:
		obj := info.Uses[x]
		if obj == nil {
			break
		}
		if kind := markerKind(obj); kind >= 0 {
			g.t.items = append(g.t.items, item{kind: kind, pos: x.Pos(), text: obj.Pkg().Name() + "." + obj.Name(), in: g.fn.holder()})
		}
		if fn, ok := obj.(*types.Func); ok && !g.called[x] {
			if node := g.p.decls[fn.Origin()]; node != nil {
				g.t.uses = append(g.t.uses, node)
			} else if isSynctestStart(fn) {
				g.t.starts = append(g.t.starts, fn)
			}
		}
	case *ast.TypeAssertExpr:
		if x.Type != nil {
			g.flowAll([]source{{obj: g.p.unknown(x.Pos(), "elements of a type assertion's container")}}, g.p.elemNode(containerElem(info.TypeOf(x))))
		}
	case *ast.TypeSwitchStmt:
		// Each clause's variable holds what the switched value held, which the walk cannot see.
		for _, clause := range x.Body.List {
			v, ok := info.Implicits[clause].(*types.Var)
			if !ok {
				continue
			}
			unknown := []source{{obj: g.p.unknown(clause.Pos(), "a type switch's value")}}
			if g.p.tracked(v.Type()) {
				g.flowAll(unknown, g.p.varNode(v))
			}
			g.flowAll(unknown, g.p.elemNode(containerElem(v.Type())))
		}
	case *ast.AssignStmt:
		if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
			break
		}
		if len(x.Lhs) == len(x.Rhs) {
			for i := range x.Lhs {
				g.store(x.Lhs[i], g.src(x.Rhs[i]))
				g.convert(x.Rhs[i], info.TypeOf(x.Lhs[i]))
			}
			break
		}
		switch rhs := ast.Unparen(x.Rhs[0]).(type) {
		case *ast.CallExpr:
			for i, lhs := range x.Lhs {
				g.store(lhs, g.result(rhs, i))
			}
		default:
			g.store(x.Lhs[0], g.src(rhs))
		}
	case *ast.ValueSpec:
		for i, name := range x.Names {
			v, ok := info.Defs[name].(*types.Var)
			if !ok {
				continue
			}
			switch {
			case len(x.Values) == len(x.Names):
				g.store(name, g.src(x.Values[i]))
				g.convert(x.Values[i], v.Type())
			case len(x.Values) == 1:
				if call, ok := ast.Unparen(x.Values[0]).(*ast.CallExpr); ok {
					g.store(name, g.result(call, i))
				} else if i == 0 {
					g.store(name, g.src(x.Values[0]))
				}
			}
		}
	case *ast.RangeStmt:
		g.rangeStores(x)
	case *ast.ReturnStmt:
		if g.fn.sig == nil {
			break
		}
		results := g.fn.sig.Results()
		switch {
		case len(x.Results) == results.Len():
			for i, result := range x.Results {
				g.flowAll(g.src(result), g.fn.results[i])
				g.convert(result, results.At(i).Type())
			}
		case len(x.Results) == 1:
			if call, ok := ast.Unparen(x.Results[0]).(*ast.CallExpr); ok {
				for i := range results.Len() {
					g.flowAll(g.result(call, i), g.fn.results[i])
				}
			}
		}
	case *ast.CompositeLit:
		g.composite(x)
	case *ast.SendStmt:
		ch := info.TypeOf(x.Chan)
		g.flowAll(g.src(x.Value), g.p.elemNode(containerElem(ch)))
		if elem := containerElem(ch); elem != nil {
			g.convert(x.Value, elem)
		}
	}
	return true
}

// store records the values an assignment's left side receives. A store through a pointer needs
// nothing: the variable it reaches had its address taken, and a read of it does not resolve.
func (g *generator) store(lhs ast.Expr, from []source) {
	info := g.info
	switch l := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		v, ok := info.Defs[l].(*types.Var)
		if !ok {
			v, ok = info.Uses[l].(*types.Var)
		}
		if ok && g.p.tracked(v.Type()) {
			g.storeVar(v.Origin(), from)
		}
	case *ast.SelectorExpr:
		if sel := info.Selections[l]; sel != nil {
			if sel.Kind() == types.FieldVal {
				if v := sel.Obj().(*types.Var).Origin(); g.p.tracked(v.Type()) {
					g.storeVar(v, from)
				}
			}
			return
		}
		if v, ok := info.Uses[l.Sel].(*types.Var); ok && g.p.tracked(v.Type()) {
			g.storeVar(v.Origin(), from)
		}
	case *ast.IndexExpr:
		g.flowAll(from, g.p.elemNode(containerElem(info.TypeOf(l.X))))
	}
}

// storeVar stores into a variable or field; one of code outside the repository is read there, so
// what it receives leaves the repository.
func (g *generator) storeVar(v *types.Var, from []source) {
	g.flowAll(from, g.p.varNode(v))
	if !g.p.inRepo(v.Pkg()) {
		g.t.escapes = append(g.t.escapes, from...)
	}
}

func (g *generator) rangeStores(x *ast.RangeStmt) {
	t := g.info.TypeOf(x.X)
	if t == nil {
		return
	}
	switch t.Underlying().(type) {
	case *types.Map:
		if x.Value != nil {
			g.store(x.Value, g.nodeSource(g.p.elemNode(containerElem(t))))
		}
	case *types.Slice, *types.Array, *types.Pointer:
		if x.Value != nil {
			g.store(x.Value, g.nodeSource(g.p.elemNode(containerElem(t))))
		}
	case *types.Chan:
		if x.Key != nil {
			g.store(x.Key, g.nodeSource(g.p.elemNode(containerElem(t))))
		}
	case *types.Signature:
		for _, target := range []ast.Expr{x.Key, x.Value} {
			if target != nil && g.p.tracked(g.info.TypeOf(target)) {
				g.store(target, []source{{obj: g.p.unknown(x.Pos(), "a value a range over a function yields")}})
			}
		}
	}
}

func (g *generator) nodeSource(n *node) []source {
	if n == nil {
		return nil
	}
	return []source{{node: n}}
}

func (g *generator) composite(lit *ast.CompositeLit) {
	info := g.info
	t := info.TypeOf(lit)
	if t == nil {
		return
	}
	switch u := derefType(t).Underlying().(type) {
	case *types.Struct:
		for i, elt := range lit.Elts {
			var field *types.Var
			val := elt
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					field, _ = info.Uses[id].(*types.Var)
				}
				val = kv.Value
			} else if i < u.NumFields() {
				field = u.Field(i)
			}
			if field == nil {
				continue
			}
			g.convert(val, field.Type())
			if g.p.tracked(field.Type()) {
				g.storeVar(field.Origin(), g.src(val))
			}
		}
	case *types.Slice, *types.Array, *types.Map:
		elemType := containerElem(t)
		elem := g.p.elemNode(elemType)
		var keyType types.Type
		if m, ok := u.(*types.Map); ok {
			keyType = m.Key()
		}
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if keyType != nil {
					g.convert(kv.Key, keyType)
				}
				elt = kv.Value
			}
			g.convert(elt, elemType)
			g.flowAll(g.src(elt), elem)
		}
	}
}

func (g *generator) builtin(call *ast.CallExpr) {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "append" || len(call.Args) < 2 || call.Ellipsis.IsValid() {
		return
	}
	elemType := containerElem(g.info.TypeOf(call))
	elem := g.p.elemNode(elemType)
	for _, arg := range call.Args[1:] {
		g.convert(arg, elemType)
		g.flowAll(g.src(arg), elem)
	}
}

// convert records a value of a concrete type that becomes a value of an interface.
func (g *generator) convert(expr ast.Expr, target types.Type) {
	if target == nil {
		return
	}
	if _, param := types.Unalias(target).(*types.TypeParam); param {
		return
	}
	if _, ok := target.Underlying().(*types.Interface); !ok {
		return
	}
	src := g.info.TypeOf(expr)
	if src == nil || types.IsInterface(src) {
		return
	}
	if basic, ok := src.(*types.Basic); ok && basic.Kind() == types.UntypedNil {
		return
	}
	g.t.convs = append(g.t.convs, conversion{typ: src, iface: target})
}

// src is every source of the value of an expression the analysis follows.
func (g *generator) src(e ast.Expr) []source {
	info := g.info
	e = ast.Unparen(e)
	t := info.TypeOf(e)
	switch x := e.(type) {
	case *ast.FuncLit:
		if lit := g.p.lits[litKey{g.fn.pkg, x}]; lit != nil {
			return []source{{obj: g.p.litObj(lit)}}
		}
	case *ast.Ident:
		return g.object(info.Uses[x], x)
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			switch sel.Kind() {
			case types.FieldVal:
				f := sel.Obj().(*types.Var).Origin()
				if !g.p.tracked(f.Type()) {
					return nil
				}
				if !g.p.inRepo(f.Pkg()) {
					if isNATS(f.Type()) {
						// A NATS value read from another one belongs to the same connection.
						return g.src(x.X)
					}
					n := g.p.varNode(f)
					g.t.flows = append(g.t.flows, flow{from: source{obj: g.p.made(nil)}, to: n})
					return []source{{node: n}}
				}
				return []source{{node: g.p.varNode(f)}}
			default:
				m := sel.Obj().(*types.Func)
				if types.IsInterface(sel.Recv()) {
					n := g.p.newNode(t)
					g.t.mvals = append(g.t.mvals, methodValue{node: n, iface: sel.Recv(), method: m})
					if !g.p.inRepo(m.Pkg()) {
						g.t.flows = append(g.t.flows, flow{from: source{obj: g.p.funcObj(m)}, to: n})
					}
					return []source{{node: n}}
				}
				return []source{{obj: g.p.funcObj(m)}}
			}
		}
		return g.object(info.Uses[x.Sel], x.Sel)
	case *ast.IndexExpr, *ast.IndexListExpr:
		var base ast.Expr
		if ix, ok := x.(*ast.IndexExpr); ok {
			base = ix.X
		} else {
			base = x.(*ast.IndexListExpr).X
		}
		if id := funcIdent(base); id != nil {
			if _, instance := info.Instances[id]; instance {
				return g.src(base)
			}
		}
		return g.nodeSource(g.p.elemNode(containerElem(info.TypeOf(base))))
	case *ast.CallExpr:
		return g.result(x, 0)
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			return g.nodeSource(g.p.elemNode(containerElem(info.TypeOf(x.X))))
		}
		return nil
	case *ast.TypeAssertExpr:
		if g.p.tracked(t) {
			return []source{{obj: g.p.unknown(x.Pos(), "a type assertion")}}
		}
		return nil
	case *ast.StarExpr:
		if g.p.tracked(t) {
			return []source{{obj: g.p.unknown(x.Pos(), "a value read through a pointer")}}
		}
		return nil
	case *ast.CompositeLit, *ast.BasicLit, *ast.BinaryExpr, *ast.SliceExpr, *ast.KeyValueExpr:
		return nil
	}
	if g.p.tracked(t) {
		return []source{{obj: g.p.unknown(e.Pos(), "%s, which no rule of the resolver reads", types.ExprString(e))}}
	}
	return nil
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

func (g *generator) object(obj types.Object, id *ast.Ident) []source {
	switch obj := obj.(type) {
	case *types.Func:
		return []source{{obj: g.p.funcObj(obj)}}
	case *types.Var:
		if !g.p.tracked(obj.Type()) {
			return nil
		}
		v := obj.Origin()
		if !g.p.inRepo(v.Pkg()) {
			n := g.p.varNode(v)
			g.t.flows = append(g.t.flows, flow{from: source{obj: g.p.made(nil)}, to: n})
			return []source{{node: n}}
		}
		if g.p.addr[v] {
			return []source{{obj: g.p.unknown(id.Pos(), "%s, whose address is taken", v.Name())}}
		}
		return []source{{node: g.p.varNode(v)}}
	}
	return nil
}

// result is the source of result i of a call.
func (g *generator) result(call *ast.CallExpr, i int) []source {
	tv := g.info.Types[call.Fun]
	switch {
	case tv.IsType():
		if i == 0 && len(call.Args) == 1 {
			return g.src(call.Args[0])
		}
		return nil
	case tv.IsBuiltin():
		return nil
	}
	s := g.site(call)
	if i < len(s.results) && s.results[i] != nil {
		return []source{{node: s.results[i]}}
	}
	return nil
}

// site builds a call's site once, with its callee, receiver and arguments.
func (g *generator) site(call *ast.CallExpr) *callSite {
	if s := g.p.sites[call]; s != nil {
		return s
	}
	info := g.info
	s := &callSite{holder: g.fn, call: call}
	g.p.sites[call] = s
	g.t.calls = append(g.t.calls, s)
	args := call.Args
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if sl := info.Selections[sel]; sl != nil && sl.Kind() != types.FieldVal {
			m := sl.Obj().(*types.Func)
			s.sig, _ = m.Type().(*types.Signature)
			if sl.Kind() == types.MethodVal {
				s.recvExpr = sel.X
			} else if len(args) > 0 {
				s.recvExpr, args = args[0], args[1:]
			}
			if types.IsInterface(sl.Recv()) {
				s.iface, s.method = sl.Recv(), m
				if !g.p.inRepo(m.Pkg()) {
					s.callee = []source{{obj: g.p.funcObj(m)}}
				}
			} else {
				s.callee = []source{{obj: g.p.funcObj(m)}}
			}
			if s.recvExpr != nil {
				s.recv = g.src(s.recvExpr)
			}
		}
	}
	if s.sig == nil {
		if tv := info.Types[call.Fun]; tv.Type != nil {
			s.sig, _ = tv.Type.Underlying().(*types.Signature)
		}
	}
	if s.callee == nil && s.iface == nil {
		s.callee = g.src(call.Fun)
		if len(s.callee) == 0 && !g.p.tracked(info.TypeOf(call.Fun)) {
			s.callee = []source{{obj: g.p.unknown(call.Pos(), "a callee the type checker gave no function type")}}
		}
	}
	s.argExprs = args
	s.args = make([][]source, len(args))
	s.argElems = make([]*node, len(args))
	for i, arg := range args {
		at := info.TypeOf(arg)
		if g.p.tracked(at) {
			s.args[i] = g.src(arg)
		}
		s.argElems[i] = g.p.elemNode(containerElem(at))
	}
	if s.sig != nil {
		params := s.sig.Params()
		for i, arg := range args {
			var pt types.Type
			switch {
			case s.sig.Variadic() && i >= params.Len()-1:
				last := params.At(params.Len() - 1).Type()
				if call.Ellipsis.IsValid() {
					pt = last
				} else {
					pt = containerElem(last)
				}
			case i < params.Len():
				pt = params.At(i).Type()
			}
			g.convert(arg, pt)
		}
		results := s.sig.Results()
		s.results = make([]*node, results.Len())
		s.resElems = make([]*node, results.Len())
		for i := range results.Len() {
			rt := results.At(i).Type()
			if g.p.tracked(rt) {
				s.results[i] = g.p.newNode(rt)
			}
			s.resElems[i] = g.p.elemNode(containerElem(rt))
		}
	}
	return s
}

// mayStartBubble reports whether a body, or what it names or calls directly, transitively, calls
// testing/synctest's Test or Run: what a function used as a value can do if a call the walk cannot
// resolve calls it.
func (p *program) mayStartBubble(n *funcNode) bool {
	if p.reaches == nil {
		p.reaches = map[*funcNode]bool{}
		callers := map[*funcNode][]*funcNode{}
		var starts []*funcNode
		for _, bodies := range p.bodies {
			for _, body := range bodies {
				starts = p.collectBubbleEdges(body, callers, starts)
			}
		}
		for _, lit := range p.lits {
			starts = p.collectBubbleEdges(lit, callers, starts)
		}
		for len(starts) > 0 {
			n := starts[len(starts)-1]
			starts = starts[:len(starts)-1]
			if p.reaches[n] {
				continue
			}
			p.reaches[n] = true
			starts = append(starts, callers[n]...)
		}
	}
	return p.reaches[n]
}

// collectBubbleEdges adds, for one body, an edge from each body it names or calls directly back
// to it, and the body to starts where it calls synctest.Test or synctest.Run.
func (p *program) collectBubbleEdges(body *funcNode, callers map[*funcNode][]*funcNode, starts []*funcNode) []*funcNode {
	t := p.template(body)
	for _, use := range t.uses {
		callers[use] = append(callers[use], body)
	}
	for _, s := range t.calls {
		for _, src := range s.callee {
			switch {
			case src.obj == nil:
			case src.obj.kind == objFunc && isSynctestStart(src.obj.fn):
				starts = append(starts, body)
			case src.obj.kind == objFunc && p.decls[src.obj.fn] != nil:
				callers[p.decls[src.obj.fn]] = append(callers[p.decls[src.obj.fn]], body)
			case src.obj.kind == objLit:
				callers[src.obj.lit] = append(callers[src.obj.lit], body)
			}
		}
	}
	return starts
}

func isSynctestStart(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "testing/synctest" && recvTypeName(fn) == "" && (fn.Name() == "Test" || fn.Name() == "Run")
}
