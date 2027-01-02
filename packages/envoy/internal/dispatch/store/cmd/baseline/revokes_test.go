package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestAPlainRevokeFollowsItsObject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"revokes of each kind", []string{"revoke all on t from public, reader;\nrevoke select (c, d) on public.t from reader;\nrevoke execute on function f(int, text[]) from reader;"}, []string{
			"REVOKE ALL ON t FROM public, reader", "REVOKE select (c, d) ON public.t FROM reader", "REVOKE execute ON FUNCTION f(int, text[]) FROM reader",
		}},
		{"a right of PUBLIC on a function, which the dump writes", []string{"revoke all on function f() from public;\nrevoke all on function g() from public, reader;"}, []string{"REVOKE ALL ON FUNCTION g() FROM reader"}},
		{"a revoke that a guard declares, and one on all tables", []string{"revoke insert on t from reader;\nrevoke all on all tables in schema public from reader;"}, nil},
		{"a revoke that a guard declares, and one with its text after the table is made again", []string{"revoke insert on t from reader;", "drop table t;\ncreate table t (c text);\nrevoke insert on t from reader;"}, []string{"REVOKE insert ON t FROM reader"}},
		{"one revoke in two files", []string{"revoke all on t from reader;", "revoke all on t from reader;"}, []string{"REVOKE ALL ON t FROM reader"}},
		{"a later grant", []string{"revoke all on t from reader;", "grant select on t to reader;"}, []string{"REVOKE ALL ON t FROM reader"}},
		{"objects that a later file drops", []string{"revoke all on t, u from reader;\nrevoke all on v from reader;\nrevoke all on function f(int), f(text), g(int) from reader;", "drop table if exists public.t cascade;\ndrop view v;\ndrop function public.f(integer), g;"},
			[]string{"REVOKE ALL ON u FROM reader", "REVOKE ALL ON FUNCTION f(text) FROM reader"}},
		{"objects that a later file drops and makes again", []string{"revoke all on t from reader;\nrevoke all on function f() from reader;", "drop function f();\ncreate function f() returns text language sql as $$ select '' $$;\ndrop table t;\ncreate table t (c text);"}, nil},
		{"a revoke after the object is made again", []string{"revoke all on t from reader;", "drop table t;\ncreate table t (c text);\nrevoke select on t from reader;"}, []string{"REVOKE select ON t FROM reader"}},
		{"objects with a later name", []string{"revoke select (c, d) on t from reader;\nrevoke all on function f(int) from reader;\nrevoke all on function f(text) from reader;",
			"alter table t rename column c to e;\nalter table public.t rename to s;\nalter function f(int) rename to g;\nalter table t2 rename to t3;\nalter table s rename constraint d to d2;"},
			[]string{"REVOKE select (e, d) ON s FROM reader", "REVOKE ALL ON FUNCTION g(int) FROM reader", "REVOKE ALL ON FUNCTION f(text) FROM reader"}},
		{"a type with another spelling", []string{"revoke all on function f(public.ty) from reader;\nrevoke all on function f(varchar, int[]) from reader;", "alter function f(ty) rename to g;\nalter function f(varchar(10), int[][]) rename to h;"},
			[]string{"REVOKE ALL ON FUNCTION g(public.ty) FROM reader", "REVOKE ALL ON FUNCTION h(varchar, int[]) FROM reader"}},
		{"a table and a function with one name", []string{"revoke all on t from reader;\nrevoke all on function u() from reader;", "drop function t;\ndrop table u;\nalter function t rename to s;\nalter table u rename to v;"},
			[]string{"REVOKE ALL ON t FROM reader", "REVOKE ALL ON FUNCTION u() FROM reader"}},
		{"a materialized view that a later file drops", []string{"revoke all on t from reader;", "drop materialized view t;"}, nil},
		{"a sequence that a later file drops", []string{"revoke all on t from reader;", "drop sequence t;"}, nil},
		{"a routine that a later file drops", []string{"revoke all on function f() from reader;", "drop routine f();"}, nil},
		{"a foreign table that a later file drops", []string{"revoke all on t from reader;", "drop foreign table t;"}, nil},
		{"an aggregate that a later file drops", []string{"revoke all on function f(int) from reader;", "drop aggregate f(int);"}, nil},
		{"statistics with the name of a table", []string{"revoke all on t, u from reader;", "drop statistics t;\nalter statistics u rename to v;"}, []string{"REVOKE ALL ON t, u FROM reader"}},
		{"columns that a later file drops", []string{"revoke select (c, d), insert (c) on t from reader;\nrevoke select (c) on t from reader;\nrevoke select (c) on u from reader;", "alter table public.t drop column if exists c, add column c text;"},
			[]string{"REVOKE select (d) ON t FROM reader", "REVOKE select (c) ON u FROM reader"}},
		{"a column of two tables that changes in one", []string{"revoke select (c) on t, u from reader;\nrevoke select (d) on t, u from reader;", "alter table t rename column c to e;\nalter table t drop column d;"},
			[]string{"REVOKE select (e) ON t FROM reader", "REVOKE select (c) ON u FROM reader", "REVOKE select (d) ON u FROM reader"}},
		{"comments before the statements", []string{"-- the reader\n/* and its rights */\nrevoke all on t, u from reader;", "-- the table goes\ndrop table t;"}, []string{"REVOKE ALL ON u FROM reader"}},
		{"a file after the cut", []string{"select 1;", "select 1;", "revoke all on t from reader;"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var source []pgmigrate.Migration
			for i, text := range row.files {
				source = append(source, pgmigrate.Migration{Version: i + 1, Name: fmt.Sprintf("%04d_file.up.sql", i+1), SQL: text})
			}
			got, err := plainRevokes(source, 2, []guard{{file: "0001_file.up.sql", statements: []string{"revoke insert on t from reader"}}}, []string{"reader"})
			if err != nil {
				t.Fatal(err)
			}
			if statements := statementsOf(got); !slices.Equal(statements, row.want) {
				t.Errorf("the baseline repeats\n%s\nwant\n%s", strings.Join(statements, "\n"), strings.Join(row.want, "\n"))
			}
		})
	}
}

