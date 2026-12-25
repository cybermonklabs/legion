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

func TestScanTokensKeepsQuotedTextAndCommentsDistinctFromWords(t *testing.T) {
	t.Parallel()
	text := `select "from",'join',$x$from t$x$,U&"t",U&'join',$1,42 -- from t
/* join t */()`
	var got []SQLToken
	valid := ScanTokens(text, true, func(token SQLToken) {
		if token.Kind != SQLSpace {
			got = append(got, token)
		}
	})
	want := []SQLToken{
		{Kind: SQLWord, Text: "select"},
		{Kind: SQLQuotedIdentifier, Text: `"from"`},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLString, Text: "'join'"},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLDollarString, Text: "$x$from t$x$"},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLUnicodeEscape, Text: `U&"t"`},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLUnicodeEscape, Text: `U&'join'`},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLParam, Text: "$1"},
		{Kind: SQLOther, Text: ","},
		{Kind: SQLNumber, Text: "42"},
		{Kind: SQLComment, Text: "-- from t"},
		{Kind: SQLComment, Text: "/* join t */"},
		{Kind: SQLOther, Text: "("},
		{Kind: SQLOther, Text: ")"},
	}
	if !valid || !slices.Equal(got, want) {
		t.Fatalf("ScanTokens(%q) = %v, valid %t; want %v, valid true", text, got, valid, want)
	}
}

func TestScanTokensReportsLexicalFailuresAndReadsTheStringSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text     string
		standard bool
		valid    bool
	}{
		{`select '\'`, true, true},
		{`select '\'`, false, false},
		{`select E'\\'`, true, true},
		{`select E'\\'`, false, true},
		{`select 'unfinished`, true, false},
		{`select "unfinished`, true, false},
		{`select $$unfinished`, true, false},
		{`select /* unfinished`, true, false},
		{`select $1junk`, true, false},
		{`select ""`, true, false},
	} {
		if valid := ScanTokens(row.text, row.standard, func(SQLToken) {}); valid != row.valid {
			t.Errorf("ScanTokens(%q, %t) valid = %t, want %t", row.text, row.standard, valid, row.valid)
		}
	}
}
