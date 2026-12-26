package store

import (
	"errors"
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
}
