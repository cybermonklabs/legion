package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// slashWordsFixture is a project whose items write words joined by slashes, which Postgres's
// parser reads as one file token, beside items that hold the other words of the queries more often.
type slashWordsFixture struct {
	handler http.Handler
	// titled is the issue titled `Write "The Spec" for Dispatch/Legion/Envoy`.
	titled string
	// comment holds `Dispatch/Legion/Envoy`, a GitHub repository written as `owner/name`, and a
	// pull request's URL; document is the spec whose text holds a file path.
	comment, document string
}

const (
	slashWordsProject = "RSLASH"
	slashWordsURL     = "https://" + slashWordsURLPath
	// slashWordsURLPath is the URL without its scheme, the form a query of the URL reads whole.
	slashWordsURLPath = "github.com/example/orrery/pull/42"
	slashWordsPath    = "packages/orrery/internal/sextant.go"
	// slashWordsLinkURL is the comment's second URL, scheme-less, which the comment writes inside a
	// markdown link at the end of a sentence.
	slashWordsLinkURL = "github.com/example/sextant/pull/7"
)

// seedSlashWords writes the fixture: the titled issue, eight issues whose titles and specs say
// `write the spec` more often than it does and hold no `legion`, a comment on one of them, and an
// issue whose spec names a file path.
func seedSlashWords(t *testing.T) slashWordsFixture {
	t.Helper()
	handler := newTestHandler(t)
	f := slashWordsFixture{handler: handler}
	f.titled = createInteractionIssue(t, handler, slashWordsProject, `Write "The Spec" for Dispatch/Legion/Envoy`, "").Key
	var noise []string
	for i := range 8 {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": slashWordsProject, "title": fmt.Sprintf("Write the spec for gateway %d", i), "force": true,
			"spec": "Write the spec first. The spec is the contract, so write the spec before the code.",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create noise issue %d: status=%d body=%s", i, response.Code, response.Body.String())
		}
		noise = append(noise, decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key)
	}
	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+noise[0]+"/comments", map[string]any{
		"body": "Moved the notes to Dispatch/Legion/Envoy, next to cybermonklabs/legion; the patch is " + slashWordsURL +
			" for review, and [the fix](https://" + slashWordsLinkURL + ").",
	}, "bob")
	if commented.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	f.comment = decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID
	pathed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": slashWordsProject, "title": "Reader notes", "force": true,
		"spec": "# Reader\n\nThe reader lives in " + slashWordsPath + " beside its tests.\n",
	}, "alice")
	if pathed.Code != http.StatusCreated {
		t.Fatalf("create the issue with a path: status=%d body=%s", pathed.Code, pathed.Body.String())
	}
	f.document = decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, pathed).PrimaryArtifactID
	return f
}

// search answers q in the fixture's project, narrowed to kind, with keywords_only set to mode.
func (f slashWordsFixture) search(t *testing.T, q, kind, mode string) displaymodel.SearchResponse {
	t.Helper()
	return searchResponse(t, f.handler, url.Values{"q": {q}, "kind": {kind}, "project": {slashWordsProject}, "keywords_only": {mode}}.Encode())
}

// slashWordsResultIDs is the id of each result of body, in its order.
func slashWordsResultIDs(body displaymodel.SearchResponse) []string {
	ids := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		ids = append(ids, result.ID)
	}
	return ids
}

// A word joined to others by slashes is found as a word of its own: the issue titled
// `Write "The Spec" for Dispatch/Legion/Envoy` leads `write the spec for legion` above eight issues
// that say `write the spec` more often and hold no `legion`, since its name holds every word
// of the query (the title list) and its text holds `legion` (the body list). `legion` alone finds
// it, `envoy` finds the comment that writes the same three words, and `orrery` finds the spec
// that names `packages/orrery/internal/sextant.go`. The file name's own `sextant.go` stays one
// word, as Postgres reads it written alone.
//
// Negative control: with search_items' trigger (search_items_words) dropped and `/` taken out of
// store.SearchNameWords' breaks, every row fails: the titled issue is not first for the sentence
// and absent for `legion`, and the comment and the spec are absent; seen failing so on main.
func TestAWordJoinedBySlashesIsFoundByEachOfItsWords(t *testing.T) {
	t.Parallel()
	f := seedSlashWords(t)
	for _, mode := range []string{"true", "false"} {
		if body := f.search(t, "write the spec for legion", "issue", mode); len(body.Results) == 0 || body.Results[0].ID != f.titled {
			t.Errorf("keywords_only=%s: q=\"write the spec for legion\" answers %v; want %s first", mode, slashWordsResultIDs(body), f.titled)
		}
		for _, row := range []struct{ q, kind, id string }{
			{"legion", "issue", f.titled},
			{"Dispatch Legion Envoy", "issue", f.titled},
			{"envoy", "comment", f.comment},
			{"orrery", "document", f.document},
			// A URL that closes a markdown link, which Postgres stores with its `).` attached; quoted, so
			// a match by its host alone, which every github.com URL shares, does not count.
			{`"` + slashWordsLinkURL + `"`, "comment", f.comment},
		} {
			if body := f.search(t, row.q, row.kind, mode); !slices.Contains(slashWordsResultIDs(body), row.id) {
				t.Errorf("keywords_only=%s: q=%q kind=%s answers %v; want %s", mode, row.q, row.kind, slashWordsResultIDs(body), row.id)
			}
		}
	}
}

