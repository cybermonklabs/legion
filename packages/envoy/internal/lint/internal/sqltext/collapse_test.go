package sqltext_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Collapse lower-cases a statement but for what Postgres reads by its case: a double-quoted
// identifier and a dollar quote's tag, found as Postgres's scanner finds them, past comments and
// string literals, so a quote within those starts no identifier.
func TestCollapseKeepsTheCaseOfQuotedNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ text, want string }{
		{`SELECT "NOW"()`, `select "NOW"()`},
		{`SELECT "A""B" FROM "T"`, `select "A""B" from "T"`},
		{"Select  'ABC'\n\tFrom T", `select 'abc' from t`},
		{`select 'IT''S "X"', "Y"`, `select 'it''s "x"', "Y"`},
		{`select E'\'' , "A"`, `select e'\'' , "A"`},
		{`select e'\\', "A"`, `select e'\\', "A"`},
		{`select $Tag$ X $tag$ "Y" $Tag$, "B"`, `select $Tag$ x $tag$ "y" $Tag$, "B"`},
		{`select $$ "X" $$, "B"`, `select $$ "x" $$, "B"`},
		{"/* \"A\" /* \"N\" */ \"M\" */ SELECT \"B\" -- \"C\"\n \"D\"", `/* "a" /* "n" */ "m" */ select "B" -- "c" "D"`},
		{`select $1, A$B, "C"`, `select $1, a$b, "C"`},
		{`select "Abc`, `select "Abc`},
		{`select $Q$ "Abc`, `select $Q$ "abc`},
	} {
		if got := sqltext.Collapse(row.text); got != row.want {
			t.Errorf("Collapse(%q) = %q, want %q", row.text, got, row.want)
		}
	}
}
