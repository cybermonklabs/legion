package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

type moveAudit struct {
	*rewriter
	bindings   map[*types.Var]ast.Expr
	candidates []types.Type
	packages   map[string]*types.Package
	shapes     map[types.Type]types.Type
	interfaces map[*types.Interface]*types.Interface
	instances  map[*types.Named][]auditNamedShape
	movedNames map[string]bool
	findings   []string
	blockers   []string
}

type auditNamedShape struct {
	original *types.Named
	shape    *types.Named
}

func auditMove(p *pkg, fset *token.FileSet, dest map[*decl]string) (diagnostics []string, err error) {
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		return nil, err
	}
	a := moveAudit{
		rewriter: rw, packages: make(map[string]*types.Package),
		shapes: make(map[types.Type]types.Type), interfaces: make(map[*types.Interface]*types.Interface),
		instances: make(map[*types.Named][]auditNamedShape), movedNames: make(map[string]bool),
	}
	for object, name := range rw.names {
		switch object := object.(type) {
		case *types.Func:
			if object.Signature().Recv() != nil {
				a.movedNames[name] = true
			}
		case *types.Var:
			if object.IsField() {
				a.movedNames[name] = true
			}
		}
	}
	a.collectBindings()
	moving := false
	for _, name := range dest {
		moving = moving || name != p.home()
	}
	for _, f := range p.files {
		ast.PreorderStack(f.ast, nil, func(n ast.Node, parents []ast.Node) bool {
			a.namesAt(f, n, parents)
			if moving {
				a.interfacesAt(n)
			}
			return true
		})
	}
	slices.Sort(a.findings)
	slices.Sort(a.blockers)
	if len(a.blockers) != 0 {
		err = fmt.Errorf("move changes structural interface checks:\n%s", strings.Join(slices.Compact(a.blockers), "\n"))
	}
	return slices.Compact(a.findings), err
}

func (a *moveAudit) collectBindings() {
	a.bindings = make(map[*types.Var]ast.Expr)
	reassigned := make(map[*types.Var]bool)
	for _, f := range a.p.files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i, id := range n.Names {
						if v, ok := a.p.info.Defs[id].(*types.Var); ok && !v.Exported() {
							a.bindings[v] = n.Values[i]
						}
					}
				}
			case *ast.AssignStmt:
				for i, expr := range n.Lhs {
					if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
						if v, ok := a.p.info.Defs[id].(*types.Var); ok && len(n.Lhs) == len(n.Rhs) {
							a.bindings[v] = n.Rhs[i]
						}
						if v, ok := a.p.info.Uses[id].(*types.Var); ok {
							reassigned[v] = true
						}
					}
				}
			case *ast.RangeStmt:
				for _, expr := range []ast.Expr{n.Key, n.Value} {
					if id, ok := expr.(*ast.Ident); ok {
						if v, ok := a.p.info.Uses[id].(*types.Var); ok {
							reassigned[v] = true
						}
					}
				}
			case *ast.UnaryExpr:
				if id, ok := ast.Unparen(n.X).(*ast.Ident); ok && n.Op == token.AND {
					if v, ok := a.p.info.Uses[id].(*types.Var); ok {
						reassigned[v] = true
					}
				}
			}
			return true
		})
	}
	for v := range reassigned {
		delete(a.bindings, v)
	}
}

func (a *moveAudit) initializer(e ast.Expr) ast.Expr {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return nil
	}
	v, _ := a.p.info.Uses[id].(*types.Var)
	return a.bindings[v]
}

func (a *moveAudit) concreteValue(e ast.Expr) types.Type {
	for e != nil {
		t := a.p.info.TypeOf(e)
		if t == nil || auditOpenType(t) || !types.IsInterface(t) {
			return types.Default(t)
		}
		if call, ok := ast.Unparen(e).(*ast.CallExpr); ok && a.p.info.Types[call.Fun].IsType() && len(call.Args) == 1 {
			e = call.Args[0]
		} else {
			e = a.initializer(e)
		}
	}
	return nil
}

