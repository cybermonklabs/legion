package store

import (
	"fmt"
	"strings"
	"testing"
)

func TestGuardCaseDefaultInlineKeysRefuseBeforeAnyApplies(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, expression, key, later string
	}{
		{"qualified_case_unique_with_later", "case when true then null::public.case end", "unique", ", add column after_scope integer"},
		{"qualified_case_unique_last", "case when true then null::public.case end", "unique", ""},
		{"qualified_end_primary_with_later", "case when true then null::public.end else 1 end", "primary key", ", add column after_scope integer"},
		{"nested_case_primary_last", "case when true then case when false then null::public.end else 1 end else null::public.case end", "primary key", ""},
		{"quoted_case_unique_last", `case when true then null::public."case" end`, "unique", ""},
		{"parenthesized_case_unique_last", "((case when true then null::public.case end))", "unique", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{`create domain public."case" as integer; create domain public."end" as integer`},
				pending: []string{"create table marker_case_scope (v integer)",
					"alter table public.things add column scope_key integer default " + row.expression + " " + row.key + row.later},
				bound: guardBelowThings, refused: []string{"things", "scope_key"}}
			defer func() {
				if value := recover(); value != nil {
					t.Fatalf("guard panicked instead of refusing the inline %s before application: %v", row.key, value)
				}
			}()
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var columns, versions, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_attribute where attrelid = 'public.things'::regclass and attname in ('scope_key', 'after_scope') and not attisdropped),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_case_scope')`).Scan(
				&columns, &versions, &markers); err != nil {
				t.Fatal(err)
			}
			if columns != 0 || versions != 0 || markers != 0 {
				t.Errorf("inline-key refusal left columns=%d versions=%d markers=%d, want all zero", columns, versions, markers)
			}
		})
	}
}

