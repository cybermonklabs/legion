package pgmigrate

import (
	"context"
	"slices"
	"testing"
)

func TestStatementLocksResolvesCallProcedures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table sink(note text);
		insert into sink values('before');
		create procedure writing_procedure() language plpgsql as $$ begin update sink set note='effect'; end $$;
		create procedure safe_procedure() language plpgsql as $$ begin null; end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, note string
		writes          []string
	}{
		{"writing", `call writing_procedure()`, "effect", []string{"sink"}},
		{"safe", `call safe_procedure()`, "before", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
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
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var note string
			if err := tx.QueryRow(ctx, `select note from sink`).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if note != tc.note {
				t.Errorf("PostgreSQL sink=%q, want %q", note, tc.note)
			}
		})
	}
}

func TestStatementLocksReportsUnvisitedDeferredCalls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table sink(note text);
		create function writing_xml(text) returns xml language plpgsql as $$
		begin update sink set note='effect'; return xmlparse(document '<a/>'); end $$;
	`); err != nil {
		t.Fatal(err)
	}
	statements, err := StatementLocks(ctx, conn, `select * from xmltable('/a' passing writing_xml('<a/>') columns payload text path 'text()')`, LockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	last := statements[len(statements)-1]
	if !slices.Contains(last.Reasons, "unresolved expression call writing_xml") {
		t.Errorf("unvisited call reasons=%v, want an explicit unresolved-expression reason", last.Reasons)
	}
	if !slices.Contains(last.RowEffects.Writes, "sink") {
		t.Errorf("unvisited call lost conservative sink coverage: %+v", last)
	}
}

func TestStatementLocksKeepsNullifValueTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer, note text); create table sink(note text);
		insert into source values(1,'before'); insert into sink values('before');
		create function picked(integer) returns text language sql as $$ select 'safe'::text $$;
		create function picked(text) returns text language plpgsql as $$ begin update sink set note='effect'; return 'effect'; end $$;
		create function picked(numeric) returns text language plpgsql as $$ begin update sink set note='effect'; return 'effect'; end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, call, source, sink string
		writes                   []string
	}{
		{"integer_value", `picked(nullif(id,0))`, "safe", "before", []string{"source"}},
		{"text_value", `picked(nullif(note,''))`, "effect", "effect", []string{"sink", "source"}},
		{"unknown_left_text", `picked(nullif('before',note))`, "effect", "effect", []string{"sink", "source"}},
		{"coerced_numeric", `picked(nullif(id,1.5))`, "effect", "effect", []string{"sink", "source"}},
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
			if source != tc.source || sink != tc.sink {
				t.Errorf("PostgreSQL source=%q sink=%q, want %q %q", source, sink, tc.source, tc.sink)
			}
		})
	}
}

func TestStatementLocksKeepsUnresolvedBodyAndRowTypesConservative(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `
		create table source(id integer); create table sink(note text);
		create function equal_integer(integer,integer) returns boolean language sql as $$ select true $$;
		create operator public.=== (leftarg=integer,rightarg=integer,function=equal_integer);
		create function equal_row(source,integer) returns boolean language plpgsql as $$
		begin update sink set note='effect'; return true; end $$;
		create operator public.=== (leftarg=source,rightarg=integer,function=equal_row);
		create function local_compare() returns boolean language plpgsql as $$
		declare row_value source; begin return row_value operator(public.===) 1; end $$;
		create function declared_compare(value integer) returns boolean language sql as $$
		select value operator(public.===) 1 $$;
		create type pair as (number integer); create table holder(value pair);
		create function equal_pair(pair,integer) returns boolean language sql as $$ select true $$;
		create operator public.==== (leftarg=pair,rightarg=integer,function=equal_pair);
		create function equal_number(integer,integer) returns boolean language plpgsql as $$
		begin update sink set note='effect'; return true; end $$;
		create operator public.==== (leftarg=integer,rightarg=integer,function=equal_number);
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, reason string
		writes            []string
	}{
		{"whole_row", `select s operator(public.===) 1 from source s`, "ambiguous executable operator public.===", nil},
		{"typed_column", `select s.id operator(public.===) 1 from source s`, "", nil},
		{"local_variable", `select local_compare()`, "", []string{"sink"}},
		{"declared_parameter", `select declared_compare(1)`, "", nil},
		{"composite_field", `select (h.value).number operator(public.====) 1 from holder h`, "ambiguous executable operator public.====", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := StatementLocks(ctx, conn, tc.sql, LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			last := statements[len(statements)-1]
			if tc.reason != "" {
				if !slices.Contains(last.Reasons, tc.reason) || !slices.Contains(last.RowEffects.Writes, "sink") {
					t.Errorf("unresolved type lost fallback or sink coverage: %+v", last)
				}
			} else if len(last.Reasons) != 0 || !slices.Equal(last.RowEffects.Writes, tc.writes) {
				t.Errorf("typed path effects=%+v reasons=%v, want writes=%v without fallback", last.RowEffects, last.Reasons, tc.writes)
			}
		})
	}
}
