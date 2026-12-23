//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// natsPath is the NATS client's import path; jetstream and its other packages are below it.
const natsPath = "github.com/nats-io/nats.go"

// funcNode is one function body of a repository package: a declaration, a literal, or the
// initializer of one package-level variable specification, which runs before main.
type funcNode struct {
	id      int
	pkg     *typedPkg
	decl    *ast.FuncDecl
	lit     *ast.FuncLit
	spec    *ast.ValueSpec
	body    *ast.BlockStmt
	sig     *types.Signature
	outer   *funcNode
	results []*node
	tmpl    *template
}

// holder is the declaration whose body holds the node, nil for a literal at package level and for
// a package-level variable's initializer.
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
	return "the initializer of the package-level " + specKey(n.spec) + " of " + n.pkg.id
}

// name is how a reason a key compares names the body: a declaration qualified by its package's
// import path, as holderName names a holder, and a literal or an initializer as describe does.
func (n *funcNode) name(fset *token.FileSet) string {
	if n.decl != nil {
		return holderName(n)
	}
	return n.describe(fset)
}

// node is an abstract location: a variable or a field (one for every value of the struct type),
// a function's result, the elements or keys of every slice, array, map or channel of one element
// type, or the result of one call. A location of a type the analysis follows only because a
// socket value can flow through it is socketOnly: it holds socket values and NATS connections
// alone. v is the variable or field a variable's node is, and elem marks the node of the elements
// of its interned type typ.
type node struct {
	id         int
	typ        types.Type
	socketOnly bool
	v          *types.Var
	elem       bool
}

type objKind int

const (
	objFunc objKind = iota
	objLit
	objMade
	objConn
	objType
	objUnknown
	objSocket
)

// object is a value the analysis follows: a function or method, a function literal, a value code
// outside the repository made (the function that made it and the call that did, where known), a
// NATS connection (its Connect call), the dynamic type of a value converted to an interface the
// repository declares, a value whose origin the walk cannot see (why), or a socket value (where
// it comes from, as why). A value the walk cannot see keeps, in places, where the walk loses it,
// where that is a place code can write to: a pointer's target, or a variable, field or element
// whose address is taken, which is also a pointer's target of its type. An object is made once,
// whole, and never changed, since the per-test fixpoints of a binary share it.
type object struct {
	kind   objKind
	fn     *types.Func
	lit    *funcNode
	site   *callSite
	typ    types.Type
	why    string
	places []place
}

// socketLike reports whether the object can be a socket value: a socket value, or a NATS
// connection, which is one unless it is in-process.
func (o *object) socketLike() bool { return o.kind == objSocket || o.kind == objConn }

// objKey is what tells one object from another. A value the walk cannot see is told by its why
// without a position, the position where the walk loses it (column included), the variable or
// field, or the body, it is about, and the place it is lost at.
type objKey struct {
	kind objKind
	fn   *types.Func
	lit  *funcNode
	site *callSite
	why  string
	pos  token.Pos
	v    *types.Var
	body *funcNode
	at   place
}

type placeKind int

const (
	placeNone placeKind = iota
	placeVariable
	placeElement
	placePointer
)

