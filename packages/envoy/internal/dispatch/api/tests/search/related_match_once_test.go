//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
)

type relatedMatchSends struct {
	sent    atomic.Int64
	failing atomic.Bool
}

func (c *relatedMatchSends) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != searchkit.RelatedKeywordMatchesQueryForTest {
		return ctx
	}
	c.sent.Add(1)
	if !c.failing.Load() {
		return ctx
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*relatedMatchSends) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARelatedCheckWhoseKeywordMatchFailsAnswersByMeaningAlone: where the check's match of its
// chosen words fails, its meaning stage still answers, from no keyword rows, and the check records
// the reason search_failed. One issue holds the text's rare word and nothing near its meaning; the
// other means the same and shares no word. With the match working the check offers both, which
// says the first is reached by its keyword alone; with the match failing it offers the second
// alone, searched by meaning and keywords, the match having been sent once and failed.
func TestARelatedCheckWhoseKeywordMatchFailsAnswersByMeaningAlone(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const text = "Zymurgy snapshots finish late"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		text:                                    apitest.QueryVector(),
	}}
	sends := &relatedMatchSends{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Tracer: sends})
	apitest.CreateSuggestionProject(t, handler, "MALONE")
	keyword := apitest.SeedRelatedTitles(t, database, "MALONE", []string{"Zymurgy ledger audit"})[0]
	meaning := apitest.CreateSearchIssue(t, handler, "MALONE", title, spec)
	apitest.ProcessAllPending(t, database, embedder)
	srv := onHeldClock(testserver.DirectServer(deps))
	input := *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "MALONE", Text: text, Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer)})
	checked := core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer)

	working, _ := api.ServerRunRelatedCheckForTest(srv, checked, input, api.ServerClockForTest(srv).Now())
	if owners := apitest.RelatedOwnerKeys(working.Related); working.Search != searchkit.RelatedMeaningAndKeywordsForTest ||
		!slices.Contains(owners, keyword) || !slices.Contains(owners, meaning) {
		t.Fatalf("with the match working the check = %+v (owners %v), want %s by its word and %s by its meaning, searched by meaning and keywords",
			working, owners, keyword, meaning)
	}

	sends.failing.Store(true)
	before := sends.sent.Load()
	suggestions, record := api.ServerRunRelatedCheckForTest(srv, checked, input, api.ServerClockForTest(srv).Now())
	if suggestions.Outcome != searchkit.RelatedFoundForTest || suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest {
		t.Fatalf("with the match failing the check = %+v, want found from its meaning stage", suggestions)
	}
	if owners := apitest.RelatedOwnerKeys(suggestions.Related); !slices.Equal(owners, []string{meaning}) {
		t.Fatalf("with the match failing the check offers %v, want %s alone, the item its meaning stage reaches without keyword rows", owners, meaning)
	}
	if reason := *searchkit.RelatedRecordReasonForTest(&record); reason != searchkit.RelatedReasonSearchFailed {
		t.Fatalf("with the match failing the check records reason %q, want %q", reason, searchkit.RelatedReasonSearchFailed)
	}
	if sent := sends.sent.Load() - before; sent != 1 {
		t.Fatalf("the check sent its match %d times, want once", sent)
	}
}

// TestARelatedCheckMatchesItsKeywordsOnceForBothStages: a check whose two stages both run, the
// keyword stage and the meaning stage, which fuses the same keyword legs with the nearest vectors,
// reads the rows its chosen words match once, in its match, and both stages rank those rows. The
// check answers by meaning and keywords and lists the item that holds the text's rare word, so
// the meaning stage ranked the matched rows, and the server sent the match once. A meaning stage
// that matched the words again would send it twice.
func TestARelatedCheckMatchesItsKeywordsOnceForBothStages(t *testing.T) {
	t.Parallel()
	const text = "Zymurgy totals drift"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{text: apitest.QueryVector()}}
	sends := &relatedMatchSends{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, Tracer: sends})
	apitest.CreateSuggestionProject(t, handler, "ONCE")
	keys := apitest.SeedRelatedTitles(t, database, "ONCE", []string{
		"Zymurgy ledger audit", "Harbour lantern rota", "Quarry crate weights", "Orchard pruning plan",
	})
	apitest.ProcessAllPending(t, database, embedder)
	before := sends.sent.Load()

	suggestions := awaitRelatedCheck(t, onHeldClock(testserver.DirectServer(deps)),
		*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "ONCE", Text: text, Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if suggestions.Outcome != searchkit.RelatedFoundForTest || suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, so that both stages ran", suggestions)
	}
	if !slices.Contains(apitest.RelatedOwnerKeys(suggestions.Related), keys[0]) {
		t.Fatalf("related = %v, want %s, which holds the text's rare word", apitest.RelatedOwnerKeys(suggestions.Related), keys[0])
	}
	if sent := sends.sent.Load() - before; sent != 1 {
		t.Fatalf("the check sent its match %d times, want once for both of its stages", sent)
	}
}
