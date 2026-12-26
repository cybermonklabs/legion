package summary

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
)

func writtenVars(info *types.Info, root ast.Node, inFuncLit bool) ([]string, []Call) {
	vars, calls := map[string]bool{}, map[Call]bool{}
	ast.PreorderStack(root, nil, func(n ast.Node, stack []ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		v, ok := info.Uses[id].(*types.Var)
		if !ok || declID(v) == "" || inFuncLit && !insideFuncLit(stack) {
			return true
		}
		written, fn := writes(info, id, stack, false)
		switch method := methodID(fn); {
		case written || fn != nil && method == "":
			vars[declID(v)] = true
		case fn != nil:
			calls[Call{Var: declID(v), Method: method}] = true
		}
		return true
	})
	return sorted(vars), sortedCalls(calls)
}

// receiverWrites reports what a method does to its own receiver: whether its code writes through
// it, and the methods it calls on it, which write it when they write through theirs. A method with
// a value receiver has neither: it is given a copy.
func receiverWrites(info *types.Info, d *ast.FuncDecl) (bool, []string) {
	recv := pointerReceiver(info, d)
	if recv == nil || d.Body == nil {
		return false, nil
	}
	mutates, calls := false, map[string]bool{}
	ast.PreorderStack(d.Body, nil, func(n ast.Node, stack []ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || info.Uses[id] != recv {
			return true
		}
		written, fn := writes(info, id, stack, true)
		switch method := methodID(fn); {
		case written || fn != nil && method == "":
			mutates = true
		case fn != nil:
			calls[method] = true
		}
		return true
	})
	return mutates, sorted(calls)
}

func pointerReceiver(info *types.Info, d *ast.FuncDecl) *types.Var {
	if d.Recv == nil || len(d.Recv.List) != 1 || len(d.Recv.List[0].Names) != 1 {
		return nil
	}
	recv, _ := info.Defs[d.Recv.List[0].Names[0]].(*types.Var)
	if recv == nil {
		return nil
	}
	if _, ptr := types.Unalias(recv.Type()).(*types.Pointer); !ptr {
		return nil
	}
	return recv
}

func insideFuncLit(stack []ast.Node) bool {
	for _, n := range stack {
		if _, ok := n.(*ast.FuncLit); ok {
			return true
		}
	}
	return false
}

// writes reports whether the use of a variable at id writes it. Where instead a method call can
// write it, writes returns that method: the call writes the variable when the method writes
// through its receiver. alias says that id holds a pointer into the variable, so a method with a
// pointer receiver reaches it without an address of its own.
func writes(info *types.Info, id *ast.Ident, stack []ast.Node, alias bool) (bool, *types.Func) {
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
				return writesIn(info, path, p), nil
			}
		case *ast.SelectorExpr:
			if p.X != path {
				return writesIn(info, path, p), nil
			}
			if sel := info.Selections[p]; sel != nil && sel.Kind() != types.FieldVal {
				return false, through(info, path, sel, alias)
			}
		default:
			return writesIn(info, path, p), nil
		}
		path = stack[i].(ast.Expr)
	}
	return false, nil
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

// through returns the method of a call that can write what it is called on: one whose pointer
// receiver takes the address of a value, or that is given a pointer into it.
func through(info *types.Info, path ast.Expr, sel *types.Selection, alias bool) *types.Func {
	fn, ok := sel.Obj().(*types.Func)
	if !ok {
		return nil
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return nil
	}
	if _, ptr := types.Unalias(recv.Type()).(*types.Pointer); !ptr {
		return nil
	}
	if _, isPtr := info.TypeOf(path).Underlying().(*types.Pointer); isPtr && !alias {
		return nil
	}
	return fn
}

func methodID(fn *types.Func) string {
	if fn == nil {
		return ""
	}
	return declID(fn)
}

func sortedCalls(set map[Call]bool) []Call {
	out := slices.Collect(maps.Keys(set))
	slices.SortFunc(out, func(x, y Call) int {
		return cmp.Or(cmp.Compare(x.Var, y.Var), cmp.Compare(x.Method, y.Method))
	})
	return out
}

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
