//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheRetiredGraphsDefinitionIsTheOneMigration0072Builds(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ctx := context.Background()
	requireRetiredGraphStands(t, store, "on the head template")
	checkDefinition := func(index retiredIndex, name, definition string) {
		t.Helper()
		qualified := index.qualified(name)
		var built, want string
		if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1)), format($2, $3::text)`,
			qualified, definition, name).Scan(&built, &want); err != nil {
			t.Fatalf("read the definition of %s: %v", qualified, err)
		}
		if built != want {
			t.Fatalf("pg_get_indexdef reads %s as %q; want %q", qualified, built, want)
		}
	}
	standing := slices.DeleteFunc(slices.Clone(retiredIndexes), func(index retiredIndex) bool { return index.droppedBy != "" })
	for _, index := range standing {
		checkDefinition(index, index.name, index.definition)
		if index.replacement != "" {
			checkDefinition(index, index.replacement, index.replacementDefinition)
		}
		if index.unique() && !strings.HasPrefix(index.replacementDefinition, "CREATE UNIQUE ") {
			t.Errorf("%s is unique and names no unique replacement, so its retirement ends its rule", index.name)
		}
	}
	for _, index := range standing {
		if _, err := store.Pool.Exec(ctx, "drop index "+pgx.Identifier{index.schema, index.name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range RetiredIndexRebuildsForTest() {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	for _, index := range retiredIndexes {
		checkDefinition(index, index.name, index.definition)
	}
}

// Each index a landed migration drops is retired with that migration as its reason, and its
// definition is the one its marked build gives it: for each entry of retiredIndexes with a
// droppedBy, the embedded set holds that migration and the marked build of the index before it, and
// on a migrated database, where the index is gone, the marked build's own statement makes an index
// whose pg_get_indexdef is the entry's definition, as does the entry's rebuild
// (RetiredIndexRebuildsForTest). The control is an entry whose definition differs from its build's.
func TestEachIndexALandedMigrationDropsIsRetiredWithItsDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	rebuilds := RetiredIndexRebuildsForTest()
	dropped := 0
	for i, index := range retiredIndexes {
		if index.droppedBy == "" {
			continue
		}
		dropped++
		at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == index.droppedBy+".up.sql" })
		if at < 0 {
			t.Errorf("%s is retired as dropped by %s, which the embedded set does not hold", index.name, index.droppedBy)
			continue
		}
		built := slices.IndexFunc(set[:at], func(m pgmigrate.Migration) bool {
			build, ok := indexBuildOf(m)
			return ok && build.Index == index.name && build.Table == index.table
		})
		if built < 0 {
			t.Errorf("%s is retired as dropped by %s, and no marked build of it on %s comes before that migration", index.name, index.droppedBy, index.table)
			continue
		}
		for _, statement := range []string{set[built].SQL, rebuilds[i]} {
			if _, err := store.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("build %s by %q: %v", index.name, statement, err)
			}
			var got, want string
			if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef(to_regclass($1)), format($2, $3::text)`,
				index.qualified(index.name), index.definition, index.name).Scan(&got, &want); err != nil {
				t.Fatalf("read the definition of %s: %v", index.name, err)
			}
			if got != want {
				t.Errorf("%q builds %s as %q; want the retired definition %q", statement, index.name, got, want)
			}
			if _, err := store.Pool.Exec(ctx, "drop index "+pgx.Identifier{index.schema, index.name}.Sanitize()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if dropped != 4 {
		t.Errorf("retiredIndexes holds %d indexes a landed migration drops, want 4", dropped)
	}
}
