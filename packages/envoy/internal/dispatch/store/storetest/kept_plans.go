package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// KeepStatementPlans makes each connection to database plan a statement once and keep that plan. By
// default PostgreSQL can plan a statement again at each call, and some statements of the server take
// longer to plan than to run.
func KeepStatementPlans(t testing.TB, database *store.Store) {
	t.Helper()
	name := pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize()
	if _, err := database.Pool.Exec(context.Background(), "alter database "+name+" set plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("keep the plan of each statement: %v", err)
	}
	database.Pool.Reset()
}
