package api

import (
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// documentNameProject's issue carries documents whose markdown never writes their own file name,
// as most documents' markdown does not.
const documentNameProject = "RNAME"

// A document is found by its own file name: `world-class-search.md` finds the document of that
// name, and `"ports.md" twin` the one named ports.md whose markdown writes twin, though neither
// markdown writes its name: the name stands in the row's text and its name field, which the BM25
// lists rank by, but not in the vector that every list tests its candidates against, so no list
// offers the document at all.
//
// Negative controls, each seen failing: with the trigger's name and slug call dropped, as the
// release before answers, neither search finds its document. A name no document holds,
// `world-class-search-two.md`, finds nothing; and the name's last word and the markdown's first
// word, `"md excellent"`, are no phrase of the document, so the search meets no document as that
// phrase and answers, if anything, with `query.broadened` true, where a search reads a question no
// item meets again as plain words: the name's words stand apart from its markdown's.
func TestADocumentIsFoundByItsOwnName(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, documentNameProject, "Search decision", "")
	decision := createIssueDocument(t, handler, issue.Key, "world-class-search.md",
		"Excellent Dispatch search: what the evidence supports.\n\nShip the standard hybrid baseline first.\n").ID
	ports := createIssueDocument(t, handler, issue.Key, "ports.md",
		"# Rocq definitions whose Lean twins are ported\n\nThe rows whose status is ported.\n").ID
	search := func(q, mode string) displaymodel.SearchResponse {
		return searchResponse(t, handler, url.Values{"q": {q}, "kind": {"document"}, "project": {documentNameProject}, "keywords_only": {mode}}.Encode())
	}
	for _, mode := range []string{"true", "false"} {
		for q, id := range map[string]string{
			"world-class-search.md": decision,
			`"ports.md" twin`:       ports,
		} {
			want := "document/" + id
			if body := search(q, mode); !slices.Contains(searchResultIDs(body), want) || body.Query.Broadened {
				t.Errorf("keywords_only=%s: q=%s answers %v, broadened %t; want %s, met as written", mode, q, searchResultIDs(body), body.Query.Broadened, want)
			}
		}
		if body := search("world-class-search-two.md", mode); len(body.Results) != 0 {
			t.Errorf("keywords_only=%s: q=world-class-search-two.md answers %v; want nothing", mode, searchResultIDs(body))
		}
		if body := search(`"md excellent"`, mode); !body.Query.Broadened && len(body.Results) != 0 {
			t.Errorf(`keywords_only=%s: q="md excellent" answers %v, not broadened; want nothing met as the phrase`, mode, searchResultIDs(body))
		}
	}
}
