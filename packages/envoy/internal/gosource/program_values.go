package gosource

import (
	"go/ast"
	"go/types"
	"slices"
)

func bodyOf(node ast.Node) *ast.BlockStmt {
	switch node := node.(type) {
	case *ast.FuncDecl:
		return node.Body
	case *ast.FuncLit:
		return node.Body
	}
	return nil
}

func calledIdent(fun ast.Expr) *ast.Ident {
	fun = ast.Unparen(fun)
	switch e := fun.(type) {
	case *ast.IndexExpr:
		fun = e.X
	case *ast.IndexListExpr:
		fun = e.X
	}
	switch e := fun.(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

func (p *Program) staticDecl(pkg *programPackage, call *ast.CallExpr) *ast.FuncDecl {
	id := calledIdent(call.Fun)
	if id == nil {
		return nil
	}
	f, ok := pkg.info.Uses[id].(*types.Func)
	if !ok || interfaceMethod(f) {
		return nil
	}
	return p.decls[f.Origin()]
}

func (p *Program) fieldTargets(pkg *programPackage, call *ast.CallExpr) []ast.Node {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := pkg.info.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	var targets []ast.Node
	for _, value := range p.fields[selection.Obj().(*types.Var).Origin()] {
		found, _ := p.funcValue(value.pkg, value.expr, value.result, map[valueKey]bool{})
		targets = append(targets, found...)
	}
	return targets
}

func (p *Program) funcValue(pkg *programPackage, expr ast.Expr, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		return []ast.Node{e}, nil
	case *ast.UnaryExpr:
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.CallExpr:
		if !pkg.info.Types[e.Fun].IsType() {
			return p.returnedValues(pkg, e, result, seen)
		}
		if len(e.Args) == 1 {
			return p.funcValue(pkg, e.Args[0], 0, seen)
		}
	case *ast.Ident:
		return p.namedValue(pkg, e, expr, seen)
	case *ast.SelectorExpr:
		if selection := pkg.info.Selections[e]; selection != nil && selection.Kind() == types.FieldVal {
			field := selection.Obj().(*types.Var).Origin()
			return p.storedValues(p.fields[field], field, seen)
		}
		return p.namedValue(pkg, e.Sel, expr, seen)
	case *ast.CompositeLit:
		return p.eachValue(pkg, e.Elts, seen)
	case *ast.SliceExpr:
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.IndexExpr:
		if f, ok := pkg.info.Uses[calledIdent(e)].(*types.Func); ok {
			return p.funcTargets(f), nil
		}
		return p.funcValue(pkg, e.X, 0, seen)
	case *ast.IndexListExpr:
		if f, ok := pkg.info.Uses[calledIdent(e)].(*types.Func); ok {
			return p.funcTargets(f), nil
		}
	}
	return nil, []ast.Expr{expr}
}

func (p *Program) eachValue(pkg *programPackage, exprs []ast.Expr, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	var targets []ast.Node
	var unfollowed []ast.Expr
	for _, expr := range exprs {
		if pair, ok := expr.(*ast.KeyValueExpr); ok {
			expr = pair.Value
		}
		found, missed := p.funcValue(pkg, expr, 0, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) namedValue(pkg *programPackage, id *ast.Ident, expr ast.Expr, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	switch obj := pkg.info.Uses[id].(type) {
	case *types.Func:
		return p.funcTargets(obj), nil
	case *types.Var:
		values := p.assigned[obj]
		if ref, ok := p.params[obj]; ok && p.escaped[obj] {
			values = append(slices.Clip(values), p.arguments(ref)...)
		}
		return p.storedValues(values, obj, seen)
	case nil, *types.Nil:
		return nil, nil
	}
	return nil, []ast.Expr{expr}
}

func (p *Program) arguments(ref paramRef) []programValue {
	decl, ok := ref.owner.(*ast.FuncDecl)
	if !ok || p.owners[decl] == p.main {
		return nil
	}
	params := p.owners[decl].info.Defs[decl.Name].Type().(*types.Signature)
	var values []programValue
	for _, site := range p.callers[decl] {
		args, index := site.call.Args, ref.index
		if selector, ok := ast.Unparen(site.call.Fun).(*ast.SelectorExpr); ok {
			if selection := site.pkg.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
				index++
			}
		}
		if len(args) == 1 {
			if _, tuple := site.pkg.info.Types[args[0]].Type.(*types.Tuple); tuple {
				values = append(values, programValue{site.pkg, args[0], index})
				continue
			}
		}
		last := index + 1
		if params.Variadic() && ref.index == params.Params().Len()-1 {
			last = len(args)
		}
		for _, arg := range args[min(index, len(args)):min(last, len(args))] {
			values = append(values, programValue{site.pkg, arg, 0})
		}
	}
	return values
}

func (p *Program) storedValues(values []programValue, v *types.Var, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	if seen[valueKey{v, 0}] {
		return nil, nil
	}
	seen[valueKey{v, 0}] = true
	var targets []ast.Node
	var unfollowed []ast.Expr
	for _, value := range values {
		found, missed := p.funcValue(value.pkg, value.expr, value.result, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) returnedValues(pkg *programPackage, call *ast.CallExpr, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	var targets, callees []ast.Node
	var unfollowed []ast.Expr
	id := calledIdent(call.Fun)
	if id != nil && pkg.info.Uses[id] == nil {
		for _, arg := range call.Args {
			if holdsFunc(pkg.info.Types[arg].Type) {
				found, missed := p.funcValue(pkg, arg, 0, seen)
				targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
			}
		}
		return targets, unfollowed
	}
	switch f := pkg.info.Uses[id].(type) {
	case *types.Builtin:
		if f.Name() == "append" {
			return p.eachValue(pkg, call.Args, seen)
		}
		return nil, nil
	case *types.Func:
		if seen[valueKey{f.Origin(), result}] {
			return nil, nil
		}
		seen[valueKey{f.Origin(), result}] = true
		callees = p.funcTargets(f)
	default:
		callees, unfollowed = p.funcValue(pkg, call.Fun, 0, seen)
	}
	for _, callee := range callees {
		found, missed := p.returnedBy(callee, result, seen)
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	return targets, unfollowed
}

func (p *Program) returnedBy(callee ast.Node, result int, seen map[valueKey]bool) ([]ast.Node, []ast.Expr) {
	pkg := p.owners[callee]
	var signature *types.Signature
	switch callee := callee.(type) {
	case *ast.FuncDecl:
		signature, _ = pkg.info.Defs[callee.Name].Type().(*types.Signature)
	case *ast.FuncLit:
		signature, _ = pkg.info.Types[callee].Type.(*types.Signature)
	}
	var targets []ast.Node
	var unfollowed []ast.Expr
	follow := func(found []ast.Node, missed []ast.Expr) {
		targets, unfollowed = append(targets, found...), append(unfollowed, missed...)
	}
	ast.Inspect(bodyOf(callee), func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			switch {
			case len(node.Results) == 0:
				if signature != nil && result < signature.Results().Len() {
					named := signature.Results().At(result)
					follow(p.storedValues(p.assigned[named], named, seen))
				}
			case len(node.Results) == 1:
				follow(p.funcValue(pkg, node.Results[0], result, seen))
			case result < len(node.Results):
				follow(p.funcValue(pkg, node.Results[result], 0, seen))
			}
		}
		return true
	})
	return targets, unfollowed
}

func holdsFunc(t types.Type) bool {
	for range 8 {
		if t == nil {
			return false
		}
		switch u := t.Underlying().(type) {
		case *types.Signature:
			return true
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		case *types.Chan:
			t = u.Elem()
		default:
			return false
		}
	}
	return false
}

func funcTyped(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

func (p *Program) callsValue(pkg *programPackage, fun ast.Expr) bool {
	switch fun := fun.(type) {
	case *ast.Ident:
		_, ok := pkg.info.Uses[fun].(*types.Var)
		return ok
	case *ast.SelectorExpr:
		_, ok := pkg.info.Uses[fun.Sel].(*types.Var)
		return ok && pkg.info.Selections[fun] == nil
	case *ast.IndexExpr, *ast.IndexListExpr:
		switch pkg.info.Uses[calledIdent(fun)].(type) {
		case *types.Func, *types.TypeName:
			return false
		}
		return true
	case *ast.CallExpr, *ast.TypeAssertExpr:
		return true
	}
	return false
}

func interfaceMethod(f *types.Func) bool {
	recv := f.Type().(*types.Signature).Recv()
	return recv != nil && types.IsInterface(recv.Type())
}

func (p *Program) funcTargets(f *types.Func) []ast.Node {
	f = f.Origin()
	if !interfaceMethod(f) {
		if decl := p.decls[f]; decl != nil {
			return []ast.Node{decl}
		}
		return nil
	}
	if targets, ok := p.implementers[f]; ok {
		return targets
	}
	iface, _ := f.Type().(*types.Signature).Recv().Type().Underlying().(*types.Interface)
	var targets []ast.Node
	for _, method := range p.methods[f.Name()] {
		if iface == nil || mayImplement(method, iface) {
			targets = append(targets, p.decls[method])
		}
	}
	p.implementers[f] = targets
	return targets
}

func mayImplement(method *types.Func, iface *types.Interface) bool {
	recv := method.Type().(*types.Signature).Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return true
	}
	embedsOutside := false
	if fields, ok := named.Underlying().(*types.Struct); ok {
		for i := range fields.NumFields() {
			embedsOutside = embedsOutside || fields.Field(i).Embedded() && fields.Field(i).Type() == types.Typ[types.Invalid]
		}
	}
	set := types.NewMethodSet(types.NewPointer(named))
	for i := range iface.NumMethods() {
		want := iface.Method(i)
		found := set.Lookup(want.Pkg(), want.Name())
		if found == nil {
			if want.Name() == method.Name() || !embedsOutside {
				return false
			}
			continue
		}
		have, ok := found.Obj().(*types.Func)
		if !ok || !sameShape(have.Type().(*types.Signature), want.Type().(*types.Signature)) {
			return false
		}
	}
	return true
}

func sameShape(have, want *types.Signature) bool {
	return have.Params().Len() == want.Params().Len() && have.Results().Len() == want.Results().Len() && have.Variadic() == want.Variadic()
}
