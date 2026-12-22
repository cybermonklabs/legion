//go:build testhooks

package store

import (
	"context"
	"testing"
)

// The retired graph's definition, by which RetireIndexes knows a leftover of a rebuild of it, is
// the one migration 0072 builds, as pg_get_indexdef writes it; and the rebuild a rollback runs
// (RetiredIndexRebuildsForTest) builds that same index again. The store's head template keeps the
// graph 0072 built, since its ladder runs no retirement, so the test reads the migration's own.
func TestTheRetiredGraphsDefinitionIsTheOneMigration0072Builds(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "on the head template")
	definition := func(when string) string {
		t.Helper()
		var built, want string
		if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef('public.embeddings_cosine'::regclass), format($1, 'embeddings_cosine')`,
			retiredIndexes[0].definition).Scan(&built, &want); err != nil {
			t.Fatalf("%s: read the graph's definition: %v", when, err)
		}
		if built != want {
			t.Fatalf("%s: pg_get_indexdef reads the graph as %q; want the retired definition %q", when, built, want)
		}
		return built
	}
	migrated := definition("as migration 0072 built it")
	if _, err := store.Pool.Exec(ctx, "drop index embeddings_cosine"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range RetiredIndexRebuildsForTest() {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	if rebuilt := definition("as the rollback's rebuild built it"); rebuilt != migrated {
		t.Fatalf("the rebuild built %q; want the migration's %q", rebuilt, migrated)
	}
}
