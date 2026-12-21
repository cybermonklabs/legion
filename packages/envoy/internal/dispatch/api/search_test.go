package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchRequestOn is one search sent to one of the two paths the search handler serves
// (their route files): GET /api/v1/search, which declares the four members every build has read,
// and GET /api/v1/search/results, which declares all ten.
func searchRequestOn(t *testing.T, handler http.Handler, path, query string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodGet, path+"?"+query, nil, "alice")
}

func searchRequest(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	return searchRequestOn(t, handler, "/api/v1/search", query)
}

type searchCorpus struct {
	issueKey          string
	primaryArtifactID string
	commentID         string
	askID             string
	messageID         string
}

func seedSearchCorpus(t *testing.T, handler http.Handler) searchCorpus {
	t.Helper()
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n\n"+strings.Repeat("Filler sentence. ", 400)+"\n")

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Replace the sextant diagram.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Keep the quadrant?",
		"options":  []map[string]string{{"label": "Yes"}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := decodeBody[model.Ask](t, ask).ID
	answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]string{
		"text": "Use an alidade.",
	}, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answer.Code, answer.Body.String())
	}

	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Compass calibration done.",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := decodeBody[model.Message](t, message).ID

	return searchCorpus{
		issueKey:          issue.Key,
		primaryArtifactID: issue.PrimaryArtifactID,
		commentID:         commentID,
		askID:             askID,
		messageID:         messageID,
	}
}

// searchResponseOn is searchRequestOn's answer, which must be 200.
func searchResponseOn(t *testing.T, handler http.Handler, path, query string) displaymodel.SearchResponse {
	t.Helper()
	response := searchRequestOn(t, handler, path, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s: status=%d body=%s", path, query, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

func searchResponse(t *testing.T, handler http.Handler, query string) displaymodel.SearchResponse {
	t.Helper()
	return searchResponseOn(t, handler, "/api/v1/search", query)
}

func TestSearchFindsEveryKindWithSnippetsAndHrefs(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedSearchCorpus(t, handler)

	cases := []struct {
		query string
		kind  string
		id    string
		href  string
		mark  string
	}{
		{"astrolabe", "document", corpus.primaryArtifactID, "/issues/" + corpus.issueKey + "/spec?q=astrolabe", "<mark>astrolabe</mark>"},
		{"sextant", "comment", corpus.commentID, "/issues/" + corpus.issueKey + "/comments/" + corpus.commentID, "<mark>sextant</mark>"},
		{"quadrant", "ask", corpus.askID, "/issues/" + corpus.issueKey + "/asks/" + corpus.askID, "<mark>quadrant</mark>"},
		{"alidade", "ask", corpus.askID, "/issues/" + corpus.issueKey + "/asks/" + corpus.askID, "<mark>alidade</mark>"},
		{"compass", "message", corpus.messageID, "/issues/" + corpus.issueKey + "/messages/" + corpus.messageID, "<mark>Compass</mark>"},
		{"instruments", "issue", corpus.issueKey, "/issues/" + corpus.issueKey, "<mark>instruments</mark>"},
	}

	for _, test := range cases {
		t.Run(test.query, func(t *testing.T) {
			body := searchResponse(t, handler, "q="+test.query)
			// The wanted row by kind and id, not the page's first: an issue carries its primary
			// document's words in its own vector (20261105145242), so a word only the spec holds
			// answers with the issue as well as the document, and the fusion lists the issue
			// first. Which hit leads is TestSearchScoresEveryKindOnOneList's subject.
			result := searchResultOf(body, test.kind, test.id)
			if result == nil {
				t.Fatalf("results = %#v, want kind=%q id=%q", body.Results, test.kind, test.id)
			}
			if result.Href != test.href {
				t.Fatalf("href = %q, want %q", result.Href, test.href)
			}
			want := model.SearchOwner{Kind: "issue", Key: corpus.issueKey, Title: "Navigation instruments", Status: "triage"}
			if result.Owner != want {
				t.Fatalf("result owner = %#v, want %#v", result.Owner, want)
			}
			if !strings.Contains(result.Snippet, test.mark) {
				t.Fatalf("snippet %q does not contain %q", result.Snippet, test.mark)
			}
			if body.TookMS < 0 {
				t.Fatalf("took_ms = %d, want non-negative", body.TookMS)
			}
		})
	}
}

// A comment's, a message's and an ask's hit names who wrote it, so a reader of the hit alone can
// say who said it, where before the hit named nobody and the reader had to read the item too. An
// issue's hit and a document's carry no author.
func TestSearchNamesWhoWroteACommentAMessageAndAnAsk(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")
	written := func(path string, body map[string]any) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	comment := written("/comments", map[string]any{"body": "Replace the sextant diagram."})
	message := written("/messages", map[string]any{"body": "Compass calibration done."})
	ask := written("/asks", map[string]any{"question": "Keep the quadrant?", "options": []map[string]string{{"label": "Yes"}}})
	for _, row := range []struct{ query, kind, id, author string }{
		{"sextant", "comment", comment, "bob"},
		{"compass", "message", message, "bob"},
		{"quadrant", "ask", ask, "bob"},
		{"instruments", "issue", issue.Key, ""},
		{"astrolabe", "document", issue.PrimaryArtifactID, ""},
	} {
		response := searchRequest(t, handler, "q="+row.query)
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", row.query, response.Code, response.Body.String())
		}
		type authoredHit struct {
			Kind   string       `json:"kind"`
			ID     string       `json:"id"`
			Author *model.Actor `json:"author"`
		}
		var hit *authoredHit
		for _, result := range decodeBody[struct {
			Results []authoredHit `json:"results"`
		}](t, response).Results {
			if result.Kind == row.kind && result.ID == row.id {
				hit = &result
			}
		}
		switch {
		case hit == nil:
			t.Errorf("search %q answered no %s %s: %s", row.query, row.kind, row.id, response.Body.String())
		case row.author == "" && hit.Author != nil:
			t.Errorf("the %s hit names the author %+v, want none", row.kind, *hit.Author)
		case row.author != "" && (hit.Author == nil || hit.Author.ID != row.author):
			t.Errorf("the %s hit names the author %+v, want %s, who wrote it", row.kind, hit.Author, row.author)
		}
	}
}

func TestSearchLinksAnchoredIssueItemsToTheirDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")

	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"content": "Please link the quadrant handbook here.\n", "name": "expert-message.md",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("create issue artifact: status=%d body=%s", upload.Code, upload.Body.String())
	}
	secondary := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, upload).Artifact

	specComment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "astrolabe"},
		"body":   "Replace the sextant diagram.",
	}, "alice")
	if specComment.Code != http.StatusCreated {
		t.Fatalf("create spec comment: status=%d body=%s", specComment.Code, specComment.Body.String())
	}
	anchoredToSpec := decodeBody[model.Comment](t, specComment).ID

	secondaryComment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": secondary.Slug, "quote": "link"},
		"body":   "Which alidade edition?",
	}, "alice")
	if secondaryComment.Code != http.StatusCreated {
		t.Fatalf("create secondary comment: status=%d body=%s", secondaryComment.Code, secondaryComment.Body.String())
	}
	anchoredToSecondary := decodeBody[model.Comment](t, secondaryComment).ID

	secondaryAsk := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": secondary.Slug, "quote": "handbook"},
		"options":  []map[string]string{{"label": "Yes"}},
		"question": "Keep the compass appendix?",
	}, "alice")
	if secondaryAsk.Code != http.StatusCreated {
		t.Fatalf("create secondary ask: status=%d body=%s", secondaryAsk.Code, secondaryAsk.Body.String())
	}
	askOnSecondary := decodeBody[model.Ask](t, secondaryAsk).ID

	issueHref := "/issues/" + issue.Key
	cases := []struct {
		query string
		kind  string
		id    string
		href  string
	}{
		{"sextant", "comment", anchoredToSpec, issueHref + "/spec?comment=" + anchoredToSpec},
		{"alidade", "comment", anchoredToSecondary, issueHref + "/artifacts/" + secondary.Slug + "?comment=" + anchoredToSecondary},
		{"compass", "ask", askOnSecondary, issueHref + "/artifacts/" + secondary.Slug + "?ask=" + askOnSecondary},
	}
	for _, test := range cases {
		t.Run(test.query, func(t *testing.T) {
			body := searchResponse(t, handler, "q="+test.query)
			result := searchResultOf(body, test.kind, test.id)
			if result == nil {
				t.Fatalf("results = %#v, want kind=%q id=%q", body.Results, test.kind, test.id)
			}
			if result.Href != test.href {
				t.Fatalf("href = %q, want %q", result.Href, test.href)
			}
		})
	}
}