// place is a place code can write a value to: a variable or field, every element and key of an
// interned type, or every target of a pointer to an interned type.
type place struct {
	kind placeKind
	v    *types.Var
	t    types.Type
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

// conversion is a value of a concrete type that a body converts to an interface, or a type
// argument a body instantiates a type parameter with. value is what the converted value holds,
// where the analysis follows its type.
type conversion struct {
	typ, iface types.Type
	value      []source
}

// methodValue is a method value taken from an interface value: every method of that name of each
// dynamic type the value can hold, bound to that value.
type methodValue struct {
	node   *node
	iface  types.Type
	method *types.Func
	recv   []source
}

// template is what one body contributes once it is reached; a body's template is the same in
// every test, since the analysis keeps no calling context. sockFlows carry socket values alone,
// and unseen are the locations the binary that reaches the body fills.
type template struct {
	flows     []flow
	sockFlows []flow
	calls     []*callSite
	convs     []conversion
	mvals     []methodValue
	uses      []*funcNode
	starts    []*types.Func
	escapes   []source
	items     []item
	writes    []write
	unseen    []unseenRead
}

// unseenRead is a location that holds a value the walk cannot see, filled by the binary that
// reaches its body: with unknown, and the socket value unknown is where a socket type the binary
// links implements the location's type. With v set, it is a read of a package-level variable or a
// field, which holds what v's location vn holds instead where no package the binary links takes
// v's address.
type unseenRead struct {
	node    *node
	unknown *object
	v       *types.Var
	vn      *node
}

// write is a store through a pointer: the place it writes, a pointer's target of the type it
// names, and the value it writes.
type write struct {
	place place
	from  []source
}

// callSite is one call: what its callee can be, a call through an interface's method, its
// receiver and its type, and the values it passes, one for each parameter they bind (each result
// of a call passed as all of them, f(g()), its own value), each with its expression, its type and
// the node of its elements, and the nodes that receive its results.
type callSite struct {
	holder   *funcNode
	call     *ast.CallExpr
	callee   []source
	iface    types.Type
	method   *types.Func
	recv     []source
	natsRecv bool
	recvExpr ast.Expr
	recvType types.Type
	argExprs []ast.Expr
	argTypes []types.Type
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

// addresses are the variables and fields, and the interned element types, whose address one
// package, or the packages a binary links, take.
type addresses struct {
	vars  map[*types.Var]bool
	elems map[types.Type]bool
}

// program is what the analysis reads of one listing's repository packages: every function body,
// its template once built, the nodes and objects they share, and the types the socket definition
// takes as able to be sockets. A fact of a package, what it takes the address of, is kept by
// package, and each binary reads the facts of the packages it links alone, so no verdict depends
// on what else the listing holds.
type program struct {
	l        *listing
	fset     *token.FileSet
	repo     map[*types.Package]*typedPkg
	decls    map[*types.Func]*funcNode
	lits     map[litKey]*funcNode
	roots    map[*typedPkg][]*funcNode
	taken    map[*typedPkg]addresses
	ids      interner
	vars     map[*types.Var]*node
	elems    map[types.Type]*node
	objects  map[objKey]*object
	typeObjs map[types.Type]*object
	sites    map[siteKey]*callSite
	carriers map[types.Type]bool
	sockets  []socketDecl
	altered  []*funcNode
	nodes    int
	funcs    int
	// bodies is every body index made, and built says each has its template. The per-test
	// fixpoints of a binary run at once once every template is built, and nodesMu (vars, elems,
	// nodes), objMu (objects, typeObjs) and memoMu (carriers) guard the maps they still fill.
	bodies  []*funcNode
	built   bool
	nodesMu sync.RWMutex
	objMu   sync.RWMutex
	memoMu  sync.RWMutex
}

// newProgram indexes every repository package the listing type-checked: each function body,
// literals included, the initializer of each package-level variable specification, each init
// function, and, for each package, each variable, and each type of element, whose address it
// takes.
func newProgram(l *listing) *program {
	p := &program{
		l:        l,
		fset:     l.r.fset,
		repo:     map[*types.Package]*typedPkg{},
		decls:    map[*types.Func]*funcNode{},
		lits:     map[litKey]*funcNode{},
		roots:    map[*typedPkg][]*funcNode{},
		taken:    map[*typedPkg]addresses{},
		vars:     map[*types.Var]*node{},
		elems:    map[types.Type]*node{},
		objects:  map[objKey]*object{},
		typeObjs: map[types.Type]*object{},
		sites:    map[siteKey]*callSite{},
		carriers: map[types.Type]bool{},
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
	p.sockets = socketTypes(l)
	return p
}

// socketDecl is a type whose values the socket definition takes as able to be sockets, and the
// package that declares it, which a binary links for the type to be one of its socket types.
type socketDecl struct {
	path string
	t    types.Type
}

// socketTypes are the types whose values the socket definition takes as able to be sockets, of
// the packages the listing lists with export data: net's Conn and its connection types, tls's
// Conn, http's Transport and ResponseWriter, and io's ReadWriteCloser.
func socketTypes(l *listing) []socketDecl {
	var out []socketDecl
	for _, want := range []struct {
		path, name string
		pointer    bool
	}{
		{"net", "Conn", false}, {"net", "TCPConn", true}, {"net", "UDPConn", true}, {"net", "IPConn", true}, {"net", "UnixConn", true},
		{"crypto/tls", "Conn", true}, {"net/http", "Transport", true}, {"net/http", "ResponseWriter", false}, {"io", "ReadWriteCloser", false},
	} {
		if pkg := l.pkgs[want.path]; pkg == nil || pkg.Export == "" {
			continue
		}
		imported, err := l.gc.Import(want.path)
		if err != nil {
			continue
		}
		named, ok := imported.Scope().Lookup(want.name).(*types.TypeName)
		if !ok {
			continue
		}
		t := named.Type()
		if want.pointer {
			t = types.NewPointer(t)
		}
		out = append(out, socketDecl{want.path, t})
	}
	return out
}

func (p *program) inRepo(pkg *types.Package) bool { return pkg != nil && p.repo[pkg] != nil }

// markAltered lists the bodies the range adds or alters: each function, package-level variable
// specification's initializer and function literal whose own text it adds or alters, by line and
// column in files, specs and lits.
func (p *program) markAltered(files, specs, lits map[string]map[string]bool) {
	at := func(pos token.Pos) (string, string) {
		position := p.fset.Position(pos)
		return position.Filename, fmt.Sprintf("%d:%d", position.Line, position.Column)
	}
	for _, n := range p.decls {
		if file, place := at(n.decl.Pos()); files[file][place] {
			p.altered = append(p.altered, n)
		}
	}
	for _, roots := range p.roots {
		for _, n := range roots {
			if n.spec == nil {
				continue
			}
			if file, place := at(n.spec.Pos()); specs[file][place] {
				p.altered = append(p.altered, n)
			}
		}
	}
	for _, n := range p.lits {
		if file, place := at(n.lit.Pos()); lits[file][place] {
			p.altered = append(p.altered, n)
		}
	}
	slices.SortFunc(p.altered, func(a, b *funcNode) int { return a.id - b.id })
}

func (p *program) newFunc(t *typedPkg, outer *funcNode) *funcNode {
	p.funcs++
	n := &funcNode{id: p.funcs, pkg: t, outer: outer}
	p.bodies = append(p.bodies, n)
	return n
}

// buildTemplates builds every body's template, once, before a binary's per-test fixpoints run at
// once: building one fills the program's maps, and a template a fixpoint reads is never half
// built. A template built for a body no test reaches changes nothing a test's reach reads.
func (p *program) buildTemplates() {
	if p.built {
		return
	}
	for _, n := range p.bodies {
		p.template(n)
	}
	p.built = true
}

func (p *program) index(t *typedPkg) {
	info := t.info
	initializers := map[*ast.ValueSpec]*funcNode{}
	var specs []*funcNode
	own := addresses{vars: map[*types.Var]bool{}, elems: map[types.Type]bool{}}
	p.taken[t] = own
	for _, f := range t.files {
		for _, declared := range f.Decls {
			if gen, ok := declared.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				for _, spec := range gen.Specs {
					node := p.newFunc(t, nil)
					node.spec = spec.(*ast.ValueSpec)
					initializers[node.spec] = node
					specs = append(specs, node)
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
					for i := len(stack) - 1; i >= 0 && node.outer == nil; i-- {
						if spec, ok := stack[i].(*ast.ValueSpec); ok {
							node.outer = initializers[spec]
						}
					}
				}
				node.lit, node.body = x, x.Body
				// A function literal's type is a signature, never a tuple.
				node.sig, _ = info.TypeOf(x).(*types.Signature)
				p.lits[litKey{t, x}] = node
				p.setResults(node)
				funcs = append(funcs, node)
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					if v := addressed(info, x.X); v != nil {
						own.vars[v] = true
					} else if ix, ok := ast.Unparen(x.X).(*ast.IndexExpr); ok {
						// An index expression's operand is one value, never a tuple.
						if elem := containerElem(info.TypeOf(ix.X)); elem != nil {
							own.elems[p.intern(elem)] = true
						}
					}
				}
			case *ast.SelectorExpr:
				// A pointer method called on an addressable variable takes its address.
				if sel := info.Selections[x]; sel != nil && sel.Kind() == types.MethodVal {
					if recv := sel.Obj().Type().(*types.Signature).Recv(); recv != nil {
						if _, pointer := recv.Type().(*types.Pointer); pointer {
							// A selector's operand is one value, never a tuple.
							if _, already := types.Unalias(info.TypeOf(x.X)).(*types.Pointer); !already {
								if v := addressed(info, x.X); v != nil {
									own.vars[v] = true
								}
							}
						}
					}
				}
			}
			return true
		})
	}
	p.roots[t] = append(p.roots[t], specs...)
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
	return &node{id: p.nodes, typ: t, socketOnly: !p.follows(t)}
}

func (p *program) varNode(v *types.Var) *node {
	if n := p.varNodeOf(v); n != nil {
		return n
	}
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	n, ok := p.vars[v]
	if !ok {
		n = p.newNode(v.Type())
		n.v = v
		p.vars[v] = n
	}
	return n
}

