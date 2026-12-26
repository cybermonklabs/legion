package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestReadersKeepCanonicalSchemaComponents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create schema other;create table public."a.b"(id integer);create table other.same(id integer);create table public.same(id integer);set quote_all_identifiers=on;set search_path=other,public,pg_catalog`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`select * from public."a.b"`, []string{`"a.b"`}},
		{`select * from other.same`, []string{"other.same"}},
		{`select * from public.same`, []string{"same"}},
		{`select * from pg_catalog.pg_database`, []string{"pg_catalog.pg_database"}},
		{`select * from pg_database`, []string{"pg_catalog.pg_database"}},
	} {
		reading, err := RelationsRead(ctx, conn, tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(reading.Relations, tc.want) || len(reading.Reasons) != 0 {
			t.Errorf("%s: reading=%+v, want %v", tc.sql, reading, tc.want)
		}
	}
}

func TestStatementLocksRestoresBlockLocalTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text);create table sink(note text);
		create function pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function pick(text) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$;
		create function nested_safe() returns trigger language plpgsql as $fn$
		declare id integer:=1;
		begin
			declare id text:='x';
			begin
				perform length(id);
			end;
			new.note:=pick(id);
			return new;
		end $fn$;
		create function nested_effect() returns trigger language plpgsql as $fn$
		declare id integer:=1;
		begin
			declare id text:='x';
			begin
				new.note:=pick(id);
			end;
			return new;
		end $fn$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		routine string
		sink    bool
	}{{"nested_safe", false}, {"nested_effect", true}} {
		last := repairStatement(t, conn, `create trigger chosen before update on source for each row execute function `+tc.routine+`();update source set note='x'`)
		if slices.Contains(last.RowEffects.Writes, "sink") != tc.sink || len(last.Reasons) != 0 {
			t.Errorf("%s: effects=%+v reasons=%v", tc.routine, last.RowEffects, last.Reasons)
		}
	}
}