func TestSearchDocumentSnippetWindowsAroundADeepMatch(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation", strings.Repeat("Filler ", 2_000)+"The astrolabe measures altitude.")

	body := searchResponse(t, handler, "q=astrolabe")
	result := searchResultOf(body, "document", issue.PrimaryArtifactID)
	if result == nil {
		t.Fatalf("results = %#v, want document %q", body.Results, issue.PrimaryArtifactID)
	}
	if !strings.Contains(result.Snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("deep search snippet %q does not contain marked match", result.Snippet)
	}
}

func TestSearchReadsOnlyTheLatestDocumentVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Instruments", "The astrolabe measures altitude.\n")

	edit := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "astrolabe", "with": "sextant"}},
		"actor": sessionActor(),
	})
	if edit.Code != http.StatusOK {
		t.Fatalf("edit document: status=%d body=%s", edit.Code, edit.Body.String())
	}

	testwait.Until(t, "the edit's second version of the document (the versions last counted)", func() (int, bool) {
		var versions int
		if err := database.Pool.QueryRow(context.Background(), "select count(*) from artifact_versions where artifact_id = $1", issue.PrimaryArtifactID).Scan(&versions); err != nil {
			t.Fatalf("count artifact versions: %v", err)
		}
		return versions, versions >= 2
	})

	// The issue carries its primary document's words too (20261105145242), so neither it nor the
	// document may answer the word the edit replaced, and both answer the word that replaced it.
	old := searchResponse(t, handler, "q=astrolabe")
	for _, result := range old.Results {
		if result.ID == issue.PrimaryArtifactID || result.ID == issue.Key {
			t.Fatalf("stale result = %#v", result)
		}
	}
	latest := searchResponse(t, handler, "q=sextant")
	if searchResultOf(latest, "document", issue.PrimaryArtifactID) == nil || searchResultOf(latest, "issue", issue.Key) == nil {
		t.Fatalf("results = %#v, want the latest document %q and its issue %q", latest.Results, issue.PrimaryArtifactID, issue.Key)
	}
}

func TestSearchRanksTitleHitsAboveBodyHits(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := createInteractionIssue(t, handler, "SRCH", "Astrolabe", "Nothing here.")
	second := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "SRCH", "title": "Other", "spec": "An astrolabe appears twice: astrolabe.",
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create body-hit issue: status=%d body=%s", second.Code, second.Body.String())
	}

	body := searchResponse(t, handler, "q=astrolabe")
	if len(body.Results) == 0 || body.Results[0].Kind != "issue" || body.Results[0].ID != first.Key {
		t.Fatalf("results = %#v, want title hit for %q first", body.Results, first.Key)
	}
}

// An issue's keyword vector carries the text of its primary document, so an issue whose title
// shares no word with its spec is found by the spec's words; and a title match still heads the
// issue list ahead of a hit only a spec makes, because the spec rides at weight C and the key and
// the title at A (store/migrations/20261105145242_issues_search_spec.up.sql).
func TestSearchFindsAnIssueByItsSpecBelowATitleHit(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	bySpec := createInteractionIssue(t, handler, "SRCH", "Tide tables for the equinox",
		"The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.\n")
	byTitle := createSearchIssue(t, handler, "SRCH", "Tyrrhenian survey", "Nothing of note.\n")

	phrase := searchResponse(t, handler, url.Values{"q": {"rhumb lines"}}.Encode())
	if !slices.Contains(searchIssueKeys(phrase), bySpec.Key) {
		t.Fatalf("results = %#v, want issue %q for a phrase its spec alone holds", phrase.Results, bySpec.Key)
	}

	shared := searchResponse(t, handler, "q=Tyrrhenian")
	if keys := searchIssueKeys(shared); !slices.Equal(keys, []string{byTitle, bySpec.Key}) {
		t.Fatalf("issue results = %v, want the title hit %q before the spec-only hit %q (results %#v)",
			keys, byTitle, bySpec.Key, shared.Results)
	}
}

// searchIssueKeys is the keys of a response's issue results, in the order the page lists them.
func searchIssueKeys(body displaymodel.SearchResponse) []string {
	var keys []string
	for _, result := range body.Results {
		if result.Kind == "issue" {
			keys = append(keys, result.ID)
		}
	}
	return keys
}

// searchResultOf is the response's result of one kind and id, or nil when the page holds none.
func searchResultOf(body displaymodel.SearchResponse, kind, id string) *displaymodel.SearchResult {
	for index := range body.Results {
		if body.Results[index].Kind == kind && body.Results[index].ID == id {
			return &body.Results[index]
		}
	}
	return nil
}

// createSearchIssue files another issue in a project that already exists, past the duplicate-title
// check, and returns its key.
func createSearchIssue(t *testing.T, handler http.Handler, project, title, spec string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response).Key
}

