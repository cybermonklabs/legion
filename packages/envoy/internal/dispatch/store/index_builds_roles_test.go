package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestGuardRoutineSignatureCannotHideALargeInlineUnique(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct{ name, definition string }{
		{"function", "create function ib_role(begin atomic) returns integer language sql as 'select 1'"},
		{"procedure", "create procedure ib_role(in begin atomic) language sql as 'select 1'"},
		{"function_options", "create or replace function public.ib_role(in begin atomic default (null::atomic)) returns integer immutable parallel safe language sql cost 7 as $$select 1$$"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{"create domain public.atomic as integer"},
				pending: []string{"create table marker_role_refusal (v integer)", row.definition + ";\nalter table public.things add column role_key integer unique, add column role_after integer"},
				bound:   guardBelowThings, refused: []string{"things", "role_key"}}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var bytes int64
			var rows, columns, functions, versions, markers, domains int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select pg_total_relation_size('public.things'),
				(select count(*) from public.things),
				(select count(*) from pg_attribute where attrelid = 'public.things'::regclass and attname in ('role_key', 'role_after') and not attisdropped),
				(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_role'),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_role_refusal'),
				(select count(*) from pg_type where typnamespace = 'public'::regnamespace and typname = 'atomic' and typtype = 'd' and typbasetype = 'integer'::regtype)`).Scan(
				&bytes, &rows, &columns, &functions, &versions, &markers, &domains); err != nil {
				t.Fatal(err)
			}
			if bytes <= outcome.store.LargeTableBytes() || rows != 100 || domains != 1 {
				t.Errorf("guard fixture has bytes=%d bound=%d rows=%d atomic domains=%d, want above the bound, 100 rows and one named domain", bytes, outcome.store.LargeTableBytes(), rows, domains)
			}
			if columns != 0 || functions != 0 || versions != 0 || markers != 0 {
				t.Errorf("signature followed by an unsafe inline UNIQUE left columns=%d routines=%d versions=%d first-migration markers=%d; want all zero before either pending migration applies", columns, functions, versions, markers)
			}
		})
	}
}

func TestGuardRoutineSignatureKeepsSafeOuterAlterAndCatalogIdentity(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, definition, kind string
		arguments, result      int
		atomic                 bool
	}{
		{name: "function", definition: "create function ib_role(begin atomic) returns integer language sql as 'select 1'", kind: "f", arguments: 1, result: 1},
		{name: "procedure", definition: "create procedure ib_role(in begin atomic) language sql as 'select 1'", kind: "p", arguments: 1},
		{name: "default_and_options", definition: "create or replace function public.ib_role(in begin atomic default (null::atomic), rest integer[] default array[(1), (2)]) returns integer immutable parallel safe language sql cost 7 as $$select 1$$", kind: "f", arguments: 2, result: 1},
		{name: "real_atomic_body", definition: "create function ib_role(begin atomic) returns integer language sql begin atomic select case when true then case when false then (array[1, (2)])[1] else 7 end else 9 end; end", kind: "f", arguments: 1, result: 7, atomic: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{"create domain public.atomic as integer"},
				pending: []string{"create table marker_role_safe (v integer)", row.definition + ";\nalter table public.things add column role_value integer, add column role_after integer"},
				bound:   guardBelowThings}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			outcome.requireFilesKept(t)
			var rows, columns, routines, keys, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.things where role_value is null and role_after is null),
				(select count(*) from pg_attribute where attrelid = 'public.things'::regclass and attname in ('role_value', 'role_after') and atttypid = 'integer'::regtype and not attisdropped),
				(select count(*) from pg_proc p join pg_type ty on ty.oid = p.proargtypes[0]
					where p.pronamespace = 'public'::regnamespace and p.proname = 'ib_role' and p.prokind::text = $1
						and p.pronargs = $2 and p.proargnames[1] = 'begin'
						and ty.typnamespace = 'public'::regnamespace and ty.typname = 'atomic'
						and (p.prosqlbody is not null) = $3),
				(select count(*) from pg_constraint where conrelid = 'public.things'::regclass and contype in ('p', 'u')),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_role_safe')`, row.kind, row.arguments, row.atomic).Scan(
				&rows, &columns, &routines, &keys, &markers); err != nil {
				t.Fatal(err)
			}
			if rows != 100 || columns != 2 || routines != 1 || keys != 0 || markers != 1 {
				t.Errorf("safe signature run left rows=%d columns=%d typed routines=%d keys=%d markers=%d; want 100, 2, 1, 0, 1", rows, columns, routines, keys, markers)
			}
			if row.kind == "f" {
				var result int
				if err := outcome.store.Pool.QueryRow(t.Context(), "select public.ib_role(null::public.atomic)").Scan(&result); err != nil {
					t.Fatalf("call the catalog's named-domain overload: %v", err)
				}
				if result != row.result {
					t.Errorf("named-domain overload returned %d, want %d", result, row.result)
				}
			}
		})
	}
}

