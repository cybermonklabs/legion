//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"strings"
	"testing"
)

// TestNoServerCodeTakesAStoreTransactionsConnection refuses each use of a transaction's Conn or
// LargeObjects, and of its rows' Conn, in the non-test code of Dispatch's packages outside the
// store. The store's transaction and rows refuse each of them with a panic at run time, so a use
// that no test drives would first surface in production.
func TestNoServerCodeTakesAStoreTransactionsConnection(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	var checked []*lockFunction
	for _, fn := range s.functions {
		if fn.path != guardFixtures && !s.testPackages[fn.path] && fn.path != guardStore && !strings.HasPrefix(fn.path, guardStore+"/") &&
			(strings.HasPrefix(fn.path, guardDispatch) || fn.path == guardModule+"cmd/dispatch") {
			checked = append(checked, fn)
		}
	}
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

// transactionConns names each selection of those methods in checked, a method value included.
// Outside the store a transaction is a pgx.Tx whose origin is often a parameter, so the check reads
// the interface that declares the method, not where the value came from; a backend's pid is
// store.BackendPID's.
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
