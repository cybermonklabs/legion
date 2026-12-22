package program

import (
	"cmp"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/refactor/satisfy"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The summary's record of the package's types: the method set of each named type a call can run
// something through (recordTypes), each conversion to a named interface of the module
// (recordConversions), and each named type of the module a declaration converts to an interface or
// gives as a type argument (recordConverted).

// recordTypes writes the method set of each package-level named type of the non-test files that
// is no interface and holds a method a call can run something through: in Types for one with no
// type parameter, and in Generics, by its origin, for one with type parameters, where a method
// whose signature names a type parameter has no Sig (Strings[Sig] is empty), since an
// instantiation can give it any.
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
				// A method a test file declares is no method of the program.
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

// namesTypeParam reports whether t names a type parameter, in its parameters and results for a
// signature, through its elements, fields, methods and type arguments for any other type.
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

// recordConversions writes each conversion the non-test files make to a named interface of the
// module (Conversion): refactor/satisfy's constraints, and each type assertion and type switch
// case to one, whose value is the asserted value's.
func (b *builder) recordConversions() {
	info := b.pass.TypesInfo
	finder := satisfy.Finder{Result: map[satisfy.Constraint]bool{}}
	finder.Find(info, b.sources)
	held := map[Conversion]bool{}
	add := func(to, from types.Type) {
		key := ModuleInterface(to)
		if key == "" {
			return
		}
		conversion := Conversion{Interface: b.str(key)}
		switch {
		case types.IsInterface(from):
			if via := ModuleInterface(from); via != "" {
				conversion.From, conversion.Via = b.str(via), true
			} else {
				conversion.From, conversion.Outside = b.str(types.TypeString(from, nil)), true
			}
		case moduleImplementation(to.Underlying().(*types.Interface), from):
			conversion.From = b.str(types.TypeString(from, nil))
		default:
			conversion.From, conversion.Outside = b.str(types.TypeString(from, nil)), true
		}
		if !types.IsInterface(from) {
			conversion.Promoted = promotesInterface(to.Underlying().(*types.Interface), from)
		}
		if !held[conversion] {
			held[conversion] = true
			b.pkg.Conversions = append(b.pkg.Conversions, conversion)
		}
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
	slices.SortFunc(b.pkg.Conversions, func(x, y Conversion) int {
		return cmp.Or(strings.Compare(b.pkg.Strings[x.Interface], b.pkg.Strings[y.Interface]), strings.Compare(b.pkg.Strings[x.From], b.pkg.Strings[y.From]))
	})
}

// promotesInterface reports whether an interface that t, a type that is no interface, embeds
// answers a method of iface on t.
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

// recordConverted writes each named type of the module each declaration of the non-test files
// converts to an interface, the empty interface among them (convertedToAny), or gives a generic
// function or type as a type argument (Converted), by the declared function that holds it where a
// summary keeps that function.
func (b *builder) recordConverted() {
	info := b.pass.TypesInfo
	held := map[Converted]bool{}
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
			add := func(t types.Type) {
				if key := moduleTypeKey(t); key != "" {
					converted := Converted{Type: b.str(key), Func: fn}
					if !held[converted] {
						held[converted] = true
						b.pkg.Converted = append(b.pkg.Converted, converted)
					}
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
		}
	}
	slices.SortFunc(b.pkg.Converted, func(x, y Converted) int {
		return cmp.Or(x.Func-y.Func, strings.Compare(b.pkg.Strings[x.Type], b.pkg.Strings[y.Type]))
	})
}

// convertedToAny is the type of each value decl converts to an interface of no method, which
// refactor/satisfy leaves out: a value given a parameter, a variable, a channel's element, a
// result, a slice's, an array's or a map's element or key or a struct's field of such an interface,
// an element append adds to a slice of one, and a value converted to one.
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

// callConverts hands to the target and the value of each argument call gives a parameter, an
// element append adds, or the value a conversion converts.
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

// literalConverts hands to the target and the value of each element, key and field literal
// writes.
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

// enclosingResults is the results of the innermost function of within, the nodes from a
// declaration down to a return statement; nil where none is.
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

// moduleTypeKey is "<package path>.<type name>" for t, a named type of the module that is no
// interface, or a pointer to one, by its origin where it has type arguments; "" for any other type.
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

// moduleImplementation reports whether t, a type that is no interface, is a named type of the
// module with no type arguments, or a pointer to one, that declares each method of iface in the
// module, its own or promoted from a type of the module.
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

// callSignature is the signature of what c calls: a function, a method or a func value; ok is
// false for a conversion and a builtin.
func callSignature(info *types.Info, c *ast.CallExpr) (*types.Signature, bool) {
	value, ok := info.Types[c.Fun]
	if !ok || !value.IsValue() || value.IsBuiltin() {
		return nil, false
	}
	signature, ok := value.Type.Underlying().(*types.Signature)
	return signature, ok
}
