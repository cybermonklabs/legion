package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestKeyCatalogReadsEveryPublicRelation(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.key_parent (id text primary key, project_key text);
		create table public.key_child (id text, project_key text,
			constraint key_child_parent foreign key (id) references public.key_parent(id));
		create table public.key_parts (id text, project_key text) partition by list (project_key);
		create table public.key_part partition of public.key_parts default;
		create view public.key_view with (security_invoker = true) as select * from public.key_child;
		alter table public.key_child add constraint key_child_held check (project_key is not null) not valid;
		alter table public.key_child enable row level security;
		create policy key_child_read on public.key_child for select using (project_key = 'visible');
	`); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"key_parent", "key_child", "key_parts", "key_part", "key_view"} {
		if catalog[name] == nil {
			t.Errorf("public relation %s was omitted", name)
		}
	}
	child := catalog["key_child"]
	if !child.rowSecurity || child.columns["project_key"].typeName != "text" {
		t.Fatalf("key column or RLS was not read: %+v", child)
	}
	check := child.constraints["key_child_held"]
	if check.Kind != "c" || check.Validated || !slices.Equal(check.Columns, []string{"project_key"}) {
		t.Fatalf("unvalidated CHECK was not read: %+v", check)
	}
	foreign := child.constraints["key_child_parent"]
	if foreign.Kind != "f" || foreign.Parent != "key_parent" || foreign.ParentSchema != "public" ||
		!slices.Equal(foreign.Columns, []string{"id"}) || !slices.Equal(foreign.ParentColumns, []string{"id"}) {
		t.Fatalf("parent identity was not read: %+v", foreign)
	}
	if catalog["key_part"].partitionOf != "key_parts" || !catalog["key_view"].securityInvoker {
		t.Fatal("partition attachment or invoker view was omitted")
	}
	policy := child.policies["key_child_read"]
	if policy.Command != "r" || !policy.Permissive || !slices.Equal(policy.Roles, []string{"public"}) || policy.Using == "" {
		t.Fatalf("policy was not read: %+v", policy)
	}
}

func TestKeyCatalogExcludesOnlyExtensionMembers(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create extension btree_gin;
		create table public.extension_owned (id text);
		alter extension btree_gin add table public.extension_owned;
		create table public.application_owned (id text);
	`); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if catalog["extension_owned"] != nil || catalog["application_owned"] == nil {
		t.Fatalf("extension membership census = %v", catalog)
	}
	if err := checkKeyCensus(RowSecurityList{"application_owned": {Class: RowSecurityNone}}, catalog); err != nil {
		t.Fatal(err)
	}
}

func TestKeyCatalogCensusRefusesOmissions(t *testing.T) {
	classes := RowSecurityList{"held": {Class: RowSecurityNone}}
	for _, test := range []struct {
		name    string
		classes RowSecurityList
		catalog keyCatalog
	}{
		{"missing relation", classes, keyCatalog{}},
		{"unlisted relation", classes, keyCatalog{"held": {kind: "r"}, "unlisted": {kind: "r"}}},
		{"unknown class", RowSecurityList{"held": {Class: "unknown"}}, keyCatalog{"held": {kind: "r"}}},
		{"unfilled expansion", RowSecurityList{"held": {Class: RowSecurityProject, Unkeyed: true}}, keyCatalog{"held": {kind: "r"}}},
		{"view replaced by table", RowSecurityList{"held": {Class: RowSecurityNone, View: true}}, keyCatalog{"held": {kind: "r"}}},
		{"foreign table", classes, keyCatalog{"held": {kind: "f"}}},
		{"materialized view", classes, keyCatalog{"held": {kind: "m"}}},
		{"empty inventory", RowSecurityList{}, keyCatalog{}},
		{"partition cycle", RowSecurityList{"held": {Class: RowSecurityNone, PartitionOf: "held"}}, keyCatalog{"held": {kind: "p", partitionOf: "held"}}},
		{"partition class mismatch", RowSecurityList{"held": {Class: RowSecurityProject, PartitionOf: "root"}, "root": {Class: RowSecurityNone}}, keyCatalog{"held": {kind: "r", partitionOf: "root"}, "root": {kind: "p"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := checkKeyCensus(test.classes, test.catalog); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("catalog census = %v, want ErrKeysNotHeld", err)
			}
		})
	}
	if err := checkKeyCensus(classes, keyCatalog{"held": {kind: "r"}}); err != nil {
		t.Fatal(err)
	}
}

