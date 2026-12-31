package store

import "testing"

func TestSearchAuthorWordsDownAllowsReapply(t *testing.T) {
	t.Parallel()
	const version = 20261230000616
	const name = "20261230000616_search_author_words"
	ctx := t.Context()
	store := openMigratedTestStore(t, version)
	requireFunction := func(want bool, when string) {
		t.Helper()
		var there bool
		if err := store.Pool.QueryRow(ctx, `select to_regprocedure('public.search_author_words(text, text, tsquery)') is not null`).Scan(&there); err != nil || there != want {
			t.Fatalf("%s: search_author_words is there: %t, %v; want %t", when, there, err, want)
		}
	}
	requireFunction(true, "after the migration")
	if err := runDownScript(t, store, name, psqlStops); err != nil {
		t.Fatal(err)
	}
	requireFunction(false, "after the down file")
	if err := store.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate again after the down file: %v", err)
	}
	requireFunction(true, "after the second migrate, which skips the file while its version is recorded")
}
