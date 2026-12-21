package api

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldEmbeddingAnswer is what heldEmbeddingSearch answers: the full search's answer, its stored
// record, the statements it ran, how long its request took, and the answer of the keyword-only
// search of the same query the test served after it, on the same server.
type heldEmbeddingAnswer struct {
	response *httptest.ResponseRecorder
	record   storedSearchRecord
	seen     []backendStatement
	took     time.Duration
	keywords displaymodel.SearchResponse
}

// heldEmbeddingSearch serves a full search of sextant under a search bound of bound, on a server
// whose embedder holds the query's embedding until held has passed since the search's capped count
// answered, or, where held is negative, until the search ends it. The server's pool records each
// statement with its backend (backendStatements; a batch's statement is recorded once its result
// is read), and its clock is held (clocktest.Held), so the embedding's own bound
// (searchEmbedTimeout) never ends it. It then serves the keyword-only search of the same query.
func heldEmbeddingSearch(t *testing.T, held, bound time.Duration) heldEmbeddingAnswer {
	t.Helper()
	e := newGatedQueryEmbedder("sextant", nil)
	statements := &backendStatements{}
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, tracer: statements, clock: clocktest.Held()})
	endSearchStatementsAt(t, srv, bound)
	createInteractionIssue(t, handler, "WAITBOUND", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, srv)
	mark := len(statements.statements())
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() { answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "")) }()
	if held >= 0 {
		testwait.Receive(t, "the search's query embedding to start", e.entered)
		testwait.Until(t, "the search's capped count to answer while its query embedding is held", func() (string, bool) {
			counted := slices.ContainsFunc(statements.statements()[mark:], func(statement backendStatement) bool {
				return strings.HasPrefix(statement.sql, bm25CountSQLStart)
			})
			return "the count has not answered", counted
		})
		testwait.Span(t, held, "the embedder holds the query's embedding this long after the capped count answered, the stimulus the search's bounds are measured against; nothing of the search shows the hold has lasted it")
		close(e.gate)
	}
	response := testwait.Receive(t, "the full search", answered)
	took := time.Since(started)
	id := searchIDOf(t, "the full search", response)
	srv.detached.Wait()
	seen := statements.statements()[mark:]
	keywords := serveSearch(handler, searchAs("/api/v1/search?q=sextant&keywords_only=true", "alice", ""))
	searchIDOf(t, "the keyword-only search", keywords)
	return heldEmbeddingAnswer{
		response: response, record: oneSearchRecord(t, database, "id = $1::uuid", id), seen: seen, took: took,
		keywords: decodeBody[displaymodel.SearchResponse](t, keywords),
	}
}

// pageAfterTheCount answers where in seen the search's capped count ran and where the page
// statement after it ran, failing t where either is missing, and how many BM25 reads seen holds.
func pageAfterTheCount(t *testing.T, seen []backendStatement) (countAt, pageAt, reads int) {
	t.Helper()
	countAt = slices.IndexFunc(seen, func(statement backendStatement) bool { return strings.HasPrefix(statement.sql, bm25CountSQLStart) })
	if countAt < 0 {
		t.Fatalf("the search ran no capped count")
	}
	pageAt = slices.IndexFunc(seen[countAt:], func(statement backendStatement) bool { return strings.Contains(statement.sql, "with q as") })
	if pageAt < 0 {
		t.Fatalf("the search ran no page statement after its capped count")
	}
	for _, statement := range seen {
		if strings.HasPrefix(statement.sql, bm25ReadSQLStart) {
			reads++
		}
	}
	return countAt, countAt + pageAt, reads
}

// requireWithinTheBound fails t unless the page statement ran under what is left of bound counted
// from its transaction's begin: the transaction recorded the end of bound (searchDeadlineSetting),
// and the page statement ran right after the setting of what is left until that end
// (boundLeftBetween), so the read, the count, the wait for the embedding and the page statement
// together stay within the one bound. A page statement still bound to what the count left would run
// up to the wait's length past it.
func requireWithinTheBound(t *testing.T, what string, seen []backendStatement, bound time.Duration) {
	t.Helper()
	countAt, pageAt, _ := pageAfterTheCount(t, seen)
	if why := boundLeftBetween(seen, countAt, pageAt, searchCountName); why != "" {
		t.Errorf("%s: %s", what, why)
	}
	if why := unboundedBecause(seen, pageAt, false, searchDeadlineSetting(bound)); why != "" {
		t.Errorf("%s: the page statement's transaction did not record the end of its %s bound: %s", what, bound, why)
	}
}

// A search waits for its query embedding inside the transaction its read opened, so it waits no
// longer than its bound less what its page statement needs (searchEmbedWaitReserve): here the
// embedding never answers and its own bound never ends it, and the search answers by keywords
// from its one read, marked, within its bound: the hits, in order, and the total the keyword-only
// search of the same query answers.
func TestASearchWhoseEmbeddingOutlastsItsBoundAnswersByKeywordsFromItsReadWithinTheBound(t *testing.T) {
	t.Parallel()
	bound := searchEmbedWaitReserve + 500*time.Millisecond
	got := heldEmbeddingSearch(t, -1, bound)
	answer := decodeBody[displaymodel.SearchResponse](t, got.response)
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
	if got.record.Shape != searchShapeKeywordDegraded || deref(got.record.FallbackReason) != searchFallbackEmbedTimeout {
		t.Errorf("the record's shape is %q and fallback %q, want %q and %q",
			got.record.Shape, deref(got.record.FallbackReason), searchShapeKeywordDegraded, searchFallbackEmbedTimeout)
	}
	if waitAt := slices.Index(searchStepNames(got.record.Steps), searchStepEmbedWait); waitAt < 0 || got.record.Steps[waitAt].Outcome != searchOutcomeTimedOut {
		t.Errorf("the record's steps are %+v, want an embed_wait step that timed out", got.record.Steps)
	}
	if _, _, reads := pageAfterTheCount(t, got.seen); reads != 1 {
		t.Errorf("the search made %d BM25 reads, want one: its keyword statement reads the read it already made", reads)
	}
	if got.took > bound+time.Second {
		t.Errorf("the search took %s, want it within its %s bound and a second of serving", got.took, bound)
	}
	requireWithinTheBound(t, "a search whose embedding outlasted its bound", got.seen, bound)
}

// A search that waited for its query embedding after its capped count runs its page statement
// under what the bound has left after the wait, not what it had left after the count.
func TestThePageStatementAfterAWaitForTheEmbeddingTakesOnlyWhatTheBoundLeft(t *testing.T) {
	t.Parallel()
	const held = 300 * time.Millisecond
	got := heldEmbeddingSearch(t, held, SearchStatementBound)
	answer := decodeBody[displaymodel.SearchResponse](t, got.response)
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	waitAt := slices.Index(searchStepNames(got.record.Steps), searchStepEmbedWait)
	if waitAt < 0 || got.record.Steps[waitAt].Outcome != searchOutcomeOK || got.record.Steps[waitAt].US < held.Microseconds()/2 {
		t.Fatalf("the record's steps are %+v, want an embed_wait step of at least half the %s the embedding was held after the count", got.record.Steps, held)
	}
	requireWithinTheBound(t, "a search that waited for its embedding", got.seen, SearchStatementBound)
}