func TestKeyCatalogReadFailureIsNotReadiness(t *testing.T) {
	database := openEmptyTestStore(t)
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeyCatalog(context.Background(), tx); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("closed transaction catalog = %v, want ErrTxClosed", err)
	}
}

func minimizedCatalogFixture(t *testing.T) (*Store, RowSecurityList, *rowSecurityCatalog) {
	t.Helper()
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.parent (id text primary key, project_key text, guarded boolean);
		create table public.child (parent_id text, copied_parent text, project_key text, guarded boolean,
			constraint original_row_security_fkey foreign key (parent_id) references public.parent(id)
				match full on update cascade on delete restrict deferrable initially deferred,
			constraint copied_parent_fkey foreign key (copied_parent) references public.parent(id));
		insert into public.parent values ('one', 'visible', true);
		insert into public.child values ('one', 'one', 'visible', true);
	`); err != nil {
		t.Fatal(err)
	}
	columns := []RowSecurityColumn{{Name: "project_key", Type: "text"}, {Name: "guarded", Type: "boolean"}}
	classes := RowSecurityList{
		"parent": {Class: RowSecurityProject, CustomKeyColumns: columns},
		"child":  {Class: RowSecurityProject, CustomKeyColumns: columns},
	}
	inputs := map[string]rowSecurityCatalogInput{}
	for _, name := range []string{"parent", "child"} {
		inputs[name] = rowSecurityCatalogInput{
			Metadata: RowSecurityMetadata{Columns: columns, Complete: "project_key is not null and guarded is not null",
				Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true,
					Roles: []string{"public"}, Using: "project_key = 'visible'", WithCheck: "project_key = 'visible'"}}},
			CheckName: name + "_row_security_key_check", CheckSource: "project_key is not null and guarded is not null",
		}
	}
	child := inputs["child"]
	child.ForeignKeys = []RowSecurityForeignKey{
		{Table: "child", Name: "original_row_security_fkey", Parent: "parent", Columns: []string{"parent_id"}, ParentColumns: []string{"id"},
			OnUpdate: "c", OnDelete: "r", Match: "f", Deferrable: true, InitiallyDeferred: true, Validated: true,
			ProtectionColumns: []string{"project_key", "guarded"}, ParentProtectionColumns: []string{"project_key", "guarded"}, Eligible: true},
		{Table: "child", Name: "copied_parent_fkey", Parent: "parent", Columns: []string{"copied_parent"}, ParentColumns: []string{"id"},
			OnUpdate: "a", OnDelete: "a", Match: "s", Validated: true, Eligible: false, Reason: "the row retains copied protection"},
	}
	inputs["child"] = child
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, inputs, "minimized", nil)
	if err != nil {
		t.Fatal(err)
	}
	return database, classes, expected
}

func TestMinimizedKeyContractValidThenBrokenRefuses(t *testing.T) {
	database, classes, expected := minimizedCatalogFixture(t)
	ctx := context.Background()
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("canonical actual catalog: %v", err)
	}
	for _, test := range []struct {
		name string
		sql  string
	}{
		{"missing CHECK", `alter table public.child drop constraint child_row_security_key_check`},
		{"unvalidated CHECK", `alter table public.child drop constraint child_row_security_key_check;
			alter table public.child add constraint child_row_security_key_check check (project_key is not null and guarded is not null) not valid`},
		{"wrong CHECK", `alter table public.child drop constraint child_row_security_key_check;
			alter table public.child add constraint child_row_security_key_check check (true)`},
		{"not enforced CHECK", `alter table public.child drop constraint child_row_security_key_check;
			alter table public.child add constraint child_row_security_key_check check (project_key is not null and guarded is not null) not enforced`},
		{"noninheritable CHECK", `alter table public.child drop constraint child_row_security_key_check;
			alter table public.child add constraint child_row_security_key_check check (project_key is not null and guarded is not null) no inherit`},
		{"wrong policy", `alter policy dispatch_row_security on public.child using (true) with check (true)`},
		{"extra permissive policy", `create policy bypass on public.child using (true)`},
		{"missing policy", `drop policy dispatch_row_security on public.child`},
		{"wrong policy roles", `alter policy dispatch_row_security on public.child to current_user`},
		{"wrong policy command", `drop policy dispatch_row_security on public.child;
			create policy dispatch_row_security on public.child for select using (project_key = 'visible')`},
		{"wrong policy permissiveness", `drop policy dispatch_row_security on public.child;
			create policy dispatch_row_security on public.child as restrictive using (project_key = 'visible') with check (project_key = 'visible')`},
		{"disabled RLS", `alter table public.child disable row level security`},
		{"forced RLS drift", `alter table public.child force row level security`},
		{"dropped original FK", `alter table public.child drop constraint original_row_security_fkey`},
		{"dropped excluded original FK", `alter table public.child drop constraint copied_parent_fkey`},
		{"wrong original FK action", `alter table public.child drop constraint copied_parent_fkey;
			alter table public.child add constraint copied_parent_fkey foreign key (copied_parent) references public.parent(id) on delete cascade`},
		{"missing composite FK", `alter table public.child drop constraint original_row_security_fkey_row_security_fkey`},
		{"unvalidated composite FK", `alter table public.child drop constraint original_row_security_fkey_row_security_fkey;
			alter table public.child add constraint original_row_security_fkey_row_security_fkey
			foreign key (parent_id, project_key, guarded) references public.parent(id, project_key, guarded)
			match simple on update cascade on delete restrict deferrable initially deferred not valid`},
		{"extra unclassified FK", `alter table public.child add constraint unexpected foreign key (parent_id) references public.parent(id)`},
		{"unlisted relation", `create table public.unlisted (id text)`},
		{"missing relation", `drop table public.child`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, test.sql); err != nil {
				t.Fatal(err)
			}
			catalog, err := readKeyCatalog(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("drifted catalog = %v, want ErrKeysNotHeld", err)
			}
		})
	}
}

func TestKeyColumnsCheckSourceAndSpecializedTypes(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table public.source_keys (subject_project text, guarded boolean, parties text[])`); err != nil {
		t.Fatal(err)
	}
	columns := []RowSecurityColumn{{Name: "subject_project", Type: "text"}, {Name: "guarded", Type: "boolean"}, {Name: "parties", Type: "text[]"}}
	classes := RowSecurityList{"source_keys": {Class: RowSecurityServer, Source: true, CustomKeyColumns: columns}}
	inputs := map[string]rowSecurityCatalogInput{"source_keys": {
		Metadata: RowSecurityMetadata{Source: true, Columns: columns, Complete: "subject_project is not null and guarded is not null and parties is not null",
			Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: "false", WithCheck: "false"}}},
		CheckName: "source_keys_row_security_key_check", CheckSource: "subject_project is not null and guarded is not null and parties is not null",
	}}
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, inputs, "specialized", nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"subject_project", "guarded", "parties"} {
		for _, broken := range []string{"absent", "wrong type", "domain"} {
			t.Run(column+"/"+broken, func(t *testing.T) {
				relation := *catalog["source_keys"]
				relation.columns = make(map[string]keyColumn, len(catalog["source_keys"].columns))
				for name, value := range catalog["source_keys"].columns {
					relation.columns[name] = value
				}
				value := relation.columns[column]
				switch broken {
				case "absent":
					delete(relation.columns, column)
				case "wrong type":
					value.typeName = "varchar"
					relation.columns[column] = value
				case "domain":
					value.typeSchema = "public"
					relation.columns[column] = value
				}
				if err := checkKeyColumns(classes, "source_keys", "source_keys", &relation); !errors.Is(err, ErrKeysNotHeld) {
					t.Fatalf("canonical type drift = %v, want ErrKeysNotHeld", err)
				}
			})
		}
	}
	for _, sql := range []string{
		`alter table public.source_keys alter column subject_project type varchar`,
		`alter table public.source_keys drop column guarded cascade`,
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		drifted, err := readKeyCatalog(ctx, tx)
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := checkRowSecurityKeys(classes, drifted, expected); !errors.Is(err, ErrKeysNotHeld) {
			tx.Rollback(ctx)
			t.Fatalf("actual PostgreSQL protection-column drift = %v, want ErrKeysNotHeld", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.source_keys drop constraint source_keys_row_security_key_check`); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("unprotected server Source = %v, want ErrKeysNotHeld", err)
	}
}

func TestKeyCatalogRuntimeNestedPartitionsInheritRootExpectations(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table public.partition_root (id text, project_key text) partition by list(project_key)`); err != nil {
		t.Fatal(err)
	}
	classes := RowSecurityList{"partition_root": {Class: RowSecurityProject}}
	input := rowSecurityCatalogInput{
		Metadata: RowSecurityMetadata{Columns: []RowSecurityColumn{{Name: "project_key", Type: "text"}}, Complete: "project_key is not null",
			Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"public"},
				Using:     "project_key = 'visible' and not exists (select 1 from unnest(array[project_key]) named(value) where value = '')",
				WithCheck: "project_key = 'visible'"}}},
		CheckName: "partition_root_row_security_key_check", CheckSource: "project_key is not null",
	}
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, map[string]rowSecurityCatalogInput{"partition_root": input}, "partitioned", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(expected.Relations["partition_root"].PolicyTemplates) == 0 {
		t.Fatal("the PostgreSQL-derived outer-relation policy binding was omitted")
	}
	if _, err := database.Pool.Exec(ctx, `
		create table public.runtime_branch partition of public.partition_root for values in ('visible') partition by list(id);
		create table public.runtime_leaf partition of public.runtime_branch default;
		create table public."Runtime Leaf" partition of public.runtime_branch for values in ('quoted');
	`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runtime_branch", "runtime_leaf", "Runtime Leaf"} {
		if err := installCatalogPolicies(ctx, database.Pool, name, input.Metadata.Policies); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	_, root, ok := effectiveRowSecurityTable(classes, catalog, "runtime_leaf")
	if !ok || root != "partition_root" {
		t.Fatalf("nested partition root = %q, %v", root, ok)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("runtime partitions with inherited protection: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `alter policy dispatch_row_security on public.runtime_leaf using (true)`); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("runtime leaf policy drift = %v, want ErrKeysNotHeld", err)
	}
}

func TestKeyCatalogManifestRefusesMissingAndStaleInput(t *testing.T) {
	if _, err := decodeRowSecurityCatalog("", "source"); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("missing manifest = %v, want ErrKeysNotHeld", err)
	}
	_, _, expected := minimizedCatalogFixture(t)
	data, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRowSecurityCatalog(string(data), "changed source"); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("stale manifest = %v, want ErrKeysNotHeld", err)
	}
	if _, err := decodeRowSecurityCatalog(string(data), "minimized"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"{", string(data) + "{}"} {
		if _, err := decodeRowSecurityCatalog(invalid, "minimized"); !errors.Is(err, ErrKeysNotHeld) {
			t.Fatalf("malformed manifest = %v, want ErrKeysNotHeld", err)
		}
	}
}

