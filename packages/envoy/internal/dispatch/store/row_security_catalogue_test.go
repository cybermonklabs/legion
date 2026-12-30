package store

import (
	"testing"
)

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
