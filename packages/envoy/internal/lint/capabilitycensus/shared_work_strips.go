package capabilitycensus

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (w *sharedWork) stripFaults() {
	pass := w.pass
	name := pass.Pkg.Name()
	for _, strip := range slices.Sorted(maps.Keys(w.table.RequestStrips)) {
		key := w.table.RequestStrips[strip]
		stripPackage, stripFunc, _ := strings.Cut(strip, ".")
		keyPackage, keyType, _ := strings.Cut(key, ".")
		var fn *types.Func
		if stripPackage == name && w.table.means(strip, pass.Pkg.Path()) {
			fn, _ = pass.Pkg.Scope().Lookup(stripFunc).(*types.Func)
		}
		var declared *types.TypeName
		if keyPackage == name && w.table.means(key, pass.Pkg.Path()) {
			declared, _ = pass.Pkg.Scope().Lookup(keyType).(*types.TypeName)
		}
		_, scoped := w.table.RequestScoped[key]
		switch {
		case fn == nil && declared == nil:
		case stripPackage != keyPackage:
			var named types.Object = declared
			if fn != nil {
				named = fn
			}
			report.Reportf(pass, named.Pos(), "%s: %s: Census.RequestStrips names it for %s, a key of another package, which only its own package stores under: "+
				"name a function of that package", checkStop, strip, key)
		case fn == nil:
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.RequestStrips names it for this key, and package %s declares no function of that name: "+
				"take the entry off, or point it at the function", checkStop, strip, name)
		case declared == nil:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and package %s declares no type of that name: point the entry at "+
				"the key its function clears", checkStop, strip, key, name)
		case !scoped:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, which Census.RequestScoped does not name: name the key there, "+
				"or take the entry off", checkStop, strip, key)
		case !w.clears(fn, key):
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and a return of it answers no context that holds nil under "+
				"that key, or it hands the context it is handed to more than that return: return context.WithValue of its parameter, the key and nil, "+
				"wrapped only in context.WithValue of keys proven other or in another entry's call, hand its parameter nowhere else, or take the entry off",
				checkStop, strip, key)
		}
	}
}

func (w *sharedWork) clears(fn *types.Func, key string) bool {
	name := funcName(fn) + " " + key
	if done, ok := w.cleared[name]; ok {
		return done
	}
	w.cleared[name] = false
	decl := w.decls[fn]
	if decl == nil || decl.Body == nil {
		return false
	}
	params := map[*types.Var]bool{}
	for param := range fn.Signature().Params().Variables() {
		params[param] = true
	}
	bases := map[*ast.Ident]bool{}
	returns := 0
	clears := true
	ast.Inspect(decl.Body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if len(x.Results) != 1 {
				clears = false
				break
			}
			base := w.clearedFrom(x.Results[0], key)
			if base == nil || !params[w.pass.TypesInfo.Uses[base].(*types.Var)] {
				clears = false
				break
			}
			bases[base] = true
		}
		return true
	})
	ast.Inspect(decl.Body, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok {
			if variable, ok := w.pass.TypesInfo.Uses[ident].(*types.Var); ok && params[variable] && !bases[ident] {
				clears = false
			}
		}
		return true
	})
	w.cleared[name] = returns > 0 && clears
	return w.cleared[name]
}

func (w *sharedWork) clearedFrom(value ast.Expr, key string) *ast.Ident {
	info := w.pass.TypesInfo
	cleared := false
	for {
		value = ast.Unparen(value)
		if ident, ok := value.(*ast.Ident); ok {
			if _, variable := info.Uses[ident].(*types.Var); !cleared || !variable {
				return nil
			}
			return ident
		}
		c, ok := value.(*ast.CallExpr)
		if !ok {
			return nil
		}
		fn := calledIn(info, c)
		switch {
		case fn == nil:
			return nil
		case fn.Pkg().Path() == "context" && fn.Name() == "WithValue" && len(c.Args) == 3:
			switch name := w.keyName(c.Args[1]); {
			case name == key:
				if !cleared && !nilValue(info, c.Args[2]) {
					return nil
				}
				cleared = true
			case name == "" && !cleared:
				return nil
			}
		case w.table.strip(fn) == key && fn.Pkg() == w.pass.Pkg && len(c.Args) == 1:
			if !w.clears(fn, key) {
				return nil
			}
			cleared = true
		default:
			return nil
		}
		value = c.Args[0]
	}
}

func (w *sharedWork) keyName(key ast.Expr) string {
	literal, ok := ast.Unparen(key).(*ast.CompositeLit)
	if !ok || len(literal.Elts) > 0 {
		return ""
	}
	named := namedOf(w.pass.TypesInfo.TypeOf(literal))
	if named == nil || named.Obj().Pkg() == nil {
		return ""
	}
	name := named.Obj().Pkg().Name() + "." + named.Obj().Name()
	if !w.table.means(name, named.Obj().Pkg().Path()) {
		return named.Obj().Pkg().Path() + "." + named.Obj().Name()
	}
	return name
}

func nilValue(info *types.Info, value ast.Expr) bool {
	value = ast.Unparen(value)
	if info.Types[value].IsNil() {
		return true
	}
	c, ok := value.(*ast.CallExpr)
	return ok && len(c.Args) == 1 && info.Types[c.Fun].IsType() && nilValue(info, c.Args[0])
}
