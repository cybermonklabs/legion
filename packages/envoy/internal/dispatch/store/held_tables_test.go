package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every name in held_exempt.txt names a migration the binary embeds and appears once: a typo in
// the file would hold an already-applied migration to heldTables and stop a database that is
// behind from catching up through it.
func TestHeldExemptNamesAreUniqueEmbeddedMigrations(t *testing.T) {
	t.Parallel()
	shipped, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	known := make(map[string]struct{}, len(shipped))
	for _, m := range shipped {
		known[m.Name] = struct{}{}
	}
	names := heldExemptNames(heldExemptFile)
	if len(names) == 0 {
		t.Fatal("held_exempt.txt holds no migration names")
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, dup := seen[name]; dup {
			t.Errorf("held_exempt.txt names %q more than once", name)
		}
		seen[name] = struct{}{}
		if _, ok := known[name]; !ok {
			t.Errorf("held_exempt.txt names %q, which is not a migration of migrationFiles", name)
		}
	}
}
