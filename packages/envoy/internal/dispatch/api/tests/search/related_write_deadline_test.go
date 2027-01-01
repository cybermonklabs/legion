//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type lateEmbedder struct {
	apitest.FakeEmbedder
	holding atomic.Bool
	called  chan *lateEmbedCall
	release chan struct{}
}

type lateEmbedCall struct {
	ctx   context.Context
	ended chan struct{}
}

func (e *lateEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || !e.holding.Load() {
		return e.FakeEmbedder.Embed(ctx, texts, kind)
	}
	call := &lateEmbedCall{ctx: ctx, ended: make(chan struct{})}
	e.called <- call
	defer close(call.ended)
	<-e.release
	return nil, context.Canceled
}

type relatedWriteDeadlineTrace struct {
	armed   atomic.Bool
	keyword chan struct{}
}

type relatedWriteKeywordKey struct{}

func (h *relatedWriteDeadlineTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if h.armed.Load() && (data.SQL == searchkit.RelatedKeywordQueryForTest || data.SQL == searchkit.RelatedKeywordExcludingQueryForTest) {
		return context.WithValue(ctx, relatedWriteKeywordKey{}, true)
	}
	return ctx
}

func (h *relatedWriteDeadlineTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if keyword, _ := ctx.Value(relatedWriteKeywordKey{}).(bool); keyword {
		h.keyword <- struct{}{}
	}
}

