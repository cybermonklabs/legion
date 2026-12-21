package api

import (
	"strings"
	"testing"
)

// The page statement takes each optional fragment from an argument of its own
// (searchPageAndTailReading): the parts headline (searchPartsSelectSQL) once, in the outer select,
// and, for a statement of the present, the list columns once each in the page CTE, the inner
// select and the outer select, the outer ones last, where scanSearchRows reads them. fmt reports
// no argument a format with explicit indexes leaves unused, so two fragments written at one index
// render one of them twice and drop the other with no error: this test is what fails then.
func TestThePageStatementRendersEachFragmentOnce(t *testing.T) {
	t.Parallel()
	for _, withLists := range []bool{false, true} {
		statement := searchPageAndTailReading("legs", searchPresentTexts, "", 9, withLists)
		if strings.Contains(statement, "%!") {
			t.Fatalf("lists %t: the statement holds a formatting error:\n%s", withLists, statement)
		}
		outer, _, found := strings.Cut(statement, "\n  from (\n")
		if !found {
			t.Fatalf("lists %t: the statement has no inner select:\n%s", withLists, statement)
		}
		if got := strings.Count(statement, "as headline_parts"); got != 1 || !strings.Contains(outer, "as headline_parts") {
			t.Errorf("lists %t: the parts headline is written %d times, in the outer select %t; want once, there",
				withLists, got, strings.Contains(outer, "as headline_parts"))
		}
		for _, relation := range []string{"f", "r", "p"} {
			want := 0
			if withLists {
				want = 1
			}
			if got := strings.Count(statement, searchListColumns(relation)); got != want {
				t.Errorf("lists %t: the list columns of %s are written %d times, want %d", withLists, relation, got, want)
			}
		}
		if withLists && !strings.HasSuffix(outer, "p.capped"+searchListColumns("p")) {
			t.Errorf("lists %t: the outer select ends %q, want the list columns after capped, where scanSearchRows reads them",
				withLists, outer[max(0, len(outer)-120):])
		}
	}
}
