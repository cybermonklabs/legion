package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestGuardKeywordRolesKeepMandatoryPolicyFacts(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	const setup = `create schema ib_other;
		create table public.ib_source ("into" integer);
		insert into public.ib_source values (7);
		create table ib_other.parent (d date primary key);
		insert into ib_other.parent values (date '2026-01-01');
		create table ib_other."as" (id integer) partition by list (id);
		create domain public."as" as date;
		create table public.child (id integer);
		insert into public.child values (11)`
	for _, row := range []struct {
		name, text, target string
	}{
		{"a qualified field precedes the outer INTO", `(select x.into k into ib_other.created from public.ib_source x)`, "ib_other.created"},
		{"a qualified keyword names the partition parent", `create table public.created partition of ib_other.as for values in (1)`, "ib_other.as"},
		{"a qualified keyword type precedes the reference", `create table public.created (d public.as references ib_other.parent (d))`, "ib_other.parent"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{setup},
				pending: []string{"create table marker_policy_facts (a integer)", row.text},
				refused: []string{row.target, "outside public"}}
			outcome := rig.run(t, input)
			var sourceRows, sourceSum, parentRows, childRows, childSum, versions, newColumns, partitions int
			var created bool
			if err := outcome.store.Pool.QueryRow(t.Context(), `select
				(select count(*) from public.ib_source), (select sum("into") from public.ib_source),
				(select count(*) from ib_other.parent where d = date '2026-01-01'),
				(select count(*) from public.child), (select sum(id) from public.child),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_attribute where attrelid = 'public.child'::regclass and attname = 'd' and not attisdropped),
				(select count(*) from pg_inherits where inhparent = 'ib_other."as"'::regclass),
				exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
					where n.nspname in ('public', 'ib_other') and c.relname in ('created', 'marker_policy_facts'))`).Scan(
				&sourceRows, &sourceSum, &parentRows, &childRows, &childSum, &versions, &newColumns, &partitions, &created); err != nil {
				t.Fatal(err)
			}
			if sourceRows != 1 || sourceSum != 7 || parentRows != 1 || childRows != 1 || childSum != 11 || versions != 0 || newColumns != 0 || partitions != 0 || created {
				t.Errorf("refused run left source=%d/%d parent=%d child=%d/%d versions=%d columns=%d partitions=%d created=%t; want 1/7, 1, 1/11, 0, 0, 0, false",
					sourceRows, sourceSum, parentRows, childRows, childSum, versions, newColumns, partitions, created)
			}
			outcome.check(t, input)
		})
	}
}

func TestGuardSmallPartialDefaultKeepsReferenceConfinement(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, schema, literal string
		refused               bool
	}{
		{"a partial date literal cannot hide an off-public reference", "ib_other", "$$2026-01-01$$", true},
		{"a complete date literal retains the same boundary", "ib_other", "'2026-01-01'", true},
		{"the partial date literal can reference public", "public", "$$2026-01-01$$", false},
		{"the complete date literal can reference public", "public", "'2026-01-01'", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{direct: []string{`create schema ib_other;
				create table ib_other.parent (d date primary key);
				insert into ib_other.parent values (date '2026-01-01');
				create table public.parent (d date primary key);
				insert into public.parent values (date '2026-01-01');
				create table public.child (id integer);
				insert into public.child values (11)`},
				pending: []string{"create table marker_partial_reference (a integer)",
					"alter table public.child add column d date default date " + row.literal + " references " + row.schema + ".parent (d)"}}
			if row.refused {
				input.refused = []string{"ib_other.parent", "outside public"}
			}
			outcome := rig.run(t, input)
			var bytes int64
			var rows, sum, parents, columns, keys, versions, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), `select pg_total_relation_size('public.child'),
				(select count(*) from public.child), (select sum(id) from public.child),
				(select count(*) from ib_other.parent where d = date '2026-01-01') +
					(select count(*) from public.parent where d = date '2026-01-01'),
				(select count(*) from pg_attribute where attrelid = 'public.child'::regclass and attname = 'd' and not attisdropped),
				(select count(*) from pg_constraint where conrelid = 'public.child'::regclass and contype = 'f'
					and confrelid = 'public.parent'::regclass),
				(select count(*) from schema_migrations where version >= 200),
				(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_partial_reference')`).Scan(
				&bytes, &rows, &sum, &parents, &columns, &keys, &versions, &markers); err != nil {
				t.Fatal(err)
			}
			if bytes > LargeTableBytes {
				t.Fatalf("the child occupies %d bytes, want a small-table witness at the default bound %d", bytes, LargeTableBytes)
			}
			wantColumns, wantKeys, wantVersions, wantMarkers := 1, 1, 2, 1
			if row.refused {
				wantColumns, wantKeys, wantVersions, wantMarkers = 0, 0, 0, 0
			}
			if rows != 1 || sum != 11 || parents != 2 || columns != wantColumns || keys != wantKeys || versions != wantVersions || markers != wantMarkers {
				t.Errorf("reference run left child=%d/%d parents=%d columns=%d keys=%d versions=%d markers=%d; want 1/11, 2, %d, %d, %d, %d",
					rows, sum, parents, columns, keys, versions, markers, wantColumns, wantKeys, wantVersions, wantMarkers)
			}
			outcome.check(t, input)
			if !row.refused {
				var dated int
				if err := outcome.store.Pool.QueryRow(t.Context(), `select count(*) from public.child where id = 11 and d = date '2026-01-01'`).Scan(&dated); err != nil {
					t.Fatal(err)
				}
				if dated != 1 {
					t.Errorf("the public reference left %d rows with the declared default, want 1", dated)
				}
			}
		})
	}
}

