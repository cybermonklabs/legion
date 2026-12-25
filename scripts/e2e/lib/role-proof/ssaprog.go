//go:build ignore

package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type runnerDefect string

func defect(format string, args ...any) {
	panic(runnerDefect(fmt.Sprintf(format, args...)))
}

func guard(keep func(runnerDefect), work func()) {
	defer func() {
		if r := recover(); r != nil {
			d, ok := r.(runnerDefect)
			if !ok {
				panic(r)
			}
			keep(d)
		}
	}()
	work()
}

func newProgram(l *listing) *program {
	p := &program{
		l:           l,
		fset:        l.r.fset,
		prog:        ssa.NewProgram(l.r.fset, ssa.BareInits|ssa.InstantiateGenerics),
		repo:        map[*types.Package]*typedPkg{},
		pkgs:        map[*typedPkg]*ssa.Package{},
		decls:       map[*types.Func]*funcNode{},
		lits:        map[litKey]*funcNode{},
		byFn:        map[*ssa.Function]*funcNode{},
		instances:   map[*ssa.Function]*funcNode{},
		synth:       map[synthKey]*funcNode{},
		methods:     map[methodKey]methodTarget{},
		instVars:    map[instVarKey]*types.Var{},
		roots:       map[*typedPkg][]*funcNode{},
		specs:       map[*typedPkg][]*funcNode{},
		taken:       map[*typedPkg]addresses{},
		calls:       map[token.Pos]*ast.CallExpr{},
		cases:       map[token.Pos]bool{},
		locals:      map[localKey][]*types.Var{},
		vars:        map[*types.Var]*node{},
		elems:       map[types.Type]*node{},
		objects:     map[objKey]*object{},
		typeObjs:    map[types.Type]*object{},
		carriers:    map[types.Type]bool{},
		carry:       map[types.Type]bool{},
		implemented: map[implKey]bool{},
	}
	p.ids.SetHasher(typeutil.MakeHasher())
	ids := slices.Sorted(maps.Keys(l.typed))
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil {
			p.repo[t.types] = t
		}
	}
	var built []*typedPkg
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil && len(t.errs) == 0 {
			p.pkgs[t] = p.prog.CreatePackage(t.types, t.files, t.info, false)
			built = append(built, t)
		}
	}
	outside := map[*types.Package]bool{}
	for _, t := range built {
		for _, imp := range t.types.Imports() {
			if p.repo[imp] == nil && !outside[imp] && p.prog.Package(imp) == nil {
				outside[imp] = true
				p.prog.CreatePackage(imp, nil, nil, true)
			}
		}
	}
	p.buildSSA(built)
	for _, t := range built {
		p.indexSyntax(t)
	}
	for _, t := range built {
		p.indexBodies(t)
	}
	p.markAddresses()
	p.sockets = socketTypes(l)
	p.buildTemplates()
	return p
}

func (p *program) buildSSA(pkgs []*typedPkg) {
	var next sync.Mutex
	var first runnerDefect
	queue := slices.Clone(pkgs)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(pkgs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				next.Lock()
				if len(queue) == 0 || first != "" {
					next.Unlock()
					return
				}
				t := queue[0]
				queue = queue[1:]
				next.Unlock()
				guard(func(d runnerDefect) {
					next.Lock()
					if first == "" {
						first = d
					}
					next.Unlock()
				}, func() {
					defer func() {
						if r := recover(); r != nil {
							defect("the SSA of %s cannot be built: %v", t.id, r)
						}
					}()
					p.pkgs[t].Build()
				})
			}
		}()
	}
	wg.Wait()
	if first != "" {
		panic(first)
	}
}

func (p *program) indexSyntax(t *typedPkg) {
	info := t.info
	p.taken[t] = addresses{vars: map[*types.Var]bool{}, elems: map[types.Type]bool{}}
	for ident, obj := range info.Defs {
		if v, ok := obj.(*types.Var); ok {
			key := localKey{t.types, ident.Pos()}
			p.locals[key] = append(p.locals[key], v)
		}
	}
	implicits := slices.SortedFunc(maps.Keys(info.Implicits), func(x, y ast.Node) int { return cmp.Compare(x.Pos(), y.Pos()) })
	for _, declared := range implicits {
		if v, ok := info.Implicits[declared].(*types.Var); ok {
			if key := (localKey{t.types, v.Pos()}); !slices.Contains(p.locals[key], v) {
				p.locals[key] = append(p.locals[key], v)
			}
		}
	}
	for _, f := range t.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				p.calls[x.Lparen] = x
			case *ast.TypeSwitchStmt:
				for _, clause := range x.Body.List {
					p.cases[clause.Pos()] = true
				}
			}
			return true
		})
	}
}

