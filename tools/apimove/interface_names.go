package main

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

type structuralMethods struct {
	*rewriter
	links      map[*types.Func]map[*types.Func]bool
	crosses    map[*types.Func]bool
	methodSets map[types.Type]*types.MethodSet
	interfaces map[*types.Interface]bool
	receivers  map[types.Type]bool
}

func (rw *rewriter) structuralMethodNames() (map[types.Object]string, error) {
	m := structuralMethods{
		rewriter:   rw,
		links:      make(map[*types.Func]map[*types.Func]bool),
		crosses:    make(map[*types.Func]bool),
		methodSets: make(map[types.Type]*types.MethodSet),
		interfaces: make(map[*types.Interface]bool),
		receivers:  make(map[types.Type]bool),
	}
	for _, d := range rw.p.decls {
		ast.PreorderStack(d.node, nil, func(n ast.Node, parents []ast.Node) bool {
			m.staticUse(n, parents)
			return true
		})
	}
	for id, instance := range rw.p.info.Instances {
		m.instantiate(id, instance)
	}
	for expr, selection := range rw.p.info.Selections {
		method, _ := selection.Obj().(*types.Func)
		if method == nil || m.links[method.Origin()] == nil {
			continue
		}
		if caller := rw.p.at(expr.Pos()); caller != nil && rw.dest[caller] != m.methodPlace(method) {
			m.crosses[method.Origin()] = true
		}
	}
	return m.allocate(), nil
}

func (m *structuralMethods) methodPlace(method *types.Func) string {
	method = method.Origin()
	if method.Pkg() != m.p.types {
		return ""
	}
	return m.dest[m.p.at(method.Pos())]
}

func (m *structuralMethods) link(a, b *types.Func) {
	a, b = a.Origin(), b.Origin()
	placeA, placeB := m.methodPlace(a), m.methodPlace(b)
	if a == b || placeA == "" || placeB == "" {
		return
	}
	if m.links[a] == nil {
		m.links[a] = make(map[*types.Func]bool)
	}
	if m.links[b] == nil {
		m.links[b] = make(map[*types.Func]bool)
	}
	m.links[a][b], m.links[b][a] = true, true
	if placeA != placeB {
		m.crosses[a], m.crosses[b] = true, true
	}
}

func (m *structuralMethods) match(value, target types.Type) {
	if value == nil || target == nil {
		return
	}
	iface, ok := target.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return
	}
	m.embeddedMethods(iface)
	set := m.methodSets[value]
	for i := range iface.NumMethods() {
		method := iface.Method(i)
		if method.Exported() || method.Pkg() != m.p.types {
			continue
		}
		if method.Name() == "_" {
			continue
		}
		if set == nil {
			set = types.NewMethodSet(value)
			m.methodSets[value] = set
		}
		if found := set.Lookup(method.Pkg(), method.Name()); found != nil {
			m.link(method, found.Obj().(*types.Func))
		}
	}
}

func (m *structuralMethods) embeddedMethods(iface *types.Interface) {
	if m.interfaces[iface] {
		return
	}
	m.interfaces[iface] = true
	if iface.NumEmbeddeds() == 0 {
		return
	}
	methods := make(map[string]*types.Func)
	for i := range iface.NumMethods() {
		method := iface.Method(i)
		if !method.Exported() && method.Pkg() == m.p.types {
			methods[method.Id()] = method
		}
	}
	for i := range iface.NumEmbeddeds() {
		embedded, ok := iface.EmbeddedType(i).Underlying().(*types.Interface)
		if !ok {
			continue
		}
		m.embeddedMethods(embedded)
		for j := range embedded.NumMethods() {
			method := embedded.Method(j)
			if selected := methods[method.Id()]; selected != nil {
				m.link(selected, method)
			}
		}
	}
}

func (m *structuralMethods) instantiate(id *ast.Ident, instance types.Instance) {
	var params *types.TypeParamList
	switch t := m.p.info.Uses[id].Type().(type) {
	case *types.Signature:
		params = t.TypeParams()
	case *types.Named:
		params = t.TypeParams()
	case *types.Alias:
		params = t.TypeParams()
	}
	for i := range params.Len() {
		m.match(instance.TypeArgs.At(i), params.At(i).Constraint())
	}
}

