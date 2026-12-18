package api

import (
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldEmbeddingSearch serves a full search of sextant under a search bound of bound, on a server
// whose embedder holds the query's embedding until held has passed since its call began, or, where
// held is negative, until the search ends it. The server's pool records each statement with its
// backend (backendStatements), and its clock is held (clocktest.Held), so the embedding's own
// bound (searchEmbedTimeout) never ends it. It answers the search's answer, its stored record, the
// statements the search ran and how long the request took.
func heldEmbeddingSearch(t *testing.T, held, bound time.Duration) (*httptest.ResponseRecorder, storedSearchRecord, []backendStatement, time.Duration) {
	t.Helper()
	e := newGatedQueryEmbedder("sextant", nil)
	statements := &backendStatements{}
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, tracer: statements, clock: clocktest.Held()})
	endSearchStatementsAt(t, srv, bound)
	createInteractionIssue(t, handler, "WAITBOUND", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, srv)
	mark := len(statements.statements())
	if held >= 0 {
		go func() {
			select {
			case <-e.entered:
			case <-t.Context().Done():
				return
			}
			time.Sleep(held)
			close(e.gate)
		}()
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	started := time.Now()
	go func() { answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "")) }()
	response := testwait.Receive(t, "the full search", answered)
	took := time.Since(started)
	id := searchIDOf(t, "the full search", response)
	srv.detached.Wait()
	return response, oneSearchRecord(t, database, "id = $1::uuid", id), statements.statements()[mark:], took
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

// lastBoundBefore is the newest statement_timeout, in milliseconds, that seen sets on the page
// statement's backend between the capped count at countAt and the page statement at pageAt, and
// how many such settings there are.
func lastBoundBefore(t *testing.T, seen []backendStatement, countAt, pageAt int) (left int64, settings int) {
	t.Helper()
	const prefix = "set local statement_timeout = "
	for at := countAt + 1; at < pageAt; at++ {
		if seen[at].pid != seen[pageAt].pid {
			continue
		}
		for _, part := range strings.Split(seen[at].sql, "; ") {
			if part = strings.TrimSpace(part); strings.HasPrefix(part, prefix) {
				value, err := strconv.ParseInt(strings.TrimPrefix(part, prefix), 10, 64)
				if err != nil {
					t.Fatalf("read the setting %q: %v", part, err)
				}
				left, settings = value, settings+1
			}
		}
	}
	return left, settings
}

// requireWithinTheBound fails t unless the page statement ran under a statement_timeout no longer
// than the bound less the search's wait for its embedding, so the read, the count, the wait and the
// page statement together stay within the one bound: a page statement still bound to what the
// count left would run up to the wait's length past it.
func requireWithinTheBound(t *testing.T, what string, seen []backendStatement, record storedSearchRecord, bound time.Duration) {
	t.Helper()
	countAt, pageAt, _ := pageAfterTheCount(t, seen)
	if why := boundLeftBetween(seen, countAt, pageAt, searchCountName); why != "" {
		t.Errorf("%s: %s", what, why)
	}
	waitAt := slices.Index(searchStepNames(record.Steps), searchStepEmbedWait)
	if waitAt < 0 {
		t.Fatalf("%s: the record's steps are %v, want an embed_wait step", what, searchStepNames(record.Steps))
	}
	wait := record.Steps[waitAt].US / 1000
	left, _ := lastBoundBefore(t, seen, countAt, pageAt)
	if limit := bound.Milliseconds() - wait + 1; left > limit {
		t.Errorf("%s: the page statement ran under a statement_timeout of %d ms after a %d ms wait for the embedding, want at most %d ms, the %s bound less the wait",
			what, left, wait, limit, bound)
	}
}

// A search waits for its query embedding inside the transaction its read opened, so it waits no
// longer than its bound less what its page statement needs (searchEmbedWaitReserve): here the
// embedding never answers and its own bound never ends it, and the search answers by keywords
// from its one read, marked, within its bound.
func TestASearchWhoseEmbeddingOutlastsItsBoundAnswersByKeywordsFromItsReadWithinTheBound(t *testing.T) {
	t.Parallel()
	bound := searchEmbedWaitReserve + 500*time.Millisecond
	response, record, seen, took := heldEmbeddingSearch(t, -1, bound)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its keyword hits marked %q",
			len(answer.Results), answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if record.Shape != searchShapeKeywordDegraded || deref(record.FallbackReason) != searchFallbackEmbedTimeout {
		t.Errorf("the record's shape is %q and fallback %q, want %q and %q",
			record.Shape, deref(record.FallbackReason), searchShapeKeywordDegraded, searchFallbackEmbedTimeout)
	}
	if waitAt := slices.Index(searchStepNames(record.Steps), searchStepEmbedWait); waitAt < 0 || record.Steps[waitAt].Outcome != searchOutcomeTimedOut {
		t.Errorf("the record's steps are %+v, want an embed_wait step that timed out", record.Steps)
	}
	if _, _, reads := pageAfterTheCount(t, seen); reads != 1 {
		t.Errorf("the search made %d BM25 reads, want one: its keyword statement reads the read it already made", reads)
	}
	if took > bound+time.Second {
		t.Errorf("the search took %s, want it within its %s bound and a second of serving", took, bound)
	}
	requireWithinTheBound(t, "a search whose embedding outlasted its bound", seen, record, bound)
}

// A search that waited for its query embedding after its capped count runs its page statement
// under what the bound has left after the wait, not what it had left after the count.
func TestThePageStatementAfterAWaitForTheEmbeddingTakesOnlyWhatTheBoundLeft(t *testing.T) {
	t.Parallel()
	const held = 400 * time.Millisecond
	response, record, seen, _ := heldEmbeddingSearch(t, held, SearchStatementBound)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	waitAt := slices.Index(searchStepNames(record.Steps), searchStepEmbedWait)
	if waitAt < 0 || record.Steps[waitAt].Outcome != searchOutcomeOK || record.Steps[waitAt].US < held.Microseconds()/2 {
		t.Fatalf("the record's steps are %+v, want an embed_wait step of at least half the %s the embedding was held", record.Steps, held)
	}
	requireWithinTheBound(t, "a search that waited for its embedding", seen, record, SearchStatementBound)
}