// One list, scored across every kind: a hit's place on the page is its own score and never its
// kind. Three issues hold the term in their titles, the strongest hit there is, and one comment
// holds it once in a body of filler, the weakest - and that comment has its kind to itself. All
// three issues list before it. Merging five per-kind lists by position put the comment second,
// ahead of two of them, because it led a list of its own and a tie went to the kind named first.
// The scores say the order is the score's: reciprocal rank fusion, where
// each issue is on the body list and the title list at one of the first three places of each, and
// the comment on the body list alone, fourth, at 1/64.
func TestSearchScoresEveryKindOnOneList(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	// No spec holds the term, so no document and no ask answers and the two kinds in play are the
	// crowded one and the lonely one.
	const quiet = "Nothing of note.\n"
	crowded := []string{createInteractionIssue(t, handler, "SRCH", "Astrolabe survey", quiet).Key}
	for range 2 {
		crowded = append(crowded, createSearchIssue(t, handler, "SRCH", "Astrolabe survey", quiet))
	}
	host := createSearchIssue(t, handler, "SRCH", "Harbour logbook", quiet)
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments", map[string]any{
		"body": strings.Repeat("Filler sentence. ", 40) + "The astrolabe needs a new rete.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	body := searchResponse(t, handler, "q=astrolabe")
	kinds := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		kinds = append(kinds, result.Kind)
	}
	if want := []string{"issue", "issue", "issue", "comment"}; !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v: the weak comment must not outrank a strong issue for having its kind to itself (results %#v)",
			kinds, want, body.Results)
	}
	if keys := searchIssueKeys(body); !slices.Equal(slices.Sorted(slices.Values(keys)), slices.Sorted(slices.Values(crowded))) {
		t.Fatalf("issue results = %v, want the three title hits %v", keys, crowded)
	}
	if body.Total != 4 || body.Reachable != 4 {
		t.Fatalf("total=%d reachable=%d, want 4 and 4", body.Total, body.Reachable)
	}
	// The three issues take places 1 to 3 of the body list and of the title list, in an order their
	// equal BM25 scores leave to the read, so each scores 1/(60+b) + 1/(60+t) for some b and t of
	// 1 to 3 and the three together score twice 1/61 + 1/62 + 1/63. The comment is fourth on the
	// body list and on no other: 1/64.
	place := func(n int) float64 { return 1.0 / (searchFusionK + float64(n)) }
	wantComment, issuesTogether := place(4), 2*(place(1)+place(2)+place(3))
	issues := 0.0
	for _, result := range body.Results {
		switch result.Kind {
		case "comment":
			if math.Abs(result.Rank-wantComment) > 1e-9 {
				t.Errorf("comment %s scored %v, want %v: fourth on the body list alone", result.ID, result.Rank, wantComment)
			}
		default:
			issues += result.Rank
			if result.Rank < 2*place(3)-1e-9 || result.Rank > 2*place(1)+1e-9 {
				t.Errorf("issue %s scored %v, want between %v and %v: a place of 1 to 3 on each of the body and the title list",
					result.ID, result.Rank, 2*place(3), 2*place(1))
			}
		}
	}
	if math.Abs(issues-issuesTogether) > 1e-9 {
		t.Errorf("the three issues scored %v together, want %v: places 1 to 3 of the body list and of the title list", issues, issuesTogether)
	}
	hit := searchResultOf(body, "comment", commentID)
	if hit == nil {
		t.Fatalf("results = %#v, want the comment %s among them, or the comparison above decided nothing", body.Results, commentID)
	}
	for _, result := range body.Results[:3] {
		if result.Rank <= hit.Rank {
			t.Errorf("issue %s scored %v, want it above the one-word comment hit's %v", result.ID, result.Rank, hit.Rank)
		}
	}
}

// An issue's key searched alone lists that issue first, though ts_rank_cd scores the key no
// higher than the title of an issue created after it that cites it.
func TestSearchListsAnIssueFirstForItsOwnKey(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	cited := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "")
	citing := createSearchIssue(t, handler, "SRCH", cited.Key+" follow-up", "")

	for _, query := range []string{cited.Key, strings.ToLower(cited.Key)} {
		t.Run(query, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {query}}.Encode())
			if len(body.Results) != 2 {
				t.Fatalf("results = %#v, want the cited and the citing issue", body.Results)
			}
			if body.Results[0].ID != cited.Key || body.Results[1].ID != citing {
				t.Fatalf("results = %s then %s, want %s first", body.Results[0].ID, body.Results[1].ID, cited.Key)
			}
		})
	}
}

