//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"testing"
)

func TestNoServerCodeTakesAStoreTransactionsConnection(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	checked := s.serverFunctions(t, func(fn *lockFunction) bool { return !s.testPackages[fn.path] && fn.path != guardStore })
	s.report(t, s.transactionConns(checked))
}

func TestTheConnectionCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	assertGuardFinds(t, s.transactionConns(s.fixtureFunctions()),
		"writeguards.ConnOfAStoreTransaction: Conn of a transaction",
		"writeguards.ConnAsAValue: Conn of a transaction",
		"writeguards.LargeObjectsOfATransaction: LargeObjects of a transaction",
		"writeguards.ConnOfATransactionsRows: Conn of a transaction's rows")
}

func (s *writeGuardGraph) transactionConns(checked []*lockFunction) []guardDiagnostic {
	var out []guardDiagnostic
	for _, fn := range checked {
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.SelectorExpr:
				selection, ok := s.info.Selections[n]
				if !ok {
					return true
				}
				f, ok := selection.Obj().(*types.Func)
				if !ok {
					return true
				}
				switch {
				case guardMethod(f, guardPGX+".Tx", "Conn"), guardMethod(f, guardPGX+".Tx", "LargeObjects"):
					out = append(out, guardDiagnostic{fn, n, f.Name() + " of a transaction, which the store's transaction refuses with a panic"})
				case guardMethod(f, guardPGX+".Rows", "Conn"):
					out = append(out, guardDiagnostic{fn, n, "Conn of a transaction's rows, which the store's rows refuse with a panic"})
				}
			}
			return true
		})
	}
	return out
}
