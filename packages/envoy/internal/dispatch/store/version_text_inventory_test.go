package store

import (
	"context"
	"testing"
)

// versionTextReadFunctions are the functions the version-form migrations create or replace that a
// read statement calls; the trigger functions they replace are left out.
var versionTextReadFunctions = []string{"artifact_version_folded_words", "artifact_version_search", "artifact_version_text", "artifact_version_text_sha256"}

// TestTheVersionTextFunctionsAreParallelSafe: each function a read statement calls to read a
// version is declared parallel safe (pg_proc.proparallel 's'). A statement that calls a function
// that is not parallel safe gets no parallel plan, and every statement that composes
// versions.TextOf, the search statement among them, calls artifact_version_text.
func TestTheVersionTextFunctionsAreParallelSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.proparallel::text
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public' and p.proname = any($1)
		 order by p.proname, 2`, versionTextReadFunctions)
	if err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var name, signature, parallel string
		if err := rows.Scan(&name, &signature, &parallel); err != nil {
			t.Fatalf("scan a function: %v", err)
		}
		found[name] = true
		if parallel != "s" {
			t.Errorf("function %s has proparallel %q; want 's' (parallel safe)", signature, parallel)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	for _, name := range versionTextReadFunctions {
		if !found[name] {
			t.Errorf("function %s is missing", name)
		}
	}
}