// A key names its issue wherever it stands among the query's plain words, and every issue the
// query names leads the page, in the order the query names them (searchOwnIssueKeys,
// searchKeysIn): a key alone, a key beside words its issue does not hold, a key beside words an
// issue citing it holds with the key itself, a key inside a link, and three keys at once. Only a
// key in its hyphen form names one: beside other words, a project and a number with a space
// between them, or a number alone, names nothing, nor does a word no issue holds as its key or a
// key the query excludes, and a project filter still leaves a named issue out. A search at a cut
// reads the keys of a longer query too.
//
// Each row is read by the full search and by the keystroke request (keywords_only=true). The
// server has an embedder, so its full search runs the meaning statement, which the answer not
// being marked degraded shows. The embedder answers every text it was given no vector for, the
// query and each item alike, with one vector, so the meaning list holds every embedded item at
// one cosine; what puts a named issue first in both modes is searchOwnKeyLead, which each
// row that leads asserts. The cut's world is the fixture a search at a cut is tested on, with its
// stand-in embedder.
func TestSearchLeadsWithEveryIssueTheQueryNamesByKey(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	named := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "").Key
	logbook := createSearchIssue(t, handler, "SRCH", "Harbour logbook", "")
	lamp := createSearchIssue(t, handler, "SRCH", "Lighthouse lamp", "")
	chain := createSearchIssue(t, handler, "SRCH", "Anchor chain", "")
	// The query of three keys names them in an order that is neither their keys' order nor its
	// reverse, which is their recency, so only the query's own order can list them so.
	threeKeys := []string{lamp, chain, logbook}
	sorted := slices.Sorted(slices.Values(threeKeys))
	reversed := slices.Clone(sorted)
	slices.Reverse(reversed)
	if slices.Equal(threeKeys, sorted) || slices.Equal(threeKeys, reversed) {
		t.Fatalf("%v is in key order, or its reverse, so the query's order is not what the test reads", threeKeys)
	}
	citing := createSearchIssue(t, handler, "SRCH", named+" follow-up", "")
	// Three issues hold the three words of a query whose key names an issue holding none of them.
	for _, pier := range []string{"north", "south", "east"} {
		createSearchIssue(t, handler, "SRCH", "Tide gauge survey of the "+pier+" pier", "")
	}
	kernel := createSearchIssue(t, handler, "SRCH", "Linux 5 kernel upgrade", "")
	deploy := createSearchIssue(t, handler, "SRCH", "Deploy 5 now, before the freeze", "")
	tokenizer := createSearchIssue(t, handler, "SRCH", "GPT-4 tokenizer notes", "")
	// LINUX-5 is the issue `linux 5 kernel` would name if a project and a number with a space
	// between them named one inside a longer query, and LINUX-5 and citing, SRCH-5, the issues
	// `deploy 5 now` would name if a number alone did. Neither title holds another word of them.
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "LINUX", "name": "LINUX project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project LINUX: status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := database.Pool.Exec(context.Background(), "update projects set next_number = 5 where key = 'LINUX'"); err != nil {
		t.Fatalf("move LINUX to number 5: %v", err)
	}
	boot := createSearchIssue(t, handler, "LINUX", "Boot loader", "")
	if boot != "LINUX-5" || citing != "SRCH-5" {
		t.Fatalf("the issues numbered 5 are %q and %q, want LINUX-5 and SRCH-5", boot, citing)
	}
	// An issue that writes the key twice and every other word of the query, as an issue citing
	// another writes it, which BM25 ranks above the named issue, whose own text holds the key once
	// and no other word of the query.
	echo := createSearchIssue(t, handler, "SRCH", named+"'s anchor drill", "The "+named+" anchor drill, repeated after "+named+".")

	both := func(t *testing.T, handler http.Handler, query url.Values, check func(*testing.T, displaymodel.SearchResponse)) {
		t.Helper()
		for _, mode := range []struct{ name, suffix string }{{"full search", ""}, {"keywords_only", "&keywords_only=true"}} {
			t.Run(mode.name, func(t *testing.T) {
				body := searchResponse(t, handler, query.Encode()+mode.suffix)
				if body.Degraded != "" {
					t.Fatalf("answered degraded %q; want the %s statement, not its fallback", body.Degraded, mode.name)
				}
				check(t, body)
			})
		}
	}
	// A leading issue's rank must be the lead, not a place the lists alone could give it.
	leads := func(t *testing.T, body displaymodel.SearchResponse, keys ...string) {
		t.Helper()
		want := make([]string, 0, len(keys))
		for _, key := range keys {
			want = append(want, "issue "+key)
		}
		listed := searchRowsOf(body)
		if len(listed) < len(want) || !slices.Equal(listed[:len(want)], want) {
			t.Fatalf("results = %v, want %v first", listed, want)
		}
		for _, result := range body.Results[:len(want)] {
			if result.Rank < searchOwnKeyLead {
				t.Fatalf("%s leads at %v, below searchOwnKeyLead: the lists put it there, not its key (results %v)", result.ID, result.Rank, listed)
			}
		}
	}
	// namesNone fails t unless the page lists the issue first first and no result stands above one
	// that outscores it. Only an issue the query names stands above a row that outscores it by its
	// lists alone, by searchOwnKeyLead, so a page whose ranks never rise names no issue.
	namesNone := func(t *testing.T, body displaymodel.SearchResponse, first string) {
		t.Helper()
		listed := searchRowsOf(body)
		if len(listed) == 0 || listed[0] != "issue "+first {
			t.Fatalf("results = %v, want the issue %s, which holds every word of the query, first", listed, first)
		}
		for index, result := range body.Results {
			if result.Rank >= searchOwnKeyLead {
				t.Fatalf("the %s %s scored %v, the lead of an issue the query names, though the query names no issue (results %v)",
					result.Kind, result.ID, result.Rank, listed)
			}
			if index > 0 && result.Rank > body.Results[index-1].Rank {
				t.Fatalf("the %s %s scored %v and stands below a row that scored %v (results %v)",
					result.Kind, result.ID, result.Rank, body.Results[index-1].Rank, listed)
			}
		}
	}
	absent := func(t *testing.T, body displaymodel.SearchResponse, key string) {
		t.Helper()
		if searchResultOf(body, "issue", key) != nil {
			t.Fatalf("results = %v, want no %s", searchRowsOf(body), key)
		}
	}
	// A key the query's conditions leave out names no hit: the issue is absent, no row has the
	// lead, and the total counts the rows listed and not the issue as well.
	failsConditions := func(t *testing.T, body displaymodel.SearchResponse, key string) {
		t.Helper()
		absent(t, body, key)
		for _, result := range body.Results {
			if result.Rank >= searchOwnKeyLead {
				t.Fatalf("the %s %s scored %v, the lead of a named issue (results %v)", result.Kind, result.ID, result.Rank, searchRowsOf(body))
			}
		}
		if body.Total != len(body.Results) {
			t.Fatalf("total = %d beside %d results %v, want the rows listed counted alone", body.Total, len(body.Results), searchRowsOf(body))
		}
	}

	rows := []struct {
		name  string
		query url.Values
		check func(*testing.T, displaymodel.SearchResponse)
	}{
		{"a key alone", url.Values{"q": {named}}, func(t *testing.T, body displaymodel.SearchResponse) {
			leads(t, body, named)
			if searchResultOf(body, "issue", citing) == nil {
				t.Fatalf("results = %v, want %s, whose title cites the key, after it", searchRowsOf(body), citing)
			}
		}},
		// The three survey issues hold every word but the key, and the named issue none of them,
		// so only the key can put it among the first three, and it is first.
		{"a lowercase key and three words three other issues hold", url.Values{"q": {strings.ToLower(named) + " tide gauge survey"}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, named) }},
		// echo holds the key twice and both other words; the named issue holds the key once.
		{"a key and words an issue citing it holds with the key", url.Values{"q": {named + " anchor drill"}},
			func(t *testing.T, body displaymodel.SearchResponse) {
				leads(t, body, named)
				if searchResultOf(body, "issue", echo) == nil {
					t.Fatalf("results = %v, want %s, which cites the key beside every other word, after it", searchRowsOf(body), echo)
				}
			}},
		{"a key and words no item holds", url.Values{"q": {logbook + " quokka marmalade"}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, logbook) }},
		{"a key and a word another issue holds", url.Values{"q": {named + " harbour"}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, named) }},
		{"a project and a number with a space between them, among words", url.Values{"q": {"linux 5 kernel"}},
			func(t *testing.T, body displaymodel.SearchResponse) { namesNone(t, body, kernel) }},
		{"a number alone among words", url.Values{"q": {"deploy 5 now"}},
			func(t *testing.T, body displaymodel.SearchResponse) { namesNone(t, body, deploy) }},
		{"a key inside a link", url.Values{"q": {"see dispatch://" + lamp + "/spec harbour"}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, lamp) }},
		{"three keys, in neither key nor recency order", url.Values{"q": {strings.Join(threeKeys, " ")}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, threeKeys...) }},
		// A quote makes the query one of operators, which holds the named issue to every word.
		{"a quoted key beside a word its issue holds", url.Values{"q": {`"` + lamp + `" lighthouse`}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, lamp) }},
		{"a key no issue holds", url.Values{"q": {"gpt-4 tokenizer"}},
			func(t *testing.T, body displaymodel.SearchResponse) { namesNone(t, body, tokenizer) }},
		{"a word whose project part is one letter", url.Values{"q": {"x-1 tokenizer"}},
			func(t *testing.T, body displaymodel.SearchResponse) { namesNone(t, body, tokenizer) }},
		{"a key numbered 0", url.Values{"q": {"srch-0 tokenizer"}},
			func(t *testing.T, body displaymodel.SearchResponse) { namesNone(t, body, tokenizer) }},
		{"an excluded key", url.Values{"q": {"-" + lamp + " harbour"}}, func(t *testing.T, body displaymodel.SearchResponse) {
			namesNone(t, body, logbook)
			absent(t, body, lamp)
		}},
		{"a key in an excluded phrase", url.Values{"q": {`-"lighthouse ` + lamp + `" harbour`}}, func(t *testing.T, body displaymodel.SearchResponse) {
			namesNone(t, body, logbook)
			absent(t, body, lamp)
		}},
		{"a key excluded inside parentheses", url.Values{"q": {"(-" + lamp + ") harbour"}}, func(t *testing.T, body displaymodel.SearchResponse) {
			namesNone(t, body, logbook)
			absent(t, body, lamp)
		}},
		// The named issue's title holds navigation and no item holds the key beside the phrase,
		// so the query's conditions leave the issue out, and the phrase row out entirely.
		{"a key beside an excluded word its issue holds", url.Values{"q": {named + " -navigation"}},
			func(t *testing.T, body displaymodel.SearchResponse) {
				failsConditions(t, body, named)
				if searchResultOf(body, "issue", citing) == nil {
					t.Fatalf("results = %v, want %s, which holds the key and not the excluded word", searchRowsOf(body), citing)
				}
			}},
		{"a key beside a phrase its issue lacks", url.Values{"q": {named + ` "harbour logbook"`}},
			func(t *testing.T, body displaymodel.SearchResponse) {
				failsConditions(t, body, named)
				if len(body.Results) != 0 {
					t.Fatalf("results = %v, want none: no item holds the key beside the phrase", searchRowsOf(body))
				}
			}},
		{"a key the query also excludes", url.Values{"q": {named + " -" + named}},
			func(t *testing.T, body displaymodel.SearchResponse) { failsConditions(t, body, named) }},
		{"a key beside an excluded word its issue lacks", url.Values{"q": {named + " -harbour"}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, named) }},
		{"a key beside a phrase its issue holds", url.Values{"q": {named + ` "navigation instruments"`}},
			func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, named) }},
		// The filter's project holds an issue of a word of the query, so the page is not empty
		// and the named issue's absence is the filter's doing.
		{"a key and a filter of another project", url.Values{"q": {named + " boot"}, "project": {"LINUX"}},
			func(t *testing.T, body displaymodel.SearchResponse) {
				namesNone(t, body, boot)
				absent(t, body, named)
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) { both(t, handler, row.query, row.check) })
	}

	t.Run("at a cut", func(t *testing.T) {
		w := newSearchAtCutWorld(t, "CUTK", "Navigation instruments", "")
		for _, pier := range []string{"north", "south", "east"} {
			createSearchIssue(t, w.handler, "CUTK", "Tide gauge survey of the "+pier+" pier", "")
		}
		cut := w.cut(t)
		w.fill(t, cut)
		atCut := func(q string) url.Values { return url.Values{"q": {q}, asOfParameter: {cut.String()}} }
		for _, q := range []string{w.issue, strings.ToLower(w.issue) + " tide gauge survey", w.issue + " -sextant", w.issue + ` "navigation instruments"`} {
			t.Run(q, func(t *testing.T) {
				both(t, w.handler, atCut(q), func(t *testing.T, body displaymodel.SearchResponse) { leads(t, body, w.issue) })
			})
		}
		for _, q := range []string{w.issue + " -navigation", w.issue + ` "tide gauge"`, w.issue + " -" + w.issue} {
			t.Run(q, func(t *testing.T) {
				both(t, w.handler, atCut(q), func(t *testing.T, body displaymodel.SearchResponse) { failsConditions(t, body, w.issue) })
			})
		}
	})
}

