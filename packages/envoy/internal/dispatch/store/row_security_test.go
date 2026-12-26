package store

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

type catalogRelation struct {
	Name        string
	View        bool
	PartitionOf string
	Columns     []string
}

func readCatalogRelations(t *testing.T, database *Store) map[string]catalogRelation {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.relname, c.relkind in ('v', 'm'), coalesce(parent.relname, ''),
			array(select a.attname::text from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped)
		from pg_class c
		left join pg_inherits i on i.inhrelid = c.oid
		left join pg_class parent on parent.oid = i.inhparent
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f')
			and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogRelation])
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	catalog := make(map[string]catalogRelation, len(relations))
	for _, relation := range relations {
		catalog[relation.Name] = relation
	}
	return catalog
}

func TestEveryTableIsClassedForRowSecurity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	catalog := readCatalogRelations(t, database)

	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if name == "events_reader" {
			expected, err := expectedRowSecurityRelation(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkReaderMask(t.Context(), database.Pool, expected); err != nil {
				t.Error(err)
			}
			continue
		}
		if _, classed := RowSecurityClasses[name]; !classed {
			t.Errorf("%s has no entry in RowSecurityClasses: add its class, and where its rows take their project from", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		table := RowSecurityClasses[name]
		relation, held := catalog[name]
		if !held {
			t.Errorf("RowSecurityClasses names %s, which no migration makes", name)
			continue
		}
		if table.View != relation.View {
			t.Errorf("%s: RowSecurityClasses says view=%t, the catalog %t", name, table.View, relation.View)
		}
		if table.PartitionOf != relation.PartitionOf {
			t.Errorf("%s: RowSecurityClasses says it is a partition of %q, the catalog of %q", name, table.PartitionOf, relation.PartitionOf)
		}
		if parent := table.PartitionOf; parent != "" && RowSecurityClasses[parent].Class != table.Class {
			t.Errorf("%s has the class %s, and its partitioned table %s has %s", name, table.Class, parent, RowSecurityClasses[parent].Class)
		}
		if table.View || !table.Keyed() {
			continue
		}
		missing := slices.DeleteFunc(RowSecurityClasses.KeyColumns(name), func(column string) bool { return slices.Contains(relation.Columns, column) })
		if table.Unkeyed != (len(missing) > 0) {
			t.Errorf("%s: RowSecurityClasses says unkeyed=%t, and the table lacks the columns %v", name, table.Unkeyed, missing)
		}
		for _, parent := range slices.Concat(table.Parents, table.Targets) {
			if !RowSecurityClasses[parent.Table].Keyed() {
				t.Errorf("%s takes its project from %s, whose rows hold none", name, parent.Table)
			}
			if _, err := database.Pool.Exec(context.Background(), `explain select from public.`+name+` t join public.`+parent.Table+` p on `+parent.On); err != nil {
				t.Errorf("%s cannot be joined to its parent %s: %v", name, parent.Table, err)
			}
		}
		if table.Owner != "" {
			if _, err := database.Pool.Exec(context.Background(), `explain select (`+table.Owner+`)::text from public.`+name+` t`); err != nil {
				t.Errorf("the owner of a row of %s cannot be read: %v", name, err)
			}
		}
	}
}
