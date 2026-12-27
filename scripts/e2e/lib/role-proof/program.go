//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

const natsPath = "github.com/nats-io/nats.go"

type funcNode struct {
	id      int
	pkg     *typedPkg
	fn      *ssa.Function
	decl    *ast.FuncDecl
	lit     *ast.FuncLit
	spec    *ast.ValueSpec
	yield   *ast.RangeStmt
	sig     *types.Signature
	outer   *funcNode
	results []*node
	tmpl    *template
	takes   []*typedPkg
	hidden  []*typedPkg
	wrapper bool
	recv    types.Type
	bound   *types.Var
}

func (n *funcNode) holder() *ast.FuncDecl {
	for n.decl == nil && n.outer != nil {
		n = n.outer
	}
	return n.decl
}

func (n *funcNode) pos() token.Pos {
	switch {
	case n.decl != nil:
		return n.decl.Pos()
	case n.lit != nil:
		return n.lit.Pos()
	case n.spec != nil:
		return n.spec.Pos()
	case n.yield != nil:
		return n.yield.Pos()
	case n.fn != nil:
		return n.syntheticPos()
	}
	return token.NoPos
}

func (n *funcNode) describe(fset *token.FileSet) string {
	switch {
	case n.decl != nil:
		return funcKey(n.decl)
	case n.lit != nil:
		at := fset.Position(n.lit.Pos())
		return fmt.Sprintf("the function literal at %s:%d", at.Filename, at.Line)
	case n.yield != nil:
		return n.outer.describe(fset)
	case n.wrapper:
		return n.syntheticName()
	}
	return "the initializer of the package-level " + specKey(n.spec) + " of " + n.pkg.id
}

func (n *funcNode) name(fset *token.FileSet) string {
	switch {
	case n.decl != nil:
		return holderName(n)
	case n.yield != nil:
		return n.outer.name(fset)
	case n.wrapper:
		return n.syntheticName()
	}
	return n.describe(fset)
}

func (n *funcNode) syntheticPos() token.Pos {
	if named, ok := types.Unalias(derefType(n.recv)).(*types.Named); ok && named.Obj().Pos().IsValid() {
		return named.Obj().Pos()
	}
	return n.pkg.files[0].Package
}

func (n *funcNode) syntheticName() string {
	fn := n.fn
	recv := "?"
	switch t := types.Unalias(derefType(n.recv)).(type) {
	case *types.Named:
		recv = declaredName(t.Obj())
	case nil:
	default:
		recv = typeText(t)
	}
	name := fn.Name()
	if m, ok := fn.Object().(*types.Func); ok {
		name = m.Id()
	}
	switch {
	case strings.HasPrefix(fn.Synthetic, "thunk"):
		return recv + "." + name + " as a method expression"
	case strings.HasPrefix(fn.Synthetic, "bound"):
		return recv + "." + name + " as a method value"
	}
	return recv + "." + name + ", promoted through an embedded field"
}

type node struct {
	id         int
	typ        types.Type
	socketOnly bool
	v          *types.Var
	elem       bool
	outside    bool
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

type object struct {
	id     int
	kind   objKind
	fn     *types.Func
	lit    *funcNode
	site   *callSite
	typ    types.Type
	why    string
	places []place
	at     place
	recv   *node
}

func (o *object) socketLike() bool { return o.kind == objSocket || o.kind == objConn }

type reference struct {
	n *node
	t types.Type
}

func (p *program) referred(o *object) []reference {
	switch {
	case o.kind == objLit && o.lit.fn != nil:
		fn := o.lit.fn
		if o.lit.bound != nil {
			return []reference{{p.varNodeOf(o.lit.bound), o.lit.bound.Type()}}
		}
		var out []reference
		for _, fv := range fn.FreeVars {
			if v := p.localVar(fv); v != nil {
				out = append(out, reference{p.varNodeOf(v), v.Type()})
			}
		}
		return out
	case o.kind == objFunc && o.recv != nil:
		return []reference{{o.recv, o.recv.typ}}
	}
	return nil
}

func (p *program) objectText(o *object) string {
	switch o.kind {
	case objFunc:
		return o.fn.FullName()
	case objLit:
		return o.lit.name(p.fset)
	case objMade:
		return "a value code outside the repository made"
	case objConn:
		return "a NATS connection"
	case objType:
		return "the dynamic type " + typeText(o.typ)
	}
	return o.why
}

func (p *program) nodeText(n *node) string {
	switch {
	case n.v != nil && n.v.IsField():
		return "the field " + n.v.Name() + " (" + p.placeText(varPlace(n.v)) + ")"
	case n.v != nil:
		return "the variable " + n.v.Name() + " (" + p.placeText(varPlace(n.v)) + ")"
	case n.elem:
		return p.placeText(place{kind: placeElement, t: n.typ})
	}
	return "a location of " + typeText(n.typ)
}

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
	recv *node
}

