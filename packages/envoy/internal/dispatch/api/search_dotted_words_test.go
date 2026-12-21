package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// dottedWordsFixture is a project whose items write identifiers joined by dots and colons, which
// Postgres's parser reads as one host or URL token, so a query of a part of one asks for tokens no
// item's vector holds.
type dottedWordsFixture struct {
	handler http.Handler
	// record is the issue titled with a refinement record's name, R:DS-wq-queue.slub-flushwq-fallible.1:
	// the parser reads DS-wq-queue.slub as one host, then flushwq-fallible and 1.
	record string
	// run is the comment that links a CI run, whose id the parser keeps inside the URL's path token.
	run string
}

const (
	dottedWordsProject = "RDOTS"
	dottedWordsRecord  = "R:DS-wq-queue.slub-flushwq-fallible.1"
	dottedWordsRunURL  = "https://github.com/example/orrery/actions/runs/49755476314"
)

// seedDottedWords writes the fixture: the issue titled with the record's name, and a comment on it
// that links the CI run.
func seedDottedWords(t *testing.T) dottedWordsFixture {
	t.Helper()
	handler := newTestHandler(t)
	f := dottedWordsFixture{handler: handler}
	f.record = createInteractionIssue(t, handler, dottedWordsProject, "Refit "+dottedWordsRecord+" after the queue split", "").Key
	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.record+"/comments", map[string]any{
		"body": "The run " + dottedWordsRunURL + " failed twice on the refit.",
	}, "bob")
	if commented.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	f.run = decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID
	return f
}

// search answers q in the fixture's project, narrowed to kind, with keywords_only set to mode.
func (f dottedWordsFixture) search(t *testing.T, q, kind, mode string) displaymodel.SearchResponse {
	t.Helper()
	return searchResponse(t, f.handler, url.Values{"q": {q}, "kind": {kind}, "project": {dottedWordsProject}, "keywords_only": {mode}}.Encode())
}

// A part of an identifier joined by dots and colons is found as Postgres reads that part written
// alone: `"slub-flushwq-fallible.1"` finds the issue titled with R:DS-wq-queue.slub-flushwq-fallible.1,
// whose own tokens hold no slub, and `"49755476314"` finds the comment whose URL holds the run's
// id inside its path token.
//
// Negative controls, each seen failing: with the trigger's words dropped, as the release before
// answers, neither search finds its item. A part no item writes,
// `"slub-flushwq-fallible.2"` and `"49755476315"`, meets no item as the phrase it writes, so the
// search answers nothing or, where its words alone find items and a search reads a question no
// item meets again as plain words, with `query.broadened` true: the rows above are found by their
// own words as the phrase, not broadened, and not by a match of any query.
func TestAPartOfADottedIdentifierIsFoundByItsWords(t *testing.T) {
	t.Parallel()
	f := seedDottedWords(t)
	for _, mode := range []string{"true", "false"} {
		for _, row := range []struct{ q, kind, id string }{
			{`"slub-flushwq-fallible.1"`, "issue", f.record},
			{`"49755476314"`, "comment", f.run},
		} {
			want := row.kind + "/" + row.id
			if body := f.search(t, row.q, row.kind, mode); !slices.Contains(searchResultIDs(body), want) || body.Query.Broadened {
				t.Errorf("keywords_only=%s: q=%q answers %v, broadened %t; want %s, met as the phrase", mode, row.q, searchResultIDs(body), body.Query.Broadened, want)
			}
		}
		for _, row := range []struct{ q, kind string }{
			{`"slub-flushwq-fallible.2"`, "issue"},
			{`"49755476315"`, "comment"},
		} {
			if body := f.search(t, row.q, row.kind, mode); !body.Query.Broadened && (len(body.Results) != 0 || body.Total != 0) {
				t.Errorf("keywords_only=%s: q=%q kind=%s answers %v (total %d), not broadened; want nothing met as the phrase", mode, row.q, row.kind, searchResultIDs(body), body.Total)
			}
		}
	}
}

// The identifier and the URL written whole still find what writes them whole: the parts are added
// beside the tokens, never in their place.
//
// Negative control: with the parts written in place of the text (search_items' text and vector
// built from the parts alone), the record's name and the URL find nothing, since Postgres reads
// each query as the host and URL tokens no row then holds.
func TestADottedIdentifierAndAURLStillMatchWhole(t *testing.T) {
	t.Parallel()
	f := seedDottedWords(t)
	for _, mode := range []string{"true", "false"} {
		for _, row := range []struct{ q, kind, id string }{
			{`"` + dottedWordsRecord + `"`, "issue", f.record},
			{"DS-wq-queue.slub", "issue", f.record},
			{`"` + dottedWordsRunURL + `"`, "comment", f.run},
		} {
			want := row.kind + "/" + row.id
			if body := f.search(t, row.q, row.kind, mode); !slices.Contains(searchResultIDs(body), want) {
				t.Errorf("keywords_only=%s: q=%q answers %v; want %s", mode, row.q, searchResultIDs(body), want)
			}
		}
	}
}
