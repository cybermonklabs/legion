package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestStatementLocksSelectsEffectiveRoutineOverloads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer, note text);
		create table sink(id integer, note text);
		insert into source values(1,'before'); insert into sink values(1,'before');
		create function picked(integer) returns text language sql as $$ select 'safe'::text $$;
		create function picked(text) returns text language plpgsql as $$ begin update sink set note='effect'; return 'effect'; end $$;
		create function forward_integer(n integer) returns text language sql as $$ select picked(n) $$;
		create function forward_text(text) returns text language sql as $$ select picked($1) $$;
		create function typed_pick(text) returns integer language sql as $$ select 1 $$;
		create function typed_pick(integer) returns text language sql as $$ select 'other'::text $$;
		create function consume_pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function consume_pick(text) returns text language plpgsql as $$ begin update sink set note='effect'; return 'effect'; end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, call, result string
		writes             []string
	}{
		{"integer_exact", `picked(1)`, "safe", []string{"source"}},
		{"text_exact", `picked('x'::text)`, "effect", []string{"sink", "source"}},
		{"unknown_literal", `picked('x')`, "effect", []string{"sink", "source"}},
		{"unknown_result_type", `consume_pick(typed_pick('x'))`, "safe", []string{"source"}},
		{"column_exact", `picked(id)`, "safe", []string{"source"}},
		{"declared_named_parameter", `forward_integer(1)`, "safe", []string{"source"}},
		{"declared_positional_parameter", `forward_text('x')`, "effect", []string{"sink", "source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := `update source set note=` + tc.call
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Fatalf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			var source, sink string
			if err := tx.QueryRow(ctx, `select source.note,sink.note from source cross join sink`).Scan(&source, &sink); err != nil {
				t.Fatal(err)
			}
			wantSink := "before"
			if slices.Contains(tc.writes, "sink") {
				wantSink = "effect"
			}
			if source != tc.result || sink != wantSink {
				t.Errorf("PostgreSQL source=%q sink=%q, want %q %q", source, sink, tc.result, wantSink)
			}
		})
	}
	for _, tc := range []struct {
		name, sql string
		writes    []string
	}{
		{"captured_typed", `update source set note=picked($1::integer)`, []string{"source"}},
		{"captured_untyped", `update source set note=picked($1)`, []string{"sink", "source"}},
		{"local_overloads", `create function local_pick(integer) returns text language sql as $$ select 'safe'::text $$; create function local_pick(text) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=local_pick(id)`, []string{"source"}},
		{"local_writing_overload", `create function local_pick(integer) returns text language sql as $$ select 'safe'::text $$; create function local_pick(text) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=local_pick(note)`, []string{"sink", "source"}},
		{"local_unknown_safe", `create function local_pick(text) returns text language sql as $$ select 'safe'::text $$; create function local_pick(integer) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=local_pick('x')`, []string{"source"}},
		{"local_unknown_effect", `create function local_pick(integer) returns text language sql as $$ select 'safe'::text $$; create function local_pick(text) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=local_pick('x')`, []string{"sink", "source"}},
		{"qualified_local_unknown_safe", `create function public.local_pick(text) returns text language sql as $$ select 'safe'::text $$; create function public.local_pick(integer) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=public.local_pick('x')`, []string{"source"}},
		{"replacement_safe", `create or replace function picked(integer) returns text language sql as $$ select 'replaced'::text $$; update source set note=picked(id)`, []string{"source"}},
		{"replacement_effect", `create or replace function picked(integer) returns text language sql as $$ update sink set note='effect' returning note $$; update source set note=picked(id)`, []string{"sink", "source"}},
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

func TestStatementLocksMapsNamedArgumentsBeforeDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer, note text); create table sink(id integer, note text);
		insert into source values(1,'before'); insert into sink values(1,'before');
		create function argument_effect() returns text language plpgsql as $$ begin update sink set note='effect'; return 'default'; end $$;
		create function supplied(a text default argument_effect(), b text default 'safe') returns text language sql as $$ select a $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, call, value, sink string
		writes                  []string
	}{
		{"omitted_earlier", `supplied(b => 'given')`, "default", "effect", []string{"sink", "source"}},
		{"supplied_earlier", `supplied(a => 'given')`, "given", "before", []string{"source"}},
		{"reordered_all", `supplied(b => 'later', a => 'given')`, "given", "before", []string{"source"}},
		{"mixed_all", `supplied('given', b => 'later')`, "given", "before", []string{"source"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := `update source set note=` + tc.call
			statements, err := StatementLocks(ctx, conn, sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if !slices.Equal(last.RowEffects.Writes, tc.writes) || len(last.Reasons) != 0 {
				t.Fatalf("writes=%v reasons=%v, want %v without fallback", last.RowEffects.Writes, last.Reasons, tc.writes)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			var value, sink string
			if err := tx.QueryRow(ctx, `select source.note,sink.note from source cross join sink`).Scan(&value, &sink); err != nil {
				t.Fatal(err)
			}
			if value != tc.value || sink != tc.sink {
				t.Errorf("PostgreSQL value=%q sink=%q, want %q %q", value, sink, tc.value, tc.sink)
			}
		})
	}
	for _, call := range []string{`supplied(missing => 'x')`, `supplied(a => 'x', a => 'y')`} {
		statements, err := StatementLocks(ctx, conn, `update source set note=`+call, LockTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if len(statements[len(statements)-1].Reasons) == 0 {
			t.Errorf("invalid call %s was resolved without a reason", call)
		}
	}
}
