package program

import (
	"cmp"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/refactor/satisfy"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (b *builder) recordTypes() {
	scope := b.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() || !b.inSource(typeName.Pos()) {
			continue
		}
		named, ok := typeName.Type().(*types.Named)
		if !ok || types.IsInterface(named) {
			continue
		}
		generic := named.TypeParams().Len() > 0
		set := types.NewMethodSet(types.NewPointer(named))
		recorded := Type{Name: name}
		runs := false
		for selection := range set.Methods() {
			method, ok := selection.Obj().(*types.Func)
			if !ok {
				continue
			}
			method = method.Origin()
			if method.Pkg() == b.pass.Pkg && !b.inSource(method.Pos()) {
				continue
			}
			sig := signature(method.Signature())
			if generic && namesTypeParam(method.Signature(), map[types.Type]bool{}) {
				sig = ""
			}
			entry := Method{ID: method.Id(), Sig: b.str(sig)}
			if recv := method.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
				entry.Promoted = types.TypeString(recv.Type(), nil)
			}
			if t := b.targetOf(method); t.iface == nil && b.targetLive(t) {
				if value, ok := b.value(t); ok {
					entry.Func = value.Func
					runs = true
				}
			}
			recorded.Methods = append(recorded.Methods, entry)
		}
		switch {
		case runs && generic:
			b.pkg.Generics = append(b.pkg.Generics, recorded)
		case runs:
			b.pkg.Types = append(b.pkg.Types, recorded)
		}
	}
}

func namesTypeParam(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch u := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Named:
		for argument := range u.TypeArgs().Types() {
			if namesTypeParam(argument, seen) {
				return true
			}
		}
		return false
	case *types.Signature:
		for variable := range u.Params().Variables() {
			if namesTypeParam(variable.Type(), seen) {
				return true
			}
		}
		for variable := range u.Results().Variables() {
			if namesTypeParam(variable.Type(), seen) {
				return true
			}
		}
		return false
	case *types.Pointer:
		return namesTypeParam(u.Elem(), seen)
	case *types.Slice:
		return namesTypeParam(u.Elem(), seen)
	case *types.Array:
		return namesTypeParam(u.Elem(), seen)
	case *types.Chan:
		return namesTypeParam(u.Elem(), seen)
	case *types.Map:
		return namesTypeParam(u.Key(), seen) || namesTypeParam(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if namesTypeParam(field.Type(), seen) {
				return true
			}
		}
	case *types.Interface:
		for method := range u.Methods() {
			if namesTypeParam(method.Type(), seen) {
				return true
			}
		}
	}
	return false
}

func (b *builder) recordConversions() {
	info := b.pass.TypesInfo
	finder := satisfy.Finder{Result: map[satisfy.Constraint]bool{}}
	finder.Find(info, b.sources)
	type namedConversion struct {
		iface, from            string
		via, outside, promoted bool
	}
	held := map[namedConversion]bool{}
	add := func(to, from types.Type) {
		conversion := namedConversion{iface: ModuleInterface(to)}
		if conversion.iface == "" {
			return
		}
		switch {
		case types.IsInterface(from):
			if via := ModuleInterface(from); via != "" {
				conversion.from, conversion.via = via, true
			} else {
				conversion.from, conversion.outside = types.TypeString(from, nil), true
			}
		case moduleImplementation(to.Underlying().(*types.Interface), from):
			conversion.from = types.TypeString(from, nil)
		default:
			conversion.from, conversion.outside = types.TypeString(from, nil), true
		}
		if !types.IsInterface(from) {
			conversion.promoted = promotesInterface(to.Underlying().(*types.Interface), from)
		}
		held[conversion] = true
	}
	for constraint := range finder.Result {
		add(constraint.LHS, constraint.RHS)
	}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.TypeAssertExpr:
				if x.Type != nil {
					add(info.TypeOf(x.Type), info.TypeOf(x.X))
				}
			case *ast.TypeSwitchStmt:
				var asserted ast.Expr
				switch assign := x.Assign.(type) {
				case *ast.AssignStmt:
					asserted = assign.Rhs[0]
				case *ast.ExprStmt:
					asserted = assign.X
				}
				assertion, ok := asserted.(*ast.TypeAssertExpr)
				if !ok {
					break
				}
				for _, clause := range x.Body.List {
					for _, each := range clause.(*ast.CaseClause).List {
						if t := info.TypeOf(each); t != nil {
							add(t, info.TypeOf(assertion.X))
						}
					}
				}
			}
			return true
		})
	}
	ordered := slices.SortedFunc(maps.Keys(held), func(x, y namedConversion) int {
		return cmp.Or(strings.Compare(x.iface, y.iface), strings.Compare(x.from, y.from), boolOrder(x.via, y.via), boolOrder(x.outside, y.outside),
			boolOrder(x.promoted, y.promoted))
	})
	for _, each := range ordered {
		b.pkg.Conversions = append(b.pkg.Conversions, Conversion{Interface: b.str(each.iface), From: b.str(each.from), Via: each.via, Outside: each.outside,
			Promoted: each.promoted})
	}
}

