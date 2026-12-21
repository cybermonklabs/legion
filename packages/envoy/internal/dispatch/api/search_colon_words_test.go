// search_colon_words_test.go holds search to reading a word that holds a colon, a URL with its
// scheme above all, as Postgres's parser reads the text of the item that holds it
// (searchWebsearchText), at the present and at a cut.
package api

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// orreryPull and orreryNotes are the URLs the tests' comments hold, each with its scheme and a
// space after it, since the parser reads a period after a URL as part of the URL.
const (
	orreryPull  = "https://github.com/example/orrery/pull/42"
	orreryNotes = "http://example.com/orrery/notes"
)

// TestSearchFindsAURLWrittenWithItsScheme: a query that writes a URL with its scheme finds the
// comments that hold that URL, with keywords_only on and off (this handler has no embedder, so
// TestAMeaningSearchFindsAURLWrittenWithItsScheme runs the meaning half), and each operator keeps
// its meaning beside the URL and over it. `-review` leaves out the comments that hold review; a
// URL after a dash leaves out the comments that hold it; OR offers either side; the person's own
// quotes around a URL and the words after it ask for that phrase in that order; and a URL after
// the person's closed quotes is outside them. Each comment a condition leaves out holds a word the
// query ranks by, which a search of those words alone shows first, so only the condition keeps it
// out. A bare URL is plain words: it names no operator and matches an item that holds any of its
// words, so the URL of another pull request on the same host finds the comments by their host, as
// BM25 over the query's own text does, and ranks the comments that hold the whole URL above them.
// A URL written in parentheses, or with a ! or a colon after it, reads as the bare URL does: the
// marks are punctuation, not an operator. The snippet of a hit marks the URL's host.
//
// Each wrong reading below fails some of the cases. A reading that gives websearch_to_tsquery
// the query as typed asks for 'https' and '/github.com/example/orrery/pull/42', since it ends an
// unquoted word at a colon, and no item's vector holds either, so each case that writes a scheme
// outside the person's quotes finds nothing. One whose operator test reads the rewritten text
// counts the quotes the rewrite adds as the person's, so the bare URL of another pull request is a
// phrase no comment holds. One that quotes a word with the marks at its edges reads a URL token
// that keeps the mark, which no comment holds. One whose searchQOpenerIn tsquery reads the query
// as typed finds the hit and marks nothing in its snippet.
func TestSearchFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RURL", "Link survey", "")
	review := searchComment(t, handler, issue.Key, "alice", orreryPull+" for review")
	merged := searchComment(t, handler, issue.Key, "alice", orreryPull+" merged")
	notes := searchComment(t, handler, issue.Key, "alice", orreryNotes+" for review")
	reversed := searchComment(t, handler, issue.Key, "alice", "review for "+orreryPull)
	other := searchComment(t, handler, issue.Key, "alice", "https://github.com/example/orrery/pull/7 merged")
	names := map[string]string{review: "the pull request's review comment", merged: "the pull request's merge comment",
		notes: "the notes comment", reversed: "the comment of review before the pull request", other: "the other pull request's comment"}
	search := func(q, keywordsOnly string) (displaymodel.SearchResponse, []string) {
		t.Helper()
		answer := searchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {keywordsOnly}}.Encode())
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return answer, ids
	}
	cases := []struct {
		q string
		// want are the comments the query finds; excluded the comments it holds a word of that a
		// condition of the query leaves out.
		want, excluded []string
		operators      []string
	}{
		{orreryPull, []string{review, merged, reversed}, nil, []string{}},
		{orreryNotes, []string{notes}, nil, []string{}},
		{"https://github.com/example/orrery/pull/7", []string{review, merged, reversed}, nil, []string{}},
		{"github.com/example/orrery/pull/42", []string{review, merged, reversed}, nil, []string{}},
		{orreryPull + " -review", []string{merged}, []string{review, reversed, other}, []string{"phrase", "exclude"}},
		{"review -" + orreryPull, []string{notes}, []string{review, reversed}, []string{"phrase", "exclude"}},
		{"review (-" + orreryPull + ")", []string{notes}, []string{review, reversed}, []string{"phrase", "exclude"}},
		{orreryPull + " OR " + orreryNotes, []string{review, merged, notes, reversed}, nil, []string{"phrase", "or"}},
		{`"` + orreryPull + ` for review"`, []string{review}, []string{merged, notes, reversed, other}, []string{"phrase"}},
		// A URL after the person's closed quotes is outside them.
		{`"review" ` + orreryPull, []string{review, reversed}, []string{merged, notes, other}, []string{"phrase"}},
		// A URL with a mark at its edge reads as the bare URL does, as plain words (#10924's rule,
		// which this pull request carries in its reconcile): the marks around a pasted link are
		// punctuation, not an operator, so the query keeps the wide read, and the comments of
		// another pull request on the same host are found by their host. BM25 still ranks each
		// comment that holds the whole URL above them (below).
		{"(" + orreryPull + ")", []string{review, merged, reversed}, nil, []string{}},
		{orreryPull + "!", []string{review, merged, reversed}, nil, []string{}},
		{orreryPull + ":", []string{review, merged, reversed}, nil, []string{}},
		{"github.com/example/orrery/pull/42:", []string{review, merged, reversed}, nil, []string{}},
	}
	for _, c := range cases {
		if len(c.excluded) > 0 {
			engine, err := readSearchEngine(t.Context(), database.Pool, c.q)
			if err != nil {
				t.Fatalf("read %q: %v", c.q, err)
			}
			_, candidates := search(engine.ranked, "true")
			for _, id := range c.excluded {
				if !slices.Contains(candidates, id) {
					t.Fatalf("q=%q ranks by %q, which answered %v without %s, so no condition of the query is what keeps it out",
						c.q, engine.ranked, candidates, names[id])
				}
			}
		}
		for _, keywordsOnly := range []string{"true", "false"} {
			answer, ids := search(c.q, keywordsOnly)
			if !slices.Equal(answer.Query.Operators, c.operators) {
				t.Errorf("q=%q keywords_only=%s names the operators %q; want %q", c.q, keywordsOnly, answer.Query.Operators, c.operators)
			}
			for _, id := range c.want {
				if !slices.Contains(ids, id) {
					t.Errorf("q=%q keywords_only=%s answered %v; want %s", c.q, keywordsOnly, ids, names[id])
				}
			}
			for _, id := range c.excluded {
				if slices.Contains(ids, id) {
					t.Errorf("q=%q keywords_only=%s answered %s, which a condition of the query leaves out", c.q, keywordsOnly, names[id])
				}
			}
			// A plain query that writes pull request 42's URL, bare or with a mark at its edge,
			// finds the other pull request's comment by its host, and ranks each comment that holds
			// the whole URL above it: the exact link comes first.
			if len(c.operators) == 0 && strings.Contains(c.q, "/pull/42") {
				at := slices.Index(ids, other)
				if at < 0 {
					t.Errorf("q=%q keywords_only=%s answered %v without %s, so the plain reading did not find it by its host",
						c.q, keywordsOnly, ids, names[other])
				}
				for _, id := range c.want {
					if i := slices.Index(ids, id); at >= 0 && (i < 0 || i > at) {
						t.Errorf("q=%q keywords_only=%s answered %v, which ranks %s at %d, below %s at %d",
							c.q, keywordsOnly, ids, names[id], i, names[other], at)
					}
				}
			}
			if c.q != orreryPull {
				continue
			}
			if hit := searchResultOf(answer, "comment", review); hit != nil && !strings.Contains(hit.Snippet, "<mark>github.com</mark>") {
				t.Errorf("q=%q keywords_only=%s found %s with the snippet %q, which does not mark the URL's host", c.q, keywordsOnly, names[review], hit.Snippet)
			}
		}
	}
}

