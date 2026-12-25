package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestRelationsReadKeepsStandaloneTransactionControlsRelationless(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id int); create table untouched(id int)`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`begin`, `begin isolation level repeatable read read only`, `commit`, `rollback`} {
		t.Run(sql, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(reading.Relations) != 0 || len(reading.Reasons) != 0 {
				t.Errorf("standalone control reads %+v, want no relations or reasons", reading)
			}
		})
	}
	for _, sql := range []string{`commit; lock table source in access exclusive mode`, `rollback to missing; lock table source in access exclusive mode`} {
		statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		last := statements[len(statements)-1]
		if last.Timeout.Known || len(last.Reasons) == 0 {
			t.Errorf("later request after unsupported state remained precise: %+v", last)
		}
	}
}

func TestStatementLocksScopesCapturedExpressionTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id int, note text, payload jsonb);
		create table sink(id int);
		create type unrelated_token as enum ('x');
		create function unrelated_equal(unrelated_token,unrelated_token) returns boolean language plpgsql as $$
		begin insert into sink values(1); return true; end $$;
		create operator public.= (leftarg=unrelated_token,rightarg=unrelated_token,function=unrelated_equal);
		create function unrelated_cast(integer) returns unrelated_token language plpgsql as $$
		begin insert into sink values(1); return 'x'; end $$;
		create cast (integer as unrelated_token) with function unrelated_cast(integer) as assignment;
		create function custom_equal(integer,integer) returns boolean language plpgsql as $$
		begin insert into sink values(1); return $1=$2; end $$;
		create operator public.=== (leftarg=integer,rightarg=integer,function=custom_equal);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		relations []string
		writes    []string
	}{
		{"heterogeneous_jsonb_text", `select payload->>'kind', payload->'item', payload ? 'kind' from source`, []string{"source"}, nil},
		{"heterogeneous_jsonb_integer", `select payload->0, payload->>0 from source`, []string{"source"}, nil},
		{"typed_parameter", `select * from source where note=$1::text`, []string{"source"}, nil},
		{"inferred_parameter", `select * from source where note=$1`, []string{"source"}, nil},
		{"jsonb_parameter", `select $1::jsonb->>'kind', $1::jsonb ? 'kind'`, nil, nil},
		{"cte_column", `with picked as (select note,payload from source) select payload->>'kind' from picked where note=$1`, []string{"source"}, nil},
		{"derived_column", `select d.note from (select note from source) d where d.note=$1`, []string{"source"}, nil},
		{"values_columns", `select s.note from (values($1::text,$2::jsonb)) s(note,payload) where s.note='' and s.payload ? 'kind'`, nil, nil},
		{"recursive_columns", `with recursive picked(id,note) as (select id,note from source union all select id+1,note from picked where id<2) select note from picked where note=$1`, []string{"source"}, nil},
		{"scope_shadowing", `select s.note from source s where exists(select 1 from (values($1::text)) s(note) where s.note='x')`, []string{"source"}, nil},
		{"coalesce_result", `with picked as(select coalesce(payload,'{}'::jsonb) as doc from source) select doc->>'kind' from picked`, []string{"source"}, nil},
		{"case_result", `select (case when id>0 then payload else '{}'::jsonb end)->>'kind' from source`, []string{"source"}, nil},
		{"custom_operator_through_cte", `with picked as(select id from source) select picked.id operator(public.===) 1 from picked`, []string{"sink", "source"}, []string{"sink"}},
		{"selected_custom_overload", `select 'x'::unrelated_token = 'x'::unrelated_token`, []string{"sink"}, []string{"sink"}},
		{"selected_custom_cast", `select id::unrelated_token from source`, []string{"sink", "source"}, []string{"sink"}},
		{"range_bound", `select lower(int8range(1,10))=1`, nil, nil},
		{"select_distinct", `select distinct id from source`, []string{"source"}, nil},
		{"select_distinct_on", `select distinct on (id) id, note from source order by id, note`, []string{"source"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reading, err := RelationsRead(ctx, conn, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reading.Relations, tc.relations) || len(reading.Reasons) != 0 {
				t.Errorf("reading=%+v, want relations=%v without fallback", reading, tc.relations)
			}
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) {
				t.Errorf("row writes=%v, want %v", last.RowEffects.Writes, tc.writes)
			}
		})
	}
}
