package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestRegisteredLockFunctionsCountAsStatementTakes(t *testing.T) {
	t.Parallel()
	for name := range advisorystore.SQLFunctions {
		for _, prefix := range []string{"", "public."} {
			sql := "select " + prefix + name + "()"
			if got := ClassifyStatement(TracedStatement{SQL: sql}); got.Class != AdvisoryLock || len(got.Keys) == 0 {
				t.Errorf("%s classified as %+v, want an advisory take", sql, got)
			}
		}
	}
	for _, sql := range []string{
		"select 'public.priority_members_lock()'",
		"select 1 -- public.priority_members_lock()",
		"select 1 /* public.priority_members_lock() */",
	} {
		if got := ClassifyStatement(TracedStatement{SQL: sql}); got.Class != PlainRead {
			t.Errorf("%s classified as %+v, want a plain read", sql, got)
		}
	}
	if got := ClassifyStatement(TracedStatement{SQL: "commit"}); got.Class != TransactionSQL {
		t.Errorf("COMMIT classified as %+v; its deferred triggers are not statement takes", got)
	}
}
