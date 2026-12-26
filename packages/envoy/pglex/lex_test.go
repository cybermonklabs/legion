package pglex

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

func TestLexReportsTheByteOffsetOfAnUnterminatedLiteral(t *testing.T) {
	t.Parallel()
	var got []Lexeme
	failure := Lex(`"a""b" '`, true, func(token Lexeme) {
		got = append(got, token)
	})
	want := []Lexeme{
		{Kind: QuotedIdentifier, Start: 0, End: 6, Identifier: `a"b`},
		{Kind: Space, Start: 6, End: 7},
		{Kind: String, Start: 7, End: 8},
	}
	if failure != 7 || !slices.Equal(got, want) {
		t.Fatalf("failure offset %d, tokens %+v; want offset 7 and %+v", failure, got, want)
	}
}

func TestTruncateIdentifierKeepsWholeUTF8CharactersAtTheLimit(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("a", 61)
	if got := TruncateIdentifier(prefix + "ébc"); got != prefix+"é" {
		t.Errorf("identifier = %q, want %q", got, prefix+"é")
	}
	if got := TruncateIdentifier(prefix + "界bc"); got != prefix {
		t.Errorf("identifier = %q, want %q", got, prefix)
	}
}