func TestTheCutAsksAboutARevokeWhoseObjectABlockCanDrop(t *testing.T) {
	t.Parallel()
	const revoke = "revoke all on t from reader"
	for _, row := range []struct {
		name, block string
		declared    []guard
		asks        bool
		revoke      string
	}{
		{"a block drops the table", "do $$ begin execute 'drop table public.t'; execute 'create table public.t (c text)'; end $$", nil, true, ""},
		{"a block renames the table", "do $$ begin alter table t rename to s; end $$", nil, true, ""},
		{"a block names the table in capitals", "do $$ begin DROP TABLE T; end $$", nil, true, ""},
		{"a block moves the table to another schema", "do $$ begin alter table t set schema older; end $$", nil, true, ""},
		{"the declared revoke", "do $$ begin drop table t; end $$", []guard{{file: "0001_revoke.up.sql", statements: []string{revoke}}}, false, ""},
		{"a block drops another table", "do $$ begin drop table public.t_older; end $$", nil, false, ""},
		{"a block that drops nothing", "do $$ begin update t set c = 'x'; end $$", nil, false, ""},
		{"a block drops a table whose name has a hyphen", `do $$ begin drop table "t-x"; end $$`, nil, true, `revoke all on "t-x" from reader`},
		{"a block drops a table by a text with a hyphen", `do $$ begin execute format('drop table %I', 't-x'); end $$`, nil, true, `revoke all on "t-x" from reader`},
		{"a block drops a table whose name has a letter of another alphabet", "do $$ begin drop table t\u00e4; end $$", nil, true, "revoke all on t\u00e4 from reader"},
		{"a block drops a table that begins with the same letter", "do $$ begin drop table t\u00e4; end $$", nil, false, ""},
		{"a block drops the table that a name with a dot ends with", "do $$ begin drop table t; end $$", nil, false, `revoke all on "x.t" from reader`},
	} {
		_, err := plainRevokes([]pgmigrate.Migration{{Version: 1, Name: "0001_revoke.up.sql", SQL: cmp.Or(row.revoke, revoke) + ";"}, {Version: 2, Name: "0002_block.up.sql", SQL: row.block + ";"}}, 2, row.declared, []string{"reader"})
		if asks := errors.As(err, new(undecided)); asks != row.asks || asks && (!strings.Contains(err.Error(), "0001_revoke.up.sql") || !strings.Contains(err.Error(), "0002_block.up.sql")) || !asks && err != nil {
			t.Errorf("%s: the cut answers %v; want a question that names both files: %t", row.name, err, row.asks)
		}
	}
}