func (p *program) indexBodies(t *typedPkg) {
	sp := p.pkgs[t]
	for _, f := range t.files {
		for _, declared := range f.Decls {
			if gen, ok := declared.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				for _, spec := range gen.Specs {
					n := p.newFunc(t, nil)
					n.spec = spec.(*ast.ValueSpec)
					p.specs[t] = append(p.specs[t], n)
				}
			}
		}
	}
	sort.SliceStable(p.specs[t], func(i, j int) bool { return p.specs[t][i].spec.Pos() < p.specs[t][j].spec.Pos() })
	for _, f := range t.files {
		for _, declared := range f.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok {
				continue
			}
			n := p.newFunc(t, nil)
			n.decl = decl
			obj, ok := t.info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			n.sig, _ = obj.Type().(*types.Signature)
			fn := p.prog.FuncValue(obj)
			if decl.Body != nil && fn != nil && len(fn.Blocks) > 0 {
				n.fn = fn
				p.decls[obj] = n
				if decl.Recv == nil && decl.Name.Name == "init" {
					p.roots[t] = append(p.roots[t], n)
				}
			}
			p.setResults(n)
			if n.fn != nil {
				p.indexAnon(t, n, n.fn.AnonFuncs)
			}
		}
	}
	if init := sp.Func("init"); init != nil {
		for _, anon := range init.AnonFuncs {
			p.indexAnon(t, p.specAt(t, anon.Pos()), []*ssa.Function{anon})
		}
	}
	p.roots[t] = append(p.roots[t], p.specs[t]...)
}

func (p *program) indexAnon(t *typedPkg, outer *funcNode, anons []*ssa.Function) {
	for _, anon := range anons {
		n := p.newFunc(t, outer)
		n.fn = anon
		p.byFn[anon] = n
		n.sig = anon.Signature
		switch syntax := anon.Syntax().(type) {
		case *ast.FuncLit:
			n.lit = syntax
			if rootOf(anon).Origin() == nil {
				p.lits[litKey{t, syntax}] = n
			}
		case *ast.RangeStmt:
			n.yield = syntax
		default:
			defect("the SSA function %s of %s has syntax %T, which is neither a function literal nor a range-over-func loop", anon, t.id, anon.Syntax())
		}
		p.setResults(n)
		p.indexAnon(t, n, anon.AnonFuncs)
	}
}

func (p *program) specAt(t *typedPkg, pos token.Pos) *funcNode {
	specs := p.specs[t]
	i := sort.Search(len(specs), func(i int) bool { return specs[i].spec.Pos() > pos }) - 1
	if i >= 0 && pos < specs[i].spec.End() {
		return specs[i]
	}
	return nil
}

// bodyNode is the body that a function value, a callee or a method of the program enters: a
// declaration or a function literal of the repository, an instance of a repository generic
// function, or SSA's wrapper, thunk or bound method of a method; nil where the function is outside
// the repository or has no body. holder is the package whose code names fn.
func (p *program) bodyNode(fn *ssa.Function, holder *typedPkg) *funcNode {
	switch {
	case fn.Parent() != nil:
		n := p.byFn[fn]
		if n == nil {
			defect("the SSA function %s is no body the program indexed", fn)
		}
		return n
	case fn.Origin() != nil:
		return p.instanceNode(fn)
	case fn.Synthetic != "":
		return p.syntheticNode(fn, holder)
	}
	if obj, ok := fn.Object().(*types.Func); ok {
		return p.decls[obj]
	}
	return nil
}

func (p *program) instanceNode(fn *ssa.Function) *funcNode {
	if n, ok := p.instances[fn]; ok {
		return n
	}
	var n *funcNode
	obj, _ := fn.Origin().Object().(*types.Func)
	if origin := p.decls[obj]; origin != nil && len(fn.Blocks) > 0 {
		n = p.newFunc(origin.pkg, nil)
		n.fn, n.decl, n.sig = fn, origin.decl, fn.Signature
		n.takes = p.typePkgs(fn.TypeArgs()...)
		p.markFunc(origin.pkg, fn)
		p.setResults(n)
		p.indexAnon(origin.pkg, n, fn.AnonFuncs)
	}
	p.instances[fn] = n
	return n
}

type synthKey struct {
	fn  *ssa.Function
	pkg *typedPkg
}