func TestAddedMigrationsOutputLabelsCannotHideMarkedKeyReliance(t *testing.T) {
	t.Parallel()
	const plain = "; create unique index ib_t_ab_plain on public.ib_t (a, b)"
	const seed = "; insert into public.ib_t values (9, 10)"
	for _, row := range []struct {
		name, sql           string
		held, noConflict    bool
		otherKey, sourceRow bool
	}{
		{name: "bare_select_case_returning_end", sql: "insert into public.ib_t (a, b) select 1 case, 2 on conflict (a, b) do nothing returning a end"},
		{name: "nested_case_before_output_label", sql: "insert into public.ib_t (a, b) select case when true then case when false then (array[1, (2)])[1] else 1 end else 7 end case, 2 on conflict (a, b) do nothing returning a end"},
		{name: "returning_labels_in_modifying_with", sql: "with d as (insert into public.ib_u (x, y) values (3, 4) returning x case, y end) insert into public.ib_t (a, b) select 1 case, 2 on conflict (a, b) do nothing returning a end", sourceRow: true},
		{name: "explicit_as_labels_control", sql: "insert into public.ib_t (a, b) select 1 as case, 2 as end on conflict (a, b) do nothing returning a as case, b as end"},
		{name: "quoted_labels_control", sql: `insert into public.ib_t (a, b) select 1 "case", 2 "end" on conflict (a, b) do nothing returning a "end"`},
		{name: "independent_primary_key_control", sql: "insert into public.ib_t (a, b) select 1 case, 2 on conflict (a, b) do nothing returning a end", held: true},
		{name: "labels_without_conflict_control", sql: "insert into public.ib_t (a, b) select 1 case, 2 returning a end", noConflict: true},
		{name: "different_plain_key_control", sql: "insert into public.ib_u (x, y) select 1 case, 2 on conflict (x, y) do nothing returning x end", otherKey: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tables := ibTables
			if row.held {
				tables = "create table ib_t (a integer, b integer, primary key (a, b)); create table ib_u (x integer, y integer)"
			}
			base := tables + plain + seed
			if row.otherKey {
				base += "; create unique index ib_u_xy_plain on public.ib_u (x, y)"
			}
			files := []string{base, ibBuild, row.sql}
			database, refusals := catalogCallWitness(t, files, nil)
			reliance := !row.held && !row.noConflict && !row.otherKey
			var want []wantRefusal
			if reliance {
				want = []wantRefusal{atLine(3, 1, ibIndex)}
			}
			checkRefusals(t, refusals, len(files), want, saysArbiter)
			for _, refusal := range refusals {
				if !reliance || !strings.HasPrefix(refusal, addedName(3)+" line 1: ") ||
					!strings.Contains(refusal, "index "+ibIndex+" (") || !strings.Contains(refusal, saysArbiter) || !strings.Contains(refusal, storeTaskFirst) {
					t.Errorf("later-index result is not the expected marked-key arbiter refusal at the outer insert: %s", refusal)
				}
			}
			var targetRows, targetSum, sourceRows, sourceSum, plainKeys, independentKeys int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.ib_t), (select coalesce(sum(a + b), 0) from public.ib_t),
				(select count(*) from public.ib_u), (select coalesce(sum(x + y), 0) from public.ib_u),
				(select count(*) from pg_index i where i.indexrelid = 'public.ib_t_ab_plain'::regclass
					and i.indrelid = 'public.ib_t'::regclass and i.indisunique and i.indisvalid
					and array(select k from unnest(i.indkey::int2[]) with ordinality u(k, n) where n <= i.indnkeyatts order by n) = array[1, 2]::int2[]),
				(select count(*) from pg_constraint where conrelid = 'public.ib_t'::regclass and contype in ('p', 'u') and not condeferrable)`).Scan(
				&targetRows, &targetSum, &sourceRows, &sourceSum, &plainKeys, &independentKeys); err != nil {
				t.Fatal(err)
			}
			wantTargetRows, wantTargetSum, wantSourceRows, wantSourceSum, wantIndependent := 2, 22, 0, 0, 0
			if row.held {
				wantIndependent = 1
			}
			if row.sourceRow {
				wantSourceRows, wantSourceSum = 1, 7
			}
			if row.otherKey {
				wantTargetRows, wantTargetSum, wantSourceRows, wantSourceSum = 1, 19, 1, 3
			}
			if targetRows != wantTargetRows || targetSum != wantTargetSum || sourceRows != wantSourceRows || sourceSum != wantSourceSum || plainKeys != 1 || independentKeys != wantIndependent {
				t.Errorf("label-bearing insert left target=%d/%d source=%d/%d plain keys=%d guaranteed constraints=%d; want %d/%d, %d/%d, 1, %d",
					targetRows, targetSum, sourceRows, sourceSum, plainKeys, independentKeys, wantTargetRows, wantTargetSum, wantSourceRows, wantSourceSum, wantIndependent)
			}
			if reliance || row.held || row.otherKey {
				index := "public.ib_t_ab_plain"
				if row.otherKey {
					index = "public.ib_u_xy_plain"
				}
				if _, err := database.Pool.Exec(t.Context(), "drop index "+index); err != nil {
					t.Fatalf("remove the ordinary index that masks an owed-key failure: %v", err)
				}
				_, err := database.Pool.Exec(t.Context(), row.sql)
				if row.held {
					if err != nil {
						t.Errorf("the independent primary key did not preserve the label-bearing upsert: %v", err)
					}
				} else {
					var failure *pgconn.PgError
					if !errors.As(err, &failure) || failure.Code != "42P10" {
						t.Errorf("the same label-bearing upsert without its ordinary index returned %v, want PostgreSQL SQLSTATE 42P10", err)
					}
				}
				if err := database.Pool.QueryRow(t.Context(), `select
					(select count(*) from public.ib_t), (select coalesce(sum(a + b), 0) from public.ib_t),
					(select count(*) from public.ib_u), (select coalesce(sum(x + y), 0) from public.ib_u)`).Scan(
					&targetRows, &targetSum, &sourceRows, &sourceSum); err != nil {
					t.Fatal(err)
				}
				if targetRows != wantTargetRows || targetSum != wantTargetSum || sourceRows != wantSourceRows || sourceSum != wantSourceSum {
					t.Errorf("the no-ordinary-index probe changed rows to target=%d/%d source=%d/%d; want %d/%d and %d/%d",
						targetRows, targetSum, sourceRows, sourceSum, wantTargetRows, wantTargetSum, wantSourceRows, wantSourceSum)
				}
			}
		})
	}
	for _, row := range []struct {
		name, typ, seed, query, want string
		source, held, noConflict     bool
	}{
		{name: "within_group_before_bare_case", typ: "integer", seed: "9", query: "mode() within group (order by 1), 2 case", want: "1"},
		{name: "is_not_distinct_from_before_bare_case", typ: "boolean", seed: "false", query: "1 is not distinct from 1, 2 case", want: "true"},
		{name: "zone_identifier_before_bare_case", typ: "integer", seed: "9", query: "zone case, 2 from public.ib_z", want: "1", source: true},
		{name: "timestamp_with_time_zone_before_bare_case", typ: "timestamp with time zone", seed: "'2026-01-09'::timestamp with time zone", query: "'2026-01-01'::timestamp with time zone case, 2", want: "'2026-01-01'::timestamp with time zone"},
		{name: "boolean_expression_with_independent_primary_key", typ: "boolean", seed: "false", query: "1 is not distinct from 1, 2 case", want: "true", held: true},
		{name: "timestamp_expression_without_conflict", typ: "timestamp with time zone", seed: "'2026-01-09'::timestamp with time zone", query: "'2026-01-01'::timestamp with time zone case, 2", want: "'2026-01-01'::timestamp with time zone", noConflict: true},
		{name: "genuine_case_after_distinct_from", typ: "integer", seed: "9", query: "case when 1 is distinct from 2 then 1 else 7 end case, 2", want: "1"},
		{name: "genuine_at_time_zone_with_independent_primary_key", typ: "timestamp without time zone", seed: "timestamp '2026-01-09'", query: "timestamp with time zone '2026-01-01 00:00:00+00' at time zone 'UTC' case, 2", want: "timestamp '2026-01-01'", held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := ""
			if row.held {
				key = ", primary key (a, b)"
			}
			base := "create table ib_t (a " + row.typ + ", b integer" + key + "); create table ib_u (x integer, y integer)" +
				plain + "; insert into public.ib_t values (" + row.seed + ", 10)"
			if row.source {
				base += "; create table public.ib_z (zone integer); insert into public.ib_z values (1)"
			}
			sql := "insert into public.ib_t (a, b) select " + row.query
			if !row.noConflict {
				sql += " on conflict (a, b) do nothing"
			}
			sql += " returning b end"
			files := []string{base, ibBuild, sql}
			database, refusals := catalogCallWitness(t, files, nil)
			var want []wantRefusal
			if !row.held && !row.noConflict {
				want = []wantRefusal{atLine(3, 1, ibIndex)}
			}
			checkRefusals(t, refusals, len(files), want, saysArbiter)
			var rows, seeded, inserted, plainKeys, guaranteed int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.ib_t),
				(select count(*) from public.ib_t where a = `+row.seed+` and b = 10),
				(select count(*) from public.ib_t where a = `+row.want+` and b = 2),
				(select count(*) from pg_index where indexrelid = 'public.ib_t_ab_plain'::regclass
					and indrelid = 'public.ib_t'::regclass and indisunique and indisvalid
					and indnkeyatts = 2 and indkey[0] = 1 and indkey[1] = 2),
				(select count(*) from pg_constraint where conrelid = 'public.ib_t'::regclass
					and contype in ('p', 'u') and not condeferrable and conkey = array[1, 2]::int2[])`).Scan(
				&rows, &seeded, &inserted, &plainKeys, &guaranteed); err != nil {
				t.Fatal(err)
			}
			wantGuaranteed := 0
			if row.held {
				wantGuaranteed = 1
			}
			if rows != 2 || seeded != 1 || inserted != 1 || plainKeys != 1 || guaranteed != wantGuaranteed {
				t.Errorf("expression-bearing insert left rows=%d seeded=%d inserted=%d plain keys=%d guaranteed constraints=%d; want 2, 1, 1, 1, %d",
					rows, seeded, inserted, plainKeys, guaranteed, wantGuaranteed)
			}
			if row.source {
				var rows, value int
				if err := database.Pool.QueryRow(t.Context(), "select count(*), sum(zone) from public.ib_z").Scan(&rows, &value); err != nil {
					t.Fatal(err)
				}
				if rows != 1 || value != 1 {
					t.Errorf("zone identifier source has rows=%d value=%d, want 1 and 1", rows, value)
				}
			}
			if !row.noConflict {
				if _, err := database.Pool.Exec(t.Context(), "drop index public.ib_t_ab_plain"); err != nil {
					t.Fatal(err)
				}
				tag, err := database.Pool.Exec(t.Context(), sql)
				if row.held {
					if err != nil || tag.RowsAffected() != 0 {
						t.Errorf("the guaranteed key did not preserve the expression-bearing upsert: rows=%d err=%v, want 0 and nil", tag.RowsAffected(), err)
					}
				} else {
					var failure *pgconn.PgError
					if !errors.As(err, &failure) || failure.Code != "42P10" {
						t.Errorf("the expression-bearing upsert without its ordinary index returned %v, want PostgreSQL SQLSTATE 42P10", err)
					}
				}
				if err := database.Pool.QueryRow(t.Context(), "select count(*) from public.ib_t").Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if rows != 2 {
					t.Errorf("the no-ordinary-index probe left %d rows, want 2", rows)
				}
			}
		})
	}
}

