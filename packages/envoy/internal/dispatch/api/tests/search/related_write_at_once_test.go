//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldWriteEmbedder struct {
	apitest.FakeEmbedder
	holding atomic.Bool
	asked   chan string
	release chan struct{}
}

func (e *heldWriteEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || !e.holding.Load() {
		return e.FakeEmbedder.Embed(ctx, texts, kind)
	}
	select {
	case e.asked <- texts[0]:
	default:
	}
	<-e.release
	return nil, context.Canceled
}

// The note's beginning is what the dispatch command asks again by meaning for:
// packages/envoy-client/src/__tests__/meaning-check.live.test.ts runs the two together.
func TestAWritesRelatedCheckAnswersByKeywordsAtOnce(t *testing.T) {
	t.Parallel()
	const note = "meaning search did not answer within this write, which does not wait for it"
	embedder := &heldWriteEmbedder{asked: make(chan string, 1), release: make(chan struct{})}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, Clock: clocktest.New(apitest.FakeClockEpoch),
	})
	defer close(embedder.release)

	for _, write := range []struct {
		name, project string
		ask           func(host, document string) (path string, body map[string]any)
		suggestions   func(response *httptest.ResponseRecorder) *displaymodel.Suggestions
		row           string
	}{
		{
			name: "issue", project: "LATEI",
			ask: func(string, string) (string, map[string]any) {
				return "/api/v2/issues", map[string]any{
					"project": "LATEI", "title": "Zymurgy ledger totals drift",
					"spec": "The batch ledger totals drift between zymurgy runs.", "force": true,
				}
			},
			suggestions: func(response *httptest.ResponseRecorder) *displaymodel.Suggestions {
				return apitest.CrossAdvice(t, "the issue create", response)
			},
			row: "source_kind = 'issue' and source_issue_key = $1",
		},
		{
			name: "ask", project: "LATEA",
			ask: func(host, _ string) (string, map[string]any) {
				return "/api/v2/issues/" + host + "/asks", map[string]any{"question": "Should zymurgy ledger totals round down?"}
			},
			suggestions: func(response *httptest.ResponseRecorder) *displaymodel.Suggestions {
				return apitest.CrossAdvice(t, "the ask create", response)
			},
			row: "source_kind = 'ask' and source_ask_id = $1::uuid",
		},
		{
			name: "ask_block", project: "LATEB",
			ask: func(_, document string) (string, map[string]any) {
				return "/api/v2/artifacts/" + document + "/edits",
					apitest.InsertAtEnd(":::ask{#window}\nWhich zymurgy ledger window closes the quarter?\n:::")
			},
			suggestions: func(response *httptest.ResponseRecorder) *displaymodel.Suggestions {
				checks, present := apitest.DecisionBlockChecksOf(t, response)
				if !present || len(checks) != 1 || checks[0].BlockID != "window" {
					t.Fatalf("decision_block_checks = %+v (present %t), want the one of the block window", checks, present)
				}
				return checks[0].Suggestions
			},
			row: "source_kind = 'decision_block' and source_block_id = $1",
		},
	} {
		apitest.CreateSuggestionProject(t, handler, write.project)
		target := apitest.CreateSearchIssue(t, handler, write.project, "Zymurgy ledger reconciliation", "")
		spec := "# Spec\n\nPlanning notes.\n"
		host := testserver.CreateAdviceIssue(t, handler, write.project, "Quarterly planning", &spec)
		path, body := write.ask(host.Key, host.PrimaryArtifactID)
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice")
		embedder.holding.Store(true)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		var response *httptest.ResponseRecorder
		select {
		case response = <-answered:
		case text := <-embedder.asked:
			t.Fatalf("%s: the write asked for the embedding of %q and waits for it", write.name, text)
		case <-testwait.Context(t).Done():
			t.Fatalf("%s: the write did not answer on a clock that stands still", write.name)
		}
		embedder.holding.Store(false)

		suggestions := write.suggestions(response)
		if suggestions == nil || suggestions.Outcome != searchkit.RelatedFound || suggestions.Search != searchkit.RelatedKeywordsOnly ||
			suggestions.SearchNote != note || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
			t.Fatalf("%s: suggestions = %+v, want %s found by keywords only with the note %q", write.name, suggestions, target, note)
		}
		answer := apitest.DecodeBody[struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}](t, response)
		source := map[string]string{"issue": answer.Key, "ask": answer.ID, "ask_block": "window"}[write.name]
		rows := readRelatedCheckRows(t, database, write.row, source)
		if len(rows) != 1 {
			t.Fatalf("%s: related_checks = %+v, want one row", write.name, rows)
		}
		row := rows[0]
		if row.Outcome != searchkit.RelatedFound || core.DerefForTest(row.Search) != searchkit.RelatedKeywordsOnly ||
			core.DerefForTest(row.Reason) != searchkit.RelatedReasonKeywordsRequested || row.MeaningMS != nil || row.TotalMS != 0 {
			t.Fatalf("%s: related_checks row = %+v, want found by keywords_only for keywords_only_requested, with no time of a meaning half and a total of 0 ms on a clock that stands still",
				write.name, row)
		}
	}
}