func TestGuardPublicKeywordIdentifiersApply(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, setup, text, query string
		want                     int
	}{
		{"a qualified field before public INTO", `create table ib_source ("into" integer); insert into ib_source values (7)`,
			`(select x.into k into public.created from ib_source x)`, `select sum(k) from public.created`, 7},
		{"a qualified INTO-shaped field without a creation", `create table ib_source ("into" integer); insert into ib_source values (7)`,
			`select x.into from ib_source x`, `select sum("into") from public.ib_source`, 7},
		{"an INTO-shaped result alias", "", `select 1 as into`, `select count(*) from public.things`, 100},
		{"a REFERENCES-shaped type name", `create type public."references" as enum ('kept')`,
			`create table public.created (v public.references); insert into public.created values ('kept')`,
			`select count(*) from public.created where v = 'kept'::public."references"`, 1},
		{"an AS-shaped public partition parent", `create table public."as" (id integer) partition by list (id);
			create table public.ib_two partition of public."as" for values in (2); insert into public."as" values (2)`,
			`create table public.created partition of public.as for values in (1); insert into public.created values (1)`,
			`select count(*) from pg_inherits where inhrelid = 'public.created'::regclass and inhparent = 'public."as"'::regclass`, 1},
		{"an AS-shaped type before a public reference", `create domain public."as" as date;
			create table public.parent (d date primary key); insert into public.parent values (date '2026-01-01')`,
			`create table public.created (d public.as references public.parent (d)); insert into public.created values (date '2026-01-01')`,
			`select count(*) from pg_constraint where conrelid = 'public.created'::regclass and contype = 'f' and confrelid = 'public.parent'::regclass`, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := guardRow{pending: []string{"create table marker_public_keywords (a integer)", row.text}}
			if row.setup != "" {
				input.direct = []string{row.setup}
			}
			outcome := rig.run(t, input)
			outcome.check(t, input)
			var got, markers int
			if err := outcome.store.Pool.QueryRow(t.Context(), row.query).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if err := outcome.store.Pool.QueryRow(t.Context(), `select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_public_keywords'`).Scan(&markers); err != nil {
				t.Fatal(err)
			}
			if got != row.want || markers != 1 {
				t.Errorf("public keyword form left result=%d markers=%d, want %d, 1", got, markers, row.want)
			}
			outcome.requireFilesKept(t)
		})
	}
}

