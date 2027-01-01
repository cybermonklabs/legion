package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The migrations this binary embeds pass every check pgmigrate.Load makes: a start and a store
// census read them with pgmigrate.LoadBuilt, so this test is where the whole check is made of the
// set Migrate applies, at every change to it. pgmigrate's
// TestLoadRefusesUnsafeNonTransactionalMigrations holds Load to refusing the unsafe marked
// statements this check exists for.
func TestTheEmbeddedMigrationsPassEveryCheckLoadMakes(t *testing.T) {
	t.Parallel()
	checked, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("the embedded migrations fail pgmigrate.Load, which a start leaves to this test: %v", err)
	}
	built, err := EmbeddedVersions()
	if err != nil {
		t.Fatalf("read the embedded migrations as a start and a census do: %v", err)
	}
	if len(built) != len(checked) {
		t.Fatalf("a start and a census read %d embedded migrations, pgmigrate.Load %d; want the same", len(built), len(checked))
	}
	for i := range checked {
		if !reflect.DeepEqual(built[i], checked[i]) {
			t.Errorf("a start and a census read %s otherwise than pgmigrate.Load reads %s", built[i].Name, checked[i].Name)
		}
	}
}