// A query that writes an operator holds a named issue to it on the vector the other keyword arms
// test, the issue's row in search_items (searchNamedKeyMeets), and not on issues.search: the two
// can differ, as where search_items holds each word of a slash-joined token that issues.search
// holds whole. So for each query the named issue is on the page, in either mode, exactly when its
// search_items vector matches the query's websearch_to_tsquery, read from search_items itself. The
// excluded word of the first query is a part of the title's Dispatch/Legion/Envoy; the second
// excludes a word the title holds alone, which leaves the issue out whichever vector is tested, and
// the third one the title lacks, which keeps it in, so the check meets both outcomes. Until #10045
// splits slash-joined words, search_items copies issues.search, so this test passes whichever
// vector the arm tests; once it does, the first query tells the two vectors apart.
func TestANamedIssueMeetsTheQueryOnItsSearchItemsVector(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	named := createInteractionIssue(t, handler, "SRCH", "Dispatch/Legion/Envoy rollout", "").Key
	ctx := context.Background()
	for _, row := range []struct {
		query string
		// matches is what the issue's search_items vector must answer, or nil where that depends
		// on how search_items reads a slash-joined token.
		matches *bool
	}{
		{named + " -legion", nil},
		{named + " -rollout", new(false)},
		{named + " -harbour", new(true)},
	} {
		for _, mode := range []struct{ name, suffix string }{{"full search", ""}, {"keywords_only", "&keywords_only=true"}} {
			t.Run(row.query+", "+mode.name, func(t *testing.T) {
				body := searchResponse(t, handler, url.Values{"q": {row.query}}.Encode()+mode.suffix)
				if body.Degraded != "" {
					t.Fatalf("answered degraded %q; want the %s statement, not its fallback", body.Degraded, mode.name)
				}
				var matches bool
				if err := database.Pool.QueryRow(ctx, `select search @@ websearch_to_tsquery('english', $1) from search_items
					where kind = 'issue' and id = $2`, row.query, named).Scan(&matches); err != nil {
					t.Fatalf("read %s's search_items vector against %q: %v", named, row.query, err)
				}
				if row.matches != nil && matches != *row.matches {
					t.Fatalf("%s's search_items vector answers %t to %q, want %t", named, matches, row.query, *row.matches)
				}
				if listed := searchResultOf(body, "issue", named) != nil; listed != matches {
					t.Fatalf("%s listed = %t, and its search_items vector answers %t to %q: results %v",
						named, listed, matches, row.query, searchRowsOf(body))
				}
			})
		}
	}
}