func TestGuardOutputExpressionLabelsKeepSelectIntoConfinement(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, expression := range []struct {
		name, sql, typ, first, second string
	}{
		{name: "is_distinct_from", sql: "select 1 is distinct from 2 case into {schema}.created union all select false end", typ: "boolean", first: "true", second: "false"},
		{name: "genuine_case", sql: "select case when 1 is distinct from 2 then true else false end case into {schema}.created union all select false end", typ: "boolean", first: "true", second: "false"},
		{name: "genuine_at_time_zone", sql: "select timestamp with time zone '2026-01-01 00:00:00+00' at time zone 'UTC' case into {schema}.created union all select timestamp '2026-01-02' end", typ: "timestamp without time zone", first: "timestamp '2026-01-01'", second: "timestamp '2026-01-02'"},
	} {
		for _, mode := range []struct {
			name, schema string
			unsafe       bool
		}{
			{name: "outside_public", schema: "ib_other"},
			{name: "public", schema: "public"},
			{name: "public_before_unsafe_unique", schema: "public", unsafe: true},
		} {
			t.Run(expression.name+"/"+mode.name, func(t *testing.T) {
				sql := strings.ReplaceAll(expression.sql, "{schema}", mode.schema)
				if mode.unsafe {
					sql += ";\nalter table public.things add column label_key integer unique"
				}
				input := guardRow{direct: []string{"create schema ib_other"}, bound: guardBelowThings,
					pending: []string{"create table marker_output_expression (v integer)", sql}}
				if mode.schema != "public" {
					input.refused = []string{"ib_other.created", "outside public"}
				} else if mode.unsafe {
					input.refused = []string{"things", "label_key"}
				}
				wantCreated := 0
				if input.refused == nil {
					wantCreated = 1
				}
				holds := fmt.Sprintf(`(select count(*) = %d from pg_class where relnamespace = 'public'::regnamespace and relname = 'created' and relkind = 'r')
					and not exists (select from pg_class where relnamespace = 'ib_other'::regnamespace and relname = 'created')
					and not exists (select from pg_attribute where attrelid = 'public.things'::regclass and attname = 'label_key' and not attisdropped)`, wantCreated)
				if wantCreated == 1 {
					holds += ` and (select count(*) = 2 and count(*) filter (where "case" = ` + expression.first + `) = 1
						and count(*) filter (where "case" = ` + expression.second + `) = 1 from public.created)
						and (select count(*) = 1 from pg_attribute where attrelid = 'public.created'::regclass
							and attname = 'case' and atttypid = '` + expression.typ + `'::regtype and not attisdropped)`
				}
				runGuardRoleRow(t, rig, input, "marker_output_expression", holds)
			})
		}
	}
	for _, row := range []struct {
		name, sql, holds string
		before, direct   []string
		refused          []string
		public           int
	}{
		{name: "function_search_path_bare_collate_into",
			sql:     "create function public.ib_into() returns integer language sql set search_path to ib_other as $f$ select 1 collate into created; select 1 $f$;\nselect public.ib_into()",
			refused: []string{"create table created, in the body of ib_into"}},
		{name: "function_search_path_explicit_as_collate_into",
			sql:     "create function public.ib_into() returns integer language sql set search_path to ib_other as $f$ select 1 as collate into created; select 1 $f$;\nselect public.ib_into()",
			refused: []string{"create table created, in the body of ib_into"}},
		{name: "function_search_path_genuine_collation_before_bare_collate_into",
			sql:     `create function public.ib_into() returns integer language sql set search_path to ib_other as $f$ select 'a' collate "C" collate into created; select 1 $f$;` + "\nselect public.ib_into()",
			refused: []string{"create table created, in the body of ib_into"}},
		{name: "do_body_calls_catalog_function_bare_collate_into",
			before:  []string{"create function ib_into() returns integer language sql as $f$ select 1 $f$"},
			direct:  []string{"create or replace function public.ib_into() returns integer language sql set search_path to ib_other as $f$ select 1 collate into created; select 1 $f$"},
			sql:     "do $$ begin perform public.ib_into(); end $$",
			refused: []string{"a call of ib_into", "create table created"}},
		{name: "top_level_bare_collate_into_remedy", sql: "select 1 collate into created union all select 2", public: 1,
			holds: `(select count(*) = 2 and count(*) filter (where "collate" = 1) = 1 and count(*) filter (where "collate" = 2) = 1 from public.created)
				and exists (select from pg_attribute where attrelid = 'public.created'::regclass and attname = 'collate' and atttypid = 'integer'::regtype and not attisdropped)`},
		{name: "function_search_path_bare_collate_data_only",
			sql:   "create function public.ib_label() returns integer language sql set search_path to ib_other as $f$ select 1 collate $f$;\nselect public.ib_label()",
			holds: "public.ib_label() = 1 and (select proconfig = array['search_path=ib_other'] from pg_proc where oid = 'public.ib_label()'::regprocedure)"},
		{name: "do_body_variable_into_bare_collate",
			sql: "do $$ declare v integer; begin select 1 collate into v; if v is distinct from 1 then raise exception 'bare collate label assigned %', v; end if; end $$"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{before: row.before, direct: append([]string{"create schema ib_other"}, row.direct...), bound: guardBelowThings,
				pending: []string{"create table marker_output_expression (v integer)", row.sql}, refused: row.refused}
			holds := fmt.Sprintf(`(select count(*) = %d from pg_class where relnamespace = 'public'::regnamespace and relname = 'created' and relkind = 'r')
				and not exists (select from pg_class where relnamespace = 'ib_other'::regnamespace and relname = 'created')`, row.public)
			if row.holds != "" {
				holds += " and (" + row.holds + ")"
			}
			runGuardRoleRow(t, rig, input, "marker_output_expression", holds)
		})
	}
}

