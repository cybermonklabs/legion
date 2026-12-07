package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The migrations this binary embeds pass every check pgmigrate.Load makes: a start reads them with
// pgmigrate.LoadBuilt, so this test is where the whole check is made of the set Migrate applies,
// at every change to it. pgmigrate's TestLoadRefusesUnsafeNonTransactionalMigrations holds Load to
// refusing the unsafe marked statements this check exists for.
func TestTheEmbeddedMigrationsPassEveryCheckLoadMakes(t *testing.T) {
	t.Parallel()
	if _, err := pgmigrate.Load(migrationFiles, "migrations"); err != nil {
		t.Fatalf("the embedded migrations fail pgmigrate.Load, which a start leaves to this test: %v", err)
	}
}

// Migrate and MigrateThrough apply the set embeddedMigrations loads once per process: a second call
// answers the slice the first loaded, on the same backing array, and that set is the one a fresh
// pgmigrate.LoadBuilt of the embedded files reads, migration for migration. It reads no database.
func TestTheEmbeddedSetIsLoadedOnceAsLoadBuiltReadsIt(t *testing.T) {
	t.Parallel()
	first, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the once-per-process load refused the embedded migrations: %v", err)
	}
	second, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the once-per-process load's second call refused the embedded migrations: %v", err)
	}
	if len(first) == 0 || len(second) != len(first) {
		t.Fatalf("the once-per-process load answered %d migrations, then %d; want the same set, of one or more", len(first), len(second))
	}
	if &second[0] != &first[0] {
		t.Fatal("the once-per-process load's two calls answered two backing arrays; want the one slice its first call loaded")
	}
	fresh, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("a fresh pgmigrate.LoadBuilt refused the embedded migrations: %v", err)
	}
	if len(fresh) != len(first) {
		t.Fatalf("the once-per-process load answered %d migrations; a fresh pgmigrate.LoadBuilt reads %d", len(first), len(fresh))
	}
	for i, cached := range first {
		read := fresh[i]
		if cached.Version != read.Version || cached.Name != read.Name || cached.Checksum != read.Checksum ||
			!slices.Equal(cached.Replaces, read.Replaces) || cached.NonTransactional != read.NonTransactional || cached.Census != read.Census {
			t.Errorf("migration %d of the once-per-process load is version %d %s sha256:%s, replaces %v, non-transactional %t, census %q;"+
				" a fresh pgmigrate.LoadBuilt reads version %d %s sha256:%s, replaces %v, non-transactional %t, census %q",
				i, cached.Version, cached.Name, cached.Checksum, cached.Replaces, cached.NonTransactional, cached.Census,
				read.Version, read.Name, read.Checksum, read.Replaces, read.NonTransactional, read.Census)
		}
	}
}