// TestASearchAtACutFindsAURLWrittenWithItsScheme: a search at a cut, whose keyword legs match the
// query's own tsquery (searchQOpenerIn), finds the comments whose text at the cut holds a URL the
// query writes with its scheme, and an exclusion beside the URL leaves out the comment that holds
// the excluded word. A tsquery read from the query as typed asks for 'https' and
// '/github.com/example/orrery/pull/42' and finds neither comment.
func TestASearchAtACutFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "RURLCUT", "Link survey", "The link list.")
	review := w.comment(t, orreryPull+" for review")
	merged := w.comment(t, orreryPull+" merged")
	cut := w.cut(t)
	w.fill(t, cut)
	for _, c := range []struct {
		q              string
		want, excluded []string
	}{
		{orreryPull, []string{review, merged}, nil},
		{orreryPull + " -review", []string{merged}, []string{review}},
	} {
		answer := w.searchAt(t, keywords(c.q), cut)
		for _, id := range c.want {
			if answer.hit("comment", id) == nil {
				t.Errorf("q=%q at the cut answered %+v; want the comment %s", c.q, answer.Results, id)
			}
		}
		for _, id := range c.excluded {
			if answer.hit("comment", id) != nil {
				t.Errorf("q=%q at the cut answered the comment %s, which holds the excluded word", c.q, id)
			}
		}
	}
}

// TestAMeaningSearchFindsAURLWrittenWithItsScheme: with the meaning half running, a query that
// writes a URL with its scheme finds both issues that hold the URL, and `-review` leaves out the
// issue that holds review though the meaning list finds it, since a meaning hit meets the query's
// conditions (searchBM25MeaningPage). Conditions read from the query as typed ask for 'https' and
// '/github.com/example/orrery/pull/42', which leave out every meaning hit, and the keyword half
// then finds nothing either.
func TestAMeaningSearchFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	const reviewTitle, mergedTitle = "Orrery pull request review", "Orrery pull request merge"
	reviewSpec, mergedSpec := orreryPull+" for review", orreryPull+" merged"
	queries := []string{orreryPull, orreryPull + " -review"}
	vectors := map[string][]float32{
		issueEmbeddingText(reviewTitle, reviewSpec): angledVector(0.9, 2),
		issueEmbeddingText(mergedTitle, mergedSpec): angledVector(0.85, 3),
	}
	for _, q := range queries {
		vectors[q] = queryVector()
	}
	embedder := &fakeEmbedder{vectors: vectors}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	review := createInteractionIssue(t, handler, "RURLA", reviewTitle, reviewSpec)
	merged := createInteractionIssue(t, handler, "RURLB", mergedTitle, mergedSpec)
	processAllPending(t, database, embedder)
	for _, c := range []struct {
		q              string
		want, excluded []string
	}{
		{orreryPull, []string{review.Key, merged.Key}, nil},
		{orreryPull + " -review", []string{merged.Key}, []string{review.Key}},
	} {
		body := searchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"issue"}, "keywords_only": {"false"}}.Encode())
		if body.Degraded != "" {
			t.Fatalf("q=%q answered degraded %q; want the meaning half to run", c.q, body.Degraded)
		}
		for _, key := range c.want {
			if searchResultOf(body, "issue", key) == nil {
				t.Errorf("q=%q answered %+v; want the issue %s", c.q, body.Results, key)
			}
		}
		for _, key := range c.excluded {
			if searchResultOf(body, "issue", key) != nil {
				t.Errorf("q=%q answered the issue %s, which holds the excluded word", c.q, key)
			}
		}
	}
}
