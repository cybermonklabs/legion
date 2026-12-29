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
		{"select/*;*/1; /* only a comment; */;", []string{"select     1"}},
		{
			`-- before;
create function body_comments() returns void as $function$
begin
    -- keep the line comment; 'quoted'
    /* keep the block comment; /* nested */ */
    perform 'it''s; -- literal', $$-- nested; /* literal */$$;
end;
$function$ language plpgsql; /* between; */
select ';'; -- after;
/* only a comment; */;`,
			[]string{`create function body_comments() returns void as $function$
begin
    -- keep the line comment; 'quoted'
    /* keep the block comment; /* nested */ */
    perform 'it''s; -- literal', $$-- nested; /* literal */$$;
end;
$function$ language plpgsql`, "select ';'"},
		},
		{
			"-- before;\r\ncreate function crlf_body() returns void as $$\r\nbegin\r\n\t-- keep this comment;\r\n\t/* keep this block; */\r\n\tperform ';';\r\nend;\r\n$$ language plpgsql; -- after;\r\n",
			[]string{"create function crlf_body() returns void as $$\r\nbegin\r\n\t-- keep this comment;\r\n\t/* keep this block; */\r\n\tperform ';';\r\nend;\r\n$$ language plpgsql"},
		},
	} {
		if got := Statements(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("Statements(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}
