package store

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateSharedCatalogue = flag.String("update-shared-catalogue", "", "Write the shared catalogue migrations to this directory")

func TestSharedCatalogueMigrationsMatchCanonicalPolicies(t *testing.T) {
	migrations, err := SharedCatalogueMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		for _, part := range []struct{ suffix, sql string }{{".up.sql", migration.Up}, {".down.sql", migration.Down}} {
			name := migration.Name + part.suffix
			if *updateSharedCatalogue != "" {
				if err := os.WriteFile(filepath.Join(*updateSharedCatalogue, name), []byte(part.sql), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			held, err := migrationFiles.ReadFile("migrations/" + name)
			if err != nil || string(held) != part.sql {
				t.Fatalf("%s differs from SharedCatalogueMigrations: %v", name, err)
			}
		}
	}
}

func TestSharedCataloguePoliciesAreCanonicalAndReadOnlyForOwnedRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range append([]string{"graph_nodes"}, sharedCatalogueRelations...) {
		t.Run(name, func(t *testing.T) {
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
			if err != nil {
				t.Fatal(err)
			}
			tx := relationshipProbeTransaction(t, database)
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			if err != nil || len(differences) != 0 {
				t.Fatalf("canonical installed %s policies: %v %v", name, differences, err)
			}
		})
	}
	for _, signature := range []string{"public.dispatch_shared_catalogue()", "public.dispatch_shared_catalogue_tuples()"} {
		var definer, pinned, request, reader, public bool
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef,
			p.proconfig @> array['search_path=pg_catalog, public, pg_temp'],
			has_function_privilege('dispatch_app', p.oid, 'EXECUTE'),
			has_function_privilege('dispatch_row_limited', p.oid, 'EXECUTE'),
			exists (select from aclexplode(p.proacl) a where a.grantee = 0)
			from pg_proc p where p.oid = $1::regprocedure`, signature).Scan(&definer, &pinned, &request, &reader, &public); err != nil || !definer || !pinned || !request || reader || public {
			t.Fatalf("%s definer=%t pinned=%t request=%t reader=%t public=%t: %v", signature, definer, pinned, request, reader, public, err)
		}
	}
}
