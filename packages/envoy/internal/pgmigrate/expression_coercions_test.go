package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestStatementLocksTraversesEffectiveCoercions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table sink(id integer, note text);
		create type token as enum ('x'); create domain integer_domain as integer;
		create type token_a as enum ('x'); create type token_b as enum ('x');
		create table source(id integer, note text, nums integer[], tokens token[], d integer_domain, a token_a, b token_b);
		create function integer_token(integer) returns token language plpgsql as $$ begin update sink set note='effect'; return 'x'::token; end $$;
		create cast (integer as token) with function integer_token(integer) as implicit;
		create function consume_token(token) returns text language sql as $$ select 'safe'::text $$;
		create function a_to_b(token_a) returns token_b language plpgsql as $$ begin update sink set note='effect'; return 'x'::token_b; end $$;
		create cast (token_a as token_b) with function a_to_b(token_a) as implicit;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
	}{
		{"implicit_argument", `update source set note=consume_token(id)`, []string{"sink", "source"}},
		{"already_typed_argument", `update source set note=consume_token('x'::token)`, []string{"source"}},
		{"array_elements", `update source set tokens=nums::token[]`, []string{"sink", "source"}},
		{"same_array", `update source set tokens=tokens`, []string{"source"}},
		{"domain_base", `update source set note=(d::token)::text`, []string{"sink", "source"}},
		{"pure_domain_base", `update source set id=d`, []string{"source"}},
		{"common_coalesce", `update source set note=coalesce(a,b)::text`, []string{"sink", "source"}},
		{"pure_coalesce", `update source set note=coalesce(b,'x'::token_b)::text`, []string{"source"}},
		{"common_case", `update source set note=(case when id=1 then a else b end)::text`, []string{"sink", "source"}},
		{"pure_case", `update source set note=(case when id=1 then b else 'x'::token_b end)::text`, []string{"source"}},
		{"common_array", `update source set note=((array[a,b])[1])::text`, []string{"sink", "source"}},
		{"pure_array", `update source set note=((array[b,b])[1])::text`, []string{"source"}},
		{"common_values", `update source set note=v.value::text from (values('x'::token_a),('x'::token_b)) v(value)`, []string{"sink", "source"}},
		{"pure_values", `update source set note=v.value::text from (values('x'::token_b),('x'::token_b)) v(value)`, []string{"source"}},
		{"common_union", `update source set note=v.value::text from (select 'x'::token_a as value union all select 'x'::token_b) v`, []string{"sink", "source"}},
		{"pure_union", `update source set note=v.value::text from (select 'x'::token_b as value union all select 'x'::token_b) v`, []string{"source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Errorf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
		})
	}
}

func TestStatementLocksTraversesSynthesizedComparisons(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create type token as enum ('a','z');
		create table source(id integer, note text, v token); create table sink(id integer, note text);
		create function tok_eq(token,integer) returns boolean language plpgsql as $$ begin update sink set note='effect'; return true; end $$;
		create operator public.= (leftarg=token,rightarg=integer,function=tok_eq);
		create function tok_lt(token,token) returns boolean language plpgsql as $$ begin update sink set note='effect'; return false; end $$;
		create operator public.< (leftarg=token,rightarg=token,function=tok_lt);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
	}{
		{"simple_case", `update source set note=case v when 1 then 'yes' else 'no' end`, []string{"sink", "source"}},
		{"integer_case", `update source set note=case id when 1 then 'yes' else 'no' end`, []string{"source"}},
		{"not_between", `update source set note='x' where v not between 'a'::token and 'z'::token`, []string{"sink", "source"}},
		{"between_safe", `update source set note='x' where v between 'a'::token and 'z'::token`, []string{"source"}},
		{"not_between_symmetric", `update source set note='x' where v not between symmetric 'a'::token and 'z'::token`, []string{"sink", "source"}},
		{"integer_not_between", `update source set note='x' where id not between 1 and 2`, []string{"source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Errorf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
		})
	}
}

func TestStatementLocksUsesLocallyDeclaredExpressionTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create type token as enum ('a'); create table source(id integer, note text); create table sink(id integer, note text);
		create function eq_ii(integer,integer) returns boolean language sql as $$ select true $$;
		create operator public.=== (leftarg=integer,rightarg=integer,function=eq_ii);
		create function eq_ti(token,integer) returns boolean language plpgsql as $$ begin update sink set note='effect'; return true; end $$;
		create operator public.=== (leftarg=token,rightarg=integer,function=eq_ti);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, prefix string
		writes       []string
	}{
		{"added_token", `alter table source add column value token;`, []string{"sink", "source"}},
		{"added_integer", `alter table source add column value integer;`, []string{"source"}},
		{"rollback_type", `alter table source add column value integer; savepoint s; alter table source alter column value type token using 'a'::token; rollback to s;`, []string{"source"}},
		{"unresolved_type", `alter table source add column value missing_type;`, []string{"sink", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.prefix+`update source set note='x' where value operator(public.===) 1`, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if tc.name == "unresolved_type" {
				if !slices.Contains(last.RowEffects.Writes, "sink") && len(last.Reasons) == 0 {
					t.Errorf("unresolved column silently chose integer overload: %+v", last)
				}
				return
			}
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Errorf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
		})
	}
}
