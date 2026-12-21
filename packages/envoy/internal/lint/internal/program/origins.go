package program

import (
	"go/ast"
	"go/token"
	"go/types"
)

// ResultOrigin is the call of body whose result is the receiver of c, a call of a method: c's
// method is selected on that call itself (q.QueryRow(…).Scan(…)), or on a local of body that one
// assignment or declaration sets to that call's result and that body never takes the address of
// nor changes otherwise; nil for any other receiver (Call.From). The capability census reads by it
// which statement a row's Scan or a batch's Close reads, in package api's syntax too.
func ResultOrigin(info *types.Info, body *ast.BlockStmt, c *ast.CallExpr) *ast.CallExpr {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || body == nil {
		return nil
	}
	if selection, ok := info.Selections[selector]; !ok || selection.Kind() != types.MethodVal {
		return nil
	}
	switch receiver := ast.Unparen(selector.X).(type) {
	case *ast.CallExpr:
		return receiver
	case *ast.Ident:
		if variable, ok := info.Uses[receiver].(*types.Var); ok {
			return onlyCall(info, body, variable)
		}
	}
	return nil
}

// onlyCall is the call whose result is variable's one value in body: the only assignment or
// declaration body gives it sets it from a call, and body never takes its address, increments
// it, ranges into it or assigns it with an operator; nil otherwise.
func onlyCall(info *types.Info, body *ast.BlockStmt, variable *types.Var) *ast.CallExpr {
	is := func(expression ast.Expr) bool {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		return ok && info.ObjectOf(ident) == variable
	}
	var values []ast.Expr
	changed := false
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for index, left := range x.Lhs {
				if !is(left) {
					continue
				}
				switch {
				case x.Tok != token.DEFINE && x.Tok != token.ASSIGN:
					changed = true
				case len(x.Rhs) == len(x.Lhs):
					values = append(values, x.Rhs[index])
				case len(x.Rhs) == 1:
					values = append(values, x.Rhs[0])
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable {
					continue
				}
				switch {
				case len(x.Values) == len(x.Names):
					values = append(values, x.Values[index])
				case len(x.Values) == 1:
					values = append(values, x.Values[0])
				}
			}
		case *ast.IncDecStmt:
			changed = changed || is(x.X)
		case *ast.UnaryExpr:
			changed = changed || x.Op == token.AND && is(x.X)
		case *ast.RangeStmt:
			changed = changed || x.Key != nil && is(x.Key) || x.Value != nil && is(x.Value)
		}
		return true
	})
	if changed || len(values) != 1 {
		return nil
	}
	call, _ := ast.Unparen(values[0]).(*ast.CallExpr)
	return call
}
