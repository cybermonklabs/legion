package mergewindow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEvaluatorBudgetLocksExcludeEarlierBuilds(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "evaluator post budget", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/mergewindow/check_write_budget.go:reserveCheckWrite",
			Previous: `select pg_advisory_xact_lock($1,hashtext($2))`, Args: []any{int32(0x4d575254), "installation:1"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockPostBudget(ctx, tx, "installation:1") },
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}
