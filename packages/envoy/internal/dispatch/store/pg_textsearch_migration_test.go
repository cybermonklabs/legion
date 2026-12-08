package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// pgTextsearchVersion creates the extension pg_textsearch, whose bm25 index access method search's
// keyword half ranks by, and holds no other statement.
const pgTextsearchVersion = 20261208053027

// Every migration, run on a new database, leaves pg_extension holding pg_textsearch, and records
// the migration that creates it. A new database may hold it already, where its template does (an
// issue pod's legion-testpg creates it in template1), so the test asks what the migrations leave,
// not what they change.
func TestEveryMigrationLeavesANewDatabaseHoldingPgTextsearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	var version string
	if err := store.Pool.QueryRow(ctx, `select coalesce((select extversion from pg_extension where extname = 'pg_textsearch'), '')`).Scan(&version); err != nil {
		t.Fatalf("read pg_textsearch from pg_extension: %v", err)
	}
	if version == "" {
		t.Fatal("every migration ran on a new database, and pg_extension holds no pg_textsearch after them")
	}
	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, pgTextsearchVersion).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !recorded {
		t.Fatalf("the migrations ran and did not record %d", pgTextsearchVersion)
	}
}

// The migration's one statement is create extension if not exists pg_textsearch, comments and
// white space aside. A version clause would name a version that a server may not ship (Cloud SQL
// offered 1.3.1 on 2026-11-28 and 1.5.1 on 2026-12-08, and upstream is ahead of both). A schema
// clause would name a schema of its own, where the migrations create every other object in the
// first schema of the search_path the runner pins. Any other statement can name a table, which the
// pre-deploy census refuses above its limit.
func TestThePgTextsearchMigrationIsOneCreateExtensionStatement(t *testing.T) {
	t.Parallel()
	const want = "create extension if not exists pg_textsearch"
	text, err := MigrationText(pgTextsearchVersion)
	if err != nil {
		t.Fatal(err)
	}
	statements := pgmigrate.Statements(text)
	for i, statement := range statements {
		statements[i] = strings.Join(strings.Fields(statement), " ")
	}
	if len(statements) != 1 || statements[0] != want {
		t.Fatalf("migration %d holds the statements %q, comments and white space aside; want the one statement %q, with no version clause and no schema clause", pgTextsearchVersion, statements, want)
	}
}