// varNodeOf is the node of a variable some body already gave one, or nil.
func (p *program) varNodeOf(v *types.Var) *node {
	p.nodesMu.RLock()
	defer p.nodesMu.RUnlock()
	return p.vars[v]
}

// elemNode is the node of every element, or every key, of type elem of a container, when the
// analysis follows that type: one for each type, as types.Identical tells types apart.
func (p *program) elemNode(elem types.Type) *node {
	if elem == nil || !p.tracked(elem) {
		return nil
	}
	elem = p.intern(elem)
	if n := p.elemNodeOf(elem); n != nil {
		return n
	}
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	n, ok := p.elems[elem]
	if !ok {
		n = p.newNode(elem)
		n.elem = true
		p.elems[elem] = n
	}
	return n
}

// elemNodeOf is the node of the elements of an interned type some body already gave one, or nil.
func (p *program) elemNodeOf(elem types.Type) *node {
	p.nodesMu.RLock()
	defer p.nodesMu.RUnlock()
	return p.elems[elem]
}

// readNode is a location that holds what one read gives, whatever its type: a value the walk
// cannot see is one of its values, as it is of a read's sources.
func (p *program) readNode(t types.Type) *node {
	p.nodes++
	return &node{id: p.nodes, typ: t}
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

// mapKey is the key type of a map type, or nil.
func mapKey(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	if m, ok := t.Underlying().(*types.Map); ok {
		return m.Key()
	}
	return nil
}

// obj is the object of a key, made once, whole, under objMu: a value the walk cannot see with
// the places it is lost at, and its why with the line where the walk loses it.
func (p *program) obj(k objKey) *object {
	p.objMu.RLock()
	o, ok := p.objects[k]
	p.objMu.RUnlock()
	if ok {
		return o
	}
	p.objMu.Lock()
	defer p.objMu.Unlock()
	if o, ok = p.objects[k]; !ok {
		why := k.why
		if k.pos.IsValid() {
			at := p.fset.Position(k.pos)
			why += fmt.Sprintf(" (%s:%d)", at.Filename, at.Line)
		}
		o = &object{kind: k.kind, fn: k.fn, lit: k.lit, site: k.site, why: why, places: p.lostPlaces(k.at)}
		p.objects[k] = o
	}
	return o
}

func (p *program) funcObj(fn *types.Func) *object {
	return p.obj(objKey{kind: objFunc, fn: fn.Origin()})
}
func (p *program) litObj(n *funcNode) *object { return p.obj(objKey{kind: objLit, lit: n}) }

// nodeObj is the value of a function, method or function literal body, or nil for a body that is
// none, such as a package-level variable's initializer.
func (p *program) nodeObj(n *funcNode) *object {
	switch {
	case n.lit != nil:
		return p.litObj(n)
	case n.decl != nil:
		if fn, ok := n.pkg.info.Defs[n.decl.Name].(*types.Func); ok {
			return p.funcObj(fn)
		}
	}
	return nil
}

func (p *program) conn(site *callSite) *object { return p.obj(objKey{kind: objConn, site: site}) }

// made is a value code outside the repository made: by a call of fn, or of a function value made
// outside, at site, or read from a variable or field outside the repository, with neither.
func (p *program) made(fn *types.Func, site *callSite) *object {
	return p.obj(objKey{kind: objMade, fn: fn, site: site})
}

// typeObj is the dynamic type of a value converted to an interface the repository declares: one
// for each type, as types.Identical tells types apart.
func (p *program) typeObj(t types.Type) *object {
	t = p.intern(t)
	p.objMu.Lock()
	defer p.objMu.Unlock()
	o := p.typeObjs[t]
	if o == nil {
		o = &object{kind: objType, typ: t}
		p.typeObjs[t] = o
	}
	return o
}

// unknown is a value the walk cannot see, for why: one for each position, column included, where
// the walk loses it (none for pos 0), and each place it is lost at (none for a zero place).
func (p *program) unknown(pos token.Pos, at place, format string, args ...any) *object {
	return p.obj(objKey{kind: objUnknown, why: fmt.Sprintf(format, args...), pos: pos, at: at})
}

// socket is a socket value, named by where it comes from.
func (p *program) socket(origin string) *object { return p.obj(objKey{kind: objSocket, why: origin}) }

// varPlace is the place a variable or field is.
func varPlace(v *types.Var) place { return place{kind: placeVariable, v: v} }

// elemPlace is the place every element and key of a type is.
func (p *program) elemPlace(elem types.Type) place {
	return place{kind: placeElement, t: p.intern(elem)}
}

// pointerPlace is the place every target of a pointer to a type is.
func (p *program) pointerPlace(t types.Type) place {
	return place{kind: placePointer, t: p.intern(t)}
}

// lostPlaces are the places a value the walk cannot see is lost at, from the place where the walk
// loses it: a variable or field whose address is taken is a pointer's target of its type too, and
// so is an element whose address is taken.
func (p *program) lostPlaces(at place) []place {
	switch at.kind {
	case placeVariable:
		return []place{at, p.pointerPlace(at.v.Type())}
	case placeElement:
		return []place{at, {kind: placePointer, t: at.t}}
	case placePointer:
		return []place{at}
	}
	return nil
}

// placeText writes a place as findings name it.
func (p *program) placeText(pl place) string {
	switch pl.kind {
	case placeVariable:
		return "variable " + p.fset.Position(pl.v.Pos()).String()
	case placeElement:
		return "element " + identityKey(pl.t)
	}
	return "pointer " + identityKey(pl.t)
}

// intern is the one type of each set of identical types, as types.Identical reads them, that
// maps, places and the candidates' signatures are keyed by.
func (p *program) intern(t types.Type) types.Type { return p.ids.intern(t) }

// interner keeps one type of each set of identical types. A type is filed under identityKey,
// which identical types share, and told from the other types filed there by types.Identical.
type interner struct {
	mu      sync.RWMutex
	buckets map[string][]types.Type
	seen    map[types.Type]types.Type
}

func (in *interner) intern(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	in.mu.RLock()
	c, ok := in.seen[t]
	in.mu.RUnlock()
	if ok {
		return c
	}
	key := identityKey(t)
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.seen == nil {
		in.buckets, in.seen = map[string][]types.Type{}, map[types.Type]types.Type{}
	}
	if c, ok := in.seen[t]; ok {
		return c
	}
	c = t
	for _, have := range in.buckets[key] {
		if types.Identical(have, t) {
			c = have
			break
		}
	}
	if c == t {
		in.buckets[key] = append(in.buckets[key], t)
	}
	in.seen[t] = c
	return c
}

// identityKey is the text a type is filed under, the same for identical types: it writes no
// alias, no parameter or result name and no receiver, a basic type by its kind, an interface by
// its method set, and a type parameter by its index. Types it writes alike that are not identical,
// such as a package's types and its test variant's, or two interfaces of one method set and other
// type terms, are told apart by types.Identical.
func identityKey(t types.Type) string {
	var b strings.Builder
	writeIdentity(&b, t)
	return b.String()
}

func writeIdentity(b *strings.Builder, t types.Type) {
	switch t := types.Unalias(t).(type) {
	case nil:
		b.WriteString("<nil>")
	case *types.Basic:
		b.WriteString(types.Typ[t.Kind()].Name())
	case *types.Named:
		if pkg := t.Obj().Pkg(); pkg != nil {
			b.WriteString(pkg.Path() + ".")
		}
		b.WriteString(t.Obj().Name())
		if args := t.TypeArgs(); args.Len() > 0 {
			b.WriteByte('[')
			for i := range args.Len() {
				if i > 0 {
					b.WriteString(", ")
				}
				writeIdentity(b, args.At(i))
			}
			b.WriteByte(']')
		}
	case *types.TypeParam:
		fmt.Fprintf(b, "$%d", t.Index())
	case *types.Pointer:
		b.WriteByte('*')
		writeIdentity(b, t.Elem())
	case *types.Slice:
		b.WriteString("[]")
		writeIdentity(b, t.Elem())
	case *types.Array:
		fmt.Fprintf(b, "[%d]", t.Len())
		writeIdentity(b, t.Elem())
	case *types.Map:
		b.WriteString("map[")
		writeIdentity(b, t.Key())
		b.WriteByte(']')
		writeIdentity(b, t.Elem())
	case *types.Chan:
		b.WriteString(map[types.ChanDir]string{types.SendRecv: "chan (", types.SendOnly: "chan<- (", types.RecvOnly: "<-chan ("}[t.Dir()])
		writeIdentity(b, t.Elem())
		b.WriteByte(')')
	case *types.Signature:
		b.WriteString("func")
		writeSignature(b, t)
	case *types.Struct:
		b.WriteString("struct{")
		for i := range t.NumFields() {
			if i > 0 {
				b.WriteString("; ")
			}
			f := t.Field(i)
			if f.Embedded() {
				b.WriteString("embedded ")
			}
			b.WriteString(f.Id() + " ")
			writeIdentity(b, f.Type())
			if tag := t.Tag(i); tag != "" {
				b.WriteString(" " + strconv.Quote(tag))
			}
		}
		b.WriteByte('}')
	case *types.Interface:
		if t.NumMethods() == 0 {
			b.WriteString("any")
			return
		}
		b.WriteString("interface{")
		for i := range t.NumMethods() {
			if i > 0 {
				b.WriteString("; ")
			}
			m := t.Method(i)
			b.WriteString(m.Id())
			writeSignature(b, m.Type().(*types.Signature))
		}
		b.WriteByte('}')
	case *types.Tuple:
		b.WriteByte('(')
		for i := range t.Len() {
			if i > 0 {
				b.WriteString(", ")
			}
			writeIdentity(b, t.At(i).Type())
		}
		b.WriteByte(')')
	default:
		b.WriteString(t.String())
	}
}

// writeSignature writes a signature's parameter and result types, without their names or a
// receiver, as a Go function type writes them.
func writeSignature(b *strings.Builder, sig *types.Signature) {
	b.WriteByte('(')
	params := sig.Params()
	for i := range params.Len() {
		if i > 0 {
			b.WriteString(", ")
		}
		t := params.At(i).Type()
		if slice, ok := types.Unalias(t).(*types.Slice); ok && sig.Variadic() && i == params.Len()-1 {
			b.WriteString("...")
			t = slice.Elem()
		}
		writeIdentity(b, t)
	}
	b.WriteByte(')')
	switch results := sig.Results(); results.Len() {
	case 0:
	case 1:
		b.WriteByte(' ')
		writeIdentity(b, results.At(0).Type())
	default:
		b.WriteByte(' ')
		writeIdentity(b, results)
	}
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
	return isNATSPackage(named.Obj().Pkg().Path())
}

func isNATSPackage(path string) bool {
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

// methodOf is the method of m's name that a value of type t has. Where t promotes it from an
// embedded field of an interface the repository declares, it is that interface's method, which
// has no body, and the field is the one a call of it goes on through: the method of each value
// that field holds is the callee. A promoted method of an interface declared outside the
// repository is a call into code outside, as any call of such a method is.
func (p *program) methodOf(t types.Type, m *types.Func) (*types.Func, *types.Var) {
	obj, index, _ := types.LookupFieldOrMethod(t, true, m.Pkg(), m.Name())
	f, ok := obj.(*types.Func)
	if !ok {
		return nil, nil
	}
	var field *types.Var
	held := t
	for _, i := range index[:len(index)-1] {
		st, ok := derefType(held).Underlying().(*types.Struct)
		if !ok {
			return f, nil
		}
		field = st.Field(i)
		held = field.Type()
	}
	if field == nil || !p.repoInterface(held) {
		return f, nil
	}
	return f, field.Origin()
}

// follows reports whether the analysis follows every value of the type: functions, the NATS
// client's values, and values of interfaces the repository declares.
func (p *program) follows(t types.Type) bool {
	return isFunc(t) || isNATS(t) || p.repoInterface(t)
}

// tracked reports whether the analysis has locations for values of the type: those follows
// names, and those that can carry a socket value.
func (p *program) tracked(t types.Type) bool {
	return p.follows(t) || p.carriesSocket(t)
}

// carriesSocket reports whether a value of the type can hold a socket value: an interface other
// than error, context.Context and fmt.Stringer, or a pointer to a struct type declared outside the
// repository.
func (p *program) carriesSocket(t types.Type) bool {
	if t == nil {
		return false
	}
	t = p.intern(t)
	p.memoMu.RLock()
	carries, ok := p.carriers[t]
	p.memoMu.RUnlock()
	if ok {
		return carries
	}
	carries = false
	switch u := types.Unalias(t).(type) {
	case *types.TypeParam:
	case *types.Pointer:
		if named, ok := types.Unalias(u.Elem()).(*types.Named); ok && named.Obj().Pkg() != nil && !p.inRepo(named.Obj().Pkg()) {
			_, carries = named.Underlying().(*types.Struct)
		}
	default:
		_, iface := t.Underlying().(*types.Interface)
		carries = iface && !quiet(t)
	}
	p.memoMu.Lock()
	p.carriers[t] = carries
	p.memoMu.Unlock()
	return carries
}

// quiet reports whether the type is error, context.Context or fmt.Stringer, whose values are no
// socket values.
func quiet(t types.Type) bool {
	if types.Identical(t, types.Universe.Lookup("error").Type()) {
		return true
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	switch named.Obj().Pkg().Path() + "." + named.Obj().Name() {
	case "context.Context", "fmt.Stringer":
		return true
	}
	return false
}

// socketPackage reports whether a package-level variable of the package holds a socket value.
func socketPackage(path string) bool {
	return path == "net" || path == "net/http" || path == "crypto/tls" || isNATSPackage(path)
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
	g := &generator{p: p, fn: n, info: n.pkg.info, t: &template{}, called: map[ast.Node]bool{}, srcs: map[ast.Expr][]source{}}
	n.tmpl = g.t
	if n.body != nil {
		ast.Inspect(n.body, g.visit)
	}
	if n.spec != nil {
		ast.Inspect(n.spec, g.visit)
	}
	return g.t
}

type generator struct {
	p      *program
	fn     *funcNode
	info   *types.Info
	t      *template
	called map[ast.Node]bool
	srcs   map[ast.Expr][]source
}

func (g *generator) flowAll(from []source, to *node) {
	if to == nil {
		return
	}
	for _, src := range from {
		g.t.flows = append(g.t.flows, flow{from: src, to: to})
	}
}

// sockFlowAll makes to hold each socket value the sources hold.
func (g *generator) sockFlowAll(from []source, to *node) {
	if to == nil {
		return
	}
	for _, src := range from {
		g.t.sockFlows = append(g.t.sockFlows, flow{from: src, to: to})
	}
}

// valueType is the type of the value an expression gives: its type, or, for a type assertion, a
// map index or a receive in the comma-ok form, which the type checker types as a tuple of the
// value and a bool, the value's type. A call of several results stays a tuple.
func valueType(info *types.Info, e ast.Expr) types.Type {
	t := info.TypeOf(e)
	if tuple, ok := t.(*types.Tuple); ok && tuple.Len() == 2 {
		switch ast.Unparen(e).(type) {
		case *ast.TypeAssertExpr, *ast.IndexExpr, *ast.UnaryExpr:
			return tuple.At(0).Type()
		}
	}
	return t
}

func (g *generator) valueType(e ast.Expr) types.Type { return valueType(g.info, e) }

// unseen is a location of type t that holds a value the walk cannot see, lost at pos for why, and
// at the place at, and the socket value it is where the binary that reaches the body links a
// socket type that implements t.
func (g *generator) unseen(pos token.Pos, at place, t types.Type, format string, args ...any) []source {
	r := unseenRead{node: g.p.readNode(t), unknown: g.p.unknown(pos, at, format, args...)}
	g.t.unseen = append(g.t.unseen, r)
	return []source{{node: r.node}}
}

// varRead is the value a read of a repository variable or field gives: what it holds, or, where
// a package the binary links takes its address, a value the walk cannot see, lost at the
// variable and at a pointer's target of its type. Only the package that declares a local variable
// can take its address, so the reader's own package decides a local's read; any package can take
// a package-level variable's or a field's, so the binary that reaches the read decides those.
func (g *generator) varRead(v *types.Var, pos token.Pos, format string, args ...any) []source {
	n := g.p.varNode(v)
	own := g.p.taken[g.fn.pkg].vars[v]
	local := !v.IsField() && (v.Pkg() == nil || v.Parent() != v.Pkg().Scope())
	switch {
	case own:
		return g.unseen(pos, varPlace(v), v.Type(), format, args...)
	case local:
		return []source{{node: n}}
	}
	r := unseenRead{node: g.p.readNode(v.Type()), unknown: g.p.unknown(pos, varPlace(v), format, args...), v: v, vn: n}
	g.t.unseen = append(g.t.unseen, r)
	return []source{{node: r.node}}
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
		g.atomicWrite(x)
		tv := info.Types[x.Fun] // a call's callee is one value, never a tuple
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
			g.t.items = append(g.t.items, item{kind: kind, pos: x.Pos(), text: obj.Pkg().Name() + "." + obj.Name(), in: g.fn.holder(), site: x.Pos(), callee: obj.Pkg().Path() + "." + obj.Name()})
		}
		if fn, ok := obj.(*types.Func); ok && !g.called[x] {
			if node := g.p.decls[fn.Origin()]; node != nil {
				g.t.uses = append(g.t.uses, node)
			} else if isSynctestStart(fn) {
				g.t.starts = append(g.t.starts, fn)
			}
		}
		if inst, ok := info.Instances[x]; ok {
			g.instance(obj, inst)
		}
	case *ast.UnaryExpr:
		if ix, ok := ast.Unparen(x.X).(*ast.IndexExpr); ok && x.Op == token.AND {
			// An index expression's operand is one value, never a tuple.
			elem := containerElem(info.TypeOf(ix.X))
			if n := g.p.elemNode(elem); n != nil {
				g.flowAll(g.unseen(x.Pos(), g.p.elemPlace(elem), elem, "an element whose address is taken"), n)
			}
		}
	case *ast.TypeAssertExpr:
		if x.Type != nil {
			elem := containerElem(g.valueType(x))
			if n := g.p.elemNode(elem); n != nil {
				g.flowAll(g.unseen(x.Pos(), place{}, elem, "elements of a type assertion's container"), n)
			}
		}
	case *ast.TypeSwitchStmt:
		// Each clause's variable holds what the switched value held, which the walk cannot see.
		for _, clause := range x.Body.List {
			v, ok := info.Implicits[clause].(*types.Var)
			if !ok {
				continue
			}
			if g.p.tracked(v.Type()) {
				g.flowAll(g.unseen(clause.Pos(), place{}, v.Type(), "a type switch's value"), g.p.varNode(v))
			}
			elem := containerElem(v.Type())
			if n := g.p.elemNode(elem); n != nil {
				g.flowAll(g.unseen(clause.Pos(), place{}, elem, "a type switch's value"), n)
			}
		}
	case *ast.AssignStmt:
		if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
			break
		}
		if len(x.Lhs) == len(x.Rhs) {
			for i := range x.Lhs {
				target := info.TypeOf(x.Lhs[i]) // an assignment's left side is one value, never a tuple
				from := g.value(x.Rhs[i], target)
				if _, through := ast.Unparen(x.Lhs[i]).(*ast.StarExpr); through {
					from = g.written(x.Rhs[i], from)
				}
				g.store(x.Lhs[i], from)
				g.convert(x.Rhs[i], target)
			}
			break
		}
		switch rhs := ast.Unparen(x.Rhs[0]).(type) {
		case *ast.CallExpr:
			for i, lhs := range x.Lhs {
				g.store(lhs, g.resultAs(rhs, i, info.TypeOf(lhs))) // never a tuple, as above
			}
		default:
			target := info.TypeOf(x.Lhs[0]) // never a tuple, as above
			g.store(x.Lhs[0], g.value(rhs, target))
			g.convert(rhs, target)
		}
	case *ast.ValueSpec:
		for i, name := range x.Names {
			v, ok := info.Defs[name].(*types.Var)
			if !ok {
				continue
			}
			switch {
			case len(x.Values) == len(x.Names):
				g.store(name, g.value(x.Values[i], v.Type()))
				g.convert(x.Values[i], v.Type())
			case len(x.Values) == 1:
				if call, ok := ast.Unparen(x.Values[0]).(*ast.CallExpr); ok {
					g.store(name, g.resultAs(call, i, v.Type()))
				} else if i == 0 {
					g.store(name, g.value(x.Values[0], v.Type()))
					g.convert(x.Values[0], v.Type())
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
				g.flowAll(g.value(result, results.At(i).Type()), g.fn.results[i])
				g.convert(result, results.At(i).Type())
			}
		case len(x.Results) == 1:
			if call, ok := ast.Unparen(x.Results[0]).(*ast.CallExpr); ok {
				for i := range results.Len() {
					g.flowAll(g.resultAs(call, i, results.At(i).Type()), g.fn.results[i])
				}
			}
		}
	case *ast.CompositeLit:
		g.composite(x)
	case *ast.SendStmt:
		elem := containerElem(info.TypeOf(x.Chan)) // a send's channel is one value, never a tuple
		g.flowAll(g.value(x.Value, elem), g.p.elemNode(elem))
		g.convert(x.Value, elem)
	}
	return true
}

// instance makes each type argument with methods that a generic function or type is instantiated
// with a dynamic type of its type parameter's constraint, since the generic code calls its
// methods through that parameter.
func (g *generator) instance(obj types.Object, inst types.Instance) {
	var params *types.TypeParamList
	switch o := obj.(type) {
	case *types.Func:
		if sig, ok := o.Type().(*types.Signature); ok {
			params = sig.TypeParams()
		}
	case *types.TypeName:
		if named, ok := types.Unalias(o.Type()).(*types.Named); ok {
			params = named.TypeParams()
		}
	}
	if params == nil || inst.TypeArgs == nil {
		return
	}
	for i := range min(params.Len(), inst.TypeArgs.Len()) {
		arg := inst.TypeArgs.At(i)
		if types.IsInterface(arg) || types.NewMethodSet(types.NewPointer(arg)).Len() == 0 {
			continue
		}
		g.t.convs = append(g.t.convs, conversion{typ: arg, iface: params.At(i).Constraint()})
	}
}

// store records the values an assignment's left side receives. A store through a pointer reaches
// a variable whose address was taken, whose reads do not resolve, so it is kept only as a write to
// a pointer's target of its type, where a call's reason may say the walk loses a value.
func (g *generator) store(lhs ast.Expr, from []source) {
	info := g.info
	switch l := ast.Unparen(lhs).(type) {
	case *ast.StarExpr:
		if t := info.TypeOf(l); g.p.tracked(t) { // a pointer's target is one value, never a tuple
			g.t.writes = append(g.t.writes, write{place: g.p.pointerPlace(t), from: from})
		}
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
		container := info.TypeOf(l.X) // an index expression's operand is one value, never a tuple
		g.flowAll(from, g.p.elemNode(containerElem(container)))
		if key := mapKey(container); key != nil {
			if n := g.p.elemNode(key); n != nil {
				g.flowAll(g.value(l.Index, key), n)
			}
		}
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
	t := g.info.TypeOf(x.X) // a range's operand is one value, never a tuple
	if t == nil {
		return
	}
	switch t.Underlying().(type) {
	case *types.Map:
		if x.Key != nil {
			g.store(x.Key, g.nodeSource(g.p.elemNode(mapKey(t))))
		}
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
			if target == nil {
				continue
			}
			if t := g.info.TypeOf(target); g.p.tracked(t) { // a range's variable is never a tuple
				g.store(target, g.unseen(x.Pos(), place{}, t, "a value a range over a function yields"))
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
	t := info.TypeOf(lit) // a composite literal is one value, never a tuple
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
				g.storeVar(field.Origin(), g.value(val, field.Type()))
			}
		}
	case *types.Slice, *types.Array, *types.Map:
		elemType := containerElem(t)
		elem := g.p.elemNode(elemType)
		keyType := mapKey(t)
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if keyType != nil {
					g.convert(kv.Key, keyType)
					g.flowAll(g.value(kv.Key, keyType), g.p.elemNode(keyType))
				}
				elt = kv.Value
			}
			g.convert(elt, elemType)
			g.flowAll(g.value(elt, elemType), elem)
		}
	}
}