type placeKind int

const (
	placeNone placeKind = iota
	placeVariable
	placeElement
	placePointer
)

type place struct {
	kind placeKind
	v    *types.Var
	t    types.Type
}

type source struct {
	node *node
	obj  *object
}

type flow struct {
	from source
	to   *node
}

type conversion struct {
	typ, iface types.Type
	value      []source
}

type valueUse struct {
	src source
	sig *types.Signature
}

type template struct {
	flows     []flow
	sockFlows []flow
	calls     []*callSite
	convs     []conversion
	uses      []valueUse
	starts    []*types.Func
	escapes   []source
	retypes   []retype
	quiets    []quietEdge
	items     []item
	writes    []write
	unseen    []unseenRead
	stores    []*node
}

type quietEdge struct {
	from []source
	to   *node
	pos  token.Pos
	text string
}

type retype struct {
	src   source
	iface types.Type
}

type unseenRead struct {
	node    *node
	unknown *object
	v       *types.Var
	vn      *node
}

type write struct {
	place place
	from  []source
}

type callSite struct {
	holder   *funcNode
	call     *ast.CallExpr
	callee   []source
	iface    types.Type
	method   *types.Func
	recv     []source
	natsRecv bool
	hasRecv  bool
	recvType types.Type
	argExprs []ast.Expr
	argTypes []types.Type
	argConst []constant.Value
	args     [][]source
	argElems []*node
	results  []*node
	resElems []*node
	sig      *types.Signature
	fnType   types.Type
	ellipsis bool
	dynamic  bool
	text     sync.Once
	funText  string
	callText string
}

func (c *callSite) at() token.Pos {
	if c.call.Lparen.IsValid() {
		return c.call.Lparen
	}
	return c.call.Pos()
}

func (c *callSite) methodName() string { return "(" + typeText(c.iface) + ")." + c.method.Id() }

func (c *callSite) funExpr() string {
	c.texts()
	return c.funText
}

func (c *callSite) callExpr() string {
	c.texts()
	return c.callText
}

func (c *callSite) texts() {
	c.text.Do(func() { c.funText, c.callText = types.ExprString(c.call.Fun), types.ExprString(c.call) })
}

type litKey struct {
	pkg *typedPkg
	lit *ast.FuncLit
}

type addresses struct {
	vars  map[*types.Var]bool
	elems map[types.Type]bool
}

type program struct {
	readVars    sync.Map
	helpers     sync.Map
	fieldOwners sync.Map
	l           *listing
	fset        *token.FileSet
	prog        *ssa.Program
	repo        map[*types.Package]*typedPkg
	pkgs        map[*typedPkg]*ssa.Package
	decls       map[*types.Func]*funcNode
	lits        map[litKey]*funcNode
	byFn        map[*ssa.Function]*funcNode
	instances   map[*ssa.Function]*funcNode
	synth       map[synthKey]*funcNode
	methods     map[methodKey]methodTarget
	unnamedIn   map[methodKey][]*typedPkg
	ownVars     map[ownVarKey]*types.Var
	fields      map[fieldKey]*types.Var
	roots       map[*typedPkg][]*funcNode
	specs       map[*typedPkg][]*funcNode
	taken       map[*typedPkg]addresses
	calls       map[token.Pos]*ast.CallExpr
	cases       map[token.Pos]bool
	locals      map[localKey][]*types.Var
	ids         typeutil.Map

	vars        map[*types.Var]*node
	elems       map[types.Type]*node
	objects     map[objKey]*object
	objCount    int
	typeObjs    map[types.Type]*object
	carriers    map[types.Type]bool
	carry       map[types.Type]bool
	implemented map[implKey]bool
	sockets     []socketDecl
	altered     []*funcNode
	labels      sync.Map
	connOrigins sync.Map
	nodes       int
	funcs       int
	bodies      []*funcNode
	built       bool
	nodesMu     sync.RWMutex
	objMu       sync.RWMutex
	memoMu      sync.RWMutex
	idsMu       sync.RWMutex
}

