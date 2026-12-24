package pgmigrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

// An overload's Args writes each part of a parameter type's name bare where it is a plain
// lower-case identifier, a keyword included, and otherwise in double quotes with each " doubled, as
// quote_ident writes an identifier, so a quoted name holding a dot, a quote, [], %type or a comma
// reads apart from the type syntax it looks like, every spelling of one type reads alike, and
// libpg_query's tree reads the same.
func TestReadStatementsKeepsAnOverloadsArgsApartFromTypeSyntax(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ parameters, args string }{
		{"integer[]", "int4[]"},
		{"int array", "int4[]"},
		{"pg_catalog.int4[]", "int4[]"},
		{`"int4[]"`, `"int4[]"`},
		{`public."int4[]"`, `"int4[]"`},
		{`"int4[]"[]`, `"int4[]"[]`},
		{`s."int4[]"`, `s."int4[]"`},
		{"s.b", "s.b"},
		{`"s"."b"`, "s.b"},
		{`"s.b"`, `"s.b"`},
		{`"x"".y"`, `"x"".y"`},
		{`"x""".y`, `"x""".y`},
		{"t.c%type", "t.c%type"},
		{`"t.c%type"`, `"t.c%type"`},
		{"int, text", "int4, text"},
		{`"int4, text"`, `"int4, text"`},
		{"Mixed", "mixed"},
		{`"Mixed"`, `"Mixed"`},
		{"char", "bpchar"},
		{`"char"`, "char"},
	} {
		t.Run(row.parameters, func(t *testing.T) {
			t.Parallel()
			sql := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
			f, ok := readsAsLibpgQueryDoes(t, sql)[0].(CreateFunction)
			if !ok || f.Args != row.args {
				t.Fatalf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		})
	}
}

// A table of public may bear a pg_catalog type's name, and its row type then bears it too, while an
// unqualified name reaches pg_catalog's type of that name first: public.int4 is a type apart from
// integer. An overload's Args keeps public where the last name is a pg_catalog type's, and leaves it
// out elsewhere, where the unqualified name reaches public's type, and libpg_query's tree reads the
// same.
func TestReadStatementsKeepsAPublicTypeApartFromPgCatalogsOfItsName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ parameters, args string }{
		{"integer", "int4"},
		{"int4", "int4"},
		{"pg_catalog.int4", "int4"},
		{"public.int4", "public.int4"},
		{`"public"."int4"`, "public.int4"},
		{"public.int4[]", "public.int4[]"},
		{"public._int4", "public._int4"},
		{"public.text, text", "public.text, text"},
		{"public.ib_rowt", "ib_rowt"},
		{"ib_rowt", "ib_rowt"},
		{`public."Int4"`, `"Int4"`},
	} {
		t.Run(row.parameters, func(t *testing.T) {
			t.Parallel()
			sql := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
			f, ok := readsAsLibpgQueryDoes(t, sql)[0].(CreateFunction)
			if !ok || f.Args != row.args {
				t.Fatalf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		})
	}
}

// PostgreSQL's writing of each overload (pg_get_functiondef), which the guard reads for a function
// a recorded migration defines, reads as the Args of the text that defined it: for types of
// pg_catalog, a domain whose name needs quoting, an array of it, a domain of another schema, the
// types a quoted name looks like, and the row type of a table of public named int4, each overload's
// Args its own.
func TestTheCatalogsWritingOfEachOverloadReadsAsItsTextsArgs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create schema ib_s;
		create domain "int4[]" as integer;
		create domain ib_s."int4[]" as integer;
		create domain "ib_s.b" as integer;
		create domain ib_s.b as integer;
		create domain "x"".y" as integer;
		create domain "Mixed" as integer;
		create domain "int4, text" as integer;
		create table int4 (a integer)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ parameters, args string }{
		{"integer[]", "int4[]"},
		{`"int4[]"`, `"int4[]"`},
		{`"int4[]"[]`, `"int4[]"[]`},
		{`ib_s."int4[]"`, `ib_s."int4[]"`},
		{`"ib_s.b"`, `"ib_s.b"`},
		{"ib_s.b", "ib_s.b"},
		{`"x"".y"`, `"x"".y"`},
		{`"Mixed"`, `"Mixed"`},
		{"int, text", "int4, text"},
		{`"int4, text"`, `"int4, text"`},
		{"character varying, timestamp with time zone, double precision", "varchar, timestamptz, float8"},
		{"public.int4", "public.int4"},
		{"public.int4[]", "public.int4[]"},
		{"integer, public.int4", "int4, public.int4"},
	} {
		text := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
		if _, err := conn.Exec(ctx, text); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		var written string
		if err := conn.QueryRow(ctx, "select pg_get_functiondef(to_regprocedure($1::text))", "ib_f("+row.parameters+")").Scan(&written); err != nil {
			t.Fatalf("PostgreSQL's writing of ib_f(%s): %v", row.parameters, err)
		}
		for _, sql := range []string{text, written} {
			statements, err := ReadStatements(sql)
			if err != nil {
				t.Fatalf("ReadStatements(%q): %v", sql, err)
			}
			if f, ok := statements[0].(CreateFunction); !ok || f.Args != row.args {
				t.Errorf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		}
	}
}