func TestKeyValidationRendererInstallsRealConstraintsOnlyWhenReady(t *testing.T) {
	database, classes, expected := minimizedCatalogFixture(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		alter table public.child drop constraint original_row_security_fkey_row_security_fkey;
		alter table public.child drop constraint child_row_security_key_check;
	`); err != nil {
		t.Fatal(err)
	}
	fk := expected.Relations["child"].ForeignKeys["original_row_security_fkey"]
	if _, err := database.Pool.Exec(ctx, "drop index public."+pgx.Identifier{fk.UniqueIndexName}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := renderKeyValidationSQL(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("missing parent unique index = %v, want ErrKeysNotHeld", err)
	}
	indexes, err := renderParentUniqueIndexSQL(classes, catalog, expected)
	if err != nil || len(indexes) != 1 || !slices.Equal(indexes[0].Columns, []string{"id", "project_key", "guarded"}) {
		t.Fatalf("multi-column parent indexes = %+v, %v", indexes, err)
	}
	if _, err := database.Pool.Exec(ctx, indexes[0].SQL); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := renderKeyValidationSQL(classes, catalog, expected)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ddl, "concurrently") {
		t.Fatal("constraint phases include an index build")
	}
	if _, err := database.Pool.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatal(err)
	}
	actual := catalog["child"].constraints[fk.CompositeName]
	if actual.Match != "s" || actual.OnUpdate != "c" || actual.OnDelete != "r" || !actual.Deferrable || !actual.Deferred {
		t.Fatalf("composite changed original identity or actions: %+v", actual)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.child values (null, 'one', 'visible', true)`); err != nil {
		t.Fatalf("optional original parent became mandatory: %v", err)
	}
	for _, sql := range []string{
		`insert into public.child values ('one', 'one', null, true)`,
		`insert into public.child values ('one', 'one', 'visible', false)`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err == nil {
			t.Fatalf("invalid child row succeeded: %s", sql)
		}
	}
	again, err := renderKeyValidationSQL(classes, catalog, expected)
	if err != nil || again != "" {
		t.Fatalf("already validated catalog = %q, %v", again, err)
	}
}

