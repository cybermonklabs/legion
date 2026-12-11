package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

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
// pgmigrate.LoadBuilt of the embedded files reads, migration for migration and field for field
// (reflect.DeepEqual), so a field Migration gains is compared too. It reads no database.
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
	if !reflect.DeepEqual(first, fresh) {
		for i := range first {
			if !reflect.DeepEqual(first[i], fresh[i]) {
				t.Fatalf("migration %d of the once-per-process load is %+v; a fresh pgmigrate.LoadBuilt reads %+v", i, first[i], fresh[i])
			}
		}
	}
}

// The request role's final grants and revokes must follow every forward migration. The control
// adds a real forward file after that role and requires the same check to name both files.
func TestTheRequestRoleMigrationRunsLast(t *testing.T) {
	t.Parallel()
	check := func(set fstest.MapFS) error {
		migrations, err := pgmigrate.LoadBuilt(set, "migrations")
		if err != nil {
			return err
		}
		for i, migration := range migrations {
			if strings.HasSuffix(migration.Name, "_dispatch_app_role.up.sql") {
				if i != len(migrations)-1 {
					return fmt.Errorf("%s must run last; %s sorts after it", migration.Name, migrations[len(migrations)-1].Name)
				}
				return nil
			}
		}
		return fmt.Errorf("the migration set holds no final dispatch_app_role migration")
	}
	set := migrationsThrough(t, latestVersion)
	if err := check(set); err != nil {
		t.Fatal(err)
	}
	const later = "20261210181341_later.up.sql"
	set["migrations/"+later] = &fstest.MapFile{Data: []byte("select 1;")}
	err := check(set)
	if err == nil || !strings.Contains(err.Error(), "20261210181340_dispatch_app_role.up.sql") || !strings.Contains(err.Error(), later) {
		t.Fatalf("the set with a forward migration after the role: %v; want a refusal naming the role and %s", err, later)
	}
}
