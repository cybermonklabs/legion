//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func seedKindSearchCorpus(t *testing.T, handler http.Handler, project, title string) searchCorpus {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, project, title, "The astrolabe measures altitude.\n")

	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The astrolabe needs a new rete.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}

	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Astrolabe calibrated.",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}

	return searchCorpus{
		issueKey:          issue.Key,
		primaryArtifactID: issue.PrimaryArtifactID,
		commentID:         apitest.DecodeBody[model.Comment](t, comment).ID,
		askID:             apitest.CreateSearchAsk(t, handler, issue.Key, "Which astrolabe do we keep?", "Brass"),
		messageID:         apitest.DecodeBody[model.Message](t, message).ID,
	}
}

func kindOf(corpus searchCorpus) map[string]string {
	return map[string]string{
		"issue":    corpus.issueKey,
		"document": corpus.primaryArtifactID,
		"comment":  corpus.commentID,
		"ask":      corpus.askID,
		"message":  corpus.messageID,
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
	handler := testserver.NewTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	every := apitest.SearchResponse(t, handler, "q=astrolabe")
	if every.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q: no embedder is configured", every.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	wantEvery := []string{"ask", "comment", "document", "issue", "message"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 5 || every.Reachable != 5 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 5 and 5",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	for kind, id := range kindOf(corpus) {
		t.Run(kind, func(t *testing.T) {
			body := apitest.SearchResponse(t, handler, "q=astrolabe&kind="+kind)
			if len(body.Results) != 1 || body.Results[0].Kind != kind || body.Results[0].ID != id {
				t.Fatalf("results = %v, want the one %s %s", resultKinds(body.Results), kind, id)
			}
			if body.Total != 1 || body.Reachable != 1 || body.Limit != searchkit.SearchDefaultLimitForTest || body.Offset != 0 {
				t.Fatalf("total=%d reachable=%d limit=%d offset=%d, want 1, 1, %d and 0",
					body.Total, body.Reachable, body.Limit, body.Offset, searchkit.SearchDefaultLimitForTest)
			}
		})
	}
}

func TestSearchByTwoKindsRanksBothAndNoOther(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	body := apitest.SearchResponse(t, handler, "q=astrolabe&kind=issue&kind=message")
	want := []string{"issue", "message"}
	if !slices.Equal(resultKinds(body.Results), want) || body.Total != 2 || body.Reachable != 2 {
		t.Fatalf("kinds=%v total=%d reachable=%d, want %v, 2 and 2",
			resultKinds(body.Results), body.Total, body.Reachable, want)
	}
	if body.Results[0].ID != corpus.issueKey || body.Results[1].ID != corpus.messageID {
		t.Fatalf("results = %s then %s, want the issue %s then the message %s",
			body.Results[0].ID, body.Results[1].ID, corpus.issueKey, corpus.messageID)
	}
}

func TestSearchByKindKeepsTheProjectLimitAndOffsetRules(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	first := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	second := seedKindSearchCorpus(t, handler, "OTHER", "Astrolabe census")

	both := apitest.SearchResponse(t, handler, "q=astrolabe&kind=issue")
	if len(both.Results) != 2 || both.Total != 2 || both.Reachable != 2 {
		t.Fatalf("kind=issue over both projects: results=%d total=%d reachable=%d, want 2, 2 and 2",
			len(both.Results), both.Total, both.Reachable)
	}

	scoped := apitest.SearchResponse(t, handler, "q=astrolabe&kind=issue&project=KIND")
	if len(scoped.Results) != 1 || scoped.Results[0].ID != first.issueKey || scoped.Total != 1 {
		t.Fatalf("kind=issue&project=KIND: results=%v total=%d, want only the issue %s",
			resultKinds(scoped.Results), scoped.Total, first.issueKey)
	}
	if scoped.Results[0].Owner.Key != first.issueKey {
		t.Fatalf("scoped hit owner = %#v, want %s", scoped.Results[0].Owner, first.issueKey)
	}

	page := func(offset int) displaymodel.SearchResponse {
		t.Helper()
		body := apitest.SearchResponse(t, handler, fmt.Sprintf("q=astrolabe&kind=issue&limit=1&offset=%d", offset))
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
	if past := apitest.SearchResponse(t, handler, "q=astrolabe&kind=issue&limit=1&offset=2"); len(past.Results) != 0 || past.Total != 2 {
		t.Fatalf("offset past the kind's rows: results=%d total=%d, want none and 2", len(past.Results), past.Total)
	}
}

func TestSearchKindHoldsInTheMeaningPath(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		"wibbleflorp":                           apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "MEAN", title, spec)
	messageID := searchIssueMessage(t, handler, issue.Key, "alice", "The rete turns freely again.")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+messageID, apitest.AngledVector(0.9, 3))
	apitest.ProcessAllPending(t, database, embedder)

	every := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	if every.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", every.Degraded)
	}
	wantEvery := []string{"issue", "message"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 2 || every.Reachable != 2 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 2 and 2",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	only := apitest.SearchResponse(t, handler, "q=wibbleflorp&kind=message")
	if only.Degraded != "" {
		t.Fatalf("kind=message Degraded = %q, want empty", only.Degraded)
	}
	if len(only.Results) != 1 || only.Results[0].Kind != "message" || only.Results[0].ID != messageID {
		t.Fatalf("kind=message results = %#v, want the one message %s", only.Results, messageID)
	}
	if only.Total != 1 || only.Reachable != 1 {
		t.Fatalf("kind=message total=%d reachable=%d, want 1 and 1: the issue the query matches is left out",
			only.Total, only.Reachable)
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchRefusesAKindItDoesNotIndex(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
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
			response := apitest.SearchRequest(t, handler, query)
			body := apitest.DecodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != wantKindRefusal {
				t.Fatalf("search %q: status=%d refusal=%+v, want 400 INVALID_QUERY %q", query, response.Code, body, wantKindRefusal)
			}
		})
	}

	response := apitest.SearchRequest(t, handler, "q=a&kind=issue")
	body := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != "q must be at least 2 characters" {
		t.Fatalf("one-character query with a kind: status=%d refusal=%+v, want 400 INVALID_QUERY for the query", response.Code, body)
	}
}
