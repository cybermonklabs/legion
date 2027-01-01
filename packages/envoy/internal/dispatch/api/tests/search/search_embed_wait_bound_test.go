//go:build testhooks

package search_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldEmbeddingAnswer struct {
	response *httptest.ResponseRecorder
	record   testserver.StoredSearchRecord
	seen     []apitest.BackendStatement
	took     time.Duration
	keywords displaymodel.SearchResponse
}

func heldEmbeddingSearch(t *testing.T, held, bound time.Duration) heldEmbeddingAnswer {
	t.Helper()
	e := newGatedQueryEmbedder("sextant", nil)
	statements := &apitest.BackendStatements{}
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
		Tracer:            statements,
		Clock:             clocktest.Held(),
	})
	testserver.EndSearchStatementsAt(t, srv, bound)
	if searchkit.ServerMeaningVectorsFillOnForTest(srv.Server, t.Context(), database.Pool) != core.FillDoneForTest {
		t.Fatal("the server reads the meaning vector fill not done on a database whose fill is done")
	}
	apitest.CreateInteractionIssue(t, handler, "WAITBOUND", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, srv)
	mark := len(statements.Statements())
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() {
		answered <- apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", ""))
	}()
	if held >= 0 {
		testwait.Receive(t, "the search's query embedding to start", e.entered)
		testwait.Until(t, "the search's capped count to answer while its query embedding is held", func() (string, bool) {
			counted := slices.ContainsFunc(statements.Statements()[mark:], func(statement apitest.BackendStatement) bool {
				return strings.HasPrefix(statement.Sql, bm25CountSQLStart)
			})
			return "the count has not answered", counted
		})
		testwait.Quiet(t, "the full search answering while its query embedding is held", answered, held,
			"no state the test can read shows the search waiting in collect, synctest cannot bubble its Postgres I/O, "+
				"and the one later action, opening the gate, ends the wait; the embed_wait step it measures is real elapsed time")
		close(e.gate)
	}
	response := testwait.Receive(t, "the full search", answered)
	took := time.Since(started)
	id := apitest.SearchIDOf(t, "the full search", response)
	api.ServerDetachedForTest(srv).Wait()
	seen := statements.Statements()[mark:]
	keywords := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	apitest.SearchIDOf(t, "the keyword-only search", keywords)
	return heldEmbeddingAnswer{
		response: response, record: oneSearchRecord(t, database, "id = $1::uuid", id), seen: seen, took: took,
		keywords: apitest.DecodeBody[displaymodel.SearchResponse](t, keywords),
	}
}

func pageAfterTheCount(t *testing.T, seen []apitest.BackendStatement) (countAt, pageAt, reads int) {
	t.Helper()
	countAt = slices.IndexFunc(seen, func(statement apitest.BackendStatement) bool {
		return strings.HasPrefix(statement.Sql, bm25CountSQLStart)
	})
	if countAt < 0 {
		t.Fatalf("the search ran no capped count")
	}
	pageAt = slices.IndexFunc(seen[countAt:], func(statement apitest.BackendStatement) bool { return strings.Contains(statement.Sql, "with q as") })
	if pageAt < 0 {
		t.Fatalf("the search ran no page statement after its capped count")
	}
	for _, statement := range seen {
		if strings.HasPrefix(statement.Sql, bm25ReadSQLStart) {
			reads++
		}
	}
	return countAt, countAt + pageAt, reads
}

func lastBoundBefore(t *testing.T, seen []apitest.BackendStatement, countAt, pageAt int) int64 {
	t.Helper()
	const prefix = "set local statement_timeout = "
	var left int64
	for at := countAt + 1; at < pageAt; at++ {
		if seen[at].Pid != seen[pageAt].Pid {
			continue
		}
		for _, part := range strings.Split(seen[at].Sql, "; ") {
			if part = strings.TrimSpace(part); strings.HasPrefix(part, prefix) {
				value, err := strconv.ParseInt(strings.TrimPrefix(part, prefix), 10, 64)
				if err != nil {
					t.Fatalf("read the setting %q: %v", part, err)
				}
				left = value
			}
		}
	}
	return left
}

func stepUS(t *testing.T, what string, record testserver.StoredSearchRecord, name string) int64 {
	t.Helper()
	at := slices.Index(searchStepNames(record.Steps), name)
	if at < 0 {
		t.Fatalf("%s: the record's steps are %v, want a %s step", what, searchStepNames(record.Steps), name)
	}
	return record.Steps[at].US
}