// The keys a longer query names are the hyphen-form keys its plain words hold, wherever each
// stands in its word, spelled as a whole-query key is spelled (searchKeyForms), in the query's
// order, each once and at most contracts.SearchKindDepth of them. An excluded word or phrase
// names nothing, and a dash inside a positive phrase is the phrase's own; the space form and a
// number alone name nothing beside other words; a project part of one letter, or more than ten,
// is no project key (contracts.ProjectKeyPattern), a number of 0 is no issue's, and a key that
// runs into further letters or digits of any script, or into a dot and a digit (a version,
// zlib-1.3.1), is part of a longer word. A word of the key's shape that no issue holds, gpt-4, is
// read: the issue arm matches it against no issue, which
// TestSearchLeadsWithEveryIssueTheQueryNamesByKey holds.
func TestSearchReadsTheKeysALongerQueryNames(t *testing.T) {
	t.Parallel()
	many := make([]string, contracts.SearchKindDepth+1)
	for index := range many {
		many[index] = fmt.Sprintf("CORE-%d", index+1)
	}
	for _, c := range []struct {
		query string
		keys  []string
	}{
		{"CORE-977 census grades", []string{"CORE-977"}},
		{"census grades core-977", []string{"CORE-977"}},
		{"core-012 then CORE-12", []string{"CORE-12"}},
		{"CORE-2 CORE-1 CORE-2", []string{"CORE-2", "CORE-1"}},
		{`"CORE-977 census" grades`, []string{"CORE-977"}},
		{`"two -CORE-977" grades`, []string{"CORE-977"}},
		{"CORE-977's census", []string{"CORE-977"}},
		{"(CORE-1042), notes", []string{"CORE-1042"}},
		{"see dispatch://CORE-1042/spec", []string{"CORE-1042"}},
		{"CORE-977 or census OR CORE-3", []string{"CORE-977", "CORE-3"}},
		{"<CORE-999> census", []string{"CORE-999"}},
		{"gpt-4 tokenizer", []string{"GPT-4"}},
		{strings.Join(many, " "), many[:contracts.SearchKindDepth]},
		{"-CORE-977 census", []string{}},
		{"census -CORE-1 CORE-2", []string{"CORE-2"}},
		{`-"two CORE-977" census`, []string{}},
		{`- "CORE-977" census`, []string{}},
		{"(-CORE-977) census", []string{}},
		{"CORE-0 census", []string{}},
		{"infra-0 retry", []string{}},
		{"CORE-000 census", []string{}},
		{"x-1 census", []string{}},
		{"ABCDEFGHIJK-1 census", []string{}},
		{"CORE-1234567890 census", []string{}},
		{"core-12abc census", []string{}},
		{"snake_CORE-12 census", []string{}},
		{"éCORE-1 notes", []string{}},
		{"CORE-1é notes", []string{}},
		{"CORE-1２ notes", []string{}},
		{"zlib-1.3.1 inflate", []string{}},
		{"linux-6.8 build", []string{}},
		{"CORE-1042.md notes", []string{"CORE-1042"}},
		{"see CORE-1042.", []string{"CORE-1042"}},
		{"CORE-1042.x and CORE-7.", []string{"CORE-1042", "CORE-7"}},
		{"CORE 1042 census", []string{}},
		{"linux 5 kernel", []string{}},
		{"deploy 5 now", []string{}},
	} {
		if keys := searchKeysIn(readSearchQuery(c.query).words); !slices.Equal(keys, c.keys) {
			t.Errorf("%q names %q, want %q", c.query, keys, c.keys)
		}
	}
	// A query that is wholly one key form names no issue numbered 0 either, in any form.
	for _, c := range []struct {
		query  string
		keys   []string
		number int
	}{
		{"CORE-12", []string{"CORE-12"}, 0},
		{"CORE-0", nil, 0},
		{"core 000", nil, 0},
		{"core0", nil, 0},
		{"core10", []string{"CORE-10"}, 0},
	} {
		if keys, number := searchKeyForms(c.query); !slices.Equal(keys, c.keys) || number != c.number {
			t.Errorf("searchKeyForms(%q) = %q, %d; want %q, %d", c.query, keys, number, c.keys, c.number)
		}
	}
}

func TestSearchKeyWithoutHyphen(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := createInteractionIssue(t, handler, "ACME", "Navigation instruments", "").Key
	second := createInteractionIssue(t, handler, "ACME2", "Calibration instruments", "").Key

	for _, tc := range []struct {
		query   string
		project string
		first   string
	}{
		{query: "acme1", first: first},
		{query: "acme21", first: second},
		{query: "1", project: "ACME2", first: second},
		{query: "1", first: first},
	} {
		t.Run(tc.query+"/"+tc.project, func(t *testing.T) {
			params := url.Values{"q": {tc.query}, "kind": {"issue"}, "keywords_only": {"true"}}
			if tc.project != "" {
				params.Set("number_project", tc.project)
			}
			body := searchResponse(t, handler, params.Encode())
			if len(body.Results) == 0 || body.Results[0].ID != tc.first {
				t.Fatalf("results = %+v, want %s first", body.Results, tc.first)
			}
		})
	}
}