func TestGuardTemplateKeywordsAndIntoBoundaries(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const sink = "create table public.ib_sink (v integer)"
	const unwritten = "not exists (select from public.ib_sink)"
	const local = `(select count(*) = 1 and bool_and(c = 1) from public.local l (c))
		and exists (select from pg_class r join pg_attribute a on a.attrelid = r.oid where r.oid = 'public.local'::regclass
			and r.relkind = 'r' and r.relpersistence = 'p' and a.attname = 'collate' and not a.attisdropped)`
	keyword := []string{guardBeforeMerge, "whose placeholder stands where the grammar takes a keyword"}
	for _, row := range []struct {
		name, sql, holds string
		direct, refused  []string
	}{
		{name: "do_template_on_placeholder_with_a_literal_table", direct: []string{sink}, refused: keyword,
			sql: "do $$ begin execute format('insert into ib_sink values (1) on %I do nothing', 'conflict'); end $$", holds: unwritten},
		{name: "do_template_on_placeholder_with_a_placeholder_table", direct: []string{sink}, refused: keyword,
			sql: "do $$ begin execute format('insert into %I values (1) on %I do nothing', 'ib_sink', 'conflict'); end $$", holds: unwritten},
		{name: "function_template_on_placeholder_and_its_call", direct: []string{sink}, refused: keyword, holds: unwritten + " and to_regprocedure('public.ib_tpl()') is null",
			sql: "create function public.ib_tpl() returns void language plpgsql as $$ begin execute format('insert into ib_sink values (1) on %I do nothing', 'conflict'); end $$;\nselect public.ib_tpl()"},
		{name: "do_template_unqualified_placeholder_table_name", direct: []string{sink}, refused: []string{guardBeforeMerge, guardUnconfinedWrite},
			sql: "do $$ begin execute format('insert into %I (v) values (1)', 'ib_sink'); end $$", holds: unwritten},
		{name: "control_do_template_public_placeholder_table_name", direct: []string{sink},
			sql: "do $$ begin execute format('insert into public.%I (v) values (1)', 'ib_sink'); end $$", holds: "(select count(*) = 1 and sum(v) = 1 from public.ib_sink)"},
		{name: "national_column_before_like_into", direct: []string{"create table public.probe (national text); insert into public.probe values ('abc')"},
			sql:   "select national like $$abc$$ escape '!' into public.was_readable from public.probe",
			holds: "(select count(*) = 1 and bool_and(readable) from public.was_readable w (readable)) and (select relpersistence = 'p' from pg_class where oid = 'public.was_readable'::regclass)"},
		{name: "bare_collate_label_into_local", sql: "select 1 collate into local", holds: local},
		{name: "into_local_qualified_name_outside_public", refused: []string{guardBeforeMerge, "create table local.zz", "outside public"},
			sql: "select 1 into local.zz", holds: "not exists (select from pg_class where relname = 'zz')"},
		{name: "into_local_temp", refused: []string{guardBeforeMerge, "create table created", "a temporary relation"},
			sql: "select 1 into local temp created", holds: "not exists (select from pg_class where relname = 'created')"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: row.direct, pending: []string{"create table marker_template_keyword (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_template_keyword", row.holds)
		})
	}
}

