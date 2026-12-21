package storetest

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// dropOwableIndexes drops each index of the store's owable set (store.Store.OwableIndexes) and no
// other. Open's clone holds the whole set before the call: each owable index that does not stand on
// it, as none does where WithoutOwableIndexesEnv dropped them from Open's template, is built first
// by its migration's own statement. After the call the catalog lists none of them,
// graph_tuples_current_in among them, and every other index it listed before, graph_tuples' primary
// key among them.
func TestDropOwableIndexesDropsEachOwableIndex(t *testing.T) {
	t.Parallel()
	database := Open(t)
	owable, err := database.OwableIndexes()
	if err != nil {
		t.Fatalf("read the owable indexes: %v", err)
	}
	listed := indexNames(t, database)
	var names []string
	for _, index := range owable {
		name := index.Schema + "." + index.Index
		names = append(names, name)
		if !slices.Contains(listed, name) {
			buildByItsMigration(t, database, index)
		}
	}
	before := indexNames(t, database)
	for _, name := range append(names, "public.graph_tuples_current_in", "public.graph_tuples_pkey") {
		if !slices.Contains(before, name) {
			t.Fatalf("the clone lists no index %s before the call; want every owable index and graph_tuples' primary key", name)
		}
	}

	if err := dropOwableIndexes(t.Context(), database); err != nil {
		t.Fatalf("drop the owable indexes: %v", err)
	}

	after := indexNames(t, database)
	for _, name := range names {
		if slices.Contains(after, name) {
			t.Errorf("the owable index %s stands after the call; want it dropped", name)
		}
	}
	for _, name := range before {
		if !slices.Contains(names, name) && !slices.Contains(after, name) {
			t.Errorf("the index %s, which is not owable, is gone after the call; want it standing", name)
		}
	}
	if slices.Contains(after, "public.graph_tuples_current_in") || !slices.Contains(after, "public.graph_tuples_pkey") {
		t.Errorf("after the call the clone lists graph_tuples_current_in: %t and graph_tuples_pkey: %t; want only the primary key",
			slices.Contains(after, "public.graph_tuples_current_in"), slices.Contains(after, "public.graph_tuples_pkey"))
	}
}

// The check that each database Open, OpenFrom, OpenFilled and OpenBuilt hand out must pass where
// WithoutOwableIndexesEnv is 1 (checkNoOwableIndexStands) answers no error on Open's clone once its
// owable indexes are dropped, and names graph_tuples_current_in once that index is built again by
// hand, as an operator could build it before a release owes it.
func TestAnOwableIndexThatStandsFailsTheOpenUnderTheVariable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := Open(t)
	if err := dropOwableIndexes(ctx, database); err != nil {
		t.Fatalf("drop the owable indexes: %v", err)
	}
	if err := checkNoOwableIndexStands(ctx, database); err != nil {
		t.Fatalf("the check of a clone without its owable indexes answers %v; want no error", err)
	}
	if _, err := database.Pool.Exec(ctx, `create index graph_tuples_current_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)`); err != nil {
		t.Fatalf("build graph_tuples_current_in by hand: %v", err)
	}

	err := checkNoOwableIndexStands(ctx, database)

	if err == nil || !strings.Contains(err.Error(), "public.graph_tuples_current_in") {
		t.Fatalf("the check of a clone that holds graph_tuples_current_in answers %v; want an error that names public.graph_tuples_current_in", err)
	}
}

// indexNames is the schema and name of each index of database outside the system's schemas, in
// order.
func indexNames(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(n.nspname || '.' || c.relname order by n.nspname, c.relname), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('i', 'I') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'`).Scan(&names); err != nil {
		t.Fatalf("list the indexes: %v", err)
	}
	return names
}

// buildByItsMigration runs index's migration, the one statement of a marked build, on database.
func buildByItsMigration(t *testing.T, database *store.Store, index store.OwableIndex) {
	t.Helper()
	statement, err := fs.ReadFile(store.Migrations(), "migrations/"+index.Migration)
	if err != nil {
		t.Fatalf("read the migration of %s.%s: %v", index.Schema, index.Index, err)
	}
	if _, err := database.Pool.Exec(t.Context(), string(statement)); err != nil {
		t.Fatalf("run %s: %v", index.Migration, err)
	}
}
