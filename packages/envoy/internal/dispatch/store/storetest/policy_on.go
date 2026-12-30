package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PolicyOn reports whether a row policy stands on table. A table gets its policy with the migration that fills its keys,
// so a test of a build before that one can expect no row of it to be hidden.
func PolicyOn(t testing.TB, q store.Queryer, table string) bool {
	t.Helper()
	var named bool
	if err := q.QueryRow(store.WithSystemWork(t.Context()), "select exists (select from pg_policy where polrelid = to_regclass($1))", "public."+table).Scan(&named); err != nil {
		t.Fatalf("read the policies of %s: %v", table, err)
	}
	return named
}