func TestKeyValidationCommitsAddsBeforeValidation(t *testing.T) {
	database, classes, expected := minimizedCatalogFixture(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		alter table public.child drop constraint original_row_security_fkey_row_security_fkey;
		alter table public.child drop constraint child_row_security_key_check;
		insert into public.child values ('one', 'one', null, true);
	`); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := renderKeyValidationSQL(classes, catalog, expected)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, ddl); err == nil {
		t.Fatal("validation accepted an incomplete existing row")
	}
	if _, err := conn.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"child_row_security_key_check", "original_row_security_fkey_row_security_fkey"} {
		constraint, exists := catalog["child"].constraints[name]
		if !exists || constraint.Validated {
			t.Fatalf("failed validation lost the committed NOT VALID constraint %s: %+v", name, constraint)
		}
	}
}

func TestKeyCatalogRequiresCompletedCanonicalFills(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table public.key_fills (table_name text primary key, done_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	createEmptyOwedTables(t, database)
	for _, sql := range []string{"", `insert into public.key_fills values ('child', null)`} {
		if sql != "" {
			if _, err := database.Pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		if err := checkRequiredKeyFills(ctx, database.Pool, []string{"child"}); !errors.Is(err, ErrKeysNotHeld) {
			t.Fatalf("incomplete fill = %v, want ErrKeysNotHeld", err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update public.key_fills set done_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := checkRequiredKeyFills(ctx, database.Pool, []string{"child"}); err != nil {
		t.Fatal(err)
	}
	owed := RowSecurityOwedTables()
	if len(owed) == 0 {
		t.Fatal("no table of open key marks")
	}
	for _, table := range owed {
		for _, mark := range []struct{ sql, want string }{
			{"insert into public." + table + " select '' from generate_series(1, 2)", "public." + table + ": 2 open marks"},
			{"delete from public." + table, ""},
			{"alter table public." + table + " rename to absent_marks", "read open key marks of public." + table},
			{"alter table public.absent_marks rename to " + table, ""},
		} {
			if _, err := database.Pool.Exec(ctx, mark.sql); err != nil {
				t.Fatal(err)
			}
			err := checkRequiredKeyFills(ctx, database.Pool, []string{"child"})
			if mark.want == "" && err != nil {
				t.Fatalf("after %s the filled keys return %v, want nil", mark.sql, err)
			}
			if mark.want != "" && (!errors.Is(err, ErrKeysNotHeld) || !strings.Contains(err.Error(), mark.want)) {
				t.Fatalf("after %s the filled keys return %v, want ErrKeysNotHeld with %q", mark.sql, err, mark.want)
			}
		}
	}
}

func createEmptyOwedTables(t *testing.T, database *Store) {
	t.Helper()
	for _, table := range RowSecurityOwedTables() {
		if _, err := database.Pool.Exec(t.Context(), "create table public."+table+" (id text)"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKeyCatalogRejectsNonCanonicalSearchPath(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `create schema other_catalog; set local search_path = other_catalog, public`); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeyCatalog(ctx, tx); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("non-canonical search_path = %v, want ErrKeysNotHeld", err)
	}
}

func TestKeyCatalogHandlesApprovedMaskViewAndRejectsMalformedViews(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.items (id text, project_key text);
		create view public.item_view with (security_invoker = true) as select id, project_key from public.items;
		create view public.events_reader with (security_barrier = true, security_invoker = false) as select id from public.items;
	`); err != nil {
		t.Fatal(err)
	}
	classes := RowSecurityList{
		"items":     {Class: RowSecurityProject},
		"item_view": {Class: RowSecurityProject, View: true},
	}
	inputs := map[string]rowSecurityCatalogInput{
		"items": {
			Metadata: RowSecurityMetadata{Columns: []RowSecurityColumn{{Name: "project_key", Type: "text"}}, Complete: "project_key is not null",
				Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: "project_key = 'visible'", WithCheck: "project_key = 'visible'"}}},
			CheckName: "items_row_security_key_check", CheckSource: "project_key is not null",
		},
		"item_view": {},
	}
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, inputs, "views", nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		sql  string
	}{
		{"invoker removed", `alter view public.item_view reset (security_invoker)`},
		{"view definition changed", `create or replace view public.item_view with (security_invoker = true) as select id, project_key from public.items where false`},
		{"mask definition changed", `create or replace view public.events_reader with (security_barrier = true, security_invoker = false) as select project_key as id from public.items`},
		{"mask barrier removed", `alter view public.events_reader reset (security_barrier)`},
		{"mask replaced by table", `drop view public.events_reader; create table public.events_reader (id text)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, test.sql); err != nil {
				t.Fatal(err)
			}
			catalog, err := readKeyCatalog(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("malformed view = %v, want ErrKeysNotHeld", err)
			}
		})
	}
}

func TestKeyCatalogPreservesUnvalidatedExcludedLegacyOriginalFK(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.nodes (id text primary key);
		create table public.followers (node_id text, project_key text);
		alter table public.followers add constraint followers_node
			foreign key (node_id) references public.nodes(id) not valid;
	`); err != nil {
		t.Fatal(err)
	}
	classes := RowSecurityList{
		"nodes":     {Class: RowSecurityNone},
		"followers": {Class: RowSecurityProject},
	}
	inputs := map[string]rowSecurityCatalogInput{
		"nodes": {Metadata: RowSecurityMetadata{Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: "true", WithCheck: "true"}}}},
		"followers": {
			Metadata: RowSecurityMetadata{Columns: []RowSecurityColumn{{Name: "project_key", Type: "text"}}, Complete: "project_key is not null",
				Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: "project_key = 'visible'", WithCheck: "project_key = 'visible'"}}},
			ForeignKeys: []RowSecurityForeignKey{{Table: "followers", Name: "followers_node", Columns: []string{"node_id"}, Parent: "nodes", ParentColumns: []string{"id"}, OnUpdate: "a", OnDelete: "a", Match: "s", Validated: false, Eligible: false, Reason: "legacy unvalidated reference"}},
			CheckName:   "followers_row_security_key_check", CheckSource: "project_key is not null",
		},
	}
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, inputs, "legacy", nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table public.followers drop constraint followers_node`); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("dropped excluded legacy FK = %v, want ErrKeysNotHeld", err)
	}
}

func retirableKeyCatalogFixture(t *testing.T, source bool) (*Store, RowSecurityList, *rowSecurityCatalog) {
	t.Helper()
	database := openEmptyTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table public.text_trees (version integer, project_key text) partition by range (version);
		create table public.text_trees_legacy partition of public.text_trees for values from (minvalue) to (10);
		create table public.text_trees_current partition of public.text_trees for values from (10) to (20);
		insert into public.text_trees values (1, 'visible'), (10, 'visible');
	`); err != nil {
		t.Fatal(err)
	}
	var columns []RowSecurityColumn
	if source {
		columns = []RowSecurityColumn{{Name: "project_key", Type: "text"}}
	}
	classes := RowSecurityList{
		"text_trees":         {Class: RowSecurityServer, Source: source, CustomKeyColumns: columns},
		"text_trees_legacy":  {Class: RowSecurityServer, Source: source, CustomKeyColumns: columns, PartitionOf: "text_trees", Retirable: true},
		"text_trees_current": {Class: RowSecurityServer, Source: source, CustomKeyColumns: columns, PartitionOf: "text_trees"},
	}
	inputs := make(map[string]rowSecurityCatalogInput, len(classes))
	for name := range classes {
		input := rowSecurityCatalogInput{Metadata: RowSecurityMetadata{
			Columns: columns, Source: source,
			Policies: []RowSecurityPolicy{{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true,
				Roles: []string{"public"}, Using: "false", WithCheck: "false"}},
		}}
		if source {
			input.Metadata.Complete = "project_key is not null"
		}
		if source && classes[name].PartitionOf == "" {
			input.CheckName, input.CheckSource = "text_trees_row_security_key_check", input.Metadata.Complete
		}
		inputs[name] = input
	}
	expected, err := generateRowSecurityCatalog(ctx, database.Pool, classes, inputs, "retirable", nil)
	if err != nil {
		t.Fatal(err)
	}
	return database, classes, expected
}

