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

func requireInstalledRowSecurity(t *testing.T, database *Store) {
	t.Helper()
	catalog := readCatalogRelations(t, database)
	rows, err := database.Pool.Query(t.Context(), `select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relrowsecurity
			and exists (select from pg_policy p where p.polrelid = c.oid
				and (select oid from pg_roles where rolname = 'dispatch_app') = any(p.polroles))`)
	if err != nil {
		t.Fatal(err)
	}
	installed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range installed {
		entry, found := RowSecurityClasses[name]
		if !found || entry.Keyed() && !entry.Activated {
			t.Errorf("installed row-security relation %s has no activated canonical class", name)
		}
	}
	for name, entry := range RowSecurityClasses {
		if entry.View || !entry.Keyed() && entry.Class != RowSecurityBeside || entry.Surface != "" && !entry.Activated {
			continue
		}
		if entry.Unkeyed && !entry.TargetOnly {
			t.Errorf("installed row-security relation %s remains Unkeyed", name)
		}
		relation, found := catalog[name]
		if !found {
			if entry.Retirable && entry.PartitionOf != "" {
				if _, parentPresent := catalog[entry.PartitionOf]; parentPresent {
					continue
				}
			}
			t.Errorf("installed row-security relation %s is absent from the migrated catalog", name)
			continue
		}
		if entry.TargetOnly {
			for _, column := range RowSecurityClasses.KeyColumns(name) {
				if !slices.Contains(relation.Columns, column) {
					t.Errorf("target-only relation %s lacks target column %s", name, column)
				}
			}
			for _, column := range []string{entry.KeyColumn(), "owner", entry.PartiesColumn()} {
				if slices.Contains(relation.Columns, column) {
					t.Errorf("target-only relation %s holds home column %s", name, column)
				}
			}
			if entry.Class == RowSecurityServer {
				requireTargetOnlyServerPolicies(t, database, name)
				continue
			}
			if !entry.sourceRuled() {
				if slices.Contains(installed, name) {
					t.Errorf("target-only relation %s has an installed request policy", name)
				}
				continue
			}
		}
		if !slices.Contains(installed, name) {
			t.Errorf("installed row-security relation %s has no enabled request policy", name)
		}
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
		if err != nil {
			t.Errorf("installed row-security metadata for %s: %v", name, err)
			continue
		}
		for _, column := range metadata.Columns {
			if !slices.Contains(relation.Columns, column.Name) {
				t.Errorf("installed row-security relation %s lacks key column %s", name, column.Name)
			}
		}
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			differences, err := contentPolicyDifferences(t.Context(), tx, name, metadata.Policies)
			for _, difference := range differences {
				t.Error(difference)
			}
			return err
		}); err != nil {
			t.Errorf("installed row-security policies for %s: %v", name, err)
		}
	}
}

func requireTargetOnlyServerPolicies(t *testing.T, database *Store, name string) {
	t.Helper()
	var enabled bool
	if err := database.Pool.QueryRow(t.Context(), `select relrowsecurity from pg_class
		where oid = ('public.' || $1)::regclass`, name).Scan(&enabled); err != nil {
		t.Fatalf("read server target-only %s row security: %v", name, err)
	}
	if !enabled {
		t.Errorf("server target-only %s has no enabled row security", name)
	}
	policies := []RowSecurityPolicy{
		{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"dispatch_app"}, Using: "false", WithCheck: "false"},
		{Name: "dispatch_other_roles", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: neitherRequestRole},
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		differences, err := contentPolicyDifferences(t.Context(), tx, name, policies)
		for _, difference := range differences {
			t.Error(difference)
		}
		return err
	}); err != nil {
		t.Errorf("server target-only %s policies: %v", name, err)
	}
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
	requireInstalledRowSecurity(t, database)

	for _, name := range slices.Sorted(maps.Keys(catalog)) {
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
		if table.Class == RowSecurityBeside {
			if table.KeylessReason == "" {
				t.Errorf("%s stores no keys and does not say why in KeylessReason", name)
			}
			for _, column := range []string{"project_key", "target_project_key", "target_project_keys"} {
				if slices.Contains(relation.Columns, column) {
					t.Errorf("%s stores no keys, and the table holds %s", name, column)
				}
			}
			if !RowSecurityClasses[table.Beside.Table].Keyed() {
				t.Errorf("%s is about a row of %s, which holds no keys either", name, table.Beside.Table)
			}
		}
		if table.View || !table.Keyed() {
			continue
		}
		missing := slices.DeleteFunc(RowSecurityClasses.KeyColumns(name), func(column string) bool { return slices.Contains(relation.Columns, column) })
		if table.TargetOnly {
			if !table.Unkeyed {
				t.Errorf("%s: TargetOnly requires Unkeyed=true", name)
			}
			if len(missing) != 0 {
				t.Errorf("%s: RowSecurityClasses says TargetOnly=true, and the table lacks target columns %v", name, missing)
			}
			for _, column := range []string{table.KeyColumn(), "owner", table.PartiesColumn()} {
				if slices.Contains(relation.Columns, column) {
					t.Errorf("%s: RowSecurityClasses says TargetOnly=true, and the table already holds source column %s", name, column)
				}
			}
		} else if table.Unkeyed != (len(missing) > 0) {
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
