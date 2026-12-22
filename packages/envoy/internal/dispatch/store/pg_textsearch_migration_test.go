package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// pgTextsearchVersion creates the extension pg_textsearch and holds no other statement.
// A search of the present ranks its keyword half by BM25 through its bm25 index access method.
const pgTextsearchVersion = 20261208053027

// pgTextsearchExtversion answers the version pg_extension records for pg_textsearch in store's
// database, and "" where the database has no pg_textsearch.
func pgTextsearchExtversion(t *testing.T, store *Store) string {
	t.Helper()
	var version string
	if err := store.Pool.QueryRow(context.Background(), `select coalesce((select extversion from pg_extension where extname = 'pg_textsearch'), '')`).Scan(&version); err != nil {
		t.Fatalf("read pg_textsearch from pg_extension: %v", err)
	}
	return version
}

// Every migration, run on a new database, leaves pg_extension holding pg_textsearch, and
// schema_migrations recording the migration that creates it. A new database holds no
// pg_textsearch before the migrations run; one that does comes from a template that carries the
// extension, as an issue pod's template1 does, and on it this test cannot tell whether a migration
// creates it, so it skips there and fails on GitHub Actions (testdb.SkipOutsideCI).
func TestEveryMigrationLeavesANewDatabaseHoldingPgTextsearch(t *testing.T) {
	t.Parallel()
	if version := pgTextsearchExtversion(t, openEmptyTestStore(t)); version != "" {
		testdb.SkipOutsideCI(t, "a new database holds pg_textsearch %s before any migration runs: its template carries the extension, so this test cannot tell whether a migration creates it", version)
	}
	store := openMigratedTestStore(t, latestVersion)
	if pgTextsearchExtversion(t, store) == "" {
		t.Fatal("every migration ran on a new database, and pg_extension holds no pg_textsearch after them")
	}
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from schema_migrations where version = $1)`, pgTextsearchVersion).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !recorded {
		t.Fatalf("the migrations ran and did not record %d", pgTextsearchVersion)
	}
}