func TestGuardCaseDefaultWithoutAKeyKeepsTheLargeTableFiles(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, expression := range []string{
		"case when true then null::public.case end",
		"case when true then null::public.end end",
		"case when true then case when false then null::public.end else null::public.case end end",
		`case when true then null::public."case" else null::public."end" end`,
		"((case when true then ((null::public.case)) end))",
		"case when true then 1 else 2 end",
	} {
		t.Run(expression, func(t *testing.T) {
			input := guardRow{direct: []string{`create domain public."case" as integer; create domain public."end" as integer`},
				pending: []string{"create table marker_case_safe (v integer)",
					"alter table public.things add column scope_value integer default " + expression + ", add column after_scope integer"},
				bound: guardBelowThings}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			outcome.requireFilesKept(t)
			var rows, columns, keys int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.things),
				(select count(*) from pg_attribute where attrelid = 'public.things'::regclass and attname in ('scope_value', 'after_scope') and not attisdropped),
				(select count(*) from pg_constraint where conrelid = 'public.things'::regclass and contype in ('p', 'u'))`).Scan(&rows, &columns, &keys); err != nil {
				t.Fatal(err)
			}
			if rows != 100 || columns != 2 || keys != 0 {
				t.Errorf("safe default left rows=%d columns=%d keys=%d, want 100, 2, 0", rows, columns, keys)
			}
		})
	}
}

func TestGuardCaseDefaultReferencesKeepSmallTableConfinement(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create domain public."case" as date;
		create domain public."end" as date;
		create schema ib_other;
		create table public.ib_parent (v date primary key);
		create table ib_other.ib_parent (v date primary key);
		create table public.ib_child (id integer);
		insert into public.ib_child values (7)`
	for _, expression := range []struct {
		name, sql string
	}{
		{"qualified_case", "case when true then null::public.case end"},
		{"nested_case", "case when true then case when false then null::public.end else null::public.case end end"},
		{"partial_literal", "date $$2026-01-01$$"},
	} {
		for _, schema := range []string{"ib_other", "public"} {
			t.Run(expression.name+"/"+schema, func(t *testing.T) {
				input := guardRow{direct: []string{setup}, pending: []string{"create table marker_case_reference (v integer)",
					"alter table public.ib_child add column v date default " + expression.sql + " references " + schema + ".ib_parent (v), add column after_scope integer"}}
				if expression.name == "partial_literal" {
					input.direct = append(input.direct, "insert into public.ib_parent values (date '2026-01-01'); insert into ib_other.ib_parent values (date '2026-01-01')")
				}
				if schema == "ib_other" {
					input.refused = []string{"ib_other.ib_parent", "outside public"}
				}
				outcome := rig.run(t, input)
				outcome.check(t, input)
				var bytes int64
				var rows, columns, keys int
				if err := outcome.store.Pool.QueryRow(t.Context(), `select pg_total_relation_size('public.ib_child'),
					(select count(*) from public.ib_child where id = 7),
					(select count(*) from pg_attribute where attrelid = 'public.ib_child'::regclass and attname in ('v', 'after_scope') and not attisdropped),
					(select count(*) from pg_constraint where conrelid = 'public.ib_child'::regclass and contype = 'f' and confrelid = 'public.ib_parent'::regclass)`).Scan(
					&bytes, &rows, &columns, &keys); err != nil {
					t.Fatal(err)
				}
				if bytes > LargeTableBytes {
					t.Fatalf("reference witness occupies %d bytes, want at most %d", bytes, LargeTableBytes)
				}
				wantColumns, wantKeys := 2, 1
				if schema == "ib_other" {
					wantColumns, wantKeys = 0, 0
				}
				if rows != 1 || columns != wantColumns || keys != wantKeys {
					t.Errorf("reference run left rows=%d columns=%d public keys=%d, want 1, %d, %d", rows, columns, keys, wantColumns, wantKeys)
				}
			})
		}
	}
}

func TestGuardNamedDoubleTypesKeepPostgreSQLCatalogIdentity(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, typ := range []struct {
		name, sql, schema, catalogName string
	}{
		{"bare", "double", "public", "double"},
		{"public", "public.double", "public", "double"},
		{"quoted", `"double"`, "public", "double"},
		{"public_quoted", `public."double"`, "public", "double"},
		{"builtin", "double precision", "pg_catalog", "float8"},
	} {
		t.Run(typ.name, func(t *testing.T) {
			input := guardRow{direct: []string{`create domain public.double as integer;
				create table public.ib_parent (v ` + typ.sql + ` primary key);
				insert into public.ib_parent values (7)`},
				pending: []string{"create table marker_named_double (v integer)",
					"create table public.ib_created (v " + typ.sql + " references public.ib_parent (v)); " +
						"alter table public.things add column scope_double " + typ.sql + " references public.ib_parent (v); " +
						"create function ib_named_double(v " + typ.sql + ") returns " + typ.sql + " language sql as 'select v'; " +
						"insert into public.ib_created values (public.ib_named_double(7::" + typ.sql + "))"}}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var matchingColumns, matchingFunctions, references, rows int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_attribute a join pg_type ty on ty.oid = a.atttypid join pg_namespace n on n.oid = ty.typnamespace
					where not a.attisdropped and ((a.attrelid = 'public.ib_created'::regclass and a.attname = 'v')
						or (a.attrelid = 'public.things'::regclass and a.attname = 'scope_double')) and n.nspname = $1 and ty.typname = $2),
				(select count(*) from pg_proc p join pg_type argument on argument.oid = p.proargtypes[0]
					join pg_namespace argument_schema on argument_schema.oid = argument.typnamespace
					join pg_type result on result.oid = p.prorettype join pg_namespace result_schema on result_schema.oid = result.typnamespace
					where p.pronamespace = 'public'::regnamespace and p.proname = 'ib_named_double' and p.pronargs = 1
						and argument_schema.nspname = $1 and argument.typname = $2 and result_schema.nspname = $1 and result.typname = $2),
				(select count(*) from pg_constraint where conrelid in ('public.ib_created'::regclass, 'public.things'::regclass)
					and contype = 'f' and confrelid = 'public.ib_parent'::regclass),
				(select count(*) from public.ib_created where v = 7)`, typ.schema, typ.catalogName).Scan(
				&matchingColumns, &matchingFunctions, &references, &rows); err != nil {
				t.Fatal(err)
			}
			if matchingColumns != 2 || matchingFunctions != 1 || references != 2 || rows != 1 {
				t.Errorf("%s catalog identity left matching columns=%d functions=%d references=%d rows=%d, want 2, 1, 2, 1", typ.sql, matchingColumns, matchingFunctions, references, rows)
			}
			outcome.requireFilesKept(t)
		})
	}
}

func TestGuardTruncatedScopesRefuseBeforeAnyApplies(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for i, sql := range []string{
		"alter table public.things add column scope_value integer default case when true then 1",
		"alter table public.things add column scope_value integer default (1",
		"alter table public.things add column scope_value integer default (1]",
		"create function ib_scope() returns void language sql begin atomic select 1;",
		"create function ib_scope() returns void language sql begin atomic select null::public.end;",
	} {
		t.Run(fmt.Sprintf("scope_%d", i), func(t *testing.T) {
			defer func() {
				if value := recover(); value != nil {
					t.Fatalf("guard panicked instead of refusing a truncated scope before application: %v", value)
				}
			}()
			input := guardRow{direct: []string{`create domain public."end" as integer`},
				pending: []string{"create table marker_truncated_scope (v integer)", sql},
				refused: []string{guardBeforeMerge}}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var columns, functions, versions, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_attribute where attrelid = 'public.things'::regclass and attname = 'scope_value' and not attisdropped),
				(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_scope'),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_truncated_scope')`).Scan(
				&columns, &functions, &versions, &markers); err != nil {
				t.Fatal(err)
			}
			if columns != 0 || functions != 0 || versions != 0 || markers != 0 {
				t.Errorf("truncated scope left columns=%d functions=%d versions=%d markers=%d, want all zero; SQL: %s", columns, functions, versions, markers, strings.TrimSpace(sql))
			}
		})
	}
}

