package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func seedKindSearchCorpus(t *testing.T, handler http.Handler, project, title string) searchCorpus {
	t.Helper()
	issue := createInteractionIssue(t, handler, project, title, "The astrolabe measures altitude.\n")

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The astrolabe needs a new rete.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}

	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Astrolabe calibrated.",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}

	return searchCorpus{
		issueKey:          issue.Key,
		primaryArtifactID: issue.PrimaryArtifactID,
		commentID:         decodeBody[model.Comment](t, comment).ID,
		askID:             createSearchAsk(t, handler, issue.Key, "Which astrolabe do we keep?", "Brass"),
		messageID:         decodeBody[model.Message](t, message).ID,
	}
}

func kindOf(corpus searchCorpus) map[string][]string {
	comments := []string{corpus.commentID, corpus.messageID}
	return map[string][]string{
		"issue":    {corpus.issueKey},
		"document": {corpus.primaryArtifactID},
		"comment":  comments,
		"ask":      {corpus.askID},
		"message":  comments,
	}
}

func resultKinds(results []displaymodel.SearchResult) []string {
	kinds := make([]string, 0, len(results))
	for _, result := range results {
		kinds = append(kinds, result.Kind)
	}
	return kinds
}

func kindsPresent(results []displaymodel.SearchResult) []string {
	return slices.Sorted(slices.Values(resultKinds(results)))
}

func TestSearchByKindRanksAndCountsThatKindAlone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	every := searchResponse(t, handler, "q=astrolabe")
	if every.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q: no embedder is configured", every.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	wantEvery := []string{"ask", "comment", "comment", "document", "issue"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 5 || every.Reachable != 5 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 5 and 5",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	for kind, ids := range kindOf(corpus) {
		t.Run(kind, func(t *testing.T) {
			body := searchResponse(t, handler, "q=astrolabe&kind="+kind)
			hitKind := kind
			if kind == "message" {
				hitKind = "comment"
			}
			var found []string
			for _, result := range body.Results {
				if result.Kind != hitKind {
					t.Fatalf("kind=%s answers a %s hit %s", kind, result.Kind, result.ID)
				}
				found = append(found, result.ID)
			}
			if !slices.Equal(slices.Sorted(slices.Values(found)), slices.Sorted(slices.Values(ids))) {
				t.Fatalf("results = %v, want %v", found, ids)
			}
			if body.Total != len(ids) || body.Reachable != len(ids) || body.Limit != searchDefaultLimit || body.Offset != 0 {
				t.Fatalf("total=%d reachable=%d limit=%d offset=%d, want %d, %d, %d and 0",
					body.Total, body.Reachable, body.Limit, body.Offset, len(ids), len(ids), searchDefaultLimit)
			}
		})
	}
}

func TestSearchByTwoKindsRanksBothAndNoOther(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	body := searchResponse(t, handler, "q=astrolabe&kind=issue&kind=message")
	want := []string{"comment", "comment", "issue"}
	if !slices.Equal(kindsPresent(body.Results), want) || body.Total != 3 || body.Reachable != 3 {
		t.Fatalf("kinds=%v total=%d reachable=%d, want %v, 3 and 3",
			kindsPresent(body.Results), body.Total, body.Reachable, want)
	}
	for _, id := range []string{corpus.issueKey, corpus.commentID, corpus.messageID} {
		if !slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool { return result.ID == id }) {
			t.Fatalf("results = %v, want %s among them", resultKinds(body.Results), id)
		}
	}
}