// A slash-joined token, a path and a URL written whole still find what writes them whole: the
// parts are added beside the token, never in its place.
//
// Negative control: with the parts written in place of the token (search_items' text and vector
// built from the parts alone), `Dispatch/Legion/Envoy`, `cybermonklabs/legion` and the path find
// nothing, since Postgres reads each query as the one file token no row then holds.
func TestASlashJoinedTokenAPathAndAURLStillMatchWhole(t *testing.T) {
	t.Parallel()
	f := seedSlashWords(t)
	for _, mode := range []string{"true", "false"} {
		for _, row := range []struct{ q, kind, id string }{
			{"Dispatch/Legion/Envoy", "issue", f.titled},
			{"cybermonklabs/legion", "comment", f.comment},
			{slashWordsURLPath, "comment", f.comment},
			{slashWordsPath, "document", f.document},
			{`"` + slashWordsPath + `"`, "document", f.document},
		} {
			if body := f.search(t, row.q, row.kind, mode); !slices.Contains(slashWordsResultIDs(body), row.id) {
				t.Errorf("keywords_only=%s: q=%q kind=%s answers %v; want %s", mode, row.q, row.kind, slashWordsResultIDs(body), row.id)
			}
		}
	}
}

// A quoted phrase finds only an item that writes it. The issue's title writes
// `alpha/bravo then charlie/delta zulu`, whose added words are `alpha bravo` and `charlie delta`:
// it never writes `bravo charlie` or `zulu alpha` side by side, nor `bravo and charlie` or
// `zulu of alpha` with a stop word between, though the added words, put after the text with no
// gap or with a gap of one position, would. Phrases the title writes, one of them with a stop
// word inside, and a phrase of one token's words, are found.
//
// A phrase no item of the project writes meets no item, so the search reads its words again as
// plain words and answers them broadened (readBM25Broadened): there the issue may come back, but
// only in an answer that says `query.broadened`, never as an item that met the phrase. Once a
// second issue writes `bravo charlie`, the phrase meets that issue alone: the answer holds the
// writer, not the first issue, and is not broadened.
//
// Negative control: search_vector_with_words as `vector || to_tsvector('english', words)`, with
// the tokens' words joined by spaces, answers the issue for the two side-by-side phrases, and with
// one stop word before each token's words for the two with a stop word between, unbroadened.
func TestAQuotedPhraseFindsOnlyAnItemThatWritesIt(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const project = "RPHRASE"
	key := createInteractionIssue(t, handler, project, "Notes on alpha/bravo then charlie/delta zulu", "").Key
	search := func(q, mode string) displaymodel.SearchResponse {
		return searchResponse(t, handler,
			url.Values{"q": {q}, "kind": {"issue"}, "project": {project}, "keywords_only": {mode}}.Encode())
	}
	modes := []string{"true", "false"}
	for _, mode := range modes {
		for _, q := range []string{`"then charlie/delta"`, `"notes on alpha/bravo"`, `"charlie delta"`} {
			if body := search(q, mode); !slices.Contains(slashWordsResultIDs(body), key) || body.Query.Broadened {
				t.Errorf("keywords_only=%s: q=%s answers %v, broadened %t; want %s, which writes it, met as the phrase", mode, q, slashWordsResultIDs(body), body.Query.Broadened, key)
			}
		}
		for _, q := range []string{`"bravo charlie"`, `"zulu alpha"`, `"bravo and charlie"`, `"zulu of alpha"`} {
			body := search(q, mode)
			t.Logf("keywords_only=%s: q=%s answers %v, broadened %t", mode, q, slashWordsResultIDs(body), body.Query.Broadened)
			if slices.Contains(slashWordsResultIDs(body), key) && !body.Query.Broadened {
				t.Errorf("keywords_only=%s: q=%s answers %v unbroadened, though %s never writes that phrase", mode, q, slashWordsResultIDs(body), key)
			}
		}
	}
	var created struct {
		Key string `json:"key"`
	}
	response := createIssueUnder(t, handler, project, "Then bravo charlie came along", "", nil)
	if response.Code != http.StatusCreated || json.Unmarshal(response.Body.Bytes(), &created) != nil || created.Key == "" {
		t.Fatalf("create the issue that writes the phrase: status=%d body=%s", response.Code, response.Body.String())
	}
	writer := created.Key
	for _, mode := range modes {
		body := search(`"bravo charlie"`, mode)
		got := slashWordsResultIDs(body)
		if body.Query.Broadened || !slices.Contains(got, writer) || slices.Contains(got, key) {
			t.Errorf("keywords_only=%s: q=\"bravo charlie\" answers %v, broadened %t; want %s alone, which writes it, and not %s, unbroadened", mode, got, body.Query.Broadened, writer, key)
		}
	}
}