// syntheticNode is SSA's wrapper of a promoted method, thunk of a method expression or bound
// method of a method value, under the package that declares its receiver's named type, or under
// holder where that type is an interface or has no name; nil where the receiver's named type is
// declared outside the repository, whose method is then classified as a function outside it.
func (p *program) syntheticNode(fn *ssa.Function, holder *typedPkg) *funcNode {
	if len(fn.Blocks) == 0 {
		return nil
	}
	t := holder
	if named, ok := types.Unalias(derefType(receiverOf(fn))).(*types.Named); ok && !types.IsInterface(named) {
		t = p.repo[named.Obj().Pkg()]
	}
	if t == nil {
		return nil
	}
	key := synthKey{fn, t}
	if n := p.synth[key]; n != nil {
		return n
	}
	n := p.newFunc(t, nil)
	n.fn, n.sig = fn, fn.Signature
	n.takes = slices.DeleteFunc(p.typePkgs(receiverOf(fn)), func(taken *typedPkg) bool { return taken == t })
	p.synth[key] = n
	p.markFunc(t, fn)
	p.setResults(n)
	return n
}

// typePkgs is the repository package of each named type that ts name: the types themselves, their
// type arguments, elements, fields, parameters and results. A named type's own declaration needs
// no walk, since a binary that links the type's package links each package that declaration names.
func (p *program) typePkgs(ts ...types.Type) []*typedPkg {
	seen := map[*typedPkg]bool{}
	var walk func(t types.Type)
	walkTuple := func(tuple *types.Tuple) {
		for i := range tuple.Len() {
			walk(tuple.At(i).Type())
		}
	}
	walk = func(t types.Type) {
		switch t := types.Unalias(t).(type) {
		case *types.Named:
			if tp := p.repo[t.Obj().Pkg()]; tp != nil {
				seen[tp] = true
			}
			for i := range t.TypeArgs().Len() {
				walk(t.TypeArgs().At(i))
			}
		case *types.Pointer:
			walk(t.Elem())
		case *types.Slice:
			walk(t.Elem())
		case *types.Array:
			walk(t.Elem())
		case *types.Chan:
			walk(t.Elem())
		case *types.Map:
			walk(t.Key())
			walk(t.Elem())
		case *types.Signature:
			walkTuple(t.Params())
			walkTuple(t.Results())
		case *types.Struct:
			for i := range t.NumFields() {
				walk(t.Field(i).Type())
			}
		case *types.Interface:
			for i := range t.NumEmbeddeds() {
				walk(t.EmbeddedType(i))
			}
			for i := range t.NumExplicitMethods() {
				walk(t.ExplicitMethod(i).Type())
			}
		}
	}
	for _, t := range ts {
		if t != nil {
			walk(t)
		}
	}
	return slices.SortedFunc(maps.Keys(seen), func(x, y *typedPkg) int { return strings.Compare(x.id, y.id) })
}

func receiverOf(fn *ssa.Function) types.Type {
	switch {
	case fn.Signature.Recv() != nil:
		return fn.Signature.Recv().Type()
	case strings.HasPrefix(fn.Synthetic, "bound") && len(fn.FreeVars) == 1:
		return fn.FreeVars[0].Type()
	case strings.HasPrefix(fn.Synthetic, "thunk") && len(fn.Params) > 0:
		return fn.Params[0].Type()
	}
	return nil
}

type methodKey struct {
	t    types.Type
	pkg  *types.Package
	name string
}

type methodTarget struct {
	body *funcNode
	fn   *types.Func
}

// methodBody is what a call of m on a value of dynamic type t enters, by the method set SSA gives
// t: a repository method or instance, or SSA's wrapper of a promoted method; fn is the method a
// call outside the repository is classified as. The fixpoints read the targets the templates
// resolved, so a type converted to an interface has each of its methods resolved before them.
func (p *program) methodBody(t types.Type, m *types.Func, holder *typedPkg) methodTarget {
	key := methodKey{p.intern(t), nil, m.Name()}
	if !m.Exported() {
		key.pkg = m.Pkg()
	}
	p.memoMu.RLock()
	target, ok := p.methods[key]
	p.memoMu.RUnlock()
	if ok {
		return target
	}
	if p.built {
		defect("the method %s of %s was not resolved before the fixpoints ran", m.Name(), t)
	}
	if sel := p.prog.MethodSets.MethodSet(t).Lookup(m.Pkg(), m.Name()); sel != nil {
		target.fn = sel.Obj().(*types.Func)
		if fn := p.prog.MethodValue(sel); fn != nil {
			target.body = p.bodyNode(fn, holder)
		}
	}
	p.memoMu.Lock()
	p.methods[key] = target
	p.memoMu.Unlock()
	return target
}