type socketDecl struct {
	path string
	t    types.Type
}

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

func (p *program) inRepoFunc(fn *ssa.Function) bool {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if origin := fn.Origin(); origin != nil {
		fn = origin
	}
	obj := fn.Object()
	return obj != nil && p.inRepo(obj.Pkg())
}

func (p *program) readVar(n *node) *types.Var {
	v, _ := p.readVars.Load(n)
	vr, _ := v.(*types.Var)
	return vr
}

func (p *program) markAltered(files, specs, lits map[string]map[string]bool) {
	at := func(pos token.Pos) (string, string) {
		position := p.fset.PositionFor(pos, false)
		return position.Filename, fmt.Sprintf("%d:%d", position.Line, position.Column)
	}
	altered := map[*funcNode]bool{}
	for _, n := range p.bodies {
		var marks map[string]map[string]bool
		var pos token.Pos
		switch {
		case n.decl != nil:
			marks, pos = files, n.decl.Pos()
		case n.spec != nil:
			marks, pos = specs, n.spec.Pos()
		case n.lit != nil:
			marks, pos = lits, n.lit.Pos()
		default:
			continue
		}
		if file, place := at(pos); marks[file][place] {
			altered[n] = true
		}
	}
	for _, n := range p.bodies {
		written := n
		for written.yield != nil {
			written = written.outer
		}
		if altered[written] {
			p.altered = append(p.altered, n)
		}
	}
}

func (p *program) newFunc(t *typedPkg, outer *funcNode) *funcNode {
	p.funcs++
	n := &funcNode{id: p.funcs, pkg: t, outer: outer}
	p.bodies = append(p.bodies, n)
	return n
}

func (p *program) buildTemplates() {
	for i := 0; i < len(p.bodies); i++ {
		n := p.bodies[i]
		for _, c := range p.template(n).convs {
			p.resolveMethods(c.typ, n.pkg)
			p.resolveMethods(types.NewPointer(c.typ), n.pkg)
		}
	}
	p.built = true
}

func generic(fn *ssa.Function) bool {
	root := rootOf(fn)
	return root.TypeParams().Len() > 0 && len(root.TypeArgs()) == 0
}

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
		if v.Name() != "" && v.Name() != "_" && !n.copied() {
			n.results[i] = p.varNode(v)
		} else {
			n.results[i] = p.newNode(v.Type())
		}
	}
}

func (p *program) newNode(t types.Type) *node {
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	return p.newNodeLocked(t)
}

func (p *program) newNodeLocked(t types.Type) *node {
	p.nodes++
	return &node{id: p.nodes, typ: t, socketOnly: !p.follows(t)}
}

func (p *program) varNode(v *types.Var) *node {
	if n := p.varNodeOf(v); n != nil {
		return n
	}
	socketOnly := !p.follows(v.Type())
	outside := v.Pkg() != nil && p.ownerOf(v).outside && (v.IsField() || v.Parent() == v.Pkg().Scope())
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	n, ok := p.vars[v]
	if !ok {
		p.nodes++
		n = &node{id: p.nodes, typ: v.Type(), socketOnly: socketOnly, v: v, outside: outside}
		p.vars[v] = n
	}
	return n
}

func (p *program) varNodeOf(v *types.Var) *node {
	p.nodesMu.RLock()
	defer p.nodesMu.RUnlock()
	return p.vars[v]
}

func (p *program) elemNode(elem types.Type) *node {
	if elem == nil || !p.tracked(elem) {
		return nil
	}
	elem = p.intern(elem)
	if n := p.elemNodeOf(elem); n != nil {
		return n
	}
	socketOnly := !p.follows(elem)
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	n, ok := p.elems[elem]
	if !ok {
		p.nodes++
		n = &node{id: p.nodes, typ: elem, socketOnly: socketOnly, elem: true}
		p.elems[elem] = n
	}
	return n
}