func promotesInterface(iface *types.Interface, t types.Type) bool {
	for method := range iface.Methods() {
		object, _, _ := types.LookupFieldOrMethod(t, true, method.Pkg(), method.Name())
		if fn, ok := object.(*types.Func); ok {
			if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
				return true
			}
		}
	}
	return false
}

func (b *builder) recordConverted() {
	info := b.pass.TypesInfo
	held := map[Converted]bool{}
	var keys []string
	for _, file := range b.sources {
		for _, decl := range file.Decls {
			fn := 0
			if declared, ok := decl.(*ast.FuncDecl); ok {
				if object, ok := info.Defs[declared.Name].(*types.Func); ok {
					if n := b.declared[object]; n != nil && n.recorded {
						fn = n.index + 1
					}
				}
			}
			keys = keys[:0]
			add := func(t types.Type) {
				if key := moduleTypeKey(t); key != "" {
					keys = append(keys, key)
				}
			}
			finder := satisfy.Finder{Result: map[satisfy.Constraint]bool{}}
			finder.Find(info, []*ast.File{{Name: file.Name, Decls: []ast.Decl{decl}}})
			for constraint := range finder.Result {
				add(constraint.RHS)
			}
			for _, t := range convertedToAny(info, decl) {
				add(t)
			}
			ast.Inspect(decl, func(visited ast.Node) bool {
				if ident, ok := visited.(*ast.Ident); ok {
					if instance, ok := info.Instances[ident]; ok && instance.TypeArgs != nil {
						for index := range instance.TypeArgs.Len() {
							add(instance.TypeArgs.At(index))
						}
					}
				}
				return true
			})
			slices.Sort(keys)
			for _, key := range keys {
				converted := Converted{Type: b.str(key), Func: fn}
				if !held[converted] {
					held[converted] = true
					b.pkg.Converted = append(b.pkg.Converted, converted)
				}
			}
		}
	}
	slices.SortFunc(b.pkg.Converted, func(x, y Converted) int {
		return cmp.Or(x.Func-y.Func, strings.Compare(b.pkg.Strings[x.Type], b.pkg.Strings[y.Type]))
	})
}

func convertedToAny(info *types.Info, decl ast.Decl) []types.Type {
	var held []types.Type
	to := func(target types.Type, value ast.Expr) {
		if target == nil {
			return
		}
		if iface, ok := target.Underlying().(*types.Interface); !ok || iface.NumMethods() > 0 {
			return
		}
		if t := info.TypeOf(value); t != nil && !types.IsInterface(t) {
			held = append(held, t)
		}
	}
	var within []ast.Node
	ast.Inspect(decl, func(visited ast.Node) bool {
		if visited == nil {
			within = within[:len(within)-1]
			return true
		}
		within = append(within, visited)
		switch x := visited.(type) {
		case *ast.CallExpr:
			callConverts(info, x, to)
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for index, lhs := range x.Lhs {
					to(info.TypeOf(lhs), x.Rhs[index])
				}
			}
		case *ast.ValueSpec:
			if x.Type != nil {
				for _, value := range x.Values {
					to(info.TypeOf(x.Type), value)
				}
			}
		case *ast.SendStmt:
			if channel, ok := info.TypeOf(x.Chan).Underlying().(*types.Chan); ok {
				to(channel.Elem(), x.Value)
			}
		case *ast.ReturnStmt:
			if results := enclosingResults(info, within); results != nil && results.Len() == len(x.Results) {
				for index, result := range x.Results {
					to(results.At(index).Type(), result)
				}
			}
		case *ast.CompositeLit:
			literalConverts(info, x, to)
		}
		return true
	})
	return held
}