func TestKeyCatalogAllowsNormalRetirementWithoutChangingExpectations(t *testing.T) {
	database, classes, expected := retirableKeyCatalogFixture(t, true)
	ctx := context.Background()
	before, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("fresh complete catalog: %v", err)
	}
	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, database.Pool, 10)
	if err != nil || len(skipped) != 0 || !slices.Equal(dropped, []string{"text_trees_legacy"}) {
		t.Fatalf("normal retention dropped=%v skipped=%v error=%v", dropped, skipped, err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if catalog["text_trees_legacy"] != nil || catalog["text_trees"] == nil || catalog["text_trees_current"] == nil {
		t.Fatal("retention did not remove only the retirable partition")
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("catalog after normal retention: %v", err)
	}
	if _, exists := expected.Relations["text_trees_legacy"]; !exists {
		t.Fatal("retention removed the legacy partition's generated expectation")
	}
	if err := checkKeyGenerationCensus(classes, catalog); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("fresh-catalog generation accepted a missing static partition: %v", err)
	}
	if indexes, err := renderParentUniqueIndexSQL(classes, catalog, expected); err != nil || len(indexes) != 0 {
		t.Fatalf("parent index plan after retention = %v, %v", indexes, err)
	}
	if ddl, err := renderKeyValidationSQL(classes, catalog, expected); err != nil || ddl != "" {
		t.Fatalf("validation plan after retention = %q, %v", ddl, err)
	}
	after, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("runtime retention changed generated catalog expectations")
	}
	if _, err := database.Pool.Exec(ctx, `drop table public.text_trees_current;
		drop table public.text_trees`); err != nil {
		t.Fatal(err)
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("missing required parent after retention = %v, want ErrKeysNotHeld", err)
	}
}