// Each kind lists only its best contracts.SearchKindDepth matches: total counts every match and
// reachable the rows the pages can return. Consecutive offsets walk those rows in one order, and
// an offset past them answers no rows with the same counts.
//
// The messages are written in one transaction on the test's database rather than posted one by
// one: the subject is how search pages and counts them, not the route that creates them, whose
// rows TestSearchFindsEveryKindWithSnippetsAndHrefs searches through that route. Each is written
// with its graph node, as the route writes it (seedSearchMessages), so search reads it through
// that node's visibility (refs.VisibleEnd) as it reads a posted message, and not as a row no node
// names, which it shows every reader. The messages_search trigger (migrations 0061 and 0087)
// fills its vector from its body on insert, and the message arm reads that vector and the issue
// the row is on. Every message ranks the same and carries its issue's updated_at as its recency,
// so the order the offsets walk is the messages' ids, whatever created_at they share.
func TestSearchPagesTheFusedOrderAndCountsEveryMatch(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation", "")
	seeded := seedSearchMessages(t, database, issue.Key, contracts.SearchKindDepth+1)
	var noded int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_nodes where kind = $1 and id = any($2)
	`, graphstore.KindMessage, seeded).Scan(&noded); err != nil {
		t.Fatalf("count the nodes of the %d seeded messages: %v", len(seeded), err)
	}
	if noded != len(seeded) {
		t.Fatalf("graph_nodes holds a message node for %d of the %d seeded messages, want one for each", noded, len(seeded))
	}

	page := func(offset int) displaymodel.SearchResponse {
		t.Helper()
		body := searchResponse(t, handler, fmt.Sprintf("q=sextant&limit=50&offset=%d", offset))
		if body.Total != contracts.SearchKindDepth+1 || body.Reachable != contracts.SearchKindDepth ||
			body.Limit != 50 || body.Offset != offset {
			t.Fatalf("offset %d: total=%d reachable=%d limit=%d offset=%d, want %d, %d, 50, %d",
				offset, body.Total, body.Reachable, body.Limit, body.Offset,
				contracts.SearchKindDepth+1, contracts.SearchKindDepth, offset)
		}
		return body
	}
	ids := func(results []displaymodel.SearchResult) []string {
		out := make([]string, 0, len(results))
		for _, result := range results {
			out = append(out, result.ID)
		}
		return out
	}

	first, overlapping, second := page(0), page(25), page(50)
	if len(first.Results) != 50 || len(second.Results) != 50 {
		t.Fatalf("pages hold %d and %d results, want 50 each", len(first.Results), len(second.Results))
	}
	if !slices.Equal(ids(overlapping.Results[:25]), ids(first.Results[25:])) ||
		!slices.Equal(ids(overlapping.Results[25:]), ids(second.Results[:25])) {
		t.Fatal("offset 25 does not continue the order offsets 0 and 50 walk")
	}
	seen := map[string]bool{}
	for _, id := range append(ids(first.Results), ids(second.Results)...) {
		if seen[id] {
			t.Fatalf("message %s is on both pages", id)
		}
		seen[id] = true
	}
	if past := page(contracts.SearchKindDepth); len(past.Results) != 0 {
		t.Fatalf("offset %d results = %#v, want none", contracts.SearchKindDepth, past.Results)
	}
}

// seedSearchMessages writes count messages by alice on issueKey, the nth saying "Sextant reading
// n.", and answers their ids. It writes each message's row and its graph node, as
// createStoredMessage writes them, in one transaction, and leaves out of that transaction the
// issue's owner lock (lockIssue), a keyed request's recovery point (queueRequestKeyRecovery), the
// event, and the block and reference index (planPendingItem, indexWrite). Search reads none of
// those: its keyword message arm reads the row and its issue, the filter over every arm reads the
// node's visibility (searchKindsCTE), and the page reads message_blocks only for the blocks a
// meaning window covers (searchPageAndTailReading), which a server with no embedder has none of.
// The seed records no event, so the node's facts carry none (graphstore.NoEvent), where the
// route's carry the message's own.
func seedSearchMessages(t *testing.T, database *store.Store, issueKey string, count int) []string {
	t.Helper()
	ctx := context.Background()
	author := model.Actor{Kind: "user", ID: "alice"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed of %d messages: %v", count, err)
	}
	defer tx.Rollback(ctx)
	var ids []string
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `
		select array_agg(gen_random_uuid()::text), now() from generate_series(1, $1::int)
	`, count).Scan(&ids, &createdAt); err != nil {
		t.Fatalf("draw the ids of %d messages: %v", count, err)
	}
	nodes := make([]graphstore.Uncaused, len(ids))
	for index, id := range ids {
		if nodes[index], err = planMessageNode(ctx, tx, id, &issueKey, nil, author, nil, createdAt); err != nil {
			t.Fatalf("plan the node of message %s: %v", id, err)
		}
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range nodes {
			graphstore.QueueNodes(b, node)
		}
		b.Queue("", `
			insert into messages (id, issue_key, author, body, created_at)
			select seeded.id::uuid, $2, $3::jsonb, 'Sextant reading ' || seeded.n || '.', $4::timestamptz
			from unnest($1::text[]) with ordinality as seeded(id, n)
		`, ids, issueKey, author, createdAt)
		for _, node := range nodes {
			graphstore.QueueCaused(b, node, graphstore.NoEvent)
		}
		return nil
	}); err != nil {
		t.Fatalf("write %d messages and their nodes: %v", count, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed of %d messages: %v", count, err)
	}
	return ids
}

func TestSearchFiltersByProjectAndHonoursLimit(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := createInteractionIssue(t, handler, "SRCH", "Astrolabe", "An astrolabe measures altitude.")
	second := createInteractionIssue(t, handler, "OTHER", "Astrolabe", "An astrolabe measures altitude.")

	filtered := searchResponse(t, handler, "q=astrolabe&project=SRCH")
	if len(filtered.Results) == 0 {
		t.Fatal("project-filtered search returned no results")
	}
	for _, result := range filtered.Results {
		if result.Owner.Key != first.Key {
			t.Fatalf("project-filtered result = %#v, want only %q", result, first.Key)
		}
	}

	limited := searchResponse(t, handler, "q=astrolabe&limit=1")
	if len(limited.Results) != 1 {
		t.Fatalf("limited results = %#v, want exactly one", limited.Results)
	}
	if limited.Results[0].Owner.Key != first.Key && limited.Results[0].Owner.Key != second.Key {
		t.Fatalf("limited result = %#v, want one seeded issue", limited.Results[0])
	}

	empty := searchResponse(t, handler, "q=astrolabe&project=NONE")
	if empty.Results == nil || len(empty.Results) != 0 {
		t.Fatalf("unknown-project results = %#v, want non-nil empty slice", empty.Results)
	}
}

func TestSearchFindsStandaloneProjectDocumentsAndTheirDiscussions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, project := range []map[string]string{
		{"key": "CORE", "name": "Core"},
		{"key": "OTHER", "name": "Other"},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", project, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project["key"], response.Code, response.Body.String())
		}
	}

	document := createProjectDocument(t, handler, "CORE", "Navigation design", "# Design\nThe astrolabe finds latitude.\n")
	_ = createProjectDocument(t, handler, "OTHER", "Other design", "# Design\nThe astrolabe finds latitude.\n")

	askResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Should the quadrant be included?",
		"actor":    sessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)

	commentResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body":  "Keep the alidade in the diagram.",
		"actor": sessionActor(),
	})
	if commentResponse.Code != http.StatusCreated {
		t.Fatalf("create document comment: status=%d body=%s", commentResponse.Code, commentResponse.Body.String())
	}
	comment := decodeBody[model.Comment](t, commentResponse)

	owner := model.SearchOwner{
		Kind:       "document",
		Project:    "CORE",
		Slug:       document.Slug,
		ArtifactID: document.ID,
		Name:       document.Name,
	}
	cases := []struct {
		query string
		kind  string
		id    string
		href  string
	}{
		{"astrolabe", "document", document.ID, "/projects/CORE/documents/" + document.Slug + "?q=astrolabe"},
		{"quadrant", "ask", ask.ID, "/projects/CORE/documents/" + document.Slug + "?ask=" + ask.ID},
		{"alidade", "comment", comment.ID, "/projects/CORE/documents/" + document.Slug + "?comment=" + comment.ID},
	}
	for _, test := range cases {
		t.Run(test.query, func(t *testing.T) {
			results := searchResponse(t, handler, "q="+test.query)
			var result *displaymodel.SearchResult
			for index := range results.Results {
				candidate := &results.Results[index]
				if candidate.Kind == test.kind && candidate.ID == test.id {
					result = candidate
					break
				}
			}
			if result == nil {
				t.Fatalf("results = %#v, want kind=%q id=%q", results.Results, test.kind, test.id)
			}
			if result.Href != test.href {
				t.Fatalf("href = %q, want %q", result.Href, test.href)
			}
			if result.Owner != owner {
				t.Fatalf("owner = %#v, want %#v", result.Owner, owner)
			}
		})
	}

	filtered := searchResponse(t, handler, "q=astrolabe&project=CORE")
	if len(filtered.Results) != 1 || filtered.Results[0].Owner != owner {
		t.Fatalf("project-filtered results = %#v, want only %#v", filtered.Results, owner)
	}
}

// Agent clients built before the owner-only search shape (#1119) render an issue-owned hit from
// result.issue.{key,status,title}. The server keeps emitting that object beside owner until no
// installed client predates the change; a project-document hit never had one and must not gain one.
func TestSearchIssueOwnedHitsCarryTheLegacyIssueField(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedSearchCorpus(t, handler)
	document := createProjectDocument(t, handler, "SRCH", "Standalone chart", "# Chart\nThe astrolabe on its own page.\n")

	hits := func(query string) []map[string]any {
		response := searchRequest(t, handler, "q="+query)
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
		}
		body := decodeBody[struct {
			Results []map[string]any `json:"results"`
		}](t, response)
		return body.Results
	}
	find := func(query, kind, id string) map[string]any {
		t.Helper()
		for _, hit := range hits(query) {
			if hit["kind"] == kind && hit["id"] == id {
				return hit
			}
		}
		t.Fatalf("search %q returned no %s %s", query, kind, id)
		return nil
	}

	for _, test := range []struct{ query, kind, id string }{
		{"instruments", "issue", corpus.issueKey},
		{"astrolabe", "document", corpus.primaryArtifactID},
		{"sextant", "comment", corpus.commentID},
		{"quadrant", "ask", corpus.askID},
		{"compass", "message", corpus.messageID},
	} {
		t.Run("issue-owned "+test.kind, func(t *testing.T) {
			hit := find(test.query, test.kind, test.id)
			owner, _ := hit["owner"].(map[string]any)
			issue, ok := hit["issue"].(map[string]any)
			if !ok {
				t.Fatalf("hit = %#v, want an issue object mirroring owner", hit)
			}
			want := map[string]any{"key": owner["key"], "title": owner["title"], "status": owner["status"]}
			if len(issue) != len(want) || issue["key"] != want["key"] || issue["title"] != want["title"] || issue["status"] != want["status"] {
				t.Fatalf("issue = %#v, want %#v", issue, want)
			}
			if issue["key"] != corpus.issueKey || issue["status"] != "triage" || issue["title"] != "Navigation instruments" {
				t.Fatalf("issue = %#v, want key=%q status=triage title=%q", issue, corpus.issueKey, "Navigation instruments")
			}
		})
	}

	t.Run("project-document-owned", func(t *testing.T) {
		hit := find("astrolabe", "document", document.ID)
		if _, present := hit["issue"]; present {
			t.Fatalf("hit = %#v, want no issue key on a project-document hit", hit)
		}
	})
}

func TestSearchOnlyReturnsServerInsertedMarks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Navigation", "No search term here.")
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "<script>alert(1)</script> astrolabe <mark>x</mark>",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	body := searchResponse(t, handler, "q=astrolabe")
	if len(body.Results) == 0 || body.Results[0].Kind != "comment" || body.Results[0].ID != commentID {
		t.Fatalf("results = %#v, want comment %q first", body.Results, commentID)
	}
	snippet := body.Results[0].Snippet
	if strings.Contains(snippet, "<script>") || strings.Contains(snippet, "<mark>x</mark>") {
		t.Fatalf("snippet %q contains user markup", snippet)
	}
	if strings.Count(snippet, "<mark>") != 1 || !strings.Contains(snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("snippet %q did not retain exactly one search mark", snippet)
	}
}

func TestMarkSnippetEscapesMarkupBeforeInjectingSearchMarks(t *testing.T) {
	t.Parallel()
	snippet := markSnippet("<script>alert(1)</script> "+markStart+"astrolabe"+markEnd+" <mark>x</mark>", markStart, markEnd)
	if !strings.Contains(snippet, "&lt;script&gt;") || !strings.Contains(snippet, "&lt;mark&gt;x&lt;/mark&gt;") {
		t.Fatalf("snippet %q did not escape user markup", snippet)
	}
	if strings.Count(snippet, "<mark>") != 1 || !strings.Contains(snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("snippet %q did not retain exactly one search mark", snippet)
	}
}

func TestSearchReturnsEmptyResultsForStopWordOnlyQueries(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)

	for _, query := range []string{"down", "up", "is", "the"} {
		t.Run(query, func(t *testing.T) {
			body := searchResponse(t, handler, "q="+query)
			if len(body.Results) != 0 {
				t.Fatalf("search %q results = %#v, want no results", query, body.Results)
			}
		})
	}
}

// A repeated limit or offset is refused rather than silently taking the first value, the same
// rule GET /api/v1/issues already applies (shared via parseQueryInt in server.go): a caller that
// sent two values almost certainly meant one of them, and guessing which is worse than saying so.
func TestSearchRejectsInvalidQueries(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	cases := map[string]string{
		"q=a":                           "INVALID_QUERY",
		"":                              "INVALID_QUERY",
		"q=astrolabe&limit=0":           "INVALID_LIMIT",
		"q=astrolabe&limit=51":          "INVALID_LIMIT",
		"q=astrolabe&limit=x":           "INVALID_LIMIT",
		"q=astrolabe&limit=5&limit=10":  "INVALID_LIMIT",
		"q=astrolabe&offset=-1":         "INVALID_OFFSET",
		"q=astrolabe&offset=x":          "INVALID_OFFSET",
		"q=astrolabe&offset=0&offset=1": "INVALID_OFFSET",
	}
	for query, code := range cases {
		t.Run(query, func(t *testing.T) {
			response := searchRequest(t, handler, query)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
			}
			body := decodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if body.Code != code {
				t.Fatalf("search %q code=%q, want %q", query, body.Code, code)
			}
		})
	}
}

// `dispatch search` refuses a query over contracts.SearchQueryMax UTF-16 units before sending it;
// the server holds the same line in the same unit, so a query the command accepts is never refused
// here, and a longer one from any other client is refused by name.
func TestSearchRefusesAQueryOverTheLimit(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	search := func(q string) *httptest.ResponseRecorder {
		return searchRequest(t, handler, url.Values{"q": {q}}.Encode())
	}

	// 1,000 two-byte characters: at the limit in UTF-16 units, twice it in bytes.
	if atLimit := search(strings.Repeat("é", contracts.SearchQueryMax)); atLimit.Code != http.StatusOK {
		t.Fatalf("query at the limit: status=%d body=%s", atLimit.Code, atLimit.Body.String())
	}

	for name, test := range overCapCases(contracts.SearchQueryMax) {
		t.Run(name, func(t *testing.T) {
			assertCapExceeded(t, "search", search(test.text), "q", test.length, contracts.SearchQueryMax, contracts.SearchQueryHint)
		})
	}
}

// A project is a key or nothing. A value no project can have, a lowercased key among them, is
// refused by name instead of answering an empty result; an empty project still searches every
// project, and a key is read after trimming, as q is.
func TestSearchRefusesAProjectThatIsNotAKey(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	seedSearchCorpus(t, handler)
	search := func(project string) *httptest.ResponseRecorder {
		return searchRequest(t, handler, url.Values{"q": {"astrolabe"}, "project": {project}}.Encode())
	}

	for _, project := range []string{"", "  SRCH  "} {
		response := search(project)
		if response.Code != http.StatusOK {
			t.Fatalf("project %q: status=%d body=%s", project, response.Code, response.Body.String())
		}
		if hits := decodeBody[displaymodel.SearchResponse](t, response).Results; len(hits) == 0 {
			t.Fatalf("project %q: no hits, want the SRCH issue", project)
		}
	}
	for _, project := range []string{"srch", "SRCH-1", strings.Repeat("中", 100)} {
		response := search(project)
		body := decodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || body.Code != "INVALID_PROJECT" || body.Error != projectKeyProblem("project", strings.TrimSpace(project)) {
			t.Fatalf("project %q: status=%d refusal=%+v, want 400 INVALID_PROJECT", project, response.Code, body)
		}
	}
}

func TestSearchAuthentication(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)

	unauthenticated := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=astrolabe", nil, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search: status=%d body=%s", unauthenticated.Code, unauthenticated.Body.String())
	}

	agent := agentRequest(t, handler, http.MethodGet, "/api/v1/search?q=astrolabe", nil, "agent-token")
	if agent.Code != http.StatusOK {
		t.Fatalf("agent search: status=%d body=%s", agent.Code, agent.Body.String())
	}

	wrongBearerRequest := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=astrolabe", nil)
	wrongBearerRequest.Header.Set("Authorization", "Bearer wrong-token")
	wrongBearer := httptest.NewRecorder()
	handler.ServeHTTP(wrongBearer, wrongBearerRequest)
	if wrongBearer.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer search: status=%d body=%s", wrongBearer.Code, wrongBearer.Body.String())
	}
}

func TestFirstTermSkipsOperators(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"astrolabe":         "astrolabe",
		"-daemon astrolabe": "astrolabe",
		`"merge queue" -x`:  "merge",
		"OR astrolabe":      "astrolabe",
		"-only":             "",
	}
	for query, want := range cases {
		t.Run(query, func(t *testing.T) {
			if got := firstTerm(query); got != want {
				t.Fatalf("firstTerm(%q) = %q, want %q", query, got, want)
			}
		})
	}
}