func TestGuardWholePieceMovesKeepPossibleArgumentBindings(t *testing.T) {
	t.Parallel()
	const shrink = `create or replace function ib_f(ib_d) returns void language plpgsql as $f$ begin truncate ib_left; end $f$`
	const noop = `create or replace function ib_f(ib_d) returns void language plpgsql as $f$ begin null; end $f$`
	const move = `alter type ib_d rename to ib_old; create type ib_d as (a integer)`
	rig := newGuardRig(t)
	for _, layout := range []struct {
		name, first, second string
	}{
		{"definition before move in source", "if i = 1 then ", "; else " + move},
		{"move before definition in source", "if i = 2 then " + move + "; else ", ""},
	} {
		for _, shrinks := range []bool{true, false} {
			name := layout.name + "/shrinking old overload"
			definition := shrink
			if !shrinks {
				name = layout.name + "/no shrinking overload"
				definition = noop
			}
			t.Run(name, func(t *testing.T) {
				body := "do $d$ declare i integer; begin for i in 1..2 loop " + layout.first + definition + layout.second + "; end if; end loop; end $d$"
				input := guardRow{before: []string{effectOverlap, "create type ib_d as (a integer)"}, bound: guardBelowThings,
					pending:  []string{body, noop + "; select ib_f(null::ib_old)", "alter table ib_right add column z integer generated always as (a * 2) stored"},
					admitted: pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, body), Reason: "the loop defines an overload before moving and recreating its argument type"}}}
				if !shrinks {
					input.refused = []string{"ib_right", "add column z"}
				}
				outcome := rig.run(t, input)
				var rows, columns, versions, oldBindings, newBindings int
				var oldType, newType bool
				if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from public.things),
					(select count(*) from pg_attribute where attrelid in ('public.ib_right'::regclass, 'public.things'::regclass)
						and attname = 'z' and attgenerated = 's' and not attisdropped),
					(select count(*) from schema_migrations where version >= 200),
					(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_f'
						and pronargs = 1 and proargtypes[0] = to_regtype('public.ib_old')::oid),
					(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_f'
						and pronargs = 1 and proargtypes[0] = to_regtype('public.ib_d')::oid),
					to_regtype('public.ib_old') is not null, to_regtype('public.ib_d') is not null`).Scan(
					&rows, &columns, &versions, &oldBindings, &newBindings, &oldType, &newType); err != nil {
					t.Fatal(err)
				}
				wantRows, wantColumns, wantVersions, wantBindings := 100, 0, 0, 0
				if shrinks {
					wantRows, wantColumns, wantVersions, wantBindings = 0, 2, 3, 1
				}
				if rows != wantRows || columns != wantColumns || versions != wantVersions || oldBindings != wantBindings || newBindings != wantBindings || oldType != shrinks || !newType {
					t.Errorf("loop left rows=%d columns=%d versions=%d old/new bindings=%d/%d old/new types=%t/%t; want %d, %d, %d, %d/%d, %t/true",
						rows, columns, versions, oldBindings, newBindings, oldType, newType,
						wantRows, wantColumns, wantVersions, wantBindings, wantBindings, shrinks)
				}
				outcome.check(t, input)
			})
		}
	}
}

func TestGuardUnchangedArgumentBindingAllowsDeterministicReplacement(t *testing.T) {
	t.Parallel()
	const body = `do $d$ begin
		create or replace function ib_f(ib_d) returns void language plpgsql as $f$ begin truncate ib_left; end $f$;
	end $d$`
	input := guardRow{before: []string{effectOverlap, "create type ib_d as (a integer)"}, bound: guardBelowThings,
		pending: []string{body, `create or replace function ib_f(ib_d) returns void language plpgsql as $f$ begin null; end $f$; select ib_f(null::ib_d)`,
			"alter table ib_right add column z integer generated always as (a * 2) stored"},
		admitted: pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, body), Reason: "the later top-level definition replaces an overload whose argument type has not moved"}},
		refused:  []string{"ib_right", "add column z"}}
	outcome := newGuardRig(t).run(t, input)
	var rows, columns, functions int
	if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from public.things),
		(select count(*) from pg_attribute where attrelid in ('public.ib_right'::regclass, 'public.things'::regclass) and attname = 'z' and not attisdropped),
		(select count(*) from pg_proc where pronamespace = 'public'::regnamespace and proname = 'ib_f')`).Scan(&rows, &columns, &functions); err != nil {
		t.Fatal(err)
	}
	if rows != 100 || columns != 0 || functions != 0 {
		t.Errorf("unchanged-binding refusal left rows=%d columns=%d functions=%d; want 100, 0, 0", rows, columns, functions)
	}
	outcome.check(t, input)
}