// A quoted name can look like other type syntax: its decoded parts, joined, read as another type's.
// DefinedBelow keeps the overload of each such type beside the other's, and FollowCalls reads both
// bodies, while a definition under another spelling of the same type replaces the one before it.
func TestDefinedBelowKeepsTheOverloadOfEachTypeAQuotedNameLooksLike(t *testing.T) {
	t.Parallel()
	both := []string{"select 10", "select 20"}
	for _, row := range []struct {
		first, second string
		bodies        []string
	}{
		{"integer[]", `"int4[]"`, both},
		{"s.b", `"s.b"`, both},
		{`"x"".y"`, `"x""".y`, both},
		{"t.c%type", `"t.c%type"`, both},
		{"int, text", `"int4, text"`, both},
		{"integer[]", "int array", []string{"select 20"}},
		{`"int4[]"`, `public."int4[]"`, []string{"select 20"}},
	} {
		t.Run(row.first+" then "+row.second, func(t *testing.T) {
			t.Parallel()
			set := []Migration{
				{Version: 10, Name: "0010_a.up.sql", SQL: "create or replace function ib_f(" + row.first + ") returns int language sql as $$ select 10 $$"},
				{Version: 20, Name: "0020_b.up.sql", SQL: "create or replace function ib_f(" + row.second + ") returns int language sql as $$ select 20 $$"},
			}
			requireDefinedBodies(t, set, 30, row.bodies)
		})
	}
}

// public.int4, the row type of a table of public named int4, is a type apart from integer, which an
// unqualified int4 reaches first; and a parameter that copies a column's type (%type) names the
// type the column has when its definition runs, so two definitions of one such Args, around a
// change of that type, define two overloads. DefinedBelow keeps each such overload beside the
// other's, and FollowCalls reads both bodies, while a definition under another spelling of the same
// type replaces the one before it.
func TestDefinedBelowKeepsTheOverloadOfAPublicTypeUnderAPgCatalogNameAndOfEachTypeCopy(t *testing.T) {
	t.Parallel()
	both := []string{"select 10", "select 20"}
	for _, row := range []struct {
		first, second string
		bodies        []string
	}{
		{"integer", "public.int4", both},
		{"public.int4", "int4", both},
		{"ib_k.n%type", "ib_k.n%type", both},
		{"integer", "public.ib_rowt", both},
		{"ib_k.n%type", "ib_k.m%type", both},
		{"public.int4", `"public"."int4"`, []string{"select 20"}},
		{"public.ib_rowt", "ib_rowt", []string{"select 20"}},
		{"pg_catalog.int4", "integer", []string{"select 20"}},
	} {
		t.Run(row.first+" then "+row.second, func(t *testing.T) {
			t.Parallel()
			set := []Migration{
				{Version: 10, Name: "0010_a.up.sql", SQL: "create or replace function ib_f(" + row.first + ") returns int language sql as $$ select 10 $$"},
				{Version: 20, Name: "0020_b.up.sql", SQL: "create or replace function ib_f(" + row.second + ") returns int language sql as $$ select 20 $$"},
			}
			requireDefinedBodies(t, set, 30, row.bodies)
		})
	}
}

