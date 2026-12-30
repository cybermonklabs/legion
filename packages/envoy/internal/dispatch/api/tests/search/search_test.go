//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type searchCorpus struct {
	issueKey          string
	primaryArtifactID string
	commentID         string
	askID             string
	messageID         string
}

func seedSearchCorpus(t *testing.T, handler http.Handler) searchCorpus {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n\n"+strings.Repeat("Filler sentence. ", 400)+"\n")

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Replace the sextant diagram.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID

	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Keep the quadrant?",
		"options":  []map[string]string{{"label": "Yes"}},
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, ask).ID
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]string{
		"text": "Use an alidade.",
	}, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answer.Code, answer.Body.String())
	}

	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Compass calibration done.",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := apitest.DecodeBody[model.Message](t, message).ID

	return searchCorpus{
		issueKey:          issue.Key,
		primaryArtifactID: issue.PrimaryArtifactID,
		commentID:         commentID,
		askID:             askID,
		messageID:         messageID,
	}
}

func TestSearchFindsEveryKindWithSnippetsAndHrefs(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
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
		{"instruments", "issue", corpus.issueKey, "/issues/" + corpus.issueKey, "<mark>Instruments</mark>"},
	}

	for _, test := range cases {
		t.Run(test.query, func(t *testing.T) {
			body := apitest.SearchResponse(t, handler, "q="+test.query)
			result := apitest.SearchResultOf(body, test.kind, test.id)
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

func TestSearchNamesWhoWroteACommentAMessageAndAnAsk(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")
	written := func(path string, body map[string]any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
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
		response := apitest.SearchRequest(t, handler, "q="+row.query)
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", row.query, response.Code, response.Body.String())
		}
		type authoredHit struct {
			Kind   string       `json:"kind"`
			ID     string       `json:"id"`
			Author *model.Actor `json:"author"`
		}
		var hit *authoredHit
		for _, result := range apitest.DecodeBody[struct {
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
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")

	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"content": "Please link the quadrant handbook here.\n", "name": "expert-message.md",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("create issue artifact: status=%d body=%s", upload.Code, upload.Body.String())
	}
	secondary := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, upload).Artifact

	specComment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "astrolabe"},
		"body":   "Replace the sextant diagram.",
	}, "alice")
	if specComment.Code != http.StatusCreated {
		t.Fatalf("create spec comment: status=%d body=%s", specComment.Code, specComment.Body.String())
	}
	anchoredToSpec := apitest.DecodeBody[model.Comment](t, specComment).ID

	secondaryComment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": secondary.Slug, "quote": "link"},
		"body":   "Which alidade edition?",
	}, "alice")
	if secondaryComment.Code != http.StatusCreated {
		t.Fatalf("create secondary comment: status=%d body=%s", secondaryComment.Code, secondaryComment.Body.String())
	}
	anchoredToSecondary := apitest.DecodeBody[model.Comment](t, secondaryComment).ID

	secondaryAsk := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": secondary.Slug, "quote": "handbook"},
		"options":  []map[string]string{{"label": "Yes"}},
		"question": "Keep the compass appendix?",
	}, "alice")
	if secondaryAsk.Code != http.StatusCreated {
		t.Fatalf("create secondary ask: status=%d body=%s", secondaryAsk.Code, secondaryAsk.Body.String())
	}
	askOnSecondary := apitest.DecodeBody[model.Ask](t, secondaryAsk).ID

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
			body := apitest.SearchResponse(t, handler, "q="+test.query)
			result := apitest.SearchResultOf(body, test.kind, test.id)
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
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation", strings.Repeat("Filler ", 2_000)+"The astrolabe measures altitude.")

	body := apitest.SearchResponse(t, handler, "q=astrolabe")
	result := apitest.SearchResultOf(body, "document", issue.PrimaryArtifactID)
	if result == nil {
		t.Fatalf("results = %#v, want document %q", body.Results, issue.PrimaryArtifactID)
	}
	if !strings.Contains(result.Snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("deep search snippet %q does not contain marked match", result.Snippet)
	}
}

