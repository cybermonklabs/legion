package summary

import (
	"go/types"
	"sort"
	"strings"
)

// ObjectID names the declaration of a package-level object or of a method, as Refs, Iface and
// Recv name it. It is empty for an object no top-level declaration declares by name: a local, a
// field, a built-in, an object of package unsafe, an init function or an interface's method.
func ObjectID(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil || obj.Pkg() == types.Unsafe {
		return ""
	}
	path := obj.Pkg().Path()
	if fn, ok := obj.(*types.Func); ok {
		fn = fn.Origin()
		if recv := fn.Signature().Recv(); recv != nil {
			named := namedOf(recv.Type())
			if named == nil || types.IsInterface(named) {
				return ""
			}
			return path + ".(" + named.Obj().Name() + ")." + fn.Name()
		}
		if fn.Name() == "init" {
			return ""
		}
	}
	if obj.Parent() != obj.Pkg().Scope() {
		return ""
	}
	return path + "." + obj.Name()
}

// MethodName is the name a dynamic call of fn matches: Go matches an exported method by its name
// alone and an unexported one by its name and package.
func MethodName(fn *types.Func) string {
	if fn.Exported() || fn.Pkg() == nil {
		return fn.Name()
	}
	return fn.Pkg().Path() + "." + fn.Name()
}

// Exported reports whether a name MethodName returned is exported.
func Exported(method string) bool {
	return !strings.Contains(method, ".")
}

func namedOf(t types.Type) *types.Named {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	named, _ := types.Unalias(t).(*types.Named)
	if named != nil {
		named = named.Origin()
	}
	return named
}

func namedIn(t types.Type, add func(string)) {
	seen := map[types.Type]bool{}
	var visit func(types.Type)
	visit = func(t types.Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.Alias:
			visit(types.Unalias(t))
		case *types.Named:
			if id := ObjectID(t.Origin().Obj()); id != "" {
				add(id)
			} else {
				visit(t.Underlying())
			}
			args := t.TypeArgs()
			for i := range args.Len() {
				visit(args.At(i))
			}
		case *types.Pointer:
			visit(t.Elem())
		case *types.Slice:
			visit(t.Elem())
		case *types.Array:
			visit(t.Elem())
		case *types.Chan:
			visit(t.Elem())
		case *types.Map:
			visit(t.Key())
			visit(t.Elem())
		case *types.Struct:
			for i := range t.NumFields() {
				visit(t.Field(i).Type())
			}
		case *types.Tuple:
			for i := range t.Len() {
				visit(t.At(i).Type())
			}
		case *types.Signature:
			visit(t.Params())
			visit(t.Results())
		case *types.Interface:
			for i := range t.NumMethods() {
				visit(t.Method(i).Type())
			}
		}
	}
	visit(t)
}

func methodSetHash(named *types.Named) string {
	if types.IsInterface(named) {
		return ""
	}
	var parts []string
	for _, set := range []struct {
		kind string
		t    types.Type
	}{{"value", named}, {"pointer", types.NewPointer(named)}} {
		mset := types.NewMethodSet(set.t)
		for i := range mset.Len() {
			fn := mset.At(i).Obj().(*types.Func)
			parts = append(parts, set.kind+" "+MethodName(fn)+" "+typeString(fn.Type()))
		}
	}
	sort.Strings(parts)
	return hashStrings(parts...)
}
