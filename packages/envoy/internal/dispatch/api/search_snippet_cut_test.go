package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// reviewRequirements and reviewPlan are the requirements.md and the plan.md
// packages/dispatch/e2e/review-seed.ts seeds on its issue, CORE-1 there and here.
// A `serves` pointer is refused unless it names a requirement block that exists, so the
// requirements are uploaded first, as the seed uploads them.
const (
	reviewRequirements = "# What the review layers open\n\n" +
		":::requirement{#r1}\nEvery route of the router is reviewed, or excluded with a reason.\n:::\n\n" +
		":::requirement{#r2}\nA page is read once it is drawn, never as a loading skeleton.\n:::\n"
	reviewPlan = "How CORE-1 is built.\n\n" +
		":::plan_task{#t0 serves=\"dispatch://CORE-1/artifact/requirements-md#b-r1\"}\nWrite the route table.\n:::\n\n" +
		":::plan_task{#t1 serves=\"dispatch://CORE-1/artifact/requirements-md#b-r2\" needs=\"dispatch://CORE-1/artifact/plan-md#b-t0\"}\n" +
		"Draw each page and read the locator that says it is drawn.\n:::\n"
)

// A search hit's tree records where its snippet leaves out text, including when the whole
// excerpt it came from was itself cut out of a longer text. The plan window holds only ten
// whitespace-separated runs but is cut at both ends because ts_headline counts parser tokens; it is
// asked for by the one word of the plan it marks, since the headline marks the words of the
// query as typed and a query that names other words too marks none of them in the plan.
// A short comment is widened back to its whole source, including its punctuation. A headline
// changed by the parser's tag handling is instead measured in the parser's own excerpt, and its
// snippet sets the tag back as the comment wrote it (pmdoc.SearchSnippet).
// Requesting a tree adds the flags without changing the HTML snippet.
func TestASearchHitsSnippetTreeSaysWhereTheWindowCutItsText(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)

	core := createInteractionIssue(t, handler, "CORE", "Review routes", "One command, a seeded corpus, a signed-in browser.\n")
	uploadSnippetDocument(t, handler, core.Key, "requirements.md", reviewRequirements)
	plan := uploadSnippetDocument(t, handler, core.Key, "plan.md", reviewPlan)

	whole := createInteractionIssue(t, handler, "WHOLE", "Instruments", "")
	short := postSnippetComment(t, handler, whole.Key, "Astrolabe measures altitude.")
	tagged := postSnippetComment(t, handler, whole.Key, "Return the `Array<string>` the gyroscope reading answers here")

	deep := createInteractionIssue(t, handler, "DEEP", "Navigation",
		strings.Repeat("Filler ", 2_000)+"The sextant measures altitude."+strings.Repeat(" Filler", 2_000))

	// Words of 240 letters: the 24-word window around the match spans more than the 1,500
	// characters the excerpt starts before it and the 2,500 it runs on after it, so the headline
	// is the whole excerpt, and only the excerpt's own place in the text says it was cut.
	long := strings.Repeat("filler", 40)
	reachText := strings.Repeat(long+" ", 60) + "The quadrant measures altitude." + strings.Repeat(" "+long, 60)
	reach := createInteractionIssue(t, handler, "REACH", "Survey", reachText)
	excerptStart := strings.Index(reachText, "quadrant") - 1_500
	reachSnippet := strings.Replace(reachText[excerptStart:excerptStart+4_000], "quadrant", "<mark>quadrant</mark>", 1)

	for _, test := range []struct {
		name, query, kind, id, snippet string
		cutStart, cutEnd               bool
	}{
		{
			name: "a plan window cut at both ends", query: "needs", kind: "document", id: plan,
			snippet: "table.\n:::\n\n:::plan_task{#t1 serves=&#34;dispatch://CORE-1/artifact/requirements-md#b-r2&#34; " +
				"<mark>needs</mark>=&#34;dispatch://CORE-1/artifact/plan-md#b-t0&#34;}\nDraw each page and read",
			cutStart: true, cutEnd: true,
		},
		{
			name: "a body the headline holds whole", query: "astrolabe", kind: "comment", id: short,
			snippet: "<mark>Astrolabe</mark> measures altitude.",
		},
		{
			name: "a whole body holding a tag", query: "gyroscope", kind: "comment", id: tagged,
			snippet: "Return the `Array&lt;string&gt;` the <mark>gyroscope</mark> reading answers here",
		},
		{
			name: "a deep match", query: "sextant", kind: "document", id: deep.PrimaryArtifactID,
			snippet:  strings.Repeat("Filler ", 10) + "The <mark>sextant</mark> measures altitude." + strings.Repeat(" Filler", 10),
			cutStart: true, cutEnd: true,
		},
		{
			name: "a window as wide as its excerpt", query: "quadrant", kind: "document", id: reach.PrimaryArtifactID,
			snippet: reachSnippet, cutStart: true, cutEnd: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := "/api/v1/search?q=" + url.QueryEscape(test.query)
			for _, trees := range []bool{false, true} {
				var body displaymodel.SearchResponse
				if err := json.Unmarshal(treesRequest(t, handler, target, trees).Body.Bytes(), &body); err != nil {
					t.Fatalf("decode the search answer: %v", err)
				}
				result := searchResultOf(body, test.kind, test.id)
				if result == nil {
					t.Fatalf("trees=%v: results = %#v, want %s %s", trees, body.Results, test.kind, test.id)
				}
				if result.Snippet != test.snippet {
					t.Errorf("trees=%v: snippet = %q, want %q", trees, result.Snippet, test.snippet)
				}
				if !trees {
					continue
				}
				var doc struct {
					Type  string         `json:"type"`
					Attrs map[string]any `json:"attrs"`
				}
				if err := json.Unmarshal(result.SnippetTree, &doc); err != nil {
					t.Fatalf("decode the snippet tree %s: %v", result.SnippetTree, err)
				}
				for _, end := range []struct {
					attr string
					cut  bool
				}{{pmdoc.SnippetCutStartAttr, test.cutStart}, {pmdoc.SnippetCutEndAttr, test.cutEnd}} {
					value, written := doc.Attrs[end.attr]
					if end.cut && value != true {
						t.Errorf("the tree's doc carries %s=%v, want true: %s", end.attr, value, result.SnippetTree)
					}
					if !end.cut && written {
						t.Errorf("the tree's doc carries %s=%v, want it absent: %s", end.attr, value, result.SnippetTree)
					}
				}
			}
		})
	}
}

// uploadSnippetDocument uploads a document of issue key and answers its id.
func uploadSnippetDocument(t *testing.T, handler http.Handler, key, name, content string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]string{"name": name, "content": content}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return decodeBody[uploadedArtifact](t, response).Artifact.ID
}

// postSnippetComment comments body on issue key and answers the comment's id.
func postSnippetComment(t *testing.T, handler http.Handler, key, body string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
		map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("comment %q: status=%d body=%s", body, response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response).ID
}