func (a *moveAudit) interfacesAt(n ast.Node) {
	switch n := n.(type) {
	case *ast.TypeAssertExpr:
		if n.Type != nil {
			a.checkMatch(n.Pos(), "type assertion", a.p.info.TypeOf(n.X), a.concreteValue(n.X), a.p.info.TypeOf(n.Type))
		}
	case *ast.TypeSwitchStmt:
		var guard *ast.TypeAssertExpr
		switch stmt := n.Assign.(type) {
		case *ast.AssignStmt:
			guard = stmt.Rhs[0].(*ast.TypeAssertExpr)
		case *ast.ExprStmt:
			guard = stmt.X.(*ast.TypeAssertExpr)
		}
		for _, stmt := range n.Body.List {
			for _, arm := range stmt.(*ast.CaseClause).List {
				a.checkMatch(arm.Pos(), "type switch case", a.p.info.TypeOf(guard.X), a.concreteValue(guard.X), a.p.info.TypeOf(arm))
			}
		}
	case *ast.CallExpr:
		a.interfaceCall(n)
	}
}

func (a *moveAudit) interfaceCall(call *ast.CallExpr) {
	fun := a.calledObject(call.Fun)
	if fun == nil || fun.Pkg() == nil {
		return
	}
	switch fun.Pkg().Path() + "." + fun.Name() {
	case "errors.As", "errors.AsType":
		a.errorMatch(call, fun.Name())
	case "reflect.Implements", "reflect.AssignableTo":
		if receiver, target := a.reflectOperands(call); target != nil && types.IsInterface(target) {
			a.checkMatch(call.Pos(), "reflect.Type."+fun.Name(), nil, receiver, target)
		} else if target == nil {
			a.uncertain(call.Pos(), "reflect.Type."+fun.Name(), "target reflect.Type is dynamic")
		}
	}
}

func (a *moveAudit) errorMatch(call *ast.CallExpr, name string) {
	var concrete, target types.Type
	switch {
	case name == "AsType":
		concrete = a.concreteValue(call.Args[0])
		target = a.p.info.TypeOf(call).(*types.Tuple).At(0).Type()
	case len(call.Args) == 1:
		args := a.p.info.TypeOf(call.Args[0]).(*types.Tuple)
		concrete, target = args.At(0).Type(), args.At(1).Type()
	default:
		concrete, target = a.concreteValue(call.Args[0]), a.concreteValue(call.Args[1])
	}
	if concrete == types.Typ[types.UntypedNil] {
		return
	}
	if concrete != nil && !auditOpenType(concrete) {
		methods := types.NewMethodSet(concrete)
		if types.IsInterface(concrete) || methods.Lookup(nil, "Unwrap") != nil || methods.Lookup(nil, "As") != nil {
			concrete = nil
		}
	}
	kind := "errors." + name
	if name == "As" {
		if target == nil || auditOpenType(target) || types.IsInterface(target) {
			a.uncertain(call.Pos(), kind, "target pointer type is dynamic")
			return
		}
		ptr, ok := target.Underlying().(*types.Pointer)
		if !ok {
			return
		}
		target = ptr.Elem()
	}
	a.checkMatch(call.Pos(), kind, types.Universe.Lookup("error").Type(), concrete, target)
}

func (a *moveAudit) reflectOperands(call *ast.CallExpr) (types.Type, types.Type) {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s := a.p.info.Selections[sel]; s != nil && s.Kind() == types.MethodVal {
			return a.reflectedType(sel.X), a.reflectedType(call.Args[0])
		}
	}
	if len(call.Args) == 2 {
		return a.reflectedType(call.Args[0]), a.reflectedType(call.Args[1])
	}
	return nil, nil
}

