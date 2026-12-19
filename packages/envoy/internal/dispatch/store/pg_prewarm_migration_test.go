package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// pgPrewarmVersion creates the extension pg_prewarm and holds no other statement: the cache replay
// (Store.RunCacheReplay) calls its function.
const pgPrewarmVersion = 20261216173438

// Every migration, run on a new database, leaves pg_extension holding pg_prewarm and the cache
// replay's record table.
func TestEveryMigrationLeavesADatabaseHoldingPgPrewarmAndTheReplayRecord(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	var extension, table bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_extension where extname = 'pg_prewarm'),
		to_regclass('public.cache_replay') is not null`).Scan(&extension, &table); err != nil {
		t.Fatalf("read pg_extension and the catalog: %v", err)
	}
	if !extension || !table {
		t.Fatalf("after every migration pg_prewarm is created %t and cache_replay %t; want both", extension, table)
	}
}

// The migration's one statement is create extension if not exists pg_prewarm, comments and white
// space aside: a version clause would name a version a server may not ship, and a schema clause a
// schema of its own.
func TestThePgPrewarmMigrationIsOneCreateExtensionStatement(t *testing.T) {
	t.Parallel()
	const want = "create extension if not exists pg_prewarm"
	text, err := MigrationText(pgPrewarmVersion)
	if err != nil {
		t.Fatal(err)
	}
	statements := pgmigrate.Statements(text)
	for i, statement := range statements {
		statements[i] = strings.Join(strings.Fields(statement), " ")
	}
	if len(statements) != 1 || statements[0] != want {
		t.Fatalf("migration %d holds the statements %q; want the one statement %q", pgPrewarmVersion, statements, want)
	}
}
