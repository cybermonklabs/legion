//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// TestHiddenRowsNearestTheQueryMoveNoPlaceOfAJoinedList adds documents and comments to a project that the
// reader may not read, with the vector arms on. Their vectors are nearer to the query than every other
// row's, they are more than an arm keeps, and none holds the word of the search. So the order by words is
// the same before and after, and the test holds it so. The joined list of words and meaning must then
// hold the same row with the same rank at each place, with the one keyword list and with a list for each
// kind.
//
// A private project gets no graph, so the bound of an exact read is as many copies as the test adds: the
// owner's search then reads the private projects exactly and is whole, and the larger readable projects
// are still walked.
//
// Control: the owner of the project finds a hidden document and a hidden comment, and the other rows of
// that list no longer have the ranks that they had.
func TestHiddenRowsNearestTheQueryMoveNoPlaceOfAJoinedList(t *testing.T) {
	t.Parallel()
	const owner, limit = "alice", 50
	w := newFilteredWorld(t)
	w.served.MeaningVectorExactWindows = filteredAddedRows
	read := func(one bool, login, more string) (places []string) {
		t.Helper()
		w.served.Deps.SearchOneKeywordList = one
		for offset := 0; offset == len(places); offset += limit {
			what := fmt.Sprintf("q=filtered%s for %s from place %d, one list %t", more, login, offset, one)
			response := apitest.ServeSearch(w.handler, apitest.SearchAs(fmt.Sprintf("/api/v1/search/results?q=filtered&limit=%d&offset=%d%s", limit, offset, more), login, ""))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: the search answered %d %s, want 200", what, response.Code, response.Body)
			}
			if path := searchReadPath(t, w.database, w.served, what, response); strings.HasPrefix(path, "one-") != one {
				t.Fatalf("%s: the search read on %s", what, path)
			}
			page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			if page.Degraded != "" {
				t.Fatalf("%s: the search is degraded: %q", what, page.Degraded)
			}
			for _, hit := range page.Results {
				places = append(places, fmt.Sprintf("%s %s rank %v", hit.Kind, hit.ID, hit.Rank))
			}
		}
		return places
	}
	type form struct {
		one         bool
		login, more string
	}
	var forms []form
	before := map[form][]string{}
	for _, one := range []bool{true, false} {
		for _, login := range []string{filteredAuthor, owner} {
			for _, more := range []string{"", "&keywords_only=true"} {
				of := form{one, login, more}
				forms = append(forms, of)
				if before[of] = read(one, login, more); len(before[of]) == 0 {
					t.Fatalf("%+v finds nothing", of)
				}
			}
		}
	}

	apitest.CreateInteractionIssue(t, w.handler, filteredAdded, "Concealed thread", "")
	issue := apitest.CreateSearchIssue(t, w.handler, filteredAdded, "Concealed backlog", "")
	hidden := map[string][]string{}
	for at := range filteredAddedRows {
		marker := filteredMarker(0, filteredAddedAt+at)
		hidden["comment"] = append(hidden["comment"], apitest.SearchComment(t, w.handler, issue, owner, "A concealed line "+marker+"."))
		hidden["document"] = append(hidden["document"], filteredUpload(t, w.handler, issue, owner, fmt.Sprintf("concealed-%d.md", at), "A concealed page "+marker+".\n"))
	}
	testserver.MakeProjectPrivate(t, w.database, w.deps, filteredAdded)
	w.takeAdded(t)

	for _, of := range forms {
		after := read(of.one, of.login, of.more)
		if of.login == filteredAuthor || of.more != "" {
			for at := range max(len(after), len(before[of])) {
				if got, want := placeOf(after, at), placeOf(before[of], at); got != want {
					t.Errorf("%+v: beside the hidden rows place %d holds %q, want %q", of, at+1, got, want)
					break
				}
			}
			continue
		}
		others := slices.Clone(after)
		for kind, ids := range hidden {
			mark := len(others)
			others = slices.DeleteFunc(others, func(place string) bool {
				return slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(place, kind+" "+id+" ") })
			})
			if len(others) == mark {
				t.Errorf("control: %+v: the owner finds no hidden %s", of, kind)
			}
		}
		if slices.Equal(others, before[of]) {
			t.Errorf("control: %+v: the hidden rows change no rank for their owner, so they are not nearest to the query", of)
		}
	}
}

func placeOf(places []string, at int) string {
	if at < len(places) {
		return places[at]
	}
	return "nothing"
}