func (a *moveAudit) reflectedType(e ast.Expr) types.Type {
	for e != nil {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			e = a.initializer(e)
			continue
		}
		fun := a.calledObject(call.Fun)
		if fun == nil || fun.Pkg() == nil || fun.Pkg().Path() != "reflect" {
			return nil
		}
		switch fun.Name() {
		case "TypeOf":
			return a.concreteValue(call.Args[0])
		case "TypeFor":
			if inst, ok := ast.Unparen(call.Fun).(*ast.IndexExpr); ok {
				return a.p.info.TypeOf(inst.Index)
			}
		case "Elem":
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if base := a.reflectedType(sel.X); base != nil {
					if ptr, ok := base.Underlying().(*types.Pointer); ok {
						return ptr.Elem()
					}
				}
			}
		}
		return nil
	}
	return nil
}

func (a *moveAudit) calledObject(e ast.Expr) *types.Func {
	for e != nil {
		switch n := ast.Unparen(e).(type) {
		case *ast.IndexExpr:
			e = n.X
		case *ast.IndexListExpr:
			e = n.X
		case *ast.SelectorExpr:
			f, _ := a.p.info.Uses[n.Sel].(*types.Func)
			return f
		case *ast.Ident:
			if f, ok := a.p.info.Uses[n].(*types.Func); ok {
				return f
			}
			e = a.initializer(n)
		default:
			return nil
		}
	}
	return nil
}

func auditOpenType(t types.Type) bool {
	return auditTypeContains(t, func(t types.Type) bool {
		switch t := t.(type) {
		case *types.TypeParam:
			return true
		case *types.Named:
			return t.TypeParams().Len() != t.TypeArgs().Len()
		}
		return false
	})
}

func auditInterface(t types.Type) types.Type {
	if t != nil && types.IsInterface(t) {
		return t.Underlying()
	}
	return nil
}

func (a *moveAudit) checkMatch(pos token.Pos, kind string, source, exact, target types.Type) {
	if target == nil || target == types.Typ[types.UntypedNil] || exact == types.Typ[types.UntypedNil] {
		return
	}
	targetInterface, _ := auditInterface(target).(*types.Interface)
	if targetInterface != nil && targetInterface.Empty() {
		return
	}
	if auditOpenType(target) || targetInterface != nil && auditOpenType(targetInterface) ||
		auditOpenType(exact) || auditOpenType(auditInterface(source)) {
		a.uncertain(pos, kind, "generic type needs its runtime instantiation")
		return
	}
	targetSensitive := a.sensitive(target) || a.sensitive(auditInterface(target))
	sourceInterface, _ := auditInterface(source).(*types.Interface)
	if !targetSensitive && !a.sensitive(auditInterface(source)) && !a.sensitive(exact) {
		return
	}
	if exact != nil {
		a.compareMatch(pos, kind, source, exact, target)
		return
	}
	if sourceInterface != nil && targetInterface != nil && types.Implements(sourceInterface, targetInterface) &&
		types.Implements(a.projectInterface(sourceInterface), a.projectInterface(targetInterface)) {
		return
	}
	if !types.IsInterface(target) && !targetSensitive {
		a.compareMatch(pos, kind, source, target, target)
		return
	}
	candidates := a.concreteTypes()
	for _, candidate := range candidates {
		a.compareMatch(pos, kind, source, candidate, target)
	}
	a.uncertain(pos, kind, fmt.Sprintf("dynamic operand checked against %d concrete types and pointer forms in the loaded package", len(candidates)))
}

func (a *moveAudit) compareMatch(pos token.Pos, kind string, source, candidate, target types.Type) {
	before := a.matches(candidate, target, false)
	after := a.matches(candidate, target, true)
	if source != nil {
		before = before && a.matches(candidate, source, false)
		after = after && a.matches(candidate, source, true)
	}
	if before != after {
		a.blockers = append(a.blockers, fmt.Sprintf("%s: %s of %s against %s with concrete type %s changes match from %t to %t",
			a.fset.Position(pos), kind, auditTypeName(source), auditTypeName(target), auditTypeName(candidate), before, after))
	}
}