func (p *program) resolveMethods(t types.Type, holder *typedPkg) {
	methods := p.prog.MethodSets.MethodSet(t)
	for i := range methods.Len() {
		p.methodBody(t, methods.At(i).Obj().(*types.Func), holder)
	}
}

func (p *program) targetObj(t methodTarget) *object {
	switch {
	case t.body != nil:
		return p.bodyObj(t.body)
	case t.fn != nil:
		return p.funcObj(t.fn)
	}
	return nil
}

type instVarKey struct {
	fn *ssa.Function
	v  *types.Var
	i  int
}

// instVar is the variable of an instance's or a wrapper's body for v, a variable of the generic
// declaration whose type there is a type parameter, or for the i-th parameter of a body that has
// no variable for it: the SSA form of an instance names its generic declaration's variables, so
// each instance gets one of its own, typed by the instance.
func (p *program) instVar(fn *ssa.Function, v *types.Var, i int, name string, pos token.Pos, t types.Type) *types.Var {
	key := instVarKey{fn, v, i}
	p.memoMu.RLock()
	iv := p.instVars[key]
	p.memoMu.RUnlock()
	if iv != nil {
		return iv
	}
	var pkg *types.Package
	if v != nil {
		pkg = v.Pkg()
	}
	p.memoMu.Lock()
	defer p.memoMu.Unlock()
	if iv = p.instVars[key]; iv == nil {
		iv = types.NewParam(pos, pkg, name, t)
		p.instVars[key] = iv
	}
	return iv
}

// paramVar is the variable of the i-th parameter of fn's body, the receiver first.
func (p *program) paramVar(fn *ssa.Function, i int) *types.Var {
	prm := fn.Params[i]
	v, _ := prm.Object().(*types.Var)
	if v != nil && types.Identical(v.Type(), prm.Type()) {
		return v
	}
	return p.instVar(fn, nil, i, prm.Name(), prm.Pos(), prm.Type())
}

// freeVarVar is the variable of a bound method's receiver, the one free variable of SSA's bound
// wrapper, which holds the receiver's value rather than an address.
func (p *program) freeVarVar(fn *ssa.Function, i int) *types.Var {
	fv := fn.FreeVars[i]
	return p.instVar(fn, nil, -1-i, fv.Name(), fv.Pos(), fv.Type())
}

func rootOf(fn *ssa.Function) *ssa.Function {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	return fn
}

func (p *program) localVar(pos token.Pos, t types.Type, fn *ssa.Function) *types.Var {
	vars := p.localVars(pos, t, fn)
	if len(vars) == 0 {
		return nil
	}
	return vars[0]
}

type localKey struct {
	pkg *types.Package
	pos token.Pos
}

func (p *program) localVars(pos token.Pos, t types.Type, fn *ssa.Function) []*types.Var {
	root := rootOf(fn)
	pkg := root.Pkg
	if origin := root.Origin(); origin != nil {
		pkg = origin.Pkg
	}
	if !pos.IsValid() || pkg == nil {
		return nil
	}
	elem := derefType(t)
	var vars []*types.Var
	for _, v := range p.locals[localKey{pkg.Pkg, pos}] {
		if v.IsField() || (v.Pkg() != nil && v.Parent() == v.Pkg().Scope()) {
			continue
		}
		switch {
		case types.Identical(v.Type(), elem):
			vars = append(vars, v)
		case root.Origin() != nil:
			vars = append(vars, p.instVar(root, v, 0, v.Name(), v.Pos(), elem))
		}
	}
	if len(vars) > 0 {
		return vars
	}
	for f := fn; f != nil; f = f.Parent() {
		results := f.Signature.Results()
		for i := range results.Len() {
			if r := results.At(i); r.Pos() == pos && types.Identical(r.Type(), elem) {
				return []*types.Var{r}
			}
		}
	}
	return nil
}

func (p *program) markAddresses() {
	pkgs := slices.SortedFunc(maps.Keys(p.pkgs), func(x, y *typedPkg) int { return cmp.Compare(x.id, y.id) })
	for _, t := range pkgs {
		p.markFunc(t, p.pkgs[t].Func("init"))
	}
	for _, n := range p.bodies {
		if n.fn != nil {
			p.markFunc(n.pkg, n.fn)
		}
	}
}