func (g *generator) builtin(call *ast.CallExpr) {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || id.Name != "append" || len(call.Args) < 2 || call.Ellipsis.IsValid() {
		return
	}
	elemType := containerElem(g.info.TypeOf(call)) // append gives one value, never a tuple
	elem := g.p.elemNode(elemType)
	for _, arg := range call.Args[1:] {
		g.convert(arg, elemType)
		g.flowAll(g.value(arg, elemType), elem)
	}
}

// convert records a value of a concrete type that becomes a value of an interface.
func (g *generator) convert(expr ast.Expr, target types.Type) {
	src := g.valueType(expr)
	if src == nil || !convertible(src, target) {
		return
	}
	var value []source
	if g.p.tracked(src) {
		value = g.src(expr)
	}
	g.t.convs = append(g.t.convs, conversion{typ: src, iface: target, value: value})
}

// convertible reports whether a value of type src that becomes a value of type target is a
// concrete value converted to an interface.
func convertible(src, target types.Type) bool {
	if target == nil || src == nil {
		return false
	}
	if _, param := types.Unalias(target).(*types.TypeParam); param {
		return false
	}
	if _, ok := target.Underlying().(*types.Interface); !ok {
		return false
	}
	if _, tuple := src.(*types.Tuple); tuple || types.IsInterface(src) {
		return false
	}
	basic, ok := src.(*types.Basic)
	return !ok || basic.Kind() != types.UntypedNil
}

