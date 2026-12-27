//go:build !race

package api

import (
	"go/ast"
	"go/types"
)

func rawSQLRewriter(info *types.Info, args []ast.Expr) bool {
	for _, arg := range args {
		typ := info.TypeOf(arg)
		if typ == nil {
			return true
		}
		if name := rawAuditName(typ); name == rawAuditPGX+".NamedArgs" || name == rawAuditPGX+".StrictNamedArgs" {
			continue
		}
		if method, _, _ := types.LookupFieldOrMethod(typ, false, nil, "RewriteQuery"); method != nil {
			return true
		}
	}
	return false
}