func TestSearchReadsOnlyTheLatestDocumentVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Instruments", "The astrolabe measures altitude.\n")

	edit := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "astrolabe", "with": "sextant"}},
		"actor": apitest.SessionActor(),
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

	old := apitest.SearchResponse(t, handler, "q=astrolabe")
	for _, result := range old.Results {
		if result.ID == issue.PrimaryArtifactID || result.ID == issue.Key {
			t.Fatalf("stale result = %#v", result)
		}
	}
	latest := apitest.SearchResponse(t, handler, "q=sextant")
	if apitest.SearchResultOf(latest, "document", issue.PrimaryArtifactID) == nil || apitest.SearchResultOf(latest, "issue", issue.Key) == nil {
		t.Fatalf("results = %#v, want the latest document %q and its issue %q", latest.Results, issue.PrimaryArtifactID, issue.Key)
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchRanksTitleHitsAboveBodyHits(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	first := apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe", "Nothing here.")
	second := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "SRCH", "title": "Other", "spec": "An astrolabe appears twice: astrolabe.",
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create body-hit issue: status=%d body=%s", second.Code, second.Body.String())
	}

	body := apitest.SearchResponse(t, handler, "q=astrolabe")
	if len(body.Results) == 0 || body.Results[0].Kind != "issue" || body.Results[0].ID != first.Key {
		t.Fatalf("results = %#v, want title hit for %q first", body.Results, first.Key)
	}
}

func TestSearchFindsAnIssueByItsSpecBelowATitleHit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	bySpec := apitest.CreateInteractionIssue(t, handler, "SRCH", "Tide tables for the equinox",
		"The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.\n")
	byTitle := apitest.CreateSearchIssue(t, handler, "SRCH", "Tyrrhenian survey", "Nothing of note.\n")

	phrase := apitest.SearchResponse(t, handler, url.Values{"q": {"rhumb lines"}}.Encode())
	if !slices.Contains(searchIssueKeys(phrase), bySpec.Key) {
		t.Fatalf("results = %#v, want issue %q for a phrase its spec alone holds", phrase.Results, bySpec.Key)
	}

	shared := apitest.SearchResponse(t, handler, "q=Tyrrhenian")
	if keys := searchIssueKeys(shared); !slices.Equal(keys, []string{byTitle, bySpec.Key}) {
		t.Fatalf("issue results = %v, want the title hit %q before the spec-only hit %q (results %#v)",
			keys, byTitle, bySpec.Key, shared.Results)
	}
}

func searchIssueKeys(body displaymodel.SearchResponse) []string {
	var keys []string
	for _, result := range body.Results {
		if result.Kind == "issue" {
			keys = append(keys, result.ID)
		}
	}
	return keys
}

func TestSearchScoresEveryKindOnOneList(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const quiet = "Nothing of note.\n"
	crowded := []string{apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe survey", quiet).Key}
	for range 2 {
		crowded = append(crowded, apitest.CreateSearchIssue(t, handler, "SRCH", "Astrolabe survey", quiet))
	}
	host := apitest.CreateSearchIssue(t, handler, "SRCH", "Harbour logbook", quiet)
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments", map[string]any{
		"body": strings.Repeat("Filler sentence. ", 40) + "The astrolabe needs a new rete.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID

	body := apitest.SearchResponse(t, handler, "q=astrolabe")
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
	hit := apitest.SearchResultOf(body, "comment", commentID)
	if hit == nil {
		t.Fatalf("results = %#v, want the comment %s among them, or the comparison above decided nothing", body.Results, commentID)
	}
	for _, result := range body.Results[:3] {
		if result.Rank <= hit.Rank {
			t.Errorf("issue %s scored %v, want it above the one-word comment hit's %v", result.ID, result.Rank, hit.Rank)
		}
	}
}

func TestSearchListsAnIssueFirstForItsOwnKey(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Embedder: &apitest.FakeEmbedder{}})
	cited := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "").Key
	apitest.SearchComment(t, handler, cited, "alice", "The issue's own comment cites "+cited+".")
	other := apitest.CreateSearchIssue(t, handler, "SRCH", cited+" follow-up", "")
	edited := apitest.SearchComment(t, handler, other, "alice", "It cites nothing yet.")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other, "notes.md", "It rests on "+cited+".\n").Artifact.ID
	message := apitest.CreateIssueMessage(t, handler, other, map[string]any{"body": "It waits for " + cited + "."}, "alice").ID
	apitest.SearchComment(t, handler, other, "alice", "It writes `"+cited+"` as code.")
	apitest.SearchComment(t, handler, other, "alice", "It holds the number 1 alone.")
	apitest.SearchComment(t, handler, other, "alice", "It holds SRCH alone.")
	apitest.Succeeded(t, "edit the oldest comment to cite the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+edited,
		map[string]any{"body": "It cites " + cited + " now."}, "alice"))

	searchForKey(t, handler, "alice", "/api/v1/search", url.Values{"q": {other}}).require(t, []string{"issue " + other}, 1, false)
	want := []string{"issue " + cited, "comment " + edited, "message " + message, "document " + document}
	for _, text := range []string{cited, strings.ToLower(cited)} {
		for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
			t.Run(path+" "+text, func(t *testing.T) {
				answer := searchForKey(t, handler, "alice", path, url.Values{"q": {text}})
				answer.require(t, want, len(want), false)
				if !slices.IsSortedFunc(answer.hits(), func(a, b displaymodel.SearchResult) int { return cmp.Compare(b.Rank, a.Rank) }) {
					t.Errorf("the ranks of %+v do not fall in the order of the list", answer.hits())
				}
				record := answer.record(t, database, served)
				if steps := searchStepNames(record.Steps); record.Shape != core.SearchShapeReferencesForTest ||
					!slices.Equal(steps, []string{core.SearchStepKeysForTest, core.SearchStepReferencesForTest, core.SearchStepPostMarksForTest, core.SearchStepDisplayForTest}) {
					t.Errorf("the record's shape is %s with the steps %v, want a read of the key and of its references alone", record.Shape, steps)
				}
			})
		}
	}
}