// typed is a value's sources where a value of type t becomes a value of type target: with the
// concrete type itself, as an object, where target is an interface the repository declares.
func (g *generator) typed(srcs []source, t, target types.Type) []source {
	if !convertible(t, target) || !g.p.repoInterface(target) {
		return srcs
	}
	return append(slices.Clone(srcs), source{obj: g.p.typeObj(t)})
}

// value is every source of an expression's value where it becomes a value of type target.
func (g *generator) value(e ast.Expr, target types.Type) []source {
	return g.typed(g.src(e), g.valueType(e), target)
}

// resultAs is result i of a call where it becomes a value of type target, recording the
// conversion where it becomes a value of an interface.
func (g *generator) resultAs(call *ast.CallExpr, i int, target types.Type) []source {
	srcs := g.result(call, i)
	// The tuple of a call of several results, read by index: no comma-ok form is a call.
	tuple, ok := g.info.TypeOf(call).(*types.Tuple)
	if !ok || i >= tuple.Len() {
		return srcs
	}
	t := tuple.At(i).Type()
	if convertible(t, target) {
		var value []source
		if g.p.tracked(t) {
			value = srcs
		}
		g.t.convs = append(g.t.convs, conversion{typ: t, iface: target, value: value})
	}
	return g.typed(srcs, t, target)
}

