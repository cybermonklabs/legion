package summary

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"unicode"
)

type subtest struct {
	name     string
	arg      ast.Expr
	sink     *sink
	children []*subtest
}

func findSubtests(info *types.Info, body *ast.BlockStmt) []*subtest {
	if body == nil || hasGoto(body) {
		return nil
	}
	return keep(scanSubtests(info, body))
}

func scanSubtests(info *types.Info, root ast.Node) []*subtest {
	var out []*subtest
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit, *ast.GoStmt, *ast.DeferStmt:
			return false
		case *ast.CallExpr:
			name, ok := runName(info, n)
			if !ok {
				return true
			}
			s := &subtest{name: name, arg: n.Args[1], sink: newSink()}
			if lit, ok := ast.Unparen(n.Args[1]).(*ast.FuncLit); ok {
				s.children = keep(scanSubtests(info, lit.Body))
			}
			out = append(out, s)
			return false
		}
		return true
	})
	return out
}

func keep(found []*subtest) []*subtest {
	count := map[string]int{}
	for _, s := range found {
		count[s.name]++
	}
	var out []*subtest
	for _, s := range found {
		if s.name != "" && count[s.name] == 1 {
			out = append(out, s)
		}
	}
	return out
}

func hasGoto(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.GOTO {
			found = true
		}
		return !found
	})
	return found
}

func runName(info *types.Info, call *ast.CallExpr) (string, bool) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) != 2 {
		return "", false
	}
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() != types.MethodVal {
		return "", false
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn.FullName() != "(*testing.T).Run" {
		return "", false
	}
	tv := info.Types[call.Args[0]]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return rewriteSubtestName(constant.StringVal(tv.Value)), true
}

func rewriteSubtestName(s string) string {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b = append(b, '_')
		case !strconv.IsPrint(r):
			q := strconv.QuoteRune(r)
			b = append(b, q[1:len(q)-1]...)
		default:
			b = append(b, string(r)...)
		}
	}
	return string(b)
}