func TestKeyCatalogRetirablePartitionStillChecksPresentRelations(t *testing.T) {
	database, classes, expected := retirableKeyCatalogFixture(t, true)
	ctx := context.Background()
	for _, test := range []struct {
		name string
		sql  string
	}{
		{"nonretirable missing", `drop table public.text_trees_current`},
		{"parent missing", `alter table public.text_trees detach partition public.text_trees_legacy;
			drop table public.text_trees_current; drop table public.text_trees`},
		{"parent no longer partitioned", `alter table public.text_trees detach partition public.text_trees_legacy;
			drop table public.text_trees_current; drop table public.text_trees;
			create table public.text_trees (version integer, project_key text)`},
		{"attached RLS disabled", `alter table public.text_trees_legacy disable row level security`},
		{"attached policy weakened", `alter policy dispatch_row_security on public.text_trees_legacy using (true)`},
		{"attached CHECK removed", `alter table public.text_trees drop constraint text_trees_row_security_key_check`},
		{"detached RLS disabled", `alter table public.text_trees detach partition public.text_trees_legacy;
			alter table public.text_trees_legacy disable row level security`},
		{"detached policy weakened", `alter table public.text_trees detach partition public.text_trees_legacy;
			alter policy dispatch_row_security on public.text_trees_legacy using (true)`},
		{"detached key column removed", `alter table public.text_trees detach partition public.text_trees_legacy;
			alter table public.text_trees_legacy drop column project_key cascade`},
		{"detached key type changed", `alter table public.text_trees detach partition public.text_trees_legacy;
			alter table public.text_trees_legacy alter column project_key type varchar`},
		{"wrong relation kind", `drop table public.text_trees_legacy;
			create view public.text_trees_legacy as select 1 as version, 'visible'::text as project_key`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, test.sql); err != nil {
				t.Fatal(err)
			}
			catalog, err := readKeyCatalog(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("present or required catalog drift = %v, want ErrKeysNotHeld", err)
			}
		})
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `alter table public.text_trees detach partition public.text_trees_legacy`); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	table, classKey, ok := effectiveRowSecurityTable(classes, catalog, "text_trees_legacy")
	if !ok || table.Class != RowSecurityServer || classKey != "text_trees_legacy" {
		t.Fatalf("detached legacy lost its Server class: %+v, %q, %v", table, classKey, ok)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("protected detached retention remnant: %v", err)
	}
	if err := checkKeyGenerationCensus(classes, catalog); !errors.Is(err, ErrKeysNotHeld) {
		t.Fatalf("fresh-catalog generation accepted a detached static partition: %v", err)
	}
}

