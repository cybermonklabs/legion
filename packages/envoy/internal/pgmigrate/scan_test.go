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
		{"do $$ begin -- why\n execute $b$ -- inner $b$; end $$", []string{"-- why"}},
		{"do $$ begin execute $b$select 1 -- note$b$; end $$", nil},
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
		{"  ;\n-- only a comment\n;", nil},
	} {
		if got := Statements(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("Statements(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestMisplacedMarkerDistinguishesHeaderLinesFromLiteralText(t *testing.T) {
	t.Parallel()
	const header = "-- pgmigrate:baseline\r\n-- pgmigrate:from a\r\n-- pgmigrate:release b\r\n-- pgmigrate:covers c\r\n"
	for name, tc := range map[string]struct {
		sql  string
		want string
	}{
		"no directive":               {"select 1;", ""},
		"header alone":               {header, ""},
		"body without directives":    {header + "select 1;", ""},
		"first line after header":    {header + "-- pgmigrate:release a\r\nselect 1;", "line 5: -- pgmigrate:release is read only in a baseline's header"},
		"nontransactional in header": {"-- pgmigrate:baseline\r\n-- pgmigrate:non-transactional\r\n", "line 2: the -- pgmigrate:non-transactional marker is read on the first line alone"},
		"inside a dollar body":       {header + "do $$\n-- pgmigrate:covers a\n$$;", ""},
		"inside a continued string":  {header + "select 'a'\n-- pgmigrate:release a\n'b';", ""},
		"upper case":                 {header + "-- PGMIGRATE:release a\nselect 1;", ""},
		"longer directive name":      {header + "-- pgmigrate:release_extra a\nselect 1;", ""},
		"tab after directive name":   {header + "-- pgmigrate:release\ta\nselect 1;", ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := misplacedMarker("0001_test.up.sql", tc.sql, 4)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("misplacedMarker: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("misplacedMarker = %v, want %q", err, tc.want)
			}
		})
	}
}