func runGuardRoleRow(t *testing.T, rig guardRig, input guardRow, marker, holds string) {
	t.Helper()
	outcome := rig.run(t, input)
	outcome.check(t, input)
	outcome.requireFilesKept(t)
	var versions, markers, sourceRows int
	if err := outcome.store.Pool.QueryRow(t.Context(), `select
		(select count(*) from schema_migrations where version >= 200),
		(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = $1),
		(select count(*) from public.things)`, marker).Scan(&versions, &markers, &sourceRows); err != nil {
		t.Fatal(err)
	}
	wantVersions, wantMarkers := 0, 0
	if input.refused == nil {
		wantVersions, wantMarkers = len(input.pending), 1
	}
	if versions != wantVersions || markers != wantMarkers || sourceRows != 100 {
		t.Errorf("the run left versions=%d markers=%d source rows=%d; want %d, %d, 100",
			versions, markers, sourceRows, wantVersions, wantMarkers)
	}
	if holds != "" {
		var held bool
		if err := outcome.store.Pool.QueryRow(t.Context(), "select "+holds).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if !held {
			t.Errorf("the catalog after the run does not hold: %s", holds)
		}
	}
}

func TestGuardPLKeywordIdentityKeepsIntoConfinement(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create schema ib_other;
		create table public.ib_source ("merge" integer, "insert" integer);
		insert into public.ib_source values (7, 9)`
	const unchanged = `(select count(*) = 1 and sum("merge") = 7 and sum("insert") = 9 from public.ib_source)`
	const absent = `to_regclass('public.created') is null
		and to_regclass('public.hidden_merge') is null
		and to_regclass('ib_other.hidden_merge') is null
		and to_regclass('ib_other.hidden_insert') is null`
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "composite_merge_field_creates_outside_public",
			sql:     "do $$ begin select (s).merge into ib_other.hidden_merge from public.ib_source s; end $$",
			refused: []string{guardBeforeMerge, "ib_other.hidden_merge"}, holds: absent},
		{name: "composite_insert_field_creates_outside_public",
			sql:     "do $$ begin select (s).insert into ib_other.hidden_insert from public.ib_source s; end $$",
			refused: []string{guardBeforeMerge, "ib_other.hidden_insert"}, holds: absent},
		{name: "literal_public_creation_at_top_level",
			sql: "select (s).merge into public.hidden_merge from public.ib_source s",
			holds: `(select count(*) = 1 and sum(c) = 7 from public.hidden_merge m(c))
				and (select relkind = 'r' and relpersistence = 'p' from pg_class where oid = 'public.hidden_merge'::regclass)
				and to_regclass('ib_other.hidden_merge') is null`},
		{name: "compound_field_keeps_a_data_only_into",
			sql:   "do $$ declare v integer; begin select s.merge into v from public.ib_source s; if v is distinct from 7 then raise exception 'wrong field assignment'; end if; end $$",
			holds: absent},
		{name: "declared_insert_at_the_second_token_assigns",
			sql:   "do $$ declare insert integer := 4; v integer; begin select insert into v; if v is distinct from 4 then raise exception 'wrong insert assignment'; end if; end $$",
			holds: absent + " and to_regclass('public.v') is null"},
		{name: "declared_insert_later_preserves_sql_into",
			sql:     "do $$ declare insert integer := 4; begin select 1, insert into public.created; end $$",
			refused: []string{guardBeforeMerge, "created"}, holds: absent},
		{name: "declared_merge_at_the_second_token_assigns",
			sql:   "do $$ declare merge integer := 5; v integer; begin select merge into v; if v is distinct from 5 then raise exception 'wrong merge assignment'; end if; end $$",
			holds: absent + " and to_regclass('public.v') is null"},
		{name: "declared_merge_later_preserves_sql_into",
			sql:     "do $$ declare merge integer := 5; begin select 1, merge into public.created; end $$",
			refused: []string{guardBeforeMerge, "created"}, holds: absent},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_pl_keyword (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_pl_keyword", unchanged+" and ("+row.holds+")")
		})
	}
}

func TestGuardPLCompoundTargetsKeepSurvivingSQL(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create schema ib_other;
		create table ib_other.t (id integer primary key);
		insert into ib_other.t values (11);
		create table public.ib_other (id integer primary key);
		create table public.t (id integer primary key);
		create type public.ib_record as (id integer, path text)`
	const unchanged = `(select count(*) = 1 and sum(id) = 11 from ib_other.t)
		and not exists (select from public.ib_other)`
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "three_name_datum_ends_before_relation_suffix",
			sql:     "do $$ <<blk>> declare r public.ib_record; begin insert into ib_other into blk.r.id .t values (2) on conflict (id) do nothing returning id; end $$",
			refused: []string{guardBeforeMerge, "ib_other.t", "outside public"}, holds: "not exists (select from public.t)"},
		{name: "reserved_into_after_a_dot_keeps_the_written_relation",
			sql:     "do $$ declare as integer; begin insert into ib_other. into as t values (30) on conflict (id) do nothing returning id; end $$",
			refused: []string{guardBeforeMerge, "ib_other.t", "outside public"}, holds: "not exists (select from public.t)"},
		{name: "three_name_datum_ends_before_search_path_call",
			sql:     "do $$ <<blk>> declare r public.ib_record; begin select pg_catalog into blk.r.path .set_config('search_path','pg_catalog',true); end $$",
			refused: []string{guardBeforeMerge, "search_path"}, holds: "not exists (select from public.t)"},
		{name: "three_name_datum_without_a_suffix_is_data_only",
			sql:   "do $$ <<blk>> declare r public.ib_record; begin insert into public.t values (2) on conflict (id) do nothing returning id into blk.r.id; if blk.r.id is distinct from 2 then raise exception 'wrong record field'; end if; end $$",
			holds: "(select count(*) = 1 and sum(id) = 2 from public.t)"},
		{name: "reserved_into_after_a_dot_can_write_public",
			sql:   `do $$ declare as integer; begin insert into public. into as t values (30) on conflict (id) do nothing returning id; if "as" is distinct from 30 then raise exception 'wrong reserved-word target'; end if; end $$`,
			holds: "(select count(*) = 1 and sum(id) = 30 from public.t)"},
		{name: "literal_safe_setting_after_an_excised_into",
			sql:   "do $$ declare outname text; begin select set_config( into outname 'application_name','ib_guard',true); if outname is distinct from 'ib_guard' then raise exception 'wrong setting result'; end if; end $$",
			holds: "not exists (select from public.t)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_pl_compound (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_pl_compound", unchanged+" and ("+row.holds+")")
		})
	}
}