func TestSearchByKindKeepsTheProjectLimitAndOffsetRules(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	second := seedKindSearchCorpus(t, handler, "OTHER", "Astrolabe census")

	both := searchResponse(t, handler, "q=astrolabe&kind=issue")
	if len(both.Results) != 2 || both.Total != 2 || both.Reachable != 2 {
		t.Fatalf("kind=issue over both projects: results=%d total=%d reachable=%d, want 2, 2 and 2",
			len(both.Results), both.Total, both.Reachable)
	}

	scoped := searchResponse(t, handler, "q=astrolabe&kind=issue&project=KIND")
	if len(scoped.Results) != 1 || scoped.Results[0].ID != first.issueKey || scoped.Total != 1 {
		t.Fatalf("kind=issue&project=KIND: results=%v total=%d, want only the issue %s",
			resultKinds(scoped.Results), scoped.Total, first.issueKey)
	}
	if scoped.Results[0].Owner.Key != first.issueKey {
		t.Fatalf("scoped hit owner = %#v, want %s", scoped.Results[0].Owner, first.issueKey)
	}

	page := func(offset int) displaymodel.SearchResponse {
		t.Helper()
		body := searchResponse(t, handler, fmt.Sprintf("q=astrolabe&kind=issue&limit=1&offset=%d", offset))
		if len(body.Results) != 1 || body.Total != 2 || body.Reachable != 2 || body.Limit != 1 || body.Offset != offset {
			t.Fatalf("offset %d: results=%d total=%d reachable=%d limit=%d offset=%d, want 1, 2, 2, 1 and %d",
				offset, len(body.Results), body.Total, body.Reachable, body.Limit, body.Offset, offset)
		}
		return body
	}
	walked := []string{page(0).Results[0].ID, page(1).Results[0].ID}
	slices.Sort(walked)
	wantWalked := []string{first.issueKey, second.issueKey}
	slices.Sort(wantWalked)
	if !slices.Equal(walked, wantWalked) {
		t.Fatalf("the two pages list %v, want the two issues %v", walked, wantWalked)
	}
	if past := searchResponse(t, handler, "q=astrolabe&kind=issue&limit=1&offset=2"); len(past.Results) != 0 || past.Total != 2 {
		t.Fatalf("offset past the kind's rows: results=%d total=%d, want none and 2", len(past.Results), past.Total)
	}
}

func TestSearchKindHoldsInTheMeaningPath(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "MEAN", title, spec)
	messageID := baseIssueMessage(t, database, issue.Key, "alice", "The rete turns freely again.")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+messageID, angledVector(0.9, 3))
	processAllPending(t, database, embedder)
	requireMovedPostCopied(t, database, messageID)

	every := searchResponse(t, handler, "q=wibbleflorp")
	if every.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", every.Degraded)
	}
	wantEvery := []string{"comment", "issue"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 2 || every.Reachable != 2 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 2 and 2",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	only := searchResponse(t, handler, "q=wibbleflorp&kind=message")
	if only.Degraded != "" {
		t.Fatalf("kind=message Degraded = %q, want empty", only.Degraded)
	}
	if len(only.Results) != 1 || only.Results[0].Kind != "comment" || only.Results[0].ID != messageID {
		t.Fatalf("kind=message results = %#v, want the one moved post %s", only.Results, messageID)
	}
	if only.Total != 1 || only.Reachable != 1 {
		t.Fatalf("kind=message total=%d reachable=%d, want 1 and 1: the issue the query matches is left out",
			only.Total, only.Reachable)
	}

	worded := baseIssueMessage(t, database, issue.Key, "alice", "A wibbleflorp turns the plate.")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+worded, angledVector(0.9, 4))
	processAllPending(t, database, embedder)
	requireMovedPostCopied(t, database, worded)
	for _, count := range []struct{ what, degraded string }{
		{"with the count's index", ""},
		{"without the count's index", contracts.SearchDegradedIndexesBuilding},
	} {
		searched := handler
		if count.degraded != "" {
			dropSearchIndex(t, database, searchBM25CountIndex)
			searched, _, _ = newTestServer(t, testServerOptions{store: database, embedder: embedder})
		}
		found := searchResponse(t, searched, "q=wibbleflorp")
		if found.Degraded != count.degraded || len(found.Results) != 3 || found.Total != 3 || found.Reachable != 3 {
			t.Errorf("%s: %d results, total=%d reachable=%d degraded=%q, want 3, 3, 3 and %q: one moved post holds the word, and it counts once",
				count.what, len(found.Results), found.Total, found.Reachable, found.Degraded, count.degraded)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchRefusesAKindItDoesNotIndex(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	wantKindRefusal := "kind must be one of issue, document, comment, ask, message"

	for _, query := range []string{
		"q=astrolabe&kind=party",
		"q=astrolabe&kind=component",
		"q=astrolabe&kind=issue&kind=person",
		"q=astrolabe&kind=",
		"q=astrolabe&kind=Issue",
		"q=astrolabe&kind=issues",
	} {
		t.Run(query, func(t *testing.T) {
			response := searchRequest(t, handler, query)
			body := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != wantKindRefusal {
				t.Fatalf("search %q: status=%d refusal=%+v, want 400 INVALID_QUERY %q", query, response.Code, body, wantKindRefusal)
			}
		})
	}

	response := searchRequest(t, handler, "q=a&kind=issue")
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != "q must be at least 2 characters" {
		t.Fatalf("one-character query with a kind: status=%d refusal=%+v, want 400 INVALID_QUERY for the query", response.Code, body)
	}
}