func callConverts(info *types.Info, call *ast.CallExpr, to func(types.Type, ast.Expr)) {
	fun := info.Types[call.Fun]
	switch {
	case fun.IsType():
		if len(call.Args) == 1 {
			to(fun.Type, call.Args[0])
		}
		return
	case fun.IsBuiltin():
		if ident, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && ident.Name == "append" && len(call.Args) > 1 && !call.Ellipsis.IsValid() {
			if slice, ok := info.TypeOf(call.Args[0]).Underlying().(*types.Slice); ok {
				for _, argument := range call.Args[1:] {
					to(slice.Elem(), argument)
				}
			}
		}
		return
	}
	sig, ok := fun.Type.Underlying().(*types.Signature)
	if !ok {
		return
	}
	params := sig.Params()
	for index, argument := range call.Args {
		switch {
		case sig.Variadic() && index >= params.Len()-1:
			if slice, ok := params.At(params.Len() - 1).Type().Underlying().(*types.Slice); ok && !call.Ellipsis.IsValid() {
				to(slice.Elem(), argument)
			}
		case index < params.Len():
			to(params.At(index).Type(), argument)
		}
	}
}

func literalConverts(info *types.Info, literal *ast.CompositeLit, to func(types.Type, ast.Expr)) {
	t := info.TypeOf(literal)
	if t == nil {
		return
	}
	for index, element := range literal.Elts {
		key, value := ast.Expr(nil), element
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			key, value = pair.Key, pair.Value
		}
		switch u := t.Underlying().(type) {
		case *types.Slice:
			to(u.Elem(), value)
		case *types.Array:
			to(u.Elem(), value)
		case *types.Map:
			to(u.Key(), key)
			to(u.Elem(), value)
		case *types.Struct:
			if ident, ok := key.(*ast.Ident); ok {
				if field, ok := info.ObjectOf(ident).(*types.Var); ok {
					to(field.Type(), value)
				}
			} else if key == nil && index < u.NumFields() {
				to(u.Field(index).Type(), value)
			}
		}
	}
}

func enclosingResults(info *types.Info, within []ast.Node) *types.Tuple {
	for index := len(within) - 1; index >= 0; index-- {
		switch fn := within[index].(type) {
		case *ast.FuncLit:
			if sig, ok := info.TypeOf(fn).(*types.Signature); ok {
				return sig.Results()
			}
			return nil
		case *ast.FuncDecl:
			if object, ok := info.Defs[fn.Name].(*types.Func); ok {
				return object.Signature().Results()
			}
			return nil
		}
	}
	return nil
}

func moduleTypeKey(t types.Type) string {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Origin().Obj().Name()
}

func moduleImplementation(iface *types.Interface, t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if pointer, isPointer := types.Unalias(t).(*types.Pointer); isPointer {
		named, ok = types.Unalias(pointer.Elem()).(*types.Named)
	}
	if !ok || named.TypeArgs().Len() > 0 || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return false
	}
	for method := range iface.Methods() {
		object, _, _ := types.LookupFieldOrMethod(t, true, method.Pkg(), method.Name())
		fn, ok := object.(*types.Func)
		if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
			return false
		}
	}
	return true
}

func callSignature(info *types.Info, c *ast.CallExpr) (*types.Signature, bool) {
	value, ok := info.Types[c.Fun]
	if !ok || !value.IsValue() || value.IsBuiltin() {
		return nil, false
	}
	signature, ok := value.Type.Underlying().(*types.Signature)
	return signature, ok
}