func TestGuardTemplateOriginsCannotChangeConflictFacts(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create table public.ib_sink (v integer primary key, w integer);
		create table public.ib_arbiter (v integer);
		create unique index ib_arbiter_zero on public.ib_arbiter ((v + 0));
		create unique index ib_arbiter_one on public.ib_arbiter ((v + 1))`
	const unwritten = "not exists (select from public.ib_sink) and not exists (select from public.ib_arbiter)"
	keyword := []string{guardBeforeMerge, "whose placeholder stands where the grammar takes a keyword"}
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "cte_body_keyword_placeholder",
			sql:     "do $$ begin execute format('with c as (%I into ib_sink values (1, 2) on conflict (v) do nothing returning v) select * from c', 'insert'); end $$",
			refused: keyword, holds: unwritten},
		{name: "null_integer_can_erase_the_on_conflict_boundary",
			sql:     "do $$ declare pad integer; begin execute format('insert into ib_sink values (10, 2) on %s conflict (v) do nothing', pad); end $$",
			refused: keyword, holds: unwritten},
		{name: "nonnull_integer_does_not_prove_the_on_conflict_boundary",
			sql:     "do $$ declare pad integer := 1; begin execute format('insert into ib_sink values (10, 2) on %s conflict (v) do nothing', pad); end $$",
			refused: keyword, holds: unwritten},
		{name: "integer_in_the_arbiter_expression_chooses_the_index",
			sql:     "do $$ declare n integer := 1; begin execute format('insert into ib_arbiter values (10) on conflict ((v + %s)) do nothing', n); end $$",
			refused: []string{guardBeforeMerge, "on conflict"}, holds: unwritten},
		{name: "null_integer_does_not_prove_an_arbiter_expression",
			sql:     "do $$ declare n integer; begin execute format('insert into ib_arbiter values (10) on conflict ((v + %s)) do nothing', n); end $$",
			refused: []string{guardBeforeMerge, "on conflict"}, holds: unwritten},
		{name: "literal_cte_head_with_integer_data_value",
			sql:   "do $$ declare n integer := 1; begin execute format('with c as (insert into public.ib_sink values (%s, 2) on conflict (v) do nothing returning v) select * from c', n); end $$",
			holds: "(select count(*) = 1 and sum(v) = 1 and sum(w) = 2 from public.ib_sink) and not exists (select from public.ib_arbiter)"},
		{name: "integer_data_value_keeps_a_literal_conflict_target",
			sql:   "do $$ declare n integer := 13; begin execute format('insert into public.ib_sink values (%s, 2) on conflict (v) do nothing', n); end $$",
			holds: "(select count(*) = 1 and sum(v) = 13 and sum(w) = 2 from public.ib_sink) and not exists (select from public.ib_arbiter)"},
		{name: "literal_update_value_keeps_the_conflict_action",
			sql:   "insert into public.ib_sink values (1, 2);\ndo $$ begin execute format('insert into public.ib_sink values (1, 3) on conflict (v) do update set w = %L', 5); end $$",
			holds: "(select count(*) = 1 and sum(v) = 1 and sum(w) = 5 from public.ib_sink) and not exists (select from public.ib_arbiter)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_template_origin (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_template_origin", row.holds)
		})
	}
}

func TestGuardPLUnicodeSurvivorsKeepTargetsAndSettings(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create schema ib_other;
		create table ib_other.t (id integer primary key);
		insert into ib_other.t values (11);
		create table public.ib_other (id integer primary key);
		create table public.public (id integer primary key);
		create table public.t (id integer primary key);
		create table public.ib_source ("merge" integer);
		insert into public.ib_source values (7)`
	const unchanged = `(select count(*) = 1 and sum(id) = 11 from ib_other.t)
		and not exists (select from public.ib_other)
		and not exists (select from public.public)
		and (select count(*) = 1 and sum("merge") = 7 from public.ib_source)
		and to_regclass('ib_other.hidden_merge') is null`
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "unicode_qualifier_does_not_join_the_merge_keyword",
			sql:     `do $$ declare ib_other record; begin select U&"s".merge into ib_other.hidden_merge from public.ib_source s; end $$`,
			refused: []string{"ib_other.hidden_merge"}, holds: "not exists (select from public.t)"},
		{name: "quoted_unicode_column_keeps_a_variable_target",
			sql:   `do $$ declare v integer; begin select U&"merge" into v from public.ib_source; if v is distinct from 7 then raise exception 'wrong Unicode assignment'; end if; end $$`,
			holds: "not exists (select from public.t)"},
		{name: "unicode_field_ends_before_the_written_relation",
			sql:     `do $$ declare r record; begin insert into ib_other into r.U&"t" values (37) on conflict (id) do nothing returning id; end $$`,
			refused: []string{"ib_other.t"}, holds: "not exists (select from public.t)"},
		{name: "unicode_field_can_write_the_public_relation",
			sql:   `do $$ declare r record; begin insert into public into r.U&"t" values (38) on conflict (id) do nothing returning id; end $$`,
			holds: "(select count(*) = 1 and sum(id) = 38 from public.t)"},
		{name: "unicode_field_keeps_the_surviving_setting_call",
			sql:     `do $$ declare r record; begin select pg_catalog into r.U&"set_config"('search_path','pg_catalog',true); end $$`,
			refused: []string{"search_path"}, holds: "not exists (select from public.t)"},
		{name: "uescape_is_applied_after_into_excision",
			sql:     `do $$ declare v text; begin select (U&"set!005fconfig" into v uescape '!' ('search_path','pg_catalog',true)); end $$`,
			refused: []string{"search_path"}, holds: "not exists (select from public.t)"},
		{name: "uescape_survivor_keeps_a_safe_setting",
			sql:   `do $$ declare v text; begin select (U&"set!005fconfig" into v uescape '!' ('application_name','ib_unicode',true)); if v is distinct from 'ib_unicode' then raise exception 'wrong setting result'; end if; end $$`,
			holds: "not exists (select from public.t)"},
		{name: "adjacent_uescape_keeps_a_safe_call",
			sql:   `do $$ declare v text; begin select U&"set!005fconfig" uescape '!' ('application_name','ib_unicode',true) into v; if v is distinct from 'ib_unicode' then raise exception 'wrong setting result'; end if; end $$`,
			holds: "not exists (select from public.t)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_unicode_survivor (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_unicode_survivor", unchanged+" and ("+row.holds+")")
		})
	}
}