// atomicWrite keeps a call that stores a pointer to a variable in a sync/atomic Pointer, as its
// Store, Swap and CompareAndSwap do, as a write of the variable's value to a pointer's target of
// its type.
func (g *generator) atomicWrite(call *ast.CallExpr) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	fn, ok := g.info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "sync/atomic" || recvTypeName(fn) != "Pointer" {
		return
	}
	i, ok := map[string]int{"Store": 0, "Swap": 0, "CompareAndSwap": 1}[fn.Name()]
	if !ok || i >= len(call.Args) {
		return
	}
	addr, ok := ast.Unparen(call.Args[i]).(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		return
	}
	if t := g.info.TypeOf(addr.X); g.p.tracked(t) { // the operand of & is one value, never a tuple
		g.t.writes = append(g.t.writes, write{place: g.p.pointerPlace(t), from: g.written(addr.X, g.src(addr.X))})
	}
}

// written is every source of the value a write stores, from an expression's sources. A read of a
// variable or a field whose address a package the binary links takes gives a value the walk
// cannot see, yet what the write stores is what that variable or field was given, so its own
// location is a source too, as a setter that stores the address of its own parameter writes what
// its callers pass it. Where no such package takes it, the read holds what that location holds
// already.
func (g *generator) written(e ast.Expr, srcs []source) []source {
	if v := addressed(g.info, e); v != nil {
		return append(slices.Clone(srcs), source{node: g.p.varNode(v)})
	}
	return srcs
}

