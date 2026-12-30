//go:build testhooks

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
// it, as none does where store.WithoutOwableIndexesEnv dropped them from Open's template, is built first
// by its migration's own statement. After the call the catalog lists none of them,
// graph_tuples_current_in among them, and every other index it listed before, graph_tuples' primary
// key among them. The two retired repeat keys of graph_tuples, whose replacement is owable, stand
// again too, so that graph_tuples still refuses a repeated claim, as a deployment's does.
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
	for _, name := range []string{"public.graph_tuples_once", "public.graph_tuples_value_once"} {
		if !slices.Contains(after, name) {
			t.Errorf("the retired index %s is absent after the call, which dropped its replacement; want it standing", name)
		}
	}
	if slices.Contains(after, "public.graph_tuples_current_in") || !slices.Contains(after, "public.graph_tuples_pkey") {
		t.Errorf("after the call the clone lists graph_tuples_current_in: %t and graph_tuples_pkey: %t; want only the primary key",
			slices.Contains(after, "public.graph_tuples_current_in"), slices.Contains(after, "public.graph_tuples_pkey"))
	}
}

// An owable index that stands on what Open clones fails the Open under store.WithoutOwableIndexesEnv: a
// clone of Open's template whose owable indexes are dropped and graph_tuples_current_in built
// again by hand is the template of Open's own clone (clone), which fails its test naming
// public.graph_tuples_current_in; without the variable the same clone opens. DropOwableIndexes,
// given a clone with the index built so, drops it under the variable alone and leaves
// graph_tuples' primary key. The control is an Open that does not check its clone, which opens it
// under the variable too.
func TestAnOwableIndexThatStandsFailsTheOpenUnderTheVariable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	withTheIndex := func() *store.Store {
		t.Helper()
		database := Open(t)
		if err := dropOwableIndexes(ctx, database); err != nil {
			t.Fatalf("drop the owable indexes: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `create index graph_tuples_current_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)`); err != nil {
			t.Fatalf("build graph_tuples_current_in by hand: %v", err)
		}
		return database
	}
	template := withTheIndex()
	name := template.Pool.Config().ConnConfig.Database
	template.Pool.Close()

	failure := fatalOf(t, func(t testing.TB) { clone(t, name, nil) })

	switch {
	case WithoutOwableIndexes() && !strings.Contains(failure, "public.graph_tuples_current_in"):
		t.Fatalf("Open's clone of a database that holds graph_tuples_current_in failed with %q under %s=1; want a failure naming public.graph_tuples_current_in", failure, store.WithoutOwableIndexesEnv)
	case !WithoutOwableIndexes() && failure != "":
		t.Fatalf("Open's clone of a database that holds graph_tuples_current_in failed with %q without %s; want it opened", failure, store.WithoutOwableIndexesEnv)
	}
	t.Logf("Open's clone answered %q", failure)
	restored := withTheIndex()
	DropOwableIndexes(t, restored)
	after := indexNames(t, restored)
	if stands := slices.Contains(after, "public.graph_tuples_current_in"); stands == WithoutOwableIndexes() {
		t.Errorf("after restoring the fixture graph_tuples_current_in stands=%t with index-free mode=%t", stands, WithoutOwableIndexes())
	}
	if !slices.Contains(after, "public.graph_tuples_pkey") {
		t.Error("restoring the fixture dropped graph_tuples' primary key")
	}
}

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