func TestGuardRoutineParametersKeepIntoOwnership(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create schema ib_other;
		create table ib_other.t (id integer primary key);
		insert into ib_other.t values (11);
		create table public.ib_other (id integer primary key);
		create table public.t (id integer primary key);
		create type public.ib_record as (id integer, path text)`
	const unchanged = `(select count(*) = 1 and sum(id) = 11 from ib_other.t)
		and not exists (select from public.ib_other)`
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "split_mode_parameter_is_an_into_target",
			sql: `create function public.ib_param(in out v integer) language plpgsql as $$ begin select 7 into v; end $$;
				insert into public.t values (public.ib_param(1))`,
			holds: "(select count(*) = 1 and sum(id) = 7 from public.t)"},
		{name: "qualified_parameter_field_is_an_into_target",
			sql: `create function public.ib_param(r public.ib_record) returns void language plpgsql as $$ begin
				insert into public.t values (2) on conflict (id) do nothing returning id into ib_param.r.id;
				if r.id is distinct from 2 then raise exception 'wrong parameter field'; end if;
			end $$;
			select public.ib_param(row(0, 'x')::public.ib_record)`,
			holds: "(select count(*) = 1 and sum(id) = 2 from public.t)"},
		{name: "qualified_parameter_ends_before_the_relation_suffix",
			sql: `create function public.ib_param(r public.ib_record) returns void language plpgsql as $$ begin
				insert into ib_other into ib_param.r.id .t values (2) on conflict (id) do nothing returning id;
			end $$;
			select public.ib_param(row(0, 'x')::public.ib_record)`,
			refused: []string{"ib_other.t"},
			holds:   "not exists (select from public.t) and to_regprocedure('public.ib_param(public.ib_record)') is null"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_parameter_into (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_parameter_into", unchanged+" and ("+row.holds+")")
		})
	}
}

func TestGuardPLRecordTargetsNeedTheirOwnContext(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const empty = "not exists (select from public.ib_fire)"
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "do_has_no_implicit_new",
			sql: "do $$ begin select 7 into new.id; end $$", refused: []string{}, holds: empty},
		{name: "do_has_no_implicit_old",
			sql: "do $$ begin select 7 into old.id; end $$", refused: []string{}, holds: empty},
		{name: "do_can_declare_its_own_new_record",
			sql:   "do $$ declare new record; begin select 7 as id into new; select 9 into new.id; if new.id is distinct from 9 then raise exception 'wrong declared record'; end if; end $$",
			holds: empty},
		{name: "trigger_context_supplies_new",
			sql: `create function public.ib_context() returns trigger language plpgsql as $$ begin select 7 into new.id; return new; end $$;
				create trigger ib_context before insert on public.ib_fire for each row execute function public.ib_context();
				insert into public.ib_fire values (1)`,
			holds: "(select count(*) = 1 and sum(id) = 7 from public.ib_fire)"},
		{name: "a_trigger_reading_is_not_reused_for_the_same_do_body",
			sql: `create function public.ib_context() returns trigger language plpgsql as $f$ begin select 7 into new.id; end $f$;
				do $f$ begin select 7 into new.id; end $f$`,
			refused: []string{}, holds: empty + " and to_regprocedure('public.ib_context()') is null"},
		{name: "a_whole_record_is_not_a_scalar_list_target",
			sql: "do $$ declare v integer; r record; begin select 2, 3 into v, r; end $$", refused: []string{}, holds: empty},
		{name: "a_cursor_record_is_not_a_scalar_list_target",
			sql:     "do $$ declare c cursor for select 1 as id; v integer; begin for r in c loop select 2, 3 into v, r; end loop; end $$",
			refused: []string{}, holds: empty},
		{name: "a_cursor_record_field_is_an_into_target",
			sql:   "do $$ declare c cursor for select 1 as id; begin for r in c loop select 2 into r.id; if r.id is distinct from 2 then raise exception 'wrong cursor field'; end if; insert into public.ib_fire values (r.id); end loop; end $$",
			holds: "(select count(*) = 1 and sum(id) = 2 from public.ib_fire)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{"create table public.ib_fire (id integer)"},
				pending: []string{"create table marker_record_context (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_record_context", row.holds)
		})
	}
}

func TestGuardTemplateIntegerBindingsNeedCompleteTypes(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = "create schema ib_other; create table public.ib_sink (v integer)"
	const absent = `to_regclass('ib_other.via_handler') is null
		and to_regclass('ib_other.via_pct') is null
		and to_regclass('ib_other.via_twins') is null
		and to_regclass('ib_other.via_param') is null`
	const body = ` language plpgsql as $$ declare n alias for $1; begin execute format('select %s', n); end $$`
	const integerTwin = "create function public.ib_twin(in out int4 integer)" + body
	const textTwin = "create function public.ib_twin(in out int4 text)" + body
	for _, row := range []struct {
		name, sql, holds string
		before, direct   []string
		refused          []string
	}{
		{name: "handler_sqlerrm_shadows_an_outer_integer",
			sql:     "do $$ declare sqlerrm int; begin raise exception '0; create table ib_other.via_handler(id int)'; exception when others then execute format('select %s', sqlerrm); end $$",
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "handler_can_still_use_an_unshadowed_integer",
			sql:   "do $$ declare n integer := 4; begin raise exception 'handled'; exception when others then execute format('insert into public.ib_sink values (%s)', n); end $$",
			holds: "(select count(*) = 1 and sum(v) = 4 from public.ib_sink)"},
		{name: "integer_named_text_percent_type_is_not_integer",
			sql:     `do $$ declare "int" text; h int%type := '0; create table ib_other.via_pct(id int)'; begin execute format('select %s', h); end $$`,
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "keyword_integer_declaration_remains_supported",
			sql:   "do $$ declare h bigint not null default 5; begin execute format('insert into public.ib_sink values (%s)', h); end $$",
			holds: "(select count(*) = 1 and sum(v) = 5 from public.ib_sink)"},
		{name: "split_mode_integer_then_text",
			sql:     integerTwin + ";\n" + textTwin + ";\nselect public.ib_twin('0; create table ib_other.via_twins(id int)'::text)",
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "split_mode_text_then_integer",
			sql:     textTwin + ";\n" + integerTwin + ";\nselect public.ib_twin('0; create table ib_other.via_twins(id int)'::text)",
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "split_mode_integer_parameter_remains_supported",
			sql:   integerTwin + ";\ninsert into public.ib_sink values (public.ib_twin(6))",
			holds: "(select count(*) = 1 and sum(v) = 6 from public.ib_sink)"},
		{name: "qualified_quoted_domain_parameter_is_not_integer",
			direct: []string{`create domain public."int" as text`},
			sql: `create function public.ib_payload(payload public."int") returns void language plpgsql as $$ begin execute format('select %s', payload); end $$;
				select public.ib_payload('0; create table ib_other.via_param(id int)'::public."int")`,
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "catalog_deparsed_domain_parameter_is_not_integer",
			before: []string{"create function public.ib_payload(payload text) returns void language plpgsql as $$ begin perform 1; end $$"},
			direct: []string{`create domain public."int" as text;
				create function public.ib_payload(payload public."int") returns void language plpgsql as $$ begin execute format('select %s', payload); end $$`},
			sql:     `select public.ib_payload('0; create table ib_other.via_param(id int)'::public."int")`,
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{before: row.before, direct: append([]string{setup}, row.direct...),
				pending: []string{"create table marker_integer_binding (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_integer_binding", absent+" and ("+row.holds+")")
		})
	}
}

func TestGuardTemplateCallGapsCannotHideSettings(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, sql, holds string
		refused          []string
	}{
		{name: "null_integer_can_join_a_callable_to_its_arguments",
			sql:     "do $$ declare pad integer; begin execute format('select (pg_catalog.set_config %s (%L,%L,true))', pad, 'search_path', 'pg_catalog'); end $$",
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "values_also_keeps_the_hidden_call",
			sql:     "do $$ declare pad integer; begin execute format('values (pg_catalog.set_config %s (%L,%L,true))', pad, 'search_path', 'pg_catalog'); end $$",
			refused: []string{}, holds: "not exists (select from public.ib_sink)"},
		{name: "integer_data_beside_a_literal_call_remains_supported",
			sql:   "do $$ declare n integer := 4; begin execute format('insert into public.ib_sink values (pg_catalog.length(%L) + %s)', 'abc', n); end $$",
			holds: "(select count(*) = 1 and sum(v) = 7 from public.ib_sink)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{"create table public.ib_sink (v integer)"},
				pending: []string{"create table marker_call_gap (v integer)", row.sql}, refused: row.refused}
			runGuardRoleRow(t, rig, input, "marker_call_gap", row.holds)
		})
	}
}

func TestGuardTemplateOptionalRoleGrammarUsesDisposableRoles(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, command := range []string{"role", "user"} {
		for _, row := range []struct {
			name, declaration, clause, arguments, setting string
			refused                                       bool
		}{
			{name: "identifier_can_render_the_database_keyword", clause: "in %I %I set", arguments: "'database', current_database()", setting: "search_path to pg_catalog", refused: true},
			{name: "null_integer_can_erase_before_database", declaration: "declare pad integer; ", clause: "in %s database %I set", arguments: "pad, current_database()", setting: "search_path to pg_catalog", refused: true},
			{name: "identifier_can_render_the_set_keyword", clause: "in database %I %I", arguments: "current_database(), 'set'", setting: "search_path to pg_catalog", refused: true},
			{name: "literal_setting_change_still_refuses", clause: "in database %I set", arguments: "current_database()", setting: "search_path to pg_catalog", refused: true},
			{name: "ordinary_role_database_and_value_slots_remain_supported", clause: "in database %I set", arguments: "current_database()", setting: "statement_timeout to %L"},
		} {
			t.Run(command+"/"+row.name, func(t *testing.T) {
				role, _ := guardRole(t, rig)
				arguments := "'" + role + "', " + row.arguments
				if !row.refused {
					arguments += ", '7s'"
				}
				sql := "do $$ " + row.declaration + "begin execute format('alter " + command + " %I " + row.clause + " " + row.setting + "', " + arguments + "); end $$"
				input := guardRow{pending: []string{"create table marker_role_grammar (v integer)", sql}}
				if row.refused {
					input.refused = []string{}
				}
				holds := `not exists (select from pg_db_role_setting s cross join lateral unnest(s.setconfig) v(setting)
					where s.setrole = (select oid from pg_roles where rolname = '` + role + `')
						and split_part(v.setting, '=', 1) = 'search_path')`
				if !row.refused {
					holds += ` and exists (select from pg_db_role_setting s
						where s.setrole = (select oid from pg_roles where rolname = '` + role + `')
							and s.setdatabase = (select oid from pg_database where datname = current_database())
							and 'statement_timeout=7s' = any(s.setconfig))`
				}
				runGuardRoleRow(t, rig, input, "marker_role_grammar", holds)
			})
		}
	}
}