// src is every source of the value of an expression the analysis follows.
func (g *generator) src(e ast.Expr) []source {
	e = ast.Unparen(e)
	if srcs, ok := g.srcs[e]; ok {
		return srcs
	}
	srcs := g.read(e)
	g.srcs[e] = srcs
	return srcs
}

func (g *generator) read(e ast.Expr) []source {
	info := g.info
	t := g.valueType(e)
	switch x := e.(type) {
	case *ast.FuncLit:
		if lit := g.p.lits[litKey{g.fn.pkg, x}]; lit != nil {
			return []source{{obj: g.p.litObj(lit)}}
		}
	case *ast.Ident:
		return g.object(info.Uses[x], x)
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			if sel.Kind() == types.FieldVal {
				return g.fieldValue(sel.Obj().(*types.Var), x.X, x.Sel.Pos())
			}
			return g.methodValue(x, sel, t)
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
		// An index expression's operand is one value, never a tuple.
		return g.nodeSource(g.p.elemNode(containerElem(info.TypeOf(base))))
	case *ast.CallExpr:
		return g.result(x, 0)
	case *ast.UnaryExpr:
		if x.Op == token.ARROW {
			// A receive's channel is one value, never a tuple.
			return g.nodeSource(g.p.elemNode(containerElem(info.TypeOf(x.X))))
		}
		return nil
	case *ast.TypeAssertExpr:
		if g.p.tracked(t) {
			return g.unseen(x.Pos(), place{}, t, "a type assertion")
		}
		return nil
	case *ast.StarExpr:
		if g.p.tracked(t) {
			return g.unseen(x.Pos(), g.p.pointerPlace(t), t, "a value read through a pointer")
		}
		return nil
	case *ast.CompositeLit, *ast.BasicLit, *ast.BinaryExpr, *ast.SliceExpr, *ast.KeyValueExpr:
		return nil
	}
	if g.p.tracked(t) {
		return g.unseen(e.Pos(), place{}, t, "%s, which no rule of the resolver reads", types.ExprString(e))
	}
	return nil
}

// fieldValue is the value of a field read from the value of base. A NATS value read from another
// one belongs to the same connection, and a field read from a socket value is one.
func (g *generator) fieldValue(f *types.Var, base ast.Expr, pos token.Pos) []source {
	f = f.Origin()
	if !g.p.tracked(f.Type()) {
		return nil
	}
	if !g.p.inRepo(f.Pkg()) {
		if isNATS(f.Type()) && !isFunc(f.Type()) {
			return g.src(base)
		}
		n := g.p.varNode(f)
		if !n.socketOnly {
			g.t.flows = append(g.t.flows, flow{from: source{obj: g.p.made(nil, nil)}, to: n})
			return []source{{node: n}}
		}
		read := g.p.newNode(f.Type())
		g.sockFlowAll(g.src(base), read)
		g.flowAll([]source{{node: n}}, read)
		return []source{{node: read}}
	}
	return g.varRead(f, pos, "the field %s, whose address is taken", f.Name())
}

// receiver is every source of the value a selected method receives: the selected expression's,
// or that of the embedded field the method is promoted from.
func (g *generator) receiver(x ast.Expr, sel *types.Selection) []source {
	path := sel.Index()
	if len(path) < 2 {
		return g.src(x)
	}
	t := sel.Recv()
	var field *types.Var
	for _, i := range path[:len(path)-1] {
		st, ok := derefType(t).Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		field = st.Field(i)
		t = field.Type()
	}
	return g.fieldValue(field, x, x.Pos())
}

