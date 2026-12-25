package summary

import (
	"go/ast"
	"go/token"
	"go/types"
)

// writtenVars returns the uses of package-level variables in root that write the variable
// directly: it, or a field, element or pointee reached from it, is assigned or incremented, has
// its address taken, receives or sends on a channel, is the first argument of delete, clear,
// close, copy or append, or is the receiver of a method whose pointer receiver takes its address.
// With inFuncLit, only uses inside function literals count, as the rest of a variable's
// initializer runs at init.
func writtenVars(info *types.Info, root ast.Node, inFuncLit bool) map[*ast.Ident]bool {
	out := map[*ast.Ident]bool{}
	if root == nil {
		return out
	}
	ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		v, ok := info.Uses[id].(*types.Var)
		if !ok || v.IsField() || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() {
			return true
		}
		if inFuncLit && !insideFuncLit(stack) {
			return true
		}
		if writes(info, id, stack) {
			out[id] = true
		}
		return true
	})
	return out
}

func insideFuncLit(stack []ast.Node) bool {
	for _, n := range stack {
		if _, ok := n.(*ast.FuncLit); ok {
			return true
		}
	}
	return false
}

// writes reports whether the use id, whose ancestors are stack, writes its variable directly.
func writes(info *types.Info, id *ast.Ident, stack []ast.Node) bool {
	var path ast.Expr = id
	i := len(stack) - 1
	if i >= 0 {
		if sel, ok := stack[i].(*ast.SelectorExpr); ok && sel.Sel == id {
			path, i = sel, i-1
		}
	}
	for ; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.ParenExpr, *ast.IndexExpr, *ast.IndexListExpr, *ast.SliceExpr, *ast.StarExpr:
			if base(p) != path {
				return writesIn(info, path, p)
			}
		case *ast.SelectorExpr:
			if p.X != path {
				return writesIn(info, path, p)
			}
			if sel := info.Selections[p]; sel != nil && sel.Kind() != types.FieldVal {
				return takesAddress(info, path, sel)
			}
		default:
			return writesIn(info, path, p)
		}
		path = stack[i].(ast.Expr)
	}
	return false
}

func base(n ast.Node) ast.Expr {
	switch n := n.(type) {
	case *ast.ParenExpr:
		return n.X
	case *ast.IndexExpr:
		return n.X
	case *ast.IndexListExpr:
		return n.X
	case *ast.SliceExpr:
		return n.X
	case *ast.StarExpr:
		return n.X
	}
	return nil
}

// takesAddress reports whether calling or taking the method sel of path takes path's address: a
// pointer receiver on a value that is not a pointer.
func takesAddress(info *types.Info, path ast.Expr, sel *types.Selection) bool {
	fn, ok := sel.Obj().(*types.Func)
	if !ok {
		return false
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	if _, ptr := types.Unalias(recv.Type()).(*types.Pointer); !ptr {
		return false
	}
	_, isPtr := info.TypeOf(path).Underlying().(*types.Pointer)
	return !isPtr
}

// writesIn reports whether the path, used as a part of parent, writes its variable directly.
func writesIn(info *types.Info, path ast.Expr, parent ast.Node) bool {
	switch p := parent.(type) {
	case *ast.AssignStmt:
		for _, lhs := range p.Lhs {
			if lhs == path {
				return p.Tok != token.DEFINE
			}
		}
	case *ast.IncDecStmt:
		return true
	case *ast.UnaryExpr:
		return p.Op == token.AND || p.Op == token.ARROW
	case *ast.SendStmt:
		return p.Chan == path
	case *ast.RangeStmt:
		if p.X == path {
			_, isChan := info.TypeOf(path).Underlying().(*types.Chan)
			return isChan
		}
		return p.Tok == token.ASSIGN
	case *ast.CallExpr:
		if len(p.Args) > 0 && p.Args[0] == path {
			if id, ok := ast.Unparen(p.Fun).(*ast.Ident); ok {
				if b, ok := info.Uses[id].(*types.Builtin); ok {
					switch b.Name() {
					case "delete", "clear", "close", "append", "copy":
						return true
					}
				}
			}
		}
	}
	return false
}