func (p *program) elemNodeOf(elem types.Type) *node {
	p.nodesMu.RLock()
	defer p.nodesMu.RUnlock()
	return p.elems[elem]
}

func (p *program) readNode(t types.Type) *node {
	p.nodesMu.Lock()
	defer p.nodesMu.Unlock()
	p.nodes++
	return &node{id: p.nodes, typ: t}
}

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

type fieldKey struct {
	st types.Type
	i  int
}

type fieldOwner struct{ unnamed, outside bool }

func (p *program) field(st types.Type, i int) *types.Var {
	if ptr, ok := st.Underlying().(*types.Pointer); ok {
		st = ptr.Elem()
	}
	st = types.Unalias(p.intern(types.Unalias(st)))
	s, ok := st.Underlying().(*types.Struct)
	if !ok {
		defect("the field selection %d of %s names no field of a struct", i, st)
	}
	return cached(&p.memoMu, p.fields, fieldKey{st, i}, func() *types.Var {
		f := s.Field(i)
		own := types.NewField(f.Pos(), f.Pkg(), f.Name(), f.Type(), f.Embedded())
		_, unnamed := st.(*types.Struct)
		outside := !p.inRepo(f.Pkg())
		if unnamed {
			outside = p.sealedOutside(s)
		}
		p.fieldOwners.Store(own, fieldOwner{unnamed, outside})
		return own
	})
}

func (p *program) sealedOutside(s *types.Struct) bool {
	for i := range s.NumFields() {
		if f := s.Field(i); !f.Exported() && !p.inRepo(f.Pkg()) {
			return true
		}
	}
	return false
}

func (p *program) ownerOf(v *types.Var) fieldOwner {
	if owner, ok := p.fieldOwners.Load(v); ok {
		return owner.(fieldOwner)
	}
	return fieldOwner{outside: !p.inRepo(v.Pkg())}
}

func (p *program) obj(k objKey) *object {
	p.objMu.RLock()
	o, ok := p.objects[k]
	p.objMu.RUnlock()
	if ok {
		return o
	}
	places := p.lostPlaces(k.at)
	p.objMu.Lock()
	defer p.objMu.Unlock()
	if o, ok = p.objects[k]; !ok {
		why := k.why
		if k.pos.IsValid() {
			at := p.fset.Position(k.pos)
			why += fmt.Sprintf(" (%s:%d)", at.Filename, at.Line)
		}
		o = &object{id: p.objCount, kind: k.kind, fn: k.fn, lit: k.lit, site: k.site, why: why, places: places, at: k.at, recv: k.recv}
		p.objCount++
		p.objects[k] = o
	}
	return o
}

func (p *program) funcObj(fn *types.Func) *object {
	return p.obj(objKey{kind: objFunc, fn: fn.Origin()})
}
func (p *program) litObj(n *funcNode) *object { return p.obj(objKey{kind: objLit, lit: n}) }

func (p *program) bodyObj(n *funcNode) *object {
	if n.decl != nil && n.fn.Origin() == nil && n.fn.Synthetic == "" {
		if obj, ok := n.fn.Object().(*types.Func); ok && p.decls[obj] == n {
			return p.funcObj(obj)
		}
	}
	return p.litObj(n)
}

func (p *program) bodyOf(o *object) *funcNode {
	switch o.kind {
	case objFunc:
		return p.decls[o.fn]
	case objLit:
		return o.lit
	}
	return nil
}

func (p *program) conn(site *callSite) *object { return p.obj(objKey{kind: objConn, site: site}) }

func (p *program) made(fn *types.Func, site *callSite) *object {
	return p.obj(objKey{kind: objMade, fn: fn, site: site})
}

func (p *program) typeObj(t types.Type) *object {
	t = p.intern(t)
	p.objMu.Lock()
	defer p.objMu.Unlock()
	o := p.typeObjs[t]
	if o == nil {
		o = &object{id: p.objCount, kind: objType, typ: t}
		p.objCount++
		p.typeObjs[t] = o
	}
	return o
}

func (p *program) unknown(pos token.Pos, at place, format string, args ...any) *object {
	return p.obj(objKey{kind: objUnknown, why: fmt.Sprintf(format, args...), pos: pos, at: at})
}