func TestKeyCatalogRetirementRequiresACompleteCanonicalParentChain(t *testing.T) {
	classes := RowSecurityList{
		"root":     {Class: RowSecurityServer},
		"branch":   {Class: RowSecurityServer, PartitionOf: "root"},
		"retiring": {Class: RowSecurityServer, PartitionOf: "branch", Retirable: true},
	}
	catalog := keyCatalog{"root": {kind: "p"}, "branch": {kind: "p", partitionOf: "root"}}
	if err := checkKeyCensus(classes, catalog); err != nil {
		t.Fatalf("retirable partition under required nested parents: %v", err)
	}
	for _, test := range []struct {
		name   string
		change func(RowSecurityList, keyCatalog)
	}{
		{"missing immediate parent", func(_ RowSecurityList, c keyCatalog) { delete(c, "branch") }},
		{"missing required root", func(_ RowSecurityList, c keyCatalog) { delete(c, "root") }},
		{"nonpartitioned root", func(_ RowSecurityList, c keyCatalog) { c["root"] = &keyRelation{kind: "r"} }},
		{"detached parent", func(_ RowSecurityList, c keyCatalog) { c["branch"] = &keyRelation{kind: "p"} }},
		{"retirable root", func(l RowSecurityList, _ keyCatalog) {
			root := l["root"]
			root.Retirable = true
			l["root"] = root
		}},
		{"no canonical parent", func(l RowSecurityList, _ keyCatalog) {
			retiring := l["retiring"]
			retiring.PartitionOf = "unlisted"
			l["retiring"] = retiring
		}},
		{"no PartitionOf", func(l RowSecurityList, _ keyCatalog) {
			retiring := l["retiring"]
			retiring.PartitionOf = ""
			l["retiring"] = retiring
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			changedClasses := make(RowSecurityList, len(classes))
			for name, table := range classes {
				changedClasses[name] = table
			}
			changedCatalog := make(keyCatalog, len(catalog))
			for name, relation := range catalog {
				changedCatalog[name] = relation
			}
			test.change(changedClasses, changedCatalog)
			if err := checkKeyCensus(changedClasses, changedCatalog); !errors.Is(err, ErrKeysNotHeld) {
				t.Fatalf("invalid retirement parent chain = %v, want ErrKeysNotHeld", err)
			}
		})
	}
}

func TestKeyCatalogRetiresPlainServerPartitionWithoutSkippingPresentPolicy(t *testing.T) {
	database, classes, expected := retirableKeyCatalogFixture(t, false)
	ctx := context.Background()
	if classes["text_trees_legacy"].Keyed() {
		t.Fatal("fixture does not exercise the plain Server class")
	}
	for _, sql := range []string{
		`alter table public.text_trees_legacy disable row level security`,
		`alter table public.text_trees detach partition public.text_trees_legacy;
			alter policy dispatch_row_security on public.text_trees_legacy using (true)`,
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		catalog, err := readKeyCatalog(ctx, tx)
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := checkRowSecurityKeys(classes, catalog, expected); !errors.Is(err, ErrKeysNotHeld) {
			tx.Rollback(ctx)
			t.Fatalf("present plain Server policy drift = %v, want ErrKeysNotHeld", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, database.Pool, 10)
	if err != nil || len(skipped) != 0 || !slices.Equal(dropped, []string{"text_trees_legacy"}) {
		t.Fatalf("plain Server retention dropped=%v skipped=%v error=%v", dropped, skipped, err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRowSecurityKeys(classes, catalog, expected); err != nil {
		t.Fatalf("plain Server catalog after normal retention: %v", err)
	}
}