func (m *structuralMethods) staticUse(node ast.Node, parents []ast.Node) {
	info := m.p.info
	switch n := node.(type) {
	case *ast.TypeSpec:
		m.receivers[info.Defs[n.Name].Type()] = true
	case *ast.StructType:
		m.receivers[info.TypeOf(n)] = true
	case *ast.InterfaceType:
		if iface, ok := info.TypeOf(n).(*types.Interface); ok {
			m.receivers[iface] = true
			m.embeddedMethods(iface)
		}
	case *ast.AssignStmt:
		m.matchList(n.Rhs, len(n.Lhs), func(i int) types.Type { return info.TypeOf(n.Lhs[i]) })
	case *ast.ValueSpec:
		if n.Type != nil {
			m.matchList(n.Values, len(n.Names), func(int) types.Type { return info.TypeOf(n.Type) })
		}
	case *ast.ReturnStmt:
		if sig := structuralReturnSignature(info, parents); sig != nil {
			results := sig.Results()
			m.matchList(n.Results, results.Len(), func(i int) types.Type { return results.At(i).Type() })
		}
	case *ast.CallExpr:
		m.matchCall(n)
	case *ast.CompositeLit:
		m.matchLiteral(n)
	case *ast.SendStmt:
		if ch, ok := info.TypeOf(n.Chan).Underlying().(*types.Chan); ok {
			m.match(info.TypeOf(n.Value), ch.Elem())
		}
	case *ast.IndexExpr:
		if t := info.TypeOf(n.X); t != nil {
			if mapping, ok := t.Underlying().(*types.Map); ok {
				m.match(info.TypeOf(n.Index), mapping.Key())
			}
		}
	case *ast.BinaryExpr:
		if n.Op == token.EQL || n.Op == token.NEQ {
			x, y := info.TypeOf(n.X), info.TypeOf(n.Y)
			m.match(x, y)
			m.match(y, x)
		}
	}
}

func structuralReturnSignature(info *types.Info, parents []ast.Node) *types.Signature {
	for i := len(parents) - 1; i >= 0; i-- {
		switch f := parents[i].(type) {
		case *ast.FuncDecl:
			return info.Defs[f.Name].(*types.Func).Signature()
		case *ast.FuncLit:
			return info.TypeOf(f).(*types.Signature)
		}
	}
	return nil
}

func (m *structuralMethods) matchList(values []ast.Expr, count int, target func(int) types.Type) {
	if len(values) == 1 {
		if tuple, ok := m.p.info.TypeOf(values[0]).(*types.Tuple); ok {
			for i := range min(count, tuple.Len()) {
				m.match(tuple.At(i).Type(), target(i))
			}
			return
		}
	}
	for i := range min(count, len(values)) {
		m.match(m.p.info.TypeOf(values[i]), target(i))
	}
}

func (m *structuralMethods) matchCall(call *ast.CallExpr) {
	fun := m.p.info.Types[call.Fun]
	if fun.IsType() {
		m.match(m.p.info.TypeOf(call.Args[0]), fun.Type)
		return
	}
	if fun.Type == nil || fun.IsBuiltin() {
		return
	}
	sig, ok := fun.Type.Underlying().(*types.Signature)
	if !ok {
		return
	}
	params := sig.Params()
	count := params.Len()
	if sig.Variadic() && !call.Ellipsis.IsValid() {
		count = len(call.Args)
		if count == 1 {
			if tuple, ok := m.p.info.TypeOf(call.Args[0]).(*types.Tuple); ok {
				count = tuple.Len()
			}
		}
	}
	m.matchList(call.Args, count, func(i int) types.Type {
		last := params.Len() - 1
		if sig.Variadic() && !call.Ellipsis.IsValid() && i >= last {
			return params.At(last).Type().(*types.Slice).Elem()
		}
		return params.At(i).Type()
	})
}

func (m *structuralMethods) matchLiteral(lit *ast.CompositeLit) {
	info := m.p.info
	t := info.TypeOf(lit)
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	for i, elem := range lit.Elts {
		var key ast.Expr
		if pair, ok := elem.(*ast.KeyValueExpr); ok {
			key, elem = pair.Key, pair.Value
		}
		var target types.Type
		switch u := t.Underlying().(type) {
		case *types.Struct:
			if key == nil {
				target = u.Field(i).Type()
			} else if field := info.Uses[key.(*ast.Ident)]; field != nil {
				target = field.Type()
			}
		case *types.Map:
			m.match(info.TypeOf(key), u.Key())
			target = u.Elem()
		case *types.Array:
			target = u.Elem()
		case *types.Slice:
			target = u.Elem()
		}
		m.match(info.TypeOf(elem), target)
	}
}

func (m *structuralMethods) allocate() map[types.Object]string {
	var seeds []*types.Func
	for method := range m.crosses {
		seeds = append(seeds, method)
	}
	slices.SortFunc(seeds, func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) })
	seen := make(map[*types.Func]bool)
	used := make(map[string]bool)
	if m.serverMethods() {
		used["Server"] = true
	}
	names := make(map[types.Object]string)
	for _, method := range seeds {
		if seen[method] {
			continue
		}
		name := exported(method.Name())
		if !token.IsExported(name) {
			name = "API" + name
		}
		for used[name] || m.hasSelector(name) {
			name += "ForAPI"
		}
		used[name] = true
		family := []*types.Func{method}
		seen[method] = true
		for len(family) > 0 {
			last := len(family) - 1
			current := family[last]
			family = family[:last]
			names[current] = name
			for related := range m.links[current] {
				if !seen[related] {
					family = append(family, related)
					seen[related] = true
				}
			}
		}
	}
	return names
}

func (m *structuralMethods) hasSelector(name string) bool {
	for receiver := range m.receivers {
		if receiver == nil {
			continue
		}
		obj, index, _ := types.LookupFieldOrMethod(receiver, true, nil, name)
		if obj != nil || index != nil {
			return true
		}
	}
	return false
}