func (a *moveAudit) matches(candidate, target types.Type, moved bool) bool {
	if iface, ok := target.Underlying().(*types.Interface); ok {
		if iface.Empty() {
			return true
		}
		if moved {
			return types.Implements(a.shape(candidate), a.projectInterface(iface))
		}
		return types.Implements(candidate, iface)
	}
	if moved {
		return types.Identical(a.projectType(candidate), a.projectType(target))
	}
	return types.Identical(candidate, target)
}

func (a *moveAudit) concreteTypes() []types.Type {
	if a.candidates != nil {
		return a.candidates
	}
	a.candidates = []types.Type{}
	seen := make(map[types.Type]bool)
	add := func(t types.Type) {
		if t == nil || types.IsInterface(t) {
			return
		}
		t = types.Unalias(t)
		if ptr, ok := t.(*types.Pointer); ok {
			t = types.Unalias(ptr.Elem())
		}
		if seen[t] || types.IsInterface(t) {
			return
		}
		switch t := t.(type) {
		case *types.Tuple, *types.TypeParam:
			return
		case *types.Basic:
			if t.Kind() == types.Invalid || t.Info()&types.IsUntyped != 0 {
				return
			}
		}
		if auditOpenType(t) {
			return
		}
		seen[t] = true
		a.candidates = append(a.candidates, t, types.NewPointer(t))
	}
	for _, tv := range a.p.info.Types {
		if tv.IsType() || tv.IsValue() {
			add(tv.Type)
		}
	}
	for _, obj := range a.p.info.Defs {
		if _, ok := obj.(*types.TypeName); ok {
			add(obj.Type())
		}
	}
	return a.candidates
}

func (a *moveAudit) sensitive(t types.Type) bool {
	return auditTypeContains(t, func(t types.Type) bool {
		switch t := t.(type) {
		case *types.Interface:
			for i := range t.NumMethods() {
				m := t.Method(i)
				if !m.Exported() && m.Pkg() == a.p.types || a.movedNames[m.Name()] {
					return true
				}
			}
		case *types.Struct:
			for i := range t.NumFields() {
				f := t.Field(i)
				if !f.Exported() && f.Pkg() == a.p.types {
					return true
				}
			}
		}
		return false
	})
}

func auditTypeContains(t types.Type, match func(types.Type) bool) bool {
	t = types.Unalias(t)
	if t == nil {
		return false
	}
	if match(t) {
		return true
	}
	switch t := t.(type) {
	case *types.Named:
		for i := range t.TypeArgs().Len() {
			if auditTypeContains(t.TypeArgs().At(i), match) {
				return true
			}
		}
	case *types.Interface:
		for i := range t.NumMethods() {
			if auditTypeContains(t.Method(i).Type(), match) {
				return true
			}
		}
	case *types.Struct:
		for i := range t.NumFields() {
			if auditTypeContains(t.Field(i).Type(), match) {
				return true
			}
		}
	case *types.Signature:
		return auditTypeContains(t.Params(), match) || auditTypeContains(t.Results(), match)
	case *types.Tuple:
		for i := range t.Len() {
			if auditTypeContains(t.At(i).Type(), match) {
				return true
			}
		}
	case *types.Map:
		return auditTypeContains(t.Key(), match) || auditTypeContains(t.Elem(), match)
	case interface{ Elem() types.Type }:
		return auditTypeContains(t.Elem(), match)
	}
	return false
}

func (a *moveAudit) projectedPackage(obj types.Object) *types.Package {
	if obj.Pkg() != a.p.types {
		return obj.Pkg()
	}
	where := a.dest[a.p.at(origin(obj).Pos())]
	if where == a.p.home() || where == "" {
		return obj.Pkg()
	}
	path := a.packagePath(where)
	if a.packages[path] == nil {
		a.packages[path] = types.NewPackage(path, packageName(where))
	}
	return a.packages[path]
}

