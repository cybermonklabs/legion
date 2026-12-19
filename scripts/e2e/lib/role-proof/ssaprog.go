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
		prog:        ssa.NewProgram(l.r.fset, ssa.BareInits),
		repo:        map[*types.Package]*typedPkg{},
		pkgs:        map[*typedPkg]*ssa.Package{},
		decls:       map[*types.Func]*funcNode{},
		lits:        map[litKey]*funcNode{},
		byFn:        map[*ssa.Function]*funcNode{},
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

func isPointer(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok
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
			p.lits[litKey{t, syntax}] = n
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

func (p *program) thunkNode(fn *ssa.Function, m *types.Func) *funcNode {
	if n := p.byFn[fn]; n != nil {
		return n
	}
	t := p.repo[m.Pkg()]
	if t == nil {
		t = p.promotedOnto(fn)
	}
	if t == nil || len(fn.Blocks) == 0 {
		return nil
	}
	n := p.newFunc(t, nil)
	n.fn, n.thunk, n.sig = fn, m, fn.Signature
	p.setResults(n)
	p.byFn[fn] = n
	return n
}

func (p *program) promotedOnto(fn *ssa.Function) *typedPkg {
	named := promotedType(fn)
	if named == nil {
		return nil
	}
	return p.repo[named.Obj().Pkg()]
}

func promotedType(fn *ssa.Function) *types.Named {
	var recv types.Type
	switch sig := fn.Signature; {
	case sig.Recv() != nil:
		recv = sig.Recv().Type()
	case sig.Params().Len() > 0:
		recv = sig.Params().At(0).Type()
	default:
		return nil
	}
	named, ok := types.Unalias(derefType(recv)).(*types.Named)
	if !ok || types.IsInterface(named) {
		return nil
	}
	return named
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
	if !pos.IsValid() || fn.Pkg == nil {
		return nil
	}
	elem := derefType(t)
	var vars []*types.Var
	for _, v := range p.locals[localKey{fn.Pkg.Pkg, pos}] {
		if v.Pkg() == nil || v.Parent() != v.Pkg().Scope() {
			if !v.IsField() && types.Identical(v.Type(), elem) {
				vars = append(vars, v)
			}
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
		if n.fn != nil && n.thunk == nil {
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
	if n.fn == nil {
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