func TestSearchKeyWithoutHyphen(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	first := apitest.CreateInteractionIssue(t, handler, "ACME", "Navigation instruments", "").Key
	second := apitest.CreateInteractionIssue(t, handler, "ACME2", "Calibration instruments", "").Key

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
			body := apitest.SearchResponse(t, handler, params.Encode())
			if len(body.Results) == 0 || body.Results[0].ID != tc.first {
				t.Fatalf("results = %+v, want %s first", body.Results, tc.first)
			}
		})
	}
}

func TestSearchPagesTheFusedOrderAndCountsEveryMatch(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation", "")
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
		body := apitest.SearchResponse(t, handler, fmt.Sprintf("q=sextant&limit=50&offset=%d", offset))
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
		if nodes[index], err = core.PlanMessageNodeForTest(ctx, tx, id, &issueKey, nil, author, nil, createdAt); err != nil {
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
	handler := testserver.NewTestHandler(t)
	first := apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe", "An astrolabe measures altitude.")
	second := apitest.CreateInteractionIssue(t, handler, "OTHER", "Astrolabe", "An astrolabe measures altitude.")

	filtered := apitest.SearchResponse(t, handler, "q=astrolabe&project=SRCH")
	if len(filtered.Results) == 0 {
		t.Fatal("project-filtered search returned no results")
	}
	for _, result := range filtered.Results {
		if result.Owner.Key != first.Key {
			t.Fatalf("project-filtered result = %#v, want only %q", result, first.Key)
		}
	}

	limited := apitest.SearchResponse(t, handler, "q=astrolabe&limit=1")
	if len(limited.Results) != 1 {
		t.Fatalf("limited results = %#v, want exactly one", limited.Results)
	}
	if limited.Results[0].Owner.Key != first.Key && limited.Results[0].Owner.Key != second.Key {
		t.Fatalf("limited result = %#v, want one seeded issue", limited.Results[0])
	}

	empty := apitest.SearchResponse(t, handler, "q=astrolabe&project=NONE")
	if empty.Results == nil || len(empty.Results) != 0 {
		t.Fatalf("unknown-project results = %#v, want non-nil empty slice", empty.Results)
	}
}

func TestSearchFindsStandaloneProjectDocumentsAndTheirDiscussions(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, project := range []map[string]string{
		{"key": "CORE", "name": "Core"},
		{"key": "OTHER", "name": "Other"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", project, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project["key"], response.Code, response.Body.String())
		}
	}

	document := testserver.CreateProjectDocument(t, handler, "CORE", "Navigation design", "# Design\nThe astrolabe finds latitude.\n")
	_ = testserver.CreateProjectDocument(t, handler, "OTHER", "Other design", "# Design\nThe astrolabe finds latitude.\n")

	askResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Should the quadrant be included?",
		"actor":    apitest.SessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)

	commentResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body":  "Keep the alidade in the diagram.",
		"actor": apitest.SessionActor(),
	})
	if commentResponse.Code != http.StatusCreated {
		t.Fatalf("create document comment: status=%d body=%s", commentResponse.Code, commentResponse.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, commentResponse)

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
			results := apitest.SearchResponse(t, handler, "q="+test.query)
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

	filtered := apitest.SearchResponse(t, handler, "q=astrolabe&project=CORE")
	if len(filtered.Results) != 1 || filtered.Results[0].Owner != owner {
		t.Fatalf("project-filtered results = %#v, want only %#v", filtered.Results, owner)
	}
}

