package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TurnRowSecurityOn puts the requests of each later transaction under the row policies, whether or not what
// store.TurnRowSecurityOn asks for holds. A transaction of the test that is open meanwhile counts as older than the
// switch, and store.RequireRowSecurity refuses until it has ended.
func TurnRowSecurityOn(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := store.WithSystemWork(context.Background())
	for _, step := range []string{
		`update public.row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`,
		`update public.row_security_switch set seen_at = clock_timestamp()`,
	} {
		written, err := database.Pool.Exec(ctx, step)
		if err != nil {
			t.Fatalf("turn row security on: %v", err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("turn row security on: %d rows of row_security_switch, want its one", written.RowsAffected())
		}
	}
}
