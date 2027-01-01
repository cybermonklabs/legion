//go:build testhooks

package search_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

const (
	orreryPull  = "https://github.com/example/orrery/pull/42"
	orreryNotes = "http://example.com/orrery/notes"
)

func TestSearchFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RURL", "Link survey", "")
	review := apitest.SearchComment(t, handler, issue.Key, "alice", orreryPull+" for review")
	merged := apitest.SearchComment(t, handler, issue.Key, "alice", orreryPull+" merged")
	notes := apitest.SearchComment(t, handler, issue.Key, "alice", orreryNotes+" for review")
	reversed := apitest.SearchComment(t, handler, issue.Key, "alice", "review for "+orreryPull)
	other := apitest.SearchComment(t, handler, issue.Key, "alice", "https://github.com/example/orrery/pull/7 merged")
	var matchedWithoutRewrite bool
	if err := database.Pool.QueryRow(t.Context(), `select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid`, review, orreryPull).Scan(&matchedWithoutRewrite); err != nil {
		t.Fatal(err)
	}
	if matchedWithoutRewrite {
		t.Fatal("the query before the URL rewrite found the fixture, so the control cannot detect a missing rewrite")
	}
	names := map[string]string{review: "the pull request's review comment", merged: "the pull request's merge comment",
		notes: "the notes comment", reversed: "the comment of review before the pull request", other: "the other pull request's comment"}
	search := func(q, keywordsOnly string) (displaymodel.SearchResponse, []string) {
		t.Helper()
		answer := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {keywordsOnly}}.Encode())
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return answer, ids
	}
	cases := []struct {
		q              string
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
		{`"review" ` + orreryPull, []string{review, reversed}, []string{merged, notes, other}, []string{"phrase"}},
		{"(" + orreryPull + ")", []string{review, merged, reversed}, nil, []string{}},
		{orreryPull + "!", []string{review, merged, reversed}, nil, []string{}},
		{orreryPull + ":", []string{review, merged, reversed}, nil, []string{}},
		{"github.com/example/orrery/pull/42:", []string{review, merged, reversed}, nil, []string{}},
	}
	for _, c := range cases {
		if len(c.excluded) > 0 {
			engine, err := searchkit.ReadSearchEngineForTest(t.Context(), database.Pool, c.q)
			if err != nil {
				t.Fatalf("read %q: %v", c.q, err)
			}
			_, candidates := search(searchkit.SearchEngineRankedForTest(&engine), "true")
			for _, id := range c.excluded {
				if !slices.Contains(candidates, id) {
					t.Fatalf("q=%q ranks by %q, which answered %v without %s, so no condition of the query is what keeps it out",
						c.q, searchkit.SearchEngineRankedForTest(&engine), candidates, names[id])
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
			if hit := apitest.SearchResultOf(answer, "comment", review); hit != nil && !strings.Contains(hit.Snippet, "<mark>github.com</mark>") {
				t.Errorf("q=%q keywords_only=%s found %s with the snippet %q, which does not mark the URL's host", c.q, keywordsOnly, names[review], hit.Snippet)
			}
		}
	}
}

func TestASearchAtACutFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "RURLCUT", "Link survey", "The link list.")
	review := w.Comment(t, orreryPull+" for review")
	merged := w.Comment(t, orreryPull+" merged")
	cut := w.Cut(t)
	w.Fill(t, cut)
	for _, c := range []struct {
		q              string
		want, excluded []string
	}{
		{orreryPull, []string{review, merged}, nil},
		{orreryPull + " -review", []string{merged}, []string{review}},
	} {
		answer := w.searchAt(t, apitest.Keywords(c.q), cut)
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

func TestAMeaningSearchFindsAURLWrittenWithItsScheme(t *testing.T) {
	t.Parallel()
	const reviewTitle, mergedTitle = "Orrery pull request review", "Orrery pull request merge"
	reviewSpec, mergedSpec := orreryPull+" for review", orreryPull+" merged"
	queries := []string{orreryPull, orreryPull + " -review"}
	vectors := map[string][]float32{
		apitest.IssueEmbeddingText(reviewTitle, reviewSpec): apitest.AngledVector(0.9, 2),
		apitest.IssueEmbeddingText(mergedTitle, mergedSpec): apitest.AngledVector(0.85, 3),
	}
	for _, q := range queries {
		vectors[q] = apitest.QueryVector()
	}
	embedder := &apitest.FakeEmbedder{Vectors: vectors}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	review := apitest.CreateInteractionIssue(t, handler, "RURLA", reviewTitle, reviewSpec)
	merged := apitest.CreateInteractionIssue(t, handler, "RURLB", mergedTitle, mergedSpec)
	apitest.ProcessAllPending(t, database, embedder)
	for _, c := range []struct {
		q              string
		want, excluded []string
	}{
		{orreryPull, []string{review.Key, merged.Key}, nil},
		{orreryPull + " -review", []string{merged.Key}, []string{review.Key}},
	} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"issue"}, "keywords_only": {"false"}}.Encode())
		if body.Degraded != "" {
			t.Fatalf("q=%q answered degraded %q; want the meaning half to run", c.q, body.Degraded)
		}
		for _, key := range c.want {
			if apitest.SearchResultOf(body, "issue", key) == nil {
				t.Errorf("q=%q answered %+v; want the issue %s", c.q, body.Results, key)
			}
		}
		for _, key := range c.excluded {
			if apitest.SearchResultOf(body, "issue", key) != nil {
				t.Errorf("q=%q answered the issue %s, which holds the excluded word", c.q, key)
			}
		}
	}
}
