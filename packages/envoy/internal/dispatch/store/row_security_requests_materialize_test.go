package store

import (
	"flag"
	"io/fs"
	"os"
	"slices"
	"testing"
)

var updateRequestRowSecurity = flag.Bool("update-request-row-security", false, "Write the policies of references and deliveries, the shared catalogue, and what replaces a content stage's policy")

// TestRequestRowSecurityMigrationsMatchTheRegistry compares each generated migration that a request meets with what the
// registry renders.
func TestRequestRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	policies, err := RowSecurityRelationshipPolicyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err := SharedCatalogueMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var held fs.FS = migrationFiles
	if *updateRequestRowSecurity {
		held = os.DirFS(".")
	}
	requests, err := rowSecurityRequestMigrations(held)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range slices.Concat(policies, catalogue, requests) {
		for suffix, rendered := range map[string]string{".up.sql": migration.Up, ".down.sql": migration.Down} {
			if rendered == "" {
				continue
			}
			path := "migrations/" + migration.Name + suffix
			if *updateRequestRowSecurity {
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			file, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(file) != rendered {
				t.Errorf("%s differs from its renderer: run this test with -update-request-row-security while no release has the file", path)
			}
		}
	}
}
