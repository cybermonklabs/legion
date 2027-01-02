package pgmigrate

import (
	"slices"
	"strings"
	"testing"
)

func TestWithoutCommentsReadsACommentWherePostgresReadsOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text     string
		comments []string
	}{
		{"update /* the name */ projects set name = name", []string{"/* the name */"}},
		{"-- the rename\nupdate projects set name = $2", []string{"-- the rename"}},
		{"select 1 -- c\rupdate projects set name = name", []string{"-- c"}},
		{"select /* a /* b\n */ c */ 1; update projects", []string{"/* a /* b\n */ c */"}},
		{"select '--'; update projects set name = name", nil},
		{"select 'it''s -- no comment', '/*'; update projects", nil},
		{`select "a--b" from projects`, nil},
		{"select $é$ x $é$; update projects -- why", []string{"-- why"}},
		{"update projects set name = $1 -- the new name", []string{"-- the new name"}},
		{"do $$ begin -- delete from graph_nodes\n execute '-- kept'; end $$", []string{"-- delete from graph_nodes"}},
		{"select $x$ -- $x$; update projects", []string{"-- "}},
		{"select $é$ -- $é$; delete from graph_tuples", []string{"-- "}},
		{"select $T$x$t$ -- $T$; update projects", []string{"-- "}},
		{"do $$ begin -- why\n execute $b$ -- inner $b$; end $$", []string{"-- why"}},
		{"do $$ begin execute $b$select 1 -- note$b$; end $$", nil},
		{"delete from graph_nodes where kind = $1", nil},
		{"DELETE FROM ONLY public.graph_tuples", nil},
		{`truncate table only graph_events, "graph_tuples" restart identity`, nil},
		{"drop table if exists retired, graph_nodes cascade", nil},
		{"delete /* the store */ from -- a note\n graph_tuples t using gone g", []string{"/* the store */", "-- a note"}},
		{"drop trigger if exists graph_nodes_block_schema_written on graph_nodes", nil},
		{"delete from graph_nodes_x", nil},
		{"do $$ begin execute 'delete from graph_nodes where kind = ''gone'''; end $$", nil},
		{"insert into graph_tuples (kind) values ('a')", nil},
		{"update graph_nodes set state = 'gone'", nil},
		{"-- delete from graph_nodes", []string{"-- delete from graph_nodes"}},
		{"select 1 -- c\rdelete from graph_nodes", []string{"-- c"}},
		{`delete from "Graph_Nodes"`, nil},
		{"DELETE FROM graph_nodes;\n", nil},
	} {
		want, rest := "", tc.text
		for _, comment := range tc.comments {
			before, after, found := strings.Cut(rest, comment)
			if !found {
				t.Fatalf("the row %q holds no comment %q after the ones before it", tc.text, comment)
			}
			blank := []byte(comment)
			for i, c := range blank {
				if c != '\n' && c != '\r' {
					blank[i] = ' '
				}
			}
			want, rest = want+before+string(blank), after
		}
		want += rest
		if got := WithoutComments(tc.text); got != want {
			t.Errorf("WithoutComments(%q) = %q, want %q", tc.text, got, want)
		}
	}
}

func TestStatementsSplitsAtTheSemicolonsOutsideQuotesAndComments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"alter table asks add column a text;\n-- why\nselect 1;", []string{"alter table asks add column a text", "select 1"}},
		{"select ';'; select \"a;b\"; select $$;$$ -- ;\n", []string{"select ';'", `select "a;b"`, "select $$;$$"}},
		{"alter table asks add column a text; -- c\rinsert into asks values (1);", []string{"alter table asks add column a text", "insert into asks values (1)"}},
		{"select 1 -- why\n;create function f() returns int language sql as $$ -- kept; as psql keeps it\nselect 1 $$;",
			[]string{"select 1", "create function f() returns int language sql as $$ -- kept; as psql keeps it\nselect 1 $$"}},
		{"  ;\n-- only a comment\n;", nil},
		{"Create Or Replace Function f() returns int language sql\nbegin atomic select case when true then 1 end; select 2; end;\nselect 3; commit;",
			[]string{"Create Or Replace Function f() returns int language sql\nbegin atomic select case when true then 1 end; select 2; end", "select 3", "commit"}},
		{"create function f(begin int) returns int language sql return 1; select 2; commit;",
			[]string{"create function f(begin int) returns int language sql return 1", "select 2", "commit"}},
		{"create procedure p() language sql begin atomic select 1; end; begin; create table function (a text); end;",
			[]string{"create procedure p() language sql begin atomic select 1; end", "begin", "create table function (a text)", "end"}},
	} {
		if got := Statements(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("Statements(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}
