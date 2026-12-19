package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// btreeGinVersion creates the extension btree_gin, whose operator classes a GIN index needs to hold
// a btree column beside an array, and holds no other statement.
const btreeGinVersion = 20261125125703

// btreeGinExtversion answers the version pg_extension records for btree_gin in store's database,
// and "" where the database has no btree_gin.
func btreeGinExtversion(t *testing.T, store *Store) string {
	t.Helper()
	var version string
	if err := store.Pool.QueryRow(context.Background(), `select coalesce((select extversion from pg_extension where extname = 'btree_gin'), '')`).Scan(&version); err != nil {
		t.Fatalf("read btree_gin from pg_extension: %v", err)
	}
	return version
}

// Every migration, run on a new database, leaves pg_extension holding btree_gin. A new database
// holds none before the migrations run; one that did would come from a template that carries the
// extension, and on it this test could not tell whether a migration creates it.
func TestEveryMigrationLeavesANewDatabaseHoldingBtreeGin(t *testing.T) {
	t.Parallel()
	if version := btreeGinExtversion(t, openEmptyTestStore(t)); version != "" {
		t.Fatalf("a new database holds btree_gin %s before any migration runs: its template carries the extension, so this test cannot tell whether a migration creates it", version)
	}
	if version := btreeGinExtversion(t, openMigratedTestStore(t, latestVersion)); version == "" {
		t.Fatal("every migration ran on a new database, and pg_extension holds no btree_gin after them")
	}
}

// A deployment where btree_gin was created by hand before the migrations ran keeps it as it was:
// every migration runs without error, and the extension keeps its version. The extension is created
// at 1.0, its first version, which is older than the version a create with no version clause
// installs (1.3 on PostgreSQL 11 to 18, 1.4 from 19), so a migration that updated the extension,
// or dropped it and created it again, would change the version this test reads.
func TestTheMigrationsKeepTheVersionOfABtreeGinCreatedBeforeThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, `create extension btree_gin version '1.0'`); err != nil {
		t.Fatalf("create btree_gin 1.0 before any migration runs: %v", err)
	}
	before := btreeGinExtversion(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate a database where btree_gin %s was created before the migrations: %v", before, err)
	}
	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $1)`, btreeGinVersion).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !recorded {
		t.Fatalf("the migrations ran and did not record %d, so none of them met the extension created before them", btreeGinVersion)
	}
	if after := btreeGinExtversion(t, store); after != before {
		t.Errorf("btree_gin is at version %q after the migrations, want the %q it was created at", after, before)
	}
}

// The migration's one statement is create extension if not exists btree_gin, comments and white
// space aside. A version clause would name a version that a server may not ship. A schema clause
// would name a schema of its own, where the migrations create every other object, vector included,
// in the first schema of the search_path the runner pins. Any other statement would make this
// migration more than the extension it exists to create.
func TestTheBtreeGinMigrationIsOneCreateExtensionStatement(t *testing.T) {
	t.Parallel()
	const want = "create extension if not exists btree_gin"
	text, err := MigrationText(btreeGinVersion)
	if err != nil {
		t.Fatal(err)
	}
	statements := pgmigrate.Statements(text)
	for i, statement := range statements {
		statements[i] = strings.Join(strings.Fields(statement), " ")
	}
	if len(statements) != 1 || statements[0] != want {
		t.Fatalf("migration %d holds the statements %q, comments and white space aside; want the one statement %q, with no version clause and no schema clause", btreeGinVersion, statements, want)
	}
}

// answersDestinationsIndexVersion and backlogMovesIndexVersion build the two events indexes that
// need btree_gin's operator class, which btreeGinVersion creates.
const (
	answersDestinationsIndexVersion = 20261125131000
	backlogMovesIndexVersion        = 20261125131100
)

// Neither index migration of events creates an extension. btree_gin, which the answers index needs,
// comes from btreeGinVersion alone, which a deploy applies before them, so a create extension in
// either would bring its extension in the release of the index instead of the one before it. The
// test reads the files themselves (MigrationText), and not the set pgmigrate.Load answers, so it
// fails on the words whatever the loader makes of a second statement. The words match in any case,
// with each comment read as a space (pgmigrate.WithoutComments) and white space folded.
func TestTheAnswersAndBacklogIndexMigrationsCreateNoExtension(t *testing.T) {
	t.Parallel()
	for _, version := range []int{answersDestinationsIndexVersion, backlogMovesIndexVersion} {
		migration, err := MigrationText(version)
		if err != nil {
			t.Error(err)
			continue
		}
		if text := strings.ToLower(strings.Join(strings.Fields(pgmigrate.WithoutComments(migration)), " ")); strings.Contains(text, "create extension") {
			t.Errorf("migration %d holds a create extension, comments aside: %q; want the one create index concurrently and nothing else", version, text)
		}
	}
}
