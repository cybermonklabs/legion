package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// The carry rule's reads of a function as a whole: each place its results can change after a
// return statement (Function.Rewrites) and each context it derives with a cause or a value
// (Function.Derives).

// rewrites is each place the body's results can change after a return (Rewrite).
func (k *keepReader) rewrites() []RewriteRead {
	named := map[*types.Var]bool{}
	if k.sig != nil {
		for each := range k.sig.Results().Variables() {
			if each.Name() != "" && each.Name() != "_" {
				named[each] = true
			}
		}
	}
	type deferSite struct {
		stmt    *ast.DeferStmt
		form    string
		ordinal int
	}
	var defers []deferSite
	seen := map[string]int{}
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			form := k.callForm(x.Call)
			seen[form]++
			defers = append(defers, deferSite{stmt: x, form: form, ordinal: seen[form]})
		}
		return true
	})
	var rewrites []RewriteRead
	add := func(at token.Pos, how RewriteHow, name string) {
		read := RewriteRead{At: at, How: how, Name: name}
		for _, each := range defers {
			if each.stmt.Pos() <= at && at < each.stmt.End() {
				read.Defer, read.Ordinal = each.form, each.ordinal
			}
		}
		if !slices.Contains(rewrites, read) {
			rewrites = append(rewrites, read)
		}
	}
	classes, returned := k.aliases()
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			if len(named) > 0 {
				if variable := k.names([]ast.Node{x.Body}, named, true); variable != nil {
					add(x.Pos(), RewriteLiteral, variable.Name())
				}
			}
			return false
		case *ast.UnaryExpr:
			if variable := k.variable(rootOf(x.X)); x.Op == token.AND && named[variable] {
				add(x.Pos(), RewriteAddress, variable.Name())
			}
		case *ast.DeferStmt:
			if len(named) > 0 {
				if calledFunc(k.info, x.Call) == nil && !k.boundByStandard(x.Call) {
					add(x.Pos(), RewriteDeferred, types.ExprString(x.Call.Fun))
				}
				if variable := k.names(deferredOperands(x.Call), named, false); variable != nil {
					add(x.Pos(), RewriteNamesResult, variable.Name())
				}
			}
			ast.Inspect(x.Call, func(inner ast.Node) bool {
				ident, ok := inner.(*ast.Ident)
				if !ok {
					return true
				}
				variable := k.variable(ident)
				if variable == nil || packageLevel(variable) || inner == x.Call.Fun && calledFunc(k.info, x.Call) != nil {
					return true
				}
				if held := returned[find(classes, variable)]; held != nil && (reaches(variable.Type()) || reaches(held.Type())) {
					add(x.Pos(), RewriteReturned, variable.Name())
				}
				return true
			})
		}
		return true
	})
	return rewrites
}

// reaches reports whether a value of type t can hold a refusal (KeptRefusal or KeptPart).
func reaches(t types.Type) bool {
	kind := TypeOfKept(t)
	return kind == KeptRefusal || kind == KeptPart
}

// deferredOperands is a deferred call's receiver, where it calls a method, and its arguments.
func deferredOperands(c *ast.CallExpr) []ast.Node {
	var operands []ast.Node
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		operands = append(operands, selector.X)
	}
	for _, argument := range c.Args {
		operands = append(operands, argument)
	}
	return operands
}

// names is the first of named that roots name, outside function literals unless literals is set.
func (k *keepReader) names(roots []ast.Node, named map[*types.Var]bool, literals bool) *types.Var {
	var found *types.Var
	for _, root := range roots {
		ast.Inspect(root, func(visited ast.Node) bool {
			if found != nil {
				return false
			}
			switch x := visited.(type) {
			case *ast.FuncLit:
				return literals
			case *ast.Ident:
				if variable := k.variable(x); named[variable] {
					found = variable
				}
			}
			return true
		})
	}
	return found
}

// rootOf is the variable expression selects, indexes, slices, dereferences or takes the address
// of, as an identifier; expression itself where it is none of those.
func rootOf(expression ast.Expr) ast.Expr {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.SelectorExpr:
			expression = x.X
		case *ast.IndexExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		case *ast.StarExpr:
			expression = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return x
			}
			expression = x.X
		default:
			return x
		}
	}
}