func (p *program) socket(origin string) *object { return p.obj(objKey{kind: objSocket, why: origin}) }

func varPlace(v *types.Var) place { return place{kind: placeVariable, v: v} }

func (p *program) elemPlace(elem types.Type) place {
	return place{kind: placeElement, t: p.intern(elem)}
}

func (p *program) pointerPlace(t types.Type) place {
	return place{kind: placePointer, t: p.intern(t)}
}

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

func (p *program) placeText(pl place) string {
	switch pl.kind {
	case placeVariable:
		return "variable " + p.fset.Position(pl.v.Pos()).String()
	case placeElement:
		return "element " + typeText(pl.t)
	}
	return "pointer " + typeText(pl.t)
}

func (p *program) intern(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	p.idsMu.RLock()
	c := p.ids.At(t)
	p.idsMu.RUnlock()
	if c != nil {
		return c.(types.Type)
	}
	p.idsMu.Lock()
	defer p.idsMu.Unlock()
	if c := p.ids.At(t); c != nil {
		return c.(types.Type)
	}
	p.ids.Set(t, t)
	return t
}

func declaredName(obj *types.TypeName) string {
	pkg := obj.Pkg()
	if pkg == nil {
		return obj.Name()
	}
	if pkg.Scope().Lookup(obj.Name()) == obj {
		return pkg.Path() + "." + obj.Name()
	}
	in, name := enclosingFunc(pkg, obj.Pos())
	name += obj.Name()
	var before int
	if in == nil {
		before = initializerTypesBefore(pkg, obj)
	} else {
		before = typesNamed(in, obj.Name(), func(at token.Pos) bool { return at < obj.Pos() })
	}
	if before > 0 {
		name += fmt.Sprintf("#%d", before+1)
	}
	return pkg.Path() + "." + name
}

func enclosingFunc(pkg *types.Package, pos token.Pos) (*types.Scope, string) {
	for _, name := range pkg.Scope().Names() {
		switch obj := pkg.Scope().Lookup(name).(type) {
		case *types.Func:
			if obj.Scope() != nil && obj.Scope().Contains(pos) {
				return obj.Scope(), name + "."
			}
		case *types.TypeName:
			named, ok := obj.Type().(*types.Named)
			for i := 0; ok && i < named.NumMethods(); i++ {
				if m := named.Method(i); m.Scope() != nil && m.Scope().Contains(pos) {
					return m.Scope(), name + "." + m.Name() + "."
				}
			}
		}
	}
	return nil, "the initializers."
}

func initializerTypesBefore(pkg *types.Package, obj *types.TypeName) int {
	n := 0
	for i := range pkg.Scope().NumChildren() {
		file := pkg.Scope().Child(i)
		here := file.Contains(obj.Pos())
		for j := range file.NumChildren() {
			body := file.Child(j)
			if in, _ := enclosingFunc(pkg, body.Pos()); in == nil {
				n += typesNamed(body, obj.Name(), func(at token.Pos) bool { return !here || at < obj.Pos() })
			}
		}
		if here {
			break
		}
	}
	return n
}

func typesNamed(scope *types.Scope, name string, counts func(at token.Pos) bool) int {
	n := 0
	if t, ok := scope.Lookup(name).(*types.TypeName); ok && counts(t.Pos()) {
		if _, param := t.Type().(*types.TypeParam); !param {
			n++
		}
	}
	for i := range scope.NumChildren() {
		n += typesNamed(scope.Child(i), name, counts)
	}
	return n
}

func typeText(t types.Type) string {
	var b strings.Builder
	writeType(&b, t, nil)
	return b.String()
}

