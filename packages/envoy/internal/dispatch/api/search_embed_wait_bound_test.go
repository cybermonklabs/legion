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
	// The server reads the meaning vector fill's record once and keeps a done answer. Read here,
	// before the create, whose related-item check reads it under the check's own deadline and keeps
	// a read that deadline cut off as not done for a second: the search then reads its vector arms'
	// reach, inside the bound this test holds, rather than every project exactly before the fill.
	if !srv.meaningVectorsFilled(t.Context()) {
		t.Fatal("the server reads the meaning vector fill not done on a database whose fill is done")
	}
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
		testwait.Quiet(t, "the full search answering while its query embedding is held", answered, held,
			"no state the test can read shows the search waiting in collect, synctest cannot bubble its Postgres I/O, "+
				"and the one later action, opening the gate, ends the wait; the embed_wait step it measures is real elapsed time")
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
// statement after it ran, failing t where either is missing, and how many BM25 reads seen holds, a
// split read (searchKindRead.run) counted once, by its merge (searchKindMergeSQL).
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
		if strings.HasPrefix(statement.sql, bm25ReadSQLStart) || statement.sql == searchKindMergeSQL {
			reads++
		}
	}
	return countAt, countAt + pageAt, reads
}

// lastBoundBefore is the newest statement_timeout, in milliseconds, that seen sets on the page
// statement's backend between the capped count at countAt and the page statement at pageAt.
func lastBoundBefore(t *testing.T, seen []backendStatement, countAt, pageAt int) int64 {
	t.Helper()
	const prefix = "set local statement_timeout = "
	var left int64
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
				left = value
			}
		}
	}
	return left
}

// stepUS is the time of the record's step named name, failing t where the record holds none.
func stepUS(t *testing.T, what string, record storedSearchRecord, name string) int64 {
	t.Helper()
	at := slices.Index(searchStepNames(record.Steps), name)
	if at < 0 {
		t.Fatalf("%s: the record's steps are %v, want a %s step", what, searchStepNames(record.Steps), name)
	}
	return record.Steps[at].US
}

// requireWithinTheBound fails t unless the page statement ran under a statement_timeout no longer
// than the bound less the search's BM25 read and its wait for the embedding, so the read, the
// count, the wait and the page statement together stay within the one bound: a page statement
// still bound to what the count left would run up to the wait's length past it, and one bound to
// the bound less the wait alone would run the read's length past it. The count and the round trips
// between the steps are left out, so the limit is looser than the true one and passes a right bound.
// The timeout must also be set after every other statement the page statement's transaction runs
// before it, such as the vector arms' reach read and their partition lock: one set before them
// would leave the page statement the time they took as well.
func requireWithinTheBound(t *testing.T, what string, seen []backendStatement, record storedSearchRecord, bound time.Duration) {
	t.Helper()
	countAt, pageAt, _ := pageAfterTheCount(t, seen)
	if why := boundLeftBetween(seen, countAt, pageAt, searchCountName); why != "" {
		t.Errorf("%s: %s", what, why)
	}
	read, wait := stepUS(t, what, record, searchStepBM25Read), stepUS(t, what, record, searchStepEmbedWait)
	left := lastBoundBefore(t, seen, countAt, pageAt)
	if limit := (bound.Microseconds()-read-wait)/1000 + 1; left > limit {
		t.Errorf("%s: the page statement ran under a statement_timeout of %d ms after a %d ms read and a %d ms wait for the embedding, want at most %d ms, the %s bound less both",
			what, left, read/1000, wait/1000, limit, bound)
	}
	const setting = "set local "
	boundAt := -1
	for at := countAt + 1; at < pageAt; at++ {
		if seen[at].pid == seen[pageAt].pid && strings.Contains(seen[at].sql, "set local statement_timeout = ") {
			boundAt = at
		}
	}
	for at := max(boundAt, countAt) + 1; at < pageAt; at++ {
		if statement := strings.TrimSpace(seen[at].sql); seen[at].pid == seen[pageAt].pid && !strings.HasPrefix(statement, setting) {
			t.Errorf("%s: the page statement's statement_timeout was set before this statement of its transaction ran, so the page statement had its time as well:\n%.300s", what, statement)
		}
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
	requireWithinTheBound(t, "a search whose embedding outlasted its bound", got.seen, got.record, bound)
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
	requireWithinTheBound(t, "a search that waited for its embedding", got.seen, got.record, SearchStatementBound)
}