func (a *moveAudit) projectMethod(method *types.Func, receiver *types.Var) *types.Func {
	sig := method.Signature()
	signature := types.NewSignatureType(receiver, nil, nil, a.projectTuple(sig.Params()), a.projectTuple(sig.Results()), sig.Variadic())
	return types.NewFunc(method.Pos(), a.projectedPackage(method), a.renamed(method), signature)
}

func (a *moveAudit) projectInterface(original *types.Interface) *types.Interface {
	if projected := a.interfaces[original]; projected != nil {
		return projected
	}
	var methods []*types.Func
	for i := range original.NumExplicitMethods() {
		methods = append(methods, a.projectMethod(original.ExplicitMethod(i), nil))
	}
	var embedded []types.Type
	for i := range original.NumEmbeddeds() {
		t := original.EmbeddedType(i)
		if iface, ok := t.Underlying().(*types.Interface); ok {
			embedded = append(embedded, a.projectInterface(iface))
		}
	}
	projected := types.NewInterfaceType(methods, embedded).Complete()
	a.interfaces[original] = projected
	return projected
}

func (a *moveAudit) projectTuple(original *types.Tuple) *types.Tuple {
	vars := make([]*types.Var, original.Len())
	for i := range vars {
		v := original.At(i)
		vars[i] = types.NewVar(v.Pos(), v.Pkg(), v.Name(), a.projectType(v.Type()))
	}
	return types.NewTuple(vars...)
}

func (a *moveAudit) projectType(t types.Type) types.Type {
	t = types.Unalias(t)
	switch t := t.(type) {
	case *types.Named:
		args := make([]types.Type, t.TypeArgs().Len())
		for i := range args {
			args[i] = a.projectType(t.TypeArgs().At(i))
		}
		if len(args) != 0 {
			projected, _ := types.Instantiate(nil, t.Origin(), args, false)
			return projected
		}
	case *types.Interface:
		return a.projectInterface(t)
	case *types.Struct:
		return a.projectStruct(t, false)
	case *types.Signature:
		return types.NewSignatureType(nil, nil, nil, a.projectTuple(t.Params()), a.projectTuple(t.Results()), t.Variadic())
	case *types.Pointer:
		return types.NewPointer(a.projectType(t.Elem()))
	case *types.Slice:
		return types.NewSlice(a.projectType(t.Elem()))
	case *types.Array:
		return types.NewArray(a.projectType(t.Elem()), t.Len())
	case *types.Map:
		return types.NewMap(a.projectType(t.Key()), a.projectType(t.Elem()))
	case *types.Chan:
		return types.NewChan(t.Dir(), a.projectType(t.Elem()))
	}
	return t
}

func (a *moveAudit) projectStruct(original *types.Struct, methodSetOnly bool) *types.Struct {
	fields := make([]*types.Var, original.NumFields())
	tags := make([]string, len(fields))
	for i := range fields {
		f := original.Field(i)
		t := f.Type()
		if methodSetOnly {
			if f.Embedded() {
				t = a.shape(t)
			}
		} else {
			t = a.projectType(t)
		}
		fields[i] = types.NewField(f.Pos(), a.projectedPackage(f), a.renamed(f), t, f.Embedded())
		tags[i] = original.Tag(i)
	}
	return types.NewStruct(fields, tags)
}

func (a *moveAudit) shape(t types.Type) types.Type {
	t = types.Unalias(t)
	if shape := a.shapes[t]; shape != nil {
		return shape
	}
	var shape types.Type
	switch t := t.(type) {
	case *types.Named:
		shape = a.namedShape(t)
	case *types.Interface:
		shape = a.projectInterface(t)
	case *types.Struct:
		shape = a.projectStruct(t, true)
	case *types.Pointer:
		shape = types.NewPointer(a.shape(t.Elem()))
	default:
		shape = t
	}
	a.shapes[t] = shape
	return shape
}

