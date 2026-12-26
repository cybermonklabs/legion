package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestReadersResolveCatalogOperatorsWithModeledImplicitCasts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create type token as enum ('x');
		create table source(id integer, note text);
		create table cast_sink(id integer);
		create table operator_sink(id integer);
		create table catalog_sink(id integer);
		create function integer_token(integer) returns token language plpgsql as $$
		begin insert into cast_sink values(1); return 'x'::token; end $$;
		create function compare_token(token,integer) returns boolean language plpgsql as $$
		begin insert into operator_sink values(1); return true; end $$;
		create function compare_bigint(bigint,bigint) returns boolean language sql as $$ select true $$;
		create function compare_integer(integer,integer) returns boolean language sql as $$ select true $$;
		create function compare_float(double precision,integer) returns boolean language sql as $$ select true $$;
		create function compare_right(integer,token) returns boolean language plpgsql as $$
		begin insert into operator_sink values(1); return true; end $$;
		create operator public.=== (leftarg=token,rightarg=integer,function=compare_token);
		create operator public.=== (leftarg=bigint,rightarg=bigint,function=compare_bigint);
		create operator public.===== (leftarg=integer,rightarg=token,function=compare_right);
		create operator public.===== (leftarg=bigint,rightarg=bigint,function=compare_bigint);
		create function compare_array(token[],integer) returns boolean language plpgsql as $$
		begin insert into operator_sink values(1); return true; end $$;
		create operator public.====== (leftarg=token[],rightarg=integer,function=compare_array);
		create function compare_bigint_array(bigint[],bigint) returns boolean language sql as $$ select true $$;
		create operator public.====== (leftarg=bigint[],rightarg=bigint,function=compare_bigint_array);
		create schema first;
		create function first.compare_token(token,integer) returns boolean language plpgsql as $$ begin return true; end $$;
		create operator first.=== (leftarg=token,rightarg=integer,function=first.compare_token);
		create function first.catalog_equal(pg_catalog.oid,pg_catalog.regclass) returns boolean language plpgsql as $$
		begin insert into public.catalog_sink values(1); return $1 OPERATOR(pg_catalog.=) $2::pg_catalog.oid; end $$;
		create operator first.= (leftarg=pg_catalog.oid,rightarg=pg_catalog.regclass,function=first.catalog_equal);
		set search_path=first,public,pg_catalog;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, before, prefix, expression string
		writes                           []string
		castRows, operatorRows           int
	}{
		{name: "new_implicit", prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "new_implicit_right", prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, expression: `id operator(public.=====) id`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "new_implicit_array_element", prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, expression: `array[id] operator(public.======) id`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "absent", writes: []string{"source"}},
		{name: "assignment_only", prefix: `create cast(integer as token) with function integer_token(integer) as assignment;`, writes: []string{"source"}},
		{name: "explicit_only", prefix: `create cast(integer as token) with function integer_token(integer);`, writes: []string{"source"}},
		{name: "dropped_new_cast", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; drop cast(integer as token);`, writes: []string{"source"}},
		{name: "rolled_back_new_cast", prefix: `savepoint s; create cast(integer as token) with function integer_token(integer) as implicit; rollback to s;`, writes: []string{"source"}},
		{name: "restored_new_cast", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; savepoint s; drop cast(integer as token); rollback to s;`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "dropped_operator", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; drop operator public.===(token,integer);`, writes: []string{"source"}},
		{name: "restored_operator", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; savepoint s; drop operator public.===(token,integer); rollback to s;`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "catalog_cast", before: `create cast(integer as token) with function integer_token(integer) as implicit;`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "dropped_catalog_cast", before: `create cast(integer as token) with function integer_token(integer) as implicit;`, prefix: `drop cast(integer as token);`, writes: []string{"source"}},
		{name: "restored_catalog_cast", before: `create cast(integer as token) with function integer_token(integer) as implicit;`, prefix: `savepoint s; drop cast(integer as token); rollback to s;`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "assignment_replaces_implicit", before: `create cast(integer as token) with function integer_token(integer) as implicit;`, prefix: `drop cast(integer as token); create cast(integer as token) with function integer_token(integer) as assignment;`, writes: []string{"source"}},
		{name: "explicit_replaces_implicit", before: `create cast(integer as token) with function integer_token(integer) as implicit;`, prefix: `drop cast(integer as token); create cast(integer as token) with function integer_token(integer);`, writes: []string{"source"}},
		{name: "exact_pure_operator", before: `create operator public.=== (leftarg=integer,rightarg=integer,function=compare_integer);`, prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, writes: []string{"source"}},
		{name: "preferred_pure_operator", before: `create operator public.=== (leftarg=double precision,rightarg=integer,function=compare_float);`, prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, writes: []string{"source"}},
		{name: "visible_pure_operator", prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, expression: `id === id`, writes: []string{"cast_sink", "source"}, castRows: 1},
		{name: "dropped_visible_operator", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; drop operator first.===(token,integer);`, expression: `id === id`, writes: []string{"cast_sink", "operator_sink", "source"}, castRows: 1, operatorRows: 1},
		{name: "restored_visible_operator", prefix: `create cast(integer as token) with function integer_token(integer) as implicit; savepoint s; drop operator first.===(token,integer); rollback to s;`, expression: `id === id`, writes: []string{"cast_sink", "source"}, castRows: 1},
		{name: "new_visible_operator", before: `create operator public.==== (leftarg=token,rightarg=integer,function=compare_token);`, prefix: `create cast(integer as token) with function integer_token(integer) as implicit; create operator first.==== (leftarg=token,rightarg=integer,function=first.compare_token);`, expression: `id ==== id`, writes: []string{"cast_sink", "source"}, castRows: 1},
		{name: "unknown_literal_exact", before: `create operator public.=== (leftarg=integer,rightarg=integer,function=compare_integer);`, prefix: `create cast(integer as token) with function integer_token(integer) as implicit;`, expression: `id operator(public.===) '1'`, writes: []string{"source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if tc.before != "" {
				if _, err := tx.Exec(ctx, tc.before); err != nil {
					t.Fatal(err)
				}
			}
			expression := tc.expression
			if expression == "" {
				expression = `id operator(public.===) id`
			}
			sql := tc.prefix + `update source set note='changed' where ` + expression
			statements, err := StatementLocks(ctx, tx, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Errorf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
			reading, err := RelationsRead(ctx, tx, sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.writes) || len(reading.Reasons) != 0 {
				t.Errorf("relations=%v reasons=%v, want %v without fallback", reading.Relations, reading.Reasons, tc.writes)
			}
			var sourceRows, castRows, operatorRows, catalogRows, casts int
			if err := tx.QueryRow(ctx, `select
				(select count(*) from source), (select count(*) from cast_sink),
				(select count(*) from operator_sink), (select count(*) from catalog_sink),
				(select count(*) from pg_catalog.pg_cast where castsource OPERATOR(pg_catalog.=) 'integer'::pg_catalog.regtype::pg_catalog.oid
				and casttarget OPERATOR(pg_catalog.=) 'token'::pg_catalog.regtype::pg_catalog.oid)`).Scan(&sourceRows, &castRows, &operatorRows, &catalogRows, &casts); err != nil {
				t.Fatal(err)
			}
			wantCasts := 0
			if tc.before == `create cast(integer as token) with function integer_token(integer) as implicit;` {
				wantCasts = 1
			}
			if sourceRows != 0 || castRows != 0 || operatorRows != 0 || catalogRows != 0 || casts != wantCasts {
				t.Fatalf("readers changed the database: source=%d cast=%d operator=%d catalog=%d casts=%d, want only %d preexisting casts", sourceRows, castRows, operatorRows, catalogRows, casts, wantCasts)
			}
			if _, err := tx.Exec(ctx, `insert into source values(1,'before')`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			var note string
			if err := tx.QueryRow(ctx, `select (select count(*) from cast_sink), (select count(*) from operator_sink), note from source`).Scan(&castRows, &operatorRows, &note); err != nil {
				t.Fatal(err)
			}
			if castRows != tc.castRows || operatorRows != tc.operatorRows || note != "changed" {
				t.Errorf("PostgreSQL cast=%d operator=%d note=%q, want cast=%d operator=%d note=changed", castRows, operatorRows, note, tc.castRows, tc.operatorRows)
			}
		})
	}
}

func TestReadersKeepUnknownModeledOperatorOperandsConservative(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create type token as enum ('x'); create table source(id integer); create table sink(id integer);
		create function integer_token(integer) returns token language sql as $$ select 'x'::token $$;
		create function compare_token(token,integer) returns boolean language plpgsql as $$ begin insert into sink values(1); return true; end $$;
		create function compare_bigint(bigint,bigint) returns boolean language sql as $$ select true $$;
		create operator public.=== (leftarg=token,rightarg=integer,function=compare_token);
		create operator public.=== (leftarg=bigint,rightarg=bigint,function=compare_bigint);
	`); err != nil {
		t.Fatal(err)
	}
	sql := `create cast(integer as token) with function integer_token(integer) as implicit; select missing operator(public.===) id from source`
	last := repairStatement(t, conn, sql)
	if len(last.Reasons) == 0 || !slices.Contains(last.RowEffects.Writes, "sink") {
		t.Errorf("unknown operand lost conservative effects: %+v", last)
	}
	reading, err := RelationsRead(ctx, conn, sql)
	if err != nil {
		t.Fatal(err)
	}
	if len(reading.Reasons) == 0 || !slices.Equal(reading.Relations, []string{"sink", "source"}) {
		t.Errorf("unknown operand reading=%+v, want sink and source with fallback", reading)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, sql); err == nil {
		t.Fatal("PostgreSQL accepted the missing operand")
	}
}