func TestGuardAtomicKeywordNamesKeepBodyAndOuterEffects(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, expression := range []string{
		"null::public.case",
		"null::public.end",
		"case when true then case when false then null::public.case else null::public.end end end",
		`case when true then null::public."case" else null::public."end" end`,
		"((case when true then ((null::public.case)) else ((null::public.end)) end))",
		"case when true then 1 else 2 end",
	} {
		t.Run(expression, func(t *testing.T) {
			input := guardRow{direct: []string{`create domain public."case" as integer;
				create domain public."end" as integer;
				create table public.ib_body (v integer)`},
				pending: []string{"create table marker_atomic_scope (v integer)",
					"create function ib_scope() returns void language sql begin atomic select " + expression +
						"; insert into public.ib_body values (1); end; insert into public.ib_body values (2); select public.ib_scope()"}}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var bodyRows, outerRows, storedBodies, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.ib_body where v = 1),
				(select count(*) from public.ib_body where v = 2),
				(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_scope' and prosqlbody is not null),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_atomic_scope')`).Scan(
				&bodyRows, &outerRows, &storedBodies, &markers); err != nil {
				t.Fatal(err)
			}
			if bodyRows != 1 || outerRows != 1 || storedBodies != 1 || markers != 1 {
				t.Errorf("atomic definition left body rows=%d outer rows=%d stored bodies=%d markers=%d, want all one",
					bodyRows, outerRows, storedBodies, markers)
			}
			outcome.requireFilesKept(t)
		})
	}
}

func TestGuardCaseDefaultInlineKeysKeepSmallTableCatalogMeaning(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, expression, key, kind, later string
	}{
		{"qualified_unique", "case when true then 7::public.case end", "unique", "u", ", add column after_scope integer"},
		{"qualified_primary", "case when true then 7::public.end end", "primary key", "p", ""},
		{"nested_primary", "case when true then case when false then null::public.end else 7::public.case end end", "primary key", "p", ", add column after_scope integer"},
		{"quoted_unique", `((case when true then 7::public."case" else null::public."end" end))`, "unique", "u", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{`create domain public."case" as integer;
				create domain public."end" as integer;
				create table public.ib_small (id integer);
				insert into public.ib_small values (1)`},
				pending: []string{"create table marker_small_case_key (v integer)",
					"alter table public.ib_small add column v integer default " + row.expression + " " + row.key + row.later}}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var bytes int64
			var keys, rows int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select pg_total_relation_size('public.ib_small'),
				(select count(*) from pg_constraint c join pg_index i on i.indexrelid = c.conindid
					where c.conrelid = 'public.ib_small'::regclass and c.contype::text = $1
						and i.indisunique and i.indisvalid and i.indisprimary = ($1 = 'p')),
				(select count(*) from public.ib_small where id = 1 and v = 7)`, row.kind).Scan(&bytes, &keys, &rows); err != nil {
				t.Fatal(err)
			}
			if bytes > LargeTableBytes || keys != 1 || rows != 1 {
				t.Errorf("small inline %s left bytes=%d keys=%d rows=%d, want at most %d bytes, one valid key and one defaulted row",
					row.key, bytes, keys, rows, LargeTableBytes)
			}
			outcome.requireFilesKept(t)
		})
	}
}
