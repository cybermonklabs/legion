package summary

import (
	"go/ast"
	"go/token"
	"go/types"
)

// quietCalls are the functions that a first value may call and still do nothing else. Each only makes a value out of what it is
// given: it keeps nothing, asks nothing of the machine, and runs no code that its caller hands it.
var quietCalls = map[string]bool{
	"errors.New": true,
}

// firstValue adds to blocks what an initializer holds besides the forms that do nothing but make a value: constants, names of
// functions and of package-level variables, function literals, composite literals, conversions, operators that cannot panic, and
// calls of quietCalls. It is a list of what is allowed, so a form that nobody thought of is in blocks.
//
// A variable that it reads was given its value before, by its own initializer or by start-up code that counts for every test
// (readsVariable).
func firstValue(info *types.Info, e ast.Expr, blocks map[string]bool) {
	e = ast.Unparen(e)
	if isConstant(info, e) {
		return
	}
	all := func(list ...ast.Expr) {
		for _, x := range list {
			firstValue(info, x, blocks)
		}
	}
	switch e := e.(type) {
	case *ast.FuncLit:
	case *ast.Ident:
		if !packageLevel(info.Uses[e]) {
			blocks["the name "+e.Name] = true
		}
	case *ast.SelectorExpr:
		switch s := info.Selections[e]; {
		case s == nil:
			if !packageLevel(info.Uses[e.Sel]) {
				blocks["the name "+e.Sel.Name] = true
			}
		case s.Kind() == types.MethodExpr:
		case s.Kind() == types.FieldVal && !s.Indirect():
			all(e.X)
		case s.Kind() == types.FieldVal:
			blocks["a field behind a pointer"] = true
		default:
			blocks["a method value"] = true
		}
	case *ast.UnaryExpr:
		if e.Op == token.ARROW {
			blocks["a receive"] = true
			return
		}
		all(e.X)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.ADD, token.SUB, token.MUL, token.AND, token.OR, token.XOR, token.AND_NOT, token.LAND, token.LOR:
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			if !basic(info.TypeOf(e.X)) || !basic(info.TypeOf(e.Y)) {
				blocks["a comparison of values that are no basic ones"] = true
			}
		default:
			blocks["the operator "+e.Op.String()] = true
		}
		all(e.X, e.Y)
	case *ast.CompositeLit:
		t := info.TypeOf(e).Underlying()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem().Underlying()
		}
		_, isMap := t.(*types.Map)
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if isMap && !isConstant(info, kv.Key) {
					if !basic(info.TypeOf(kv.Key)) {
						blocks["a key of a map that is no basic value"] = true
					}
					all(kv.Key)
				}
				elt = kv.Value
			}
			all(elt)
		}
	case *ast.CallExpr:
		fun := ast.Unparen(e.Fun)
		if info.Types[fun].IsType() {
			all(e.Args...)
			if len(e.Args) == 1 && sliceToArray(info.TypeOf(fun), info.TypeOf(e.Args[0])) {
				blocks["a conversion of a slice to an array"] = true
			}
			return
		}
		switch x := fun.(type) {
		case *ast.IndexExpr:
			fun = ast.Unparen(x.X)
		case *ast.IndexListExpr:
			fun = ast.Unparen(x.X)
		}
		switch x := fun.(type) {
		case *ast.Ident:
			if b, ok := info.Uses[x].(*types.Builtin); ok {
				quietBuiltin(info, b.Name(), e.Args, blocks, all)
				return
			}
			quietCall(info.Uses[x], blocks)
		case *ast.SelectorExpr:
			quietCall(info.Uses[x.Sel], blocks)
			if info.Selections[x] != nil {
				all(x.X)
			}
		default:
			blocks["a call of a value"] = true
		}
		all(e.Args...)
	default:
		blocks["another form"] = true
	}
}

// readsVariable says whether a first value of these forms names another package-level variable. Its value can be another one before and
// after some start-up code. What stands in a function literal runs later.
func readsVariable(info *types.Info, e ast.Expr) (reads bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.Ident:
			if v, ok := info.Uses[n].(*types.Var); ok && packageLevel(v) {
				reads = true
			}
		}
		return !reads
	})
	return reads
}

func packageLevel(obj types.Object) bool {
	switch obj := obj.(type) {
	case *types.Func:
		return true
	case *types.Var:
		return obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope()
	}
	return false
}

func quietCall(obj types.Object, blocks map[string]bool) {
	fn, ok := obj.(*types.Func)
	if !ok {
		blocks["a call of a value"] = true
	} else if name := fn.Origin().FullName(); !quietCalls[name] {
		blocks["a call of "+name] = true
	}
}

// quietBuiltin allows the functions of the language that make or measure a value. make with a size can panic where the size is no
// constant, and append can write into what its first argument shares.
func quietBuiltin(info *types.Info, name string, args []ast.Expr, blocks map[string]bool, all func(...ast.Expr)) {
	switch name {
	case "new", "make":
		if info.Types[args[0]].IsType() {
			args = args[1:]
		}
		for _, x := range args {
			if name == "make" && !isConstant(info, x) {
				blocks["make with a size that is no constant"] = true
			}
		}
	case "len", "cap", "min", "max", "real", "imag", "complex":
	default:
		blocks["a call of "+name] = true
	}
	all(args...)
}

func basic(t types.Type) bool {
	_, ok := t.Underlying().(*types.Basic)
	return ok
}

// sliceToArray says whether this conversion can fail while the program runs: of a slice to an array, or to a pointer to one.
func sliceToArray(to, from types.Type) bool {
	to = to.Underlying()
	if p, ok := to.(*types.Pointer); ok {
		to = p.Elem().Underlying()
	}
	_, array := to.(*types.Array)
	_, slice := from.Underlying().(*types.Slice)
	return array && slice
}