func (a *moveAudit) namedShape(original *types.Named) *types.Named {
	for _, instance := range a.instances[original.Origin()] {
		if types.Identical(instance.original, original) {
			return instance.shape
		}
	}
	obj := original.Obj()
	name := types.NewTypeName(obj.Pos(), a.projectedPackage(obj), a.renamed(obj), nil)
	projected := types.NewNamed(name, types.Typ[types.Invalid], nil)
	a.instances[original.Origin()] = append(a.instances[original.Origin()], auditNamedShape{original, projected})
	underlying := original.Underlying()
	switch u := underlying.(type) {
	case *types.Struct:
		underlying = a.projectStruct(u, true)
	case *types.Interface:
		underlying = a.projectInterface(u)
	}
	projected.SetUnderlying(underlying)
	for i := range original.NumMethods() {
		m := original.Method(i)
		if obj.Pkg() == a.p.types && a.projectedPackage(m) != name.Pkg() {
			continue
		}
		var receiver types.Type = projected
		if _, pointer := types.Unalias(m.Signature().Recv().Type()).(*types.Pointer); pointer {
			receiver = types.NewPointer(projected)
		}
		projected.AddMethod(a.projectMethod(m, types.NewVar(m.Pos(), name.Pkg(), "", receiver)))
	}
	return projected
}

func auditTypeName(t types.Type) string {
	if t == nil {
		return "any type"
	}
	return types.TypeString(t, (*types.Package).Name)
}

func (a *moveAudit) uncertain(pos token.Pos, kind, reason string) {
	a.findings = append(a.findings, fmt.Sprintf("%s: move audit dynamic %s: %s", a.fset.Position(pos), kind, reason))
}

func (a *moveAudit) namesAt(f *file, n ast.Node, parents []ast.Node) {
	var reason string
	switch n := n.(type) {
	case *ast.CallExpr:
		reason = a.nameCall(n)
	case *ast.SelectorExpr:
		if field, ok := a.p.info.Uses[n.Sel].(*types.Var); ok && field.Pkg() != nil {
			if field.Pkg().Path() == "runtime" && (field.Name() == "Function" || field.Name() == "File") ||
				field.Pkg().Path() == "reflect" && (field.Name() == "PkgPath" || field.Name() == "Name") ||
				field.Pkg().Path() == "encoding/json" && field.Name() == "Struct" {
				reason = auditAccess(parents, n) + " " + field.Pkg().Path() + "." + field.Name()
			}
		}
		if fn, ok := a.p.info.Uses[n.Sel].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == "errors" &&
			(fn.Name() == "As" || fn.Name() == "AsType") && !auditDirectCall(parents, n) {
			a.uncertain(n.Pos(), "errors."+fn.Name(), "function value may be invoked outside this expression")
		}
	case *ast.BinaryExpr:
		switch n.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			if a.nameOperand(n.X) || a.nameOperand(n.Y) {
				reason = "Go name or reflection comparison"
			}
		}
	case *ast.CaseClause:
		if len(parents) > 1 {
			if sw, ok := parents[len(parents)-2].(*ast.SwitchStmt); ok && sw.Tag != nil &&
				(a.nameOperand(sw.Tag) || slices.ContainsFunc(n.List, a.nameOperand)) {
				reason = "Go name or reflection switch case"
			}
		}
	case *ast.IndexExpr:
		if m := a.p.info.TypeOf(n.X); m != nil {
			if _, ok := m.Underlying().(*types.Map); ok && a.nameOperand(n.Index) {
				reason = auditAccess(parents, n) + " Go name or reflection map key"
			}
		}
	}
	if reason != "" {
		start := a.fset.PositionFor(n.Pos(), false).Offset
		end := a.fset.PositionFor(n.End(), false).Offset
		text := strings.Join(strings.Fields(string(f.src[start:end])), " ")
		if runes := []rune(text); len(runes) > 160 {
			text = string(runes[:157]) + "..."
		}
		a.findings = append(a.findings, fmt.Sprintf("%s: move audit %s: %s", a.fset.Position(n.Pos()), reason, text))
	}
}