func TestSearchIssueOwnedHitsCarryTheLegacyIssueField(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	corpus := seedSearchCorpus(t, handler)
	document := testserver.CreateProjectDocument(t, handler, "SRCH", "Standalone chart", "# Chart\nThe astrolabe on its own page.\n")

	hits := func(query string) []map[string]any {
		response := apitest.SearchRequest(t, handler, "q="+query)
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
		}
		body := apitest.DecodeBody[struct {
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
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation", "No search term here.")
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"body": "<script>alert(1)</script> astrolabe <mark>x</mark>",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID

	body := apitest.SearchResponse(t, handler, "q=astrolabe")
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
	snippet := core.MarkSnippetForTest("<script>alert(1)</script> "+apitest.MarkStart+"astrolabe"+apitest.MarkEnd+" <mark>x</mark>", apitest.MarkStart, apitest.MarkEnd)
	if !strings.Contains(snippet, "&lt;script&gt;") || !strings.Contains(snippet, "&lt;mark&gt;x&lt;/mark&gt;") {
		t.Fatalf("snippet %q did not escape user markup", snippet)
	}
	if strings.Count(snippet, "<mark>") != 1 || !strings.Contains(snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("snippet %q did not retain exactly one search mark", snippet)
	}
}

func TestSearchRejectsInvalidQueries(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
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
			response := apitest.SearchRequest(t, handler, query)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
			}
			body := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if body.Code != code {
				t.Fatalf("search %q code=%q, want %q", query, body.Code, code)
			}
		})
	}
}

func TestSearchRefusesAQueryOverTheLimit(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	search := func(q string) *httptest.ResponseRecorder {
		return apitest.SearchRequest(t, handler, url.Values{"q": {q}}.Encode())
	}

	if atLimit := search(strings.Repeat("é", contracts.SearchQueryMax)); atLimit.Code != http.StatusOK {
		t.Fatalf("query at the limit: status=%d body=%s", atLimit.Code, atLimit.Body.String())
	}

	for name, test := range apitest.OverCapCases(contracts.SearchQueryMax) {
		t.Run(name, func(t *testing.T) {
			testserver.AssertCapExceeded(t, "search", search(test.Text), "q", test.Length, contracts.SearchQueryMax, contracts.SearchQueryHint)
		})
	}
}

func TestSearchRefusesAProjectThatIsNotAKey(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	seedSearchCorpus(t, handler)
	search := func(project string) *httptest.ResponseRecorder {
		return apitest.SearchRequest(t, handler, url.Values{"q": {"astrolabe"}, "project": {project}}.Encode())
	}

	for _, project := range []string{"", "  SRCH  "} {
		response := search(project)
		if response.Code != http.StatusOK {
			t.Fatalf("project %q: status=%d body=%s", project, response.Code, response.Body.String())
		}
		if hits := apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results; len(hits) == 0 {
			t.Fatalf("project %q: no hits, want the SRCH issue", project)
		}
	}
	for _, project := range []string{"srch", "SRCH-1", strings.Repeat("中", 100)} {
		response := search(project)
		body := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || body.Code != "INVALID_PROJECT" || body.Error != core.ProjectKeyProblemForTest("project", strings.TrimSpace(project)) {
			t.Fatalf("project %q: status=%d refusal=%+v, want 400 INVALID_PROJECT", project, response.Code, body)
		}
	}
}

func TestSearchAuthentication(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	unauthenticated := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=astrolabe", nil, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search: status=%d body=%s", unauthenticated.Code, unauthenticated.Body.String())
	}

	agent := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/search?q=astrolabe", nil, "agent-token")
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
			if got := api.FirstTermForTest(query); got != want {
				t.Fatalf("firstTerm(%q) = %q, want %q", query, got, want)
			}
		})
	}
}