// boundByStandard reports whether c is a call through a local that the body binds only from calls
// of functions of the standard library given no function value (context.WithCancel's cancel).
func (k *keepReader) boundByStandard(c *ast.CallExpr) bool {
	variable := k.variable(c.Fun)
	if variable == nil {
		return false
	}
	bound := false
	standard := true
	ast.Inspect(k.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, target := range assign.Lhs {
			if k.variable(target) != variable {
				continue
			}
			bound = true
			value := assign.Rhs[0]
			if len(assign.Rhs) == len(assign.Lhs) {
				value = assign.Rhs[index]
			}
			call, ok := ast.Unparen(value).(*ast.CallExpr)
			fn := (*types.Func)(nil)
			if ok {
				fn = calledFunc(k.info, call)
			}
			if fn == nil || fn.Pkg() == nil || strings.Contains(strings.SplitN(fn.Pkg().Path(), "/", 2)[0], ".") {
				standard = false
				continue
			}
			for _, argument := range call.Args {
				if t := k.info.TypeOf(argument); t == nil {
					standard = false
				} else if _, isFunc := t.Underlying().(*types.Signature); isFunc {
					standard = false
				}
			}
		}
		return true
	})
	return bound && standard
}

// aliases reads the classes of locals the body's own assignments alias (a local assigned another,
// its address, a field, an element or its pointee), and, by the representative of each class
// (find), a local of it that a return statement of the body's own names: one whose type can hold
// a refusal, where the class has one. A local a call takes, but a conversion, is no local the
// return names, since the call answers a value of its own (`return rows.failed()` beside a
// `defer rows.Close()`).
func (k *keepReader) aliases() (map[*types.Var]*types.Var, map[*types.Var]*types.Var) {
	classes := map[*types.Var]*types.Var{}
	union := func(x, y *types.Var) {
		if x == nil || y == nil || packageLevel(x) || packageLevel(y) {
			return
		}
		if x, y = find(classes, x), find(classes, y); x != y {
			classes[x] = y
		}
	}
	returnedBy := map[*types.Var]bool{}
	ast.Inspect(k.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for index, target := range x.Lhs {
					union(k.variable(target), k.variable(rootOf(x.Rhs[index])))
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) == len(x.Values) {
				for index, name := range x.Names {
					union(k.variable(name), k.variable(rootOf(x.Values[index])))
				}
			}
		case *ast.ReturnStmt:
			for _, result := range x.Results {
				ast.Inspect(result, func(inner ast.Node) bool {
					switch x := inner.(type) {
					case *ast.FuncLit:
						return false
					case *ast.CallExpr:
						if !k.info.Types[x.Fun].IsType() {
							return false
						}
					}
					if ident, ok := inner.(*ast.Ident); ok {
						if variable := k.variable(ident); variable != nil && !packageLevel(variable) {
							returnedBy[variable] = true
						}
					}
					return true
				})
			}
		}
		return true
	})
	returned := map[*types.Var]*types.Var{}
	for variable := range returnedBy {
		root := find(classes, variable)
		if held := returned[root]; held == nil || reaches(variable.Type()) {
			returned[root] = variable
		}
	}
	return classes, returned
}

// find is the representative of variable's class in classes.
func find(classes map[*types.Var]*types.Var, variable *types.Var) *types.Var {
	for {
		parent, ok := classes[variable]
		if !ok || parent == variable {
			return variable
		}
		variable = parent
	}
}

// derives is each call of the body's own that derives a context with a cause or a value, where the
// body's function returns a context.Context.
func (k *keepReader) derives() []*ast.CallExpr {
	if k.sig == nil {
		return nil
	}
	returnsContext := false
	for each := range k.sig.Results().Variables() {
		if namedName(each.Type()) == "context.Context" {
			returnsContext = true
		}
	}
	if !returnsContext {
		return nil
	}
	var derived []*ast.CallExpr
	for _, c := range k.calls {
		for _, name := range []string{"WithValue", "WithCancelCause", "WithTimeoutCause", "WithDeadlineCause"} {
			if isFunc(calledFunc(k.info, c), "context", name) {
				derived = append(derived, c)
			}
		}
	}
	return derived
}
