package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestStatementLocksKeepsSameLineBlockScopes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text);create table sink(note text);
		create function text_effect(integer) returns text language sql as $$ select 'safe'::text $$;
		create function text_effect(text) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$;
		create function integer_effect(text) returns text language sql as $$ select 'safe'::text $$;
		create function integer_effect(integer) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		sink       bool
	}{
		{"inner_text_writes", `declare id integer:=1;begin declare id text:='x';begin new.note:=text_effect(id);end;return new;end`, true},
		{"outer_integer_restored", `declare id integer:=1;begin declare id text:='x';begin perform length(id);end;new.note:=text_effect(id);return new;end`, false},
		{"inner_integer_pure", `declare id text:='x';begin declare id integer:=1;begin new.note:=text_effect(id);end;return new;end`, false},
		{"outer_text_restored", `declare id text:='x';begin declare id integer:=1;begin perform abs(id);end;new.note:=text_effect(id);return new;end`, true},
		{"inner_integer_writes", `declare id text:='x';begin declare id integer:=1;begin new.note:=integer_effect(id);end;return new;end`, true},
		{"outer_text_pure", `declare id text:='x';begin declare id integer:=1;begin perform abs(id);end;new.note:=integer_effect(id);return new;end`, false},
		{"inner_text_pure", `declare id integer:=1;begin declare id text:='x';begin new.note:=integer_effect(id);end;return new;end`, false},
		{"outer_integer_writes", `declare id integer:=1;begin declare id text:='x';begin perform length(id);end;new.note:=integer_effect(id);return new;end`, true},
		{"initializer_sees_outer_integer", `declare id integer:=1;begin declare id text:=text_effect(id);begin perform length(id);end;return new;end`, false},
		{"initializer_sees_outer_text", `declare id text:='x';begin declare id text:=text_effect(id);begin perform length(id);end;return new;end`, true},
		{"identical_sibling_declarations", `begin declare id integer:=1;begin declare value text:=text_effect(id);begin perform length(value);end;end;declare id text:='x';begin declare value text:=text_effect(id);begin perform length(value);end;end;return new;end`, true},
		{"identical_siblings_pure", `begin declare id integer:=1;begin declare value text:=text_effect(id);begin perform length(value);end;end;declare id integer:=1;begin declare value text:=text_effect(id);begin perform length(value);end;end;return new;end`, false},
		{"opaque_tokens_in_strings", `declare id integer:=1;begin declare id text:=E'begin;\\nend';begin perform length($quoted$declare id text;begin end$quoted$);end;new.note:=text_effect(id);return new;end`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, layout := range []struct{ name, body string }{
				{"one_line", tc.body},
				{"multiline", strings.ReplaceAll(tc.body, ";", ";\n")},
			} {
				t.Run(layout.name, func(t *testing.T) {
					sql := `create function chosen() returns trigger language plpgsql as $body$` + layout.body + `$body$;create trigger chosen before update on source for each row execute function chosen();update source set note='x'`
					last := repairStatement(t, conn, sql)
					want := []string{"source"}
					if tc.sink {
						want = []string{"sink", "source"}
					}
					if !slices.Equal(last.RowEffects.Writes, want) || len(last.Reasons) != 0 {
						t.Errorf("effects=%+v reasons=%v; want writes=%v", last.RowEffects, last.Reasons, want)
					}
					checkBodyScopePostgres(t, conn, sql, tc.sink)
				})
			}
		})
	}
}