func auditDirectCall(parents []ast.Node, expr ast.Expr) bool {
	for i := len(parents) - 1; i >= 0; i-- {
		switch n := parents[i].(type) {
		case *ast.ParenExpr:
			expr = n
		case *ast.IndexExpr:
			if n.X != expr {
				return false
			}
			expr = n
		case *ast.IndexListExpr:
			if n.X != expr {
				return false
			}
			expr = n
		case *ast.CallExpr:
			return n.Fun == expr
		default:
			return false
		}
	}
	return false
}

func auditAccess(parents []ast.Node, n ast.Node) string {
	for i := len(parents) - 1; i >= 0; i-- {
		switch p := parents[i].(type) {
		case *ast.ParenExpr:
			n = p
		case *ast.AssignStmt:
			if e, ok := n.(ast.Expr); ok && slices.Contains(p.Lhs, e) {
				return "write"
			}
			return "read"
		default:
			return "read"
		}
	}
	return "read"
}

func (a *moveAudit) nameOperand(e ast.Expr) bool {
	if n, ok := types.Unalias(a.p.info.TypeOf(e)).(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "reflect" && n.Obj().Name() == "Type" {
		return true
	}
	if s := a.constantString(e); s != "" {
		_, typeName := a.p.types.Scope().Lookup(s).(*types.TypeName)
		if typeName || strings.Contains(s, a.p.types.Path()) || s == a.p.types.Name() || strings.Contains(s, a.p.types.Name()+".") {
			return true
		}
	}
	for node := range ast.Preorder(e) {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if obj := a.p.info.Uses[sel.Sel]; obj != nil && obj.Pkg() != nil {
				switch obj.Pkg().Path() + "." + obj.Name() {
				case "reflect.PkgPath", "reflect.Name", "reflect.String", "runtime.Function", "runtime.Name":
					return true
				}
			}
		}
	}
	return false
}

func (a *moveAudit) nameCall(call *ast.CallExpr) string {
	f := a.calledObject(call.Fun)
	if f == nil || f.Pkg() == nil {
		return ""
	}
	switch f.Pkg().Path() {
	case "reflect":
		name := f.Name()
		switch {
		case strings.HasPrefix(name, "Set"):
			return "reflection write " + name
		case slices.Contains([]string{"Append", "AppendSlice", "Clear", "Copy", "Grow", "Reset", "Swapper"}, name):
			return "reflection write " + name
		}
		return "reflection read " + name
	case "runtime":
		switch f.Name() {
		case "Caller", "Callers", "CallersFrames", "FuncForPC", "Name", "FileLine", "Next":
			return "runtime name or source read " + f.Name()
		}
	case "strings", "bytes", "regexp":
		if slices.ContainsFunc(call.Args, a.nameOperand) {
			return "Go name or reflection string operation " + f.Name()
		}
	}
	for _, arg := range call.Args {
		if auditTypeFormat(a.constantString(arg)) {
			return "Go type-name formatting"
		}
	}
	if f.Pkg().Path() == "fmt" && slices.ContainsFunc(call.Args, a.nameOperand) {
		return "Go name or reflection formatting"
	}
	return ""
}

func (a *moveAudit) constantString(e ast.Expr) string {
	if v := a.p.info.Types[e].Value; v != nil && v.Kind() == constant.String {
		return constant.StringVal(v)
	}
	return ""
}

func auditTypeFormat(format string) bool {
	inDirective, sharp := false, false
	for _, r := range format {
		if !inDirective {
			inDirective = r == '%'
			sharp = false
			continue
		}
		if r == 'T' || r == 'v' && sharp {
			return true
		}
		sharp = sharp || r == '#'
		inDirective = strings.ContainsRune("[0123456789]#. +-*", r)
	}
	return false
}