func (p *program) markFunc(t *typedPkg, fn *ssa.Function) {
	own := p.taken[t]
	var operands []*ssa.Value
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			operands = instr.Operands(operands[:0])
			for _, op := range operands {
				if *op != nil && !loadsOrSelects(instr, op) {
					p.markAddress(own, fn, *op)
				}
			}
		}
	}
}

func loadsOrSelects(instr ssa.Instruction, op *ssa.Value) bool {
	switch x := instr.(type) {
	case *ssa.UnOp:
		return x.Op == token.MUL && op == &x.X
	case *ssa.Store:
		return op == &x.Addr
	case *ssa.FieldAddr:
		return op == &x.X
	case *ssa.IndexAddr:
		return op == &x.X
	case *ssa.MakeClosure:
		if op == &x.Fn {
			return false
		}
		switch x.Fn.(*ssa.Function).Syntax().(type) {
		case *ast.FuncLit, *ast.RangeStmt:
			return true
		}
	}
	return false
}

func (p *program) markAddress(own addresses, fn *ssa.Function, v ssa.Value) {
	switch a := v.(type) {
	case *ssa.Alloc, *ssa.FreeVar:
		for _, lv := range p.localVars(a.Pos(), a.Type(), fn) {
			own.vars[lv] = true
		}
	case *ssa.Global:
		if g, ok := a.Object().(*types.Var); ok {
			own.vars[g] = true
		}
	case *ssa.FieldAddr:
		own.vars[p.field(derefType(a.X.Type()), a.Field)] = true
	case *ssa.IndexAddr:
		own.elems[p.intern(derefType(a.Type()))] = true
	}
}

func (p *program) template(n *funcNode) *template {
	if n.tmpl != nil {
		return n.tmpl
	}
	if p.built {
		defect("the template of %s was not built before the fixpoints ran", n.describe(p.fset))
	}
	if n.spec != nil {
		p.initTemplates(n.pkg)
		return n.tmpl
	}
	n.tmpl = &template{}
	if n.fn == nil || generic(n.fn) {
		return n.tmpl
	}
	g := newGenerator(p, n.fn, n)
	g.scanSyntax(n)
	g.body()
	return n.tmpl
}

func (p *program) initTemplates(t *typedPkg) {
	for _, n := range p.specs[t] {
		n.tmpl = &template{}
	}
	init := p.pkgs[t].Func("init")
	g := newGenerator(p, init, nil)
	for _, n := range p.specs[t] {
		g.scanSyntax(n)
	}
	var owner *funcNode
	if len(p.specs[t]) > 0 {
		owner = p.specs[t][0]
	}
	for _, b := range init.Blocks {
		for _, instr := range b.Instrs {
			if call, ok := instr.(*ssa.Call); ok {
				if fn := call.Call.StaticCallee(); fn != nil && fn.Pkg == init.Pkg && fn.Object() != nil && fn.Object().Name() == "init" {
					continue
				}
			}
			pos := instr.Pos()
			if call := packingCall(instr); call.IsValid() {
				pos = call
			}
			if pos.IsValid() {
				owner = p.specAt(t, pos)
				if owner == nil {
					defect("the initializer of %s has an instruction %T at %s in no package-level variable specification", t.id, instr, p.fset.Position(pos))
				}
			} else if owned(instr) {
				defect("the initializer of %s has an instruction %T with no position, whose specification it cannot tell", t.id, instr)
			}
			if owner == nil {
				continue
			}
			g.node = owner
			g.transfer(instr)
		}
	}
}

func packingCall(instr ssa.Instruction) token.Pos {
	store, ok := instr.(*ssa.Store)
	if !ok {
		return token.NoPos
	}
	elem, ok := store.Addr.(*ssa.IndexAddr)
	if !ok {
		return token.NoPos
	}
	array, ok := elem.X.(*ssa.Alloc)
	if !ok || array.Comment != "varargs" {
		return token.NoPos
	}
	for _, use := range *array.Referrers() {
		if slice, ok := use.(*ssa.Slice); ok {
			for _, use := range *slice.Referrers() {
				if call, ok := use.(ssa.CallInstruction); ok {
					return call.Common().Pos()
				}
			}
		}
	}
	return token.NoPos
}

func owned(instr ssa.Instruction) bool {
	switch instr.(type) {
	case *ssa.Call, *ssa.Go, *ssa.Defer, *ssa.Store, *ssa.MapUpdate, *ssa.Send:
		return true
	}
	return false
}