// PostgreSQL binds a parameter to the type its name denotes when the definition runs, and a rename,
// a create or a drop of a type, a domain, a table, a view or a materialized view can make a name
// denote another type: the name a rename takes, or a create makes, where a schema later on the
// search_path held a type of that name, and the name a rename or a drop frees. After such a move of
// a name a definition's Args writes, or of the name of its array type, or of a name a placeholder
// stands for, the definition replaces no earlier one of the same Args, and no later one replaces it:
// DefinedBelow gives every such body, and FollowCalls reads each. PostgreSQL gives a type's array a
// free name, _ib_d_1 where _ib_d is taken, so after a move of any type name the same holds for a
// type whose own name starts with an underscore. A move of another name, a move of the name in
// another schema, a move before the first definition, a move of any name beside a function of no
// parameters, and an alter domain of a constraint, the default, not null or the owner leave the
// later definition replacing the earlier.
func TestDefinedBelowKeepsEachOverloadOfATypeNameAMoveMadeDenoteAnotherType(t *testing.T) {
	t.Parallel()
	define := func(parameters, body string) string {
		return "create or replace function ib_f(" + parameters + ") returns int language sql as $$ select " + body + " $$"
	}
	around := func(parameters, move string) []string {
		return []string{define(parameters, "10"), move, define(parameters, "20")}
	}
	both := []string{"select 10", "select 20"}
	later := []string{"select 20"}
	for _, row := range []struct {
		name       string
		migrations []string
		bodies     []string
	}{
		{"a composite type renamed and made again", around("ib_d", "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)"), both},
		{"a table renamed and made again", around("ib_d", "alter table ib_d rename to ib_d_old; create table ib_d (a integer)"), both},
		{"a domain renamed and made again", around("ib_d", "alter domain ib_d rename to ib_d_old; create domain ib_d as integer"), both},
		{"a view renamed and made again", around("ib_d", "alter view ib_d rename to ib_d_old; create view ib_d as select 1 as a"), both},
		{"a materialized view renamed", around("ib_d", "alter materialized view ib_d rename to ib_d_old"), both},
		{"the array of a composite type renamed and made again", around("ib_d[]", "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)"), both},
		{"the array type's own name of a composite type renamed and made again", around("_ib_d", "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)"), both},
		{"a quoted name renamed and made again", around(`"Ib D"`, `alter type "Ib D" rename to ib_x; create type "Ib D" as (a integer)`), both},
		{"a type of another schema, written so, renamed and made again", around("ib_s.ib_d", "alter type ib_s.ib_d rename to ib_d_old; create type ib_s.ib_d as (a integer)"), both},
		{"the table int4 of public renamed and made again", around("public.int4", "alter table int4 rename to int4_old; create table int4 (a integer)"), both},
		{"a type renamed to the name", around("ib_e", "alter type ib_d rename to ib_e"), both},
		{"a table moved to public under the name", around("ib_e", "alter table ib_s.ib_e set schema public"), both},
		{"a composite type made under the name", around("ib_e", "create type ib_e as (a integer)"), both},
		{"a table made under the name", around("ib_e", "create table ib_e (a integer)"), both},
		{"a view made under the name", around("ib_e", "create view ib_e as select 1 as a"), both},
		{"a domain made under the name", around("ib_e", "create domain ib_e as integer"), both},
		{"a type dropped", around("ib_d", "drop type ib_d cascade"), both},
		{"a table dropped", around("ib_d", "drop table ib_d cascade"), both},
		{"a view dropped", around("ib_d", "drop view ib_d cascade"), both},
		{"a materialized view dropped", around("ib_d", "drop materialized view ib_d cascade"), both},
		{"a foreign table dropped", around("ib_d", "drop foreign table ib_d cascade"), both},
		{"a domain dropped", around("ib_d", "drop domain ib_d cascade"), both},
		{"a table an execute template names with a placeholder made", around("ib_d", "do $$ begin execute format('create table %I (a integer)', 'ib_e'); end $$"), both},
		{"a third definition after the move", []string{define("ib_d", "10"), "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)", define("ib_d", "20"), define("ib_d", "30")},
			[]string{"select 10", "select 20", "select 30"}},
		{"a domain moved to another schema", around("ib_d", "alter domain ib_d set schema ib_s"), both},
		{"an alter domain of a subcommand the reader does not know", around("ib_d", "alter domain ib_d frobnicate"), both},
		{"the array type PostgreSQL names _ib_d_1 where _ib_d is taken, its type renamed and made again",
			[]string{"create type _ib_d as (a integer); create type ib_d as (a integer)", define("_ib_d_1", "10"), "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)", define("_ib_d_1", "20")}, both},
		{"an underscore-named type, beside another type renamed and made again", around("_ib_u", "alter type ib_e rename to ib_e_old; create type ib_e as (a integer)"), both},
		{"an array of an underscore-named type, beside a table made", around("_ib_u[]", "create table ib_e (a integer)"), both},
		{"an underscore-named type of another schema, beside a domain dropped", around("ib_s._ib_u", "drop domain ib_e"), both},
		{"a quoted name that starts with an underscore, beside a view made", around(`"_Ib U"`, "create view ib_e as select 1 as a"), both},
		{"control: another type renamed and made again", around("ib_d", "alter type ib_e rename to ib_e_old; create type ib_e as (a integer)"), later},
		{"control: the type of another schema renamed", around("ib_d", "alter type ib_s.ib_d rename to ib_d_old"), later},
		{"control: the type made before the first definition", []string{"create type ib_d as (a integer)", define("ib_d", "10"), define("ib_d", "20")}, later},
		{"control: a quoted name that holds the moved name and a comma", around(`"ib_d, x"`, "alter type ib_d rename to ib_d_old; create type ib_d as (a integer)"), later},
		{"control: a function of no parameters, beside a table a placeholder names", around("", "do $$ begin execute format('create table %I (a integer)', 'ib_e'); end $$"), later},
		{"control: an underscore-named type redefined with no move between", around("_ib_u", "select 1"), later},
		{"control: an underscore-named type, beside a move before the first definition", []string{"create type ib_e as (a integer)", define("_ib_u", "10"), define("_ib_u", "20")}, later},
		{"control: an underscore-named schema, the type's own name not", around("_ib_s.ib_d", "alter type ib_e rename to ib_e_old; create type ib_e as (a integer)"), later},
		{"control: a quoted name that starts with a quote, then an underscore", around(`"""_ib"`, "alter type ib_e rename to ib_e_old; create type ib_e as (a integer)"), later},
		{"control: a constraint added to a domain", around("ib_d", "alter domain ib_d add constraint ib_d_positive check (value > 0)"), later},
		{"control: a constraint of a domain dropped", around("ib_d", "alter domain ib_d drop constraint if exists ib_d_positive"), later},
		{"control: a constraint of a domain validated", around("ib_d", "alter domain ib_d validate constraint ib_d_positive"), later},
		{"control: a constraint of a domain renamed", around("ib_d", "alter domain ib_d rename constraint ib_d_positive to ib_d_above"), later},
		{"control: a domain's default set", around("ib_d", "alter domain ib_d set default 1"), later},
		{"control: a domain's default dropped", around("ib_d", "alter domain ib_d drop default"), later},
		{"control: a domain set not null", around("ib_d", "alter domain ib_d set not null"), later},
		{"control: a domain's not null dropped", around("ib_d", "alter domain ib_d drop not null"), later},
		{"control: a domain's owner changed", around("ib_d", "alter domain ib_d owner to current_user"), later},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var set []Migration
			for i, sql := range row.migrations {
				set = append(set, Migration{Version: 10 * (i + 1), Name: fmt.Sprintf("%04d_m.up.sql", 10*(i+1)), SQL: sql})
			}
			requireDefinedBodies(t, set, 1000, row.bodies)
		})
	}
}

func requireDefinedBodies(t *testing.T, set []Migration, version int, want []string) {
	t.Helper()
	define := DefinedBelow(set, version)
	var bodies []string
	for _, f := range define(RelationName{Name: "ib_f"}) {
		bodies = append(bodies, strings.TrimSpace(f.Body))
	}
	if !slices.Equal(bodies, want) {
		t.Fatalf("DefinedBelow gives the bodies %q for ib_f, want %q", bodies, want)
	}
	followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
	if err != nil || len(followed) != len(want) {
		t.Fatalf("FollowCalls reads %d statements (%v), want one of each body of %q", len(followed), err, want)
	}
}