// methodValue is the value of a method value or a method expression. A method of an interface is
// each method of that name of the dynamic types the receiver can hold, bound to the receiver; a
// method of a type is that method, its receiver bound where the value is taken. A method
// expression's caller passes the receiver, which the walk does not follow.
func (g *generator) methodValue(x *ast.SelectorExpr, sel *types.Selection, t types.Type) []source {
	m := sel.Obj().(*types.Func)
	recv := m.Type().(*types.Signature).Recv()
	var recvSrc []source
	if sel.Kind() == types.MethodVal {
		recvSrc = g.receiver(x.X, sel)
	} else if recv != nil && g.p.tracked(recv.Type()) {
		recvSrc = g.unseen(x.Pos(), place{}, recv.Type(), "the receiver a method expression's caller passes")
	}
	if recv != nil && types.IsInterface(recv.Type()) {
		n := g.p.newNode(t)
		g.t.mvals = append(g.t.mvals, methodValue{node: n, iface: recv.Type(), method: m, recv: recvSrc})
		if !g.p.inRepo(m.Pkg()) {
			g.t.flows = append(g.t.flows, flow{from: source{obj: g.p.funcObj(m)}, to: n})
		}
		return []source{{node: n}}
	}
	if body := g.p.decls[m.Origin()]; body != nil && body.sig != nil {
		if r := body.sig.Recv(); r != nil && g.p.tracked(r.Type()) {
			g.flowAll(recvSrc, g.p.varNode(r))
		}
	}
	return []source{{obj: g.p.funcObj(m)}}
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
			from := g.p.made(nil, nil)
			if !isFunc(v.Type()) && socketPackage(v.Pkg().Path()) {
				from = g.p.socket(v.Pkg().Name() + "." + v.Name())
			}
			g.t.flows = append(g.t.flows, flow{from: source{obj: from}, to: n})
			return []source{{node: n}}
		}
		return g.varRead(v, id.Pos(), "%s, whose address is taken", v.Name())
	}
	return nil
}

// result is the source of result i of a call.
func (g *generator) result(call *ast.CallExpr, i int) []source {
	tv := g.info.Types[call.Fun] // a call's callee is one value, never a tuple
	switch {
	case tv.IsType():
		if i == 0 && len(call.Args) == 1 {
			return g.value(call.Args[0], tv.Type)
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

// paramType is the type of the parameter a call's argument i is passed as, or nil.
func (s *callSite) paramType(i int) types.Type {
	if s.sig == nil {
		return nil
	}
	params := s.sig.Params()
	switch {
	case s.sig.Variadic() && i >= params.Len()-1:
		last := params.At(params.Len() - 1).Type()
		if s.call.Ellipsis.IsValid() {
			return last
		}
		return containerElem(last)
	case i < params.Len():
		return params.At(i).Type()
	}
	return nil
}

// siteKey is a call in one package. A file a package and its test variant both compile is parsed
// once, so each variant has a call site of its own for one call.
type siteKey struct {
	pkg  *typedPkg
	call *ast.CallExpr
}

// site builds a call's site once, with its callee, receiver and arguments.
func (g *generator) site(call *ast.CallExpr) *callSite {
	if s := g.p.sites[siteKey{g.fn.pkg, call}]; s != nil {
		return s
	}
	info := g.info
	s := &callSite{holder: g.fn, call: call}
	g.p.sites[siteKey{g.fn.pkg, call}] = s
	g.t.calls = append(g.t.calls, s)
	vals := g.arguments(call.Args)
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if sl := info.Selections[sel]; sl != nil && sl.Kind() != types.FieldVal {
			m := sl.Obj().(*types.Func)
			s.sig, _ = m.Type().(*types.Signature)
			switch {
			case sl.Kind() == types.MethodVal:
				// A selector's operand is one value, never a tuple.
				s.recvExpr, s.recvType = sel.X, info.TypeOf(sel.X)
				s.recv = g.receiver(sel.X, sl)
			case len(vals) > 0:
				// A method expression's caller passes the receiver as its first value.
				s.recvExpr, s.recvType = vals[0].expr, vals[0].typ
				if vals[0].call != nil {
					s.recv = g.result(vals[0].call, vals[0].result)
				} else {
					s.recv = g.receiver(vals[0].expr, sl)
				}
				vals = vals[1:]
			}
			if recv := s.sig.Recv(); recv != nil {
				s.natsRecv = isNATS(recv.Type())
				if types.IsInterface(recv.Type()) {
					s.iface, s.method = recv.Type(), m
				}
			}
			if s.iface == nil || !g.p.inRepo(m.Pkg()) {
				s.callee = []source{{obj: g.p.funcObj(m)}}
			}
		}
	}
	if s.sig == nil {
		if tv := info.Types[call.Fun]; tv.Type != nil { // a call's callee is never a tuple
			s.sig, _ = tv.Type.Underlying().(*types.Signature)
		}
	}
	if s.callee == nil && s.iface == nil {
		s.callee = g.src(call.Fun)
		if len(s.callee) == 0 && !g.p.tracked(info.TypeOf(call.Fun)) { // never a tuple, as above
			s.callee = []source{{obj: g.p.unknown(call.Pos(), place{}, "a callee the type checker gave no function type")}}
		}
	}
	s.argExprs = make([]ast.Expr, len(vals))
	s.argTypes = make([]types.Type, len(vals))
	s.args = make([][]source, len(vals))
	s.argElems = make([]*node, len(vals))
	for i, a := range vals {
		pt := s.paramType(i)
		s.argExprs[i], s.argTypes[i] = a.expr, a.typ
		switch {
		case a.call != nil:
			s.args[i] = g.resultAs(a.call, a.result, pt)
		case g.p.tracked(a.typ) || g.p.tracked(pt):
			s.args[i] = g.value(a.expr, pt)
		}
		if a.call == nil {
			g.convert(a.expr, pt)
		}
		s.argElems[i] = g.p.elemNode(containerElem(a.typ))
	}
	if s.sig != nil {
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

// argValue is one value a call passes: its expression and its type, and, for a result of a call
// of several results passed as all the arguments, f(g()), that call and the result's index.
type argValue struct {
	expr   ast.Expr
	typ    types.Type
	call   *ast.CallExpr
	result int
}

// arguments are the values a call's arguments pass, each result of f(g()) its own value.
func (g *generator) arguments(args []ast.Expr) []argValue {
	if len(args) == 1 {
		if inner, ok := ast.Unparen(args[0]).(*ast.CallExpr); ok {
			// The tuple of a call of several results: no comma-ok form is a call.
			if tuple, ok := g.info.TypeOf(inner).(*types.Tuple); ok && tuple.Len() > 1 {
				out := make([]argValue, tuple.Len())
				for i := range out {
					out[i] = argValue{expr: inner, typ: tuple.At(i).Type(), call: inner, result: i}
				}
				return out
			}
		}
	}
	out := make([]argValue, len(args))
	for i, arg := range args {
		out[i] = argValue{expr: arg, typ: g.valueType(arg)}
	}
	return out
}

func isSynctestStart(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "testing/synctest" && recvTypeName(fn) == "" && (fn.Name() == "Test" || fn.Name() == "Run")
}