func TestAWritesRelatedCheckAnswersByKeywordsAtItsDeadlineWhileTheEmbedderIsLate(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"the issue create", "the ask create", "the new ask block"} {
		t.Run(what, func(t *testing.T) {
			clk := clocktest.New(apitest.FakeClockEpoch)
			embedder := &lateEmbedder{
				called: make(chan *lateEmbedCall, queryEmbeddingCalls), release: make(chan struct{}),
			}
			defer close(embedder.release)
			trace := &relatedWriteDeadlineTrace{keyword: make(chan struct{}, 1)}
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Embedder: embedder, Clock: clk, Tracer: trace,
				WriteSearchBudget: searchkit.RelatedWriteSearchBudgetForTest,
			})
			apitest.CreateSuggestionProject(t, handler, "LATE")
			target := apitest.CreateSearchIssue(t, handler, "LATE", "Zymurgy ledger reconciliation", "")
			hostSpec := "# Spec\n\nPlanning notes.\n"
			host := testserver.CreateAdviceIssue(t, handler, "LATE", "Quarterly planning", &hostSpec)

			const (
				issueTitle    = "Zymurgy ledger totals drift"
				issueSpec     = "The batch ledger totals drift between zymurgy runs."
				question      = "Should zymurgy ledger totals round down?"
				blockQuestion = "Which zymurgy ledger window closes the quarter?"
				note          = "meaning search did not answer within the write's 200ms search budget"
			)
			var path string
			var body map[string]any
			switch what {
			case "the issue create":
				path = "/api/v1/issues"
				body = map[string]any{"project": "LATE", "title": issueTitle, "spec": issueSpec, "force": true}
			case "the ask create":
				path = "/api/v1/issues/" + host.Key + "/asks"
				body = map[string]any{"question": question}
			case "the new ask block":
				path = "/api/v1/artifacts/" + host.PrimaryArtifactID + "/edits"
				body = apitest.InsertAtEnd(":::ask{#window}\n" + blockQuestion + "\n:::")
			}
			request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice")
			embedder.holding.Store(true)
			trace.armed.Store(true)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()

			calls := make([]*lateEmbedCall, queryEmbeddingCalls)
			for index := range calls {
				calls[index] = testwait.Receive(t, what+": a call of the embedding to start", embedder.called)
			}
			deadline := apitest.FakeClockEpoch.Add(200 * time.Millisecond)
			clk.AwaitArmedAt(t, what+": the write's meaning deadline", deadline)
			testwait.Receive(t, what+": the keyword statement to finish", trace.keyword)
			clk.Set(deadline.Add(-time.Nanosecond))
			for _, call := range calls {
				if err := call.ctx.Err(); err != nil {
					t.Fatalf("%s: the embedding was cancelled before the write's deadline: %v", what, err)
				}
			}
			select {
			case response := <-answered:
				t.Fatalf("%s answered one tick before its deadline: status=%d body=%s", what, response.Code, response.Body.String())
			default:
			}

			clk.Set(deadline)
			response := testwait.Receive(t, what+": the keyword answer at the write's deadline with the embedding still held", answered)
			var suggestions *displaymodel.Suggestions
			var where string
			var source any
			switch what {
			case "the issue create":
				issue := apitest.RequireCreatedIssue(t, response)
				found := testserver.CreatedSuggestions(t, response)
				suggestions = &found
				where, source = `source_kind = 'issue' and source_issue_key = $1`, issue.Key
				var title string
				if err := database.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue.Key).Scan(&title); err != nil {
					t.Fatalf("read the committed issue: %v", err)
				}
				if title != issueTitle {
					t.Fatalf("committed issue title = %q, want %q", title, issueTitle)
				}
			case "the ask create":
				if response.Code != http.StatusCreated {
					t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
				}
				suggestions = apitest.CrossAdvice(t, what, response)
				askID := apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID
				where, source = `source_kind = 'ask' and source_ask_id = $1::uuid`, askID
				var storedQuestion string
				if err := database.Pool.QueryRow(t.Context(), `select question from asks where id = $1::uuid and issue_key = $2`, askID, host.Key).Scan(&storedQuestion); err != nil {
					t.Fatalf("read the committed ask: %v", err)
				}
				if storedQuestion != question {
					t.Fatalf("committed ask question = %q, want %q", storedQuestion, question)
				}
			case "the new ask block":
				checks, present := apitest.DecisionBlockChecksOf(t, response)
				if !present || len(checks) != 1 || checks[0].BlockID != "window" || checks[0].Question != blockQuestion {
					t.Fatalf("decision_block_checks = %+v (present %t), want the question of the block window", checks, present)
				}
				suggestions = checks[0].Suggestions
				where, source = `source_kind = 'decision_block' and source_block_id = $1`, "window"
				var markdown string
				if err := database.Pool.QueryRow(t.Context(), `
					select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
				`, host.PrimaryArtifactID).Scan(&markdown); err != nil {
					t.Fatalf("read the committed document: %v", err)
				}
				if !strings.Contains(markdown, blockQuestion) {
					t.Fatalf("committed document = %q, want the new ask block's question %q", markdown, blockQuestion)
				}
			}
			if suggestions == nil || suggestions.Outcome != searchkit.RelatedFoundForTest || suggestions.Search != searchkit.RelatedKeywordsOnlyForTest ||
				suggestions.SearchNote != note || !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), target) {
				t.Fatalf("%s: suggestions = %+v, want %s found by keywords only with the note %q", what, suggestions, target, note)
			}
			rows := readRelatedCheckRows(t, database, where, source)
			if len(rows) != 1 {
				t.Fatalf("%s: related_checks = %+v, want one row", what, rows)
			}
			row := rows[0]
			if row.Outcome != searchkit.RelatedFoundForTest || core.DerefForTest(row.Search) != searchkit.RelatedKeywordsOnlyForTest || core.DerefForTest(row.Reason) != searchkit.RelatedReasonMeaningTimeoutForTest {
				t.Fatalf("%s: related_checks row = %+v, want found by keywords_only for meaning_timeout", what, row)
			}
			if row.MeaningMS == nil || *row.MeaningMS != 200 || row.TotalMS != 200 {
				t.Fatalf("%s: related_checks row = %+v, want its meaning wait and total time to end at 200 ms on the injected clock", what, row)
			}
			for _, call := range calls {
				testwait.Receive(t, what+": the abandoned embedding call to be cancelled", call.ctx.Done())
				select {
				case <-call.ended:
					t.Fatalf("%s: the embedder answered before the write and its keyword result were verified", what)
				default:
				}
			}
		})
	}
}