func TestStatementLocksKeepsLabeledLoopScopes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create table source(id integer,note text);create table sink(note text);
		create function pick(integer) returns text language sql as $$ select 'safe'::text $$;
		create function pick(text) returns text language plpgsql as $$ begin update sink set note='effect';return 'x';end $$;
		create function bound(integer) returns integer language sql as $$ select 1 $$;
		create function bound(text) returns integer language plpgsql as $$ begin update sink set note='effect';return 1;end $$;
		create function parameter(id text) returns text language plpgsql as $$ begin return pick(id);end $$`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		sink       bool
	}{
		{"qualified_outer_integer", `<<outside>>declare id integer:=1;begin <<inside>>declare id text:='x';begin new.note:=pick(outside.id);end inside;return new;end outside`, false},
		{"qualified_inner_text", `<<outside>>declare id integer:=1;begin <<inside>>declare id text:='x';begin new.note:=pick(inside.id);end inside;return new;end outside`, true},
		{"qualified_outer_text", `<<outside>>declare id text:='x';begin <<inside>>declare id integer:=1;begin new.note:=pick(outside.id);end inside;return new;end outside`, true},
		{"qualified_inner_integer", `<<outside>>declare id text:='x';begin <<inside>>declare id integer:=1;begin new.note:=pick(inside.id);end inside;return new;end outside`, false},
		{"loop_integer_is_local", `declare id text:='x';begin <<counter>>for id in 1..1 loop new.note:=pick(counter.id);end loop counter;return new;end`, false},
		{"loop_restores_outer_text", `declare id text:='x';begin for id in 1..1 loop perform abs(id);end loop;new.note:=pick(id);return new;end`, true},
		{"bounds_see_outer_text", `declare id text:='x';begin for id in bound(id)..1 loop perform abs(id);end loop;return new;end`, true},
		{"bounds_see_outer_integer", `declare id integer:=1;begin for id in bound(id)..1 loop perform abs(id);end loop;return new;end`, false},
		{"nested_loop_restores_local_integer", `declare id text:='x';begin for id in 1..1 loop declare id text:='x';begin perform length(id);end;new.note:=pick(id);end loop;return new;end`, false},
		{"callee_parameter_not_trigger_column", `declare id text:='x';begin new.note:=parameter(id);return new;end`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, body := range []string{tc.body, strings.ReplaceAll(tc.body, ";", ";\n")} {
				sql := `create function chosen() returns trigger language plpgsql as $body$` + body + `$body$;create trigger chosen before update on source for each row execute function chosen();update source set note='x'`
				last := repairStatement(t, conn, sql)
				want := []string{"source"}
				if tc.sink {
					want = []string{"sink", "source"}
				}
				if !slices.Equal(last.RowEffects.Writes, want) || len(last.Reasons) != 0 {
					t.Errorf("%s: effects=%+v reasons=%v; want writes=%v", body, last.RowEffects, last.Reasons, want)
				}
				checkBodyScopePostgres(t, conn, sql, tc.sink)
			}
		})
	}
}

func TestStatementLocksKeepsBlockDestinationTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := lockReaderCatalog(t)
	if _, err := conn.Exec(ctx, `create type token as enum('x');create table source(id integer,note text);create table sink(note text);
		create function to_token(integer) returns token language plpgsql as $$ begin update sink set note='effect';return 'x'::token;end $$;
		create cast(integer as token) with function to_token(integer) as assignment`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		sink       bool
	}{
		{"declaration_destination_cast", `declare id integer:=1;begin declare id token:=id;begin perform id;end;return new;end`, true},
		{"declaration_integer_control", `declare id integer:=1;begin declare id integer:=id;begin perform id;end;return new;end`, false},
		{"inner_assignment_cast", `declare id integer:=1;begin declare id token:='x'::token;begin id:=new.id;end;return new;end`, true},
		{"restored_assignment_integer", `declare id integer:=1;begin declare id token:='x'::token;begin perform id;end;id:=new.id;return new;end`, false},
		{"inner_assignment_integer", `declare id token:='x'::token;begin declare id integer:=1;begin id:=new.id;end;return new;end`, false},
		{"restored_assignment_cast", `declare id token:='x'::token;begin declare id integer:=1;begin perform id;end;id:=new.id;return new;end`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, body := range []string{tc.body, strings.ReplaceAll(tc.body, ";", ";\n")} {
				sql := `create function chosen() returns trigger language plpgsql as $body$` + body + `$body$;create trigger chosen before update on source for each row execute function chosen();update source set note='x'`
				last := repairStatement(t, conn, sql)
				want := []string{"source"}
				if tc.sink {
					want = []string{"sink", "source"}
				}
				if !slices.Equal(last.RowEffects.Writes, want) || len(last.Reasons) != 0 {
					t.Errorf("%s: effects=%+v reasons=%v; want writes=%v", body, last.RowEffects, last.Reasons, want)
				}
				checkBodyScopePostgres(t, conn, sql, tc.sink)
			}
		})
	}
}

func checkBodyScopePostgres(t *testing.T, conn *pgx.Conn, sql string, want bool) {
	t.Helper()
	ctx := context.Background()
	var count int
	if err := conn.QueryRow(ctx, `select count(*) from sink`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("static analysis changed sink: %d rows", count)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into source(id,note) values(1,'before');insert into sink values('before');`+sql); err != nil {
		t.Fatal(err)
	}
	var changed bool
	if err := tx.QueryRow(ctx, `select note='effect' from sink`).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if changed != want {
		t.Errorf("PostgreSQL sink changed=%t; want %t", changed, want)
	}
}

func TestLockBodyKeepsOriginalFragments(t *testing.T) {
	t.Parallel()
	const query = `new.note := 'first'
		'second' || E'\n' || $literal$declare id text; begin end$literal$`
	body, err := parseLockBody(`create function chosen() returns trigger language plpgsql as $body$declare id integer:=1;begin declare id text:='x';begin perform length(id);end;` + query + `;return new;end$body$`)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT new.note ,  'first'\n\t\t'second' || E'\\n' || $literal$declare id text; begin end$literal$"
	found := false
	for _, statement := range body.statements {
		if statement.assignment {
			found = true
			if statement.text != want {
				t.Errorf("assignment fragment=%q; want %q", statement.text, want)
			}
		}
	}
	if !found {
		t.Fatal("assignment fragment missing")
	}
	if _, err := parseLockBody(`create function broken() returns void language plpgsql as $body$declare id integer;begin id := ;end$body$`); err == nil {
		t.Fatal("malformed assignment was accepted")
	}
}