func writeType(b *strings.Builder, t types.Type, open []*types.Interface) {
	switch t := types.Unalias(t).(type) {
	case nil:
		b.WriteString("<nil>")
	case *types.Basic:
		b.WriteString(types.Typ[t.Kind()].Name())
	case *types.Named:
		b.WriteString(declaredName(t.Obj()))
		if args := t.TypeArgs(); args.Len() > 0 {
			b.WriteByte('[')
			for i := range args.Len() {
				if i > 0 {
					b.WriteString(", ")
				}
				writeType(b, args.At(i), open)
			}
			b.WriteByte(']')
		}
	case *types.TypeParam:
		fmt.Fprintf(b, "$%d", t.Index())
	case *types.Pointer:
		b.WriteByte('*')
		writeType(b, t.Elem(), open)
	case *types.Slice:
		b.WriteString("[]")
		writeType(b, t.Elem(), open)
	case *types.Array:
		fmt.Fprintf(b, "[%d]", t.Len())
		writeType(b, t.Elem(), open)
	case *types.Map:
		b.WriteString("map[")
		writeType(b, t.Key(), open)
		b.WriteByte(']')
		writeType(b, t.Elem(), open)
	case *types.Chan:
		b.WriteString(map[types.ChanDir]string{types.SendRecv: "chan (", types.SendOnly: "chan<- (", types.RecvOnly: "<-chan ("}[t.Dir()])
		writeType(b, t.Elem(), open)
		b.WriteByte(')')
	case *types.Signature:
		b.WriteString("func")
		writeSignature(b, t, open)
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
			writeType(b, f.Type(), open)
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
		if slices.ContainsFunc(open, func(in *types.Interface) bool { return types.Identical(in, t) }) {
			b.WriteString("interface{...}")
			return
		}
		open = append(open, t)
		b.WriteString("interface{")
		for i := range t.NumMethods() {
			if i > 0 {
				b.WriteString("; ")
			}
			m := t.Method(i)
			b.WriteString(m.Id())
			writeSignature(b, m.Type().(*types.Signature), open)
		}
		b.WriteByte('}')
	case *types.Tuple:
		b.WriteByte('(')
		for i := range t.Len() {
			if i > 0 {
				b.WriteString(", ")
			}
			writeType(b, t.At(i).Type(), open)
		}
		b.WriteByte(')')
	default:
		b.WriteString(t.String())
	}
}

func writeSignature(b *strings.Builder, sig *types.Signature, open []*types.Interface) {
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
		writeType(b, t, open)
	}
	b.WriteByte(')')
	switch results := sig.Results(); results.Len() {
	case 0:
	case 1:
		b.WriteByte(' ')
		writeType(b, results.At(0).Type(), open)
	default:
		b.WriteByte(' ')
		writeType(b, results, open)
	}
}

func isFunc(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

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
	if iface.NumMethods() == 0 {
		return false
	}
	for i := range iface.NumMethods() {
		if m := iface.Method(i); !m.Exported() && !p.inRepo(m.Pkg()) {
			return false
		}
	}
	return true
}

func (p *program) follows(t types.Type) bool {
	return isFunc(t) || isNATS(t) || p.repoInterface(t) || quiet(t)
}

func (p *program) tracked(t types.Type) bool {
	return p.follows(t) || p.carriesSocket(t)
}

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

func (p *program) carries(t types.Type) bool {
	return cached(&p.memoMu, p.carry, p.intern(t), func() bool { return p.carriesIn(t, map[types.Type]bool{}) })
}

func (p *program) carriesIn(t types.Type, seen map[types.Type]bool) bool {
	t = p.intern(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if isNATS(t) || p.carriesSocket(t) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Signature, *types.Interface:
		return true
	case *types.Pointer:
		return p.carriesIn(u.Elem(), seen)
	case *types.Struct:
		for i := range u.NumFields() {
			if p.carriesIn(u.Field(i).Type(), seen) {
				return true
			}
		}
	case *types.Slice:
		return p.carriesIn(u.Elem(), seen)
	case *types.Array:
		return p.carriesIn(u.Elem(), seen)
	case *types.Chan:
		return p.carriesIn(u.Elem(), seen)
	case *types.Map:
		return p.carriesIn(u.Key(), seen) || p.carriesIn(u.Elem(), seen)
	}
	return false
}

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

func (s *callSite) paramType(i int) types.Type {
	if s.sig == nil {
		return nil
	}
	params := s.sig.Params()
	switch {
	case s.sig.Variadic() && i >= params.Len()-1:
		last := params.At(params.Len() - 1).Type()
		if s.ellipsis {
			return last
		}
		return containerElem(last)
	case i < params.Len():
		return params.At(i).Type()
	}
	return nil
}

func isSynctestStart(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "testing/synctest" && recvTypeName(fn) == "" && (fn.Name() == "Test" || fn.Name() == "Run")
}