func requireWithinTheBound(t *testing.T, what string, seen []apitest.BackendStatement, record testserver.StoredSearchRecord, bound time.Duration) {
	t.Helper()
	countAt, pageAt, _ := pageAfterTheCount(t, seen)
	if why := boundLeftBetween(seen, countAt, pageAt, searchCountName); why != "" {
		t.Errorf("%s: %s", what, why)
	}
	read, wait := stepUS(t, what, record, searchkit.SearchStepBM25ReadForTest), stepUS(t, what, record, searchkit.SearchStepEmbedWaitForTest)
	left := lastBoundBefore(t, seen, countAt, pageAt)
	if limit := (bound.Microseconds()-read-wait)/1000 + 1; left > limit {
		t.Errorf("%s: the page statement ran under a statement_timeout of %d ms after a %d ms read and a %d ms wait for the embedding, want at most %d ms, the %s bound less both",
			what, left, read/1000, wait/1000, limit, bound)
	}
	const setting = "set local "
	boundAt := -1
	for at := countAt + 1; at < pageAt; at++ {
		if seen[at].Pid == seen[pageAt].Pid && strings.Contains(seen[at].Sql, "set local statement_timeout = ") {
			boundAt = at
		}
	}
	for at := max(boundAt, countAt) + 1; at < pageAt; at++ {
		if statement := strings.TrimSpace(seen[at].Sql); seen[at].Pid == seen[pageAt].Pid && !strings.HasPrefix(statement, setting) {
			t.Errorf("%s: the page statement's statement_timeout was set before this statement of its transaction ran, so the page statement had its time as well:\n%.300s", what, statement)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchWhoseEmbeddingOutlastsItsBoundAnswersByKeywordsFromItsReadWithinTheBound(t *testing.T) {
	t.Parallel()
	bound := searchkit.SearchEmbedWaitReserveForTest + 500*time.Millisecond
	got := heldEmbeddingSearch(t, -1, bound)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, got.response)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its keyword hits marked %q",
			len(answer.Results), answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if answer.Total != got.keywords.Total || answer.TotalCapped != got.keywords.TotalCapped {
		t.Errorf("the search's total is %d (capped %t), want the keyword-only search's %d (capped %t): the read's count",
			answer.Total, answer.TotalCapped, got.keywords.Total, got.keywords.TotalCapped)
	}
	ids := func(response displaymodel.SearchResponse) []string {
		out := make([]string, 0, len(response.Results))
		for _, result := range response.Results {
			out = append(out, result.Kind+" "+result.ID)
		}
		return out
	}
	if !slices.Equal(ids(answer), ids(got.keywords)) {
		t.Errorf("the search answered %v, want the keyword-only search's hits %v: the read's rows", ids(answer), ids(got.keywords))
	}
	if got.record.Shape != searchkit.SearchShapeKeywordDegradedForTest || core.DerefForTest(got.record.FallbackReason) != searchkit.SearchFallbackEmbedTimeoutForTest {
		t.Errorf("the record's shape is %q and fallback %q, want %q and %q",
			got.record.Shape, core.DerefForTest(got.record.FallbackReason), searchkit.SearchShapeKeywordDegradedForTest, searchkit.SearchFallbackEmbedTimeoutForTest)
	}
	if waitAt := slices.Index(searchStepNames(got.record.Steps), searchkit.SearchStepEmbedWaitForTest); waitAt < 0 || got.record.Steps[waitAt].Outcome != core.SearchOutcomeTimedOutForTest {
		t.Errorf("the record's steps are %+v, want an embed_wait step that timed out", got.record.Steps)
	}
	if got.took > bound+time.Second {
		t.Errorf("the search took %s, want it within its %s bound and a second of serving", got.took, bound)
	}
}

// The meaning queue's helpers read the embedding's error (vectorFor) as soon as the embedding has
// ended, while the search that cut it collects it. So the words collect adds to that error are in
// its own answer alone, and it writes nothing that a helper reads.
func TestAHelperReadsTheEmbeddingsOwnErrorWhileTheSearchCollectsIt(t *testing.T) {
	t.Parallel()
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){"sextant": embeddingHangs}}
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, EmbedBudget: apitest.PastTheRun})
	embedding := searchkit.ServerStartQueryEmbeddingForTest(served.Server, searchkit.WithSearchTrace(t.Context(), searchkit.NewSearchTrace()), searchkit.SearchParameters{Text: "sextant"})
	helper := make(chan error, 1)
	go func() {
		_, err := searchkit.QueryEmbeddingVectorForForTest(embedding, t.Context())
		helper <- err
	}()
	_, _, collected := searchkit.QueryEmbeddingCollectForTest(embedding, time.Now())
	read := testwait.Receive(t, "the helper's read of the embedding", helper)
	if collected == nil || !strings.Contains(collected.Error(), "embedding did not answer before") {
		t.Errorf("the search collected %v, want an error that says the embedding did not answer in its time", collected)
	}
	_, after := searchkit.QueryEmbeddingVectorForForTest(embedding, t.Context())
	for when, err := range map[string]error{"as the search collected it": read, "after the search collected it": after} {
		if err == nil || strings.Contains(err.Error(), "embedding did not answer") {
			t.Errorf("a helper that read the embedding %s got %v, want the embedding's own error", when, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestThePageStatementAfterAWaitForTheEmbeddingTakesOnlyWhatTheBoundLeft(t *testing.T) {
	t.Parallel()
	const held = 300 * time.Millisecond
	got := heldEmbeddingSearch(t, held, searchkit.SearchStatementBound)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, got.response)
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	waitAt := slices.Index(searchStepNames(got.record.Steps), searchkit.SearchStepEmbedWaitForTest)
	if waitAt < 0 || got.record.Steps[waitAt].Outcome != core.SearchOutcomeOKForTest || got.record.Steps[waitAt].US < held.Microseconds()/2 {
		t.Fatalf("the record's steps are %+v, want an embed_wait step of at least half the %s the embedding was held after the count", got.record.Steps, held)
	}
	requireWithinTheBound(t, "a search that waited for its embedding", got.seen, got.record, searchkit.SearchStatementBound)
}
