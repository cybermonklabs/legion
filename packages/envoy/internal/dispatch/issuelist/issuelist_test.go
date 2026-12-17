package issuelist

import (
	"strings"
	"testing"
)

// Terms writes order by terms only for the order rank, which every route leaves to its listing
// otherwise; its descending terms are its ascending terms with every direction reversed, over the
// same expressions in the same order, so a descending page is the ascending order read backwards;
// and the key term compares as bytes (collate "C"), as the indexes of the one order hold it.
func TestTermsReadTheOneOrderAndReverseEveryTerm(t *testing.T) {
	t.Parallel()
	for _, keys := range []Keys{{}, {Sort: SortStatus}, {Sort: SortStatus, Descending: true}} {
		if got := Terms(keys); got != "" || keys.Rank() {
			t.Errorf("Terms(%+v) = %q, Rank %t; want no terms of its own", keys, got, keys.Rank())
		}
	}
	split := func(terms string) (expressions, directions []string) {
		for _, term := range strings.Split(terms, ", ") {
			at := strings.LastIndex(term, " ")
			expressions, directions = append(expressions, term[:at]), append(directions, term[at+1:])
		}
		return expressions, directions
	}
	ascending, up := split(Terms(Keys{Sort: SortRank}))
	descending, down := split(Terms(Keys{Sort: SortRank, Descending: true}))
	if strings.Join(ascending, "|") != strings.Join(descending, "|") || len(ascending) != 3 {
		t.Fatalf("ascending terms over %v, descending over %v; want the same three expressions", ascending, descending)
	}
	for i := range up {
		if up[i] != "asc" || down[i] != "desc" {
			t.Errorf("term %d reads %s ascending and %s descending; want asc and desc", i, up[i], down[i])
		}
	}
	if ascending[0] != "i.rank" || ascending[1] != "i.created_at" || ascending[2] != `i.key collate "C"` {
		t.Errorf("the one order's terms are %v; want rank, then creation time, then the key as bytes", ascending)
	}
}
