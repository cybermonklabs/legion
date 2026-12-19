package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bm25ReadSQLStart is how the statement of the BM25 read (searchBM25ReadSQL) begins where it opens
// with no CTE: the test the tracer made before the read could open with one, its test's control.
const bm25ReadSQLStart = "select list, kind, id, written_at"

// isBM25ReadSQL says whether sql is the statement of the BM25 read (searchBM25ReadSQL): one that
// ends with its order (searchBM25ReadOrder), whatever CTEs it opens with.
func isBM25ReadSQL(sql string) bool { return strings.HasSuffix(sql, searchBM25ReadOrder) }

// The tests' tracer finds the BM25 read in each form searchBM25ReadSQL writes, on each path: a
// word's, which opens with the probe of the stored word counts' statistics (searchBM25Probe), and
// a phrase's, which also reads its condition's first rows (searchBM25ConditionCandidates); and it
// takes the capped count after the read (searchBM25CountSQL) for no read.
//
// Control: a test of the read's opening select finds no read that opens with a CTE.
func TestTheTracerFindsTheBM25ReadInEachForm(t *testing.T) {
	t.Parallel()
	var reads []string
	for _, text := range []string{"orrery", `"orrery gear"`} {
		parameters := conditionSearch(text)
		for path := range searchBM25Paths {
			if read := bm25ReadOn(parameters, path); read != "" {
				reads = append(reads, read)
			}
		}
	}
	if !slices.ContainsFunc(reads, func(read string) bool { return strings.HasPrefix(read, "with ") }) {
		t.Fatalf("none of the %d reads opens with a CTE, so this test checks none", len(reads))
	}
	requireFound := func(tb testing.TB, name string, found func(string) bool) {
		tb.Helper()
		for _, read := range reads {
			if !found(read) {
				tb.Errorf("%s finds no BM25 read in the read that opens %q", name, read[:min(60, len(read))])
			}
		}
	}
	requireFound(t, "the tracer", isBM25ReadSQL)
	if count := conditionSearch("orrery").bm25Count(); isBM25ReadSQL(count) {
		t.Errorf("the tracer takes the capped count for the BM25 read: %q", count[:min(60, len(count))])
	}
	explaintest.RequireControlFails(t, "a test of the read's opening select", "the control",
		"a test that finds each form of the read from one that misses the forms with a CTE", nil,
		func(tb testing.TB) {
			requireFound(tb, "the control", func(sql string) bool { return strings.HasPrefix(sql, bm25ReadSQLStart) })
		})
}

// bm25CountSQLStart is how the statement of the capped count (searchBM25CountSQL) begins.
const bm25CountSQLStart = "select count(*) from (select 1 from search_items s"

// bm25ReadTracer watches the server's pool for the BM25 read (searchBM25ReadSQL's statement) and
// the capped count after it (searchBM25CountSQL's, which countBM25 sends in a batch): once armed,
// it counts each read that answered, and closes answered at the first, and closes counted at the
// first count that answered. pgx traces a query's end once its rows are read and closed, so
// answered closes after the read has answered whole. Arming it after the test's writes keeps reads
// their checks make out of the count.
type bm25ReadTracer struct {
	armed     atomic.Bool
	reads     atomic.Int32
	once      sync.Once
	answered  chan struct{}
	countOnce sync.Once
	counted   chan struct{}
}

func newBM25ReadTracer() *bm25ReadTracer {
	return &bm25ReadTracer{answered: make(chan struct{}), counted: make(chan struct{})}
}

type bm25ReadTraceKey struct{}

func (r *bm25ReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, bm25ReadTraceKey{}, r.armed.Load() && isBM25ReadSQL(data.SQL))
}

func (r *bm25ReadTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(bm25ReadTraceKey{}).(bool); read && data.Err == nil {
		r.reads.Add(1)
		r.once.Do(func() { close(r.answered) })
	}
}

func (r *bm25ReadTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *bm25ReadTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if r.armed.Load() && data.Err == nil && strings.HasPrefix(data.SQL, bm25CountSQLStart) {
		r.countOnce.Do(func() { close(r.counted) })
	}
}

func (r *bm25ReadTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// gatedQueryEmbedder holds the query embedding of the text it gates until gate is closed, and then
// answers it with fail, or with the vector fakeEmbedder holds where fail is nil. entered says
// when that embedding has started. Every other text answers at once, as fakeEmbedder does.
type gatedQueryEmbedder struct {
	fakeEmbedder
	text    string
	fail    error
	entered chan struct{}
	gate    chan struct{}
}

func newGatedQueryEmbedder(text string, fail error) *gatedQueryEmbedder {
	return &gatedQueryEmbedder{
		fakeEmbedder: fakeEmbedder{vectors: map[string][]float32{text: queryVector()}},
		text:         text, fail: fail, entered: make(chan struct{}, 1), gate: make(chan struct{}),
	}
}

func (e *gatedQueryEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || texts[0] != e.text {
		return e.fakeEmbedder.Embed(ctx, texts, kind)
	}
	select {
	case e.entered <- struct{}{}:
	default:
	}
	select {
	case <-e.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.fail != nil {
		return nil, e.fail
	}
	return e.fakeEmbedder.Embed(ctx, texts, kind)
}

// embedBesideRead serves a full search of sextant on a server whose embedder holds the query's
// embedding until the server's pool has answered the search's BM25 read and its capped count, and
// held after that, then lets it answer: so the search answers at all only by making its read and
// its count while its query is still being embedded, and waits held or longer for the embedding
// after them. The server's clock is held (clocktest.Held), so the embedding's own bound
// (searchEmbedTimeout) never ends it on a slow machine. It answers the search's answer, its stored
// record, and how many BM25 reads it made.
func embedBesideRead(t *testing.T, e *gatedQueryEmbedder, held time.Duration) (*httptest.ResponseRecorder, storedSearchRecord, int32) {
	t.Helper()
	reads := newBM25ReadTracer()
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, tracer: reads, clock: clocktest.Held()})
	createInteractionIssue(t, handler, "BESIDE", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, srv)
	reads.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "")) }()
	testwait.Receive(t, "the search's query embedding to start", e.entered)
	testwait.Receive(t, "the search's BM25 read to answer while its query embedding is held", reads.answered)
	testwait.Receive(t, "the search's capped count to answer while its query embedding is held", reads.counted)
	time.Sleep(held)
	close(e.gate)
	response := testwait.Receive(t, "the full search", answered)
	id := searchIDOf(t, "the full search", response)
	srv.detached.Wait()
	return response, oneSearchRecord(t, database, "id = $1::uuid", id), reads.reads.Load()
}

// requireEmbeddingBesideRead fails t unless record lists the query's embedding where it began,
// before the BM25 read it ran beside, then the read, then the wait for the embedding the read and
// the capped count left (embed_wait), at least held, then the statement; the embedding's step with
// outcome and the record's embed_us its time; and every step but the embedding within the search's
// whole time, which a statement step that also counted the wait would pass by about held.
func requireEmbeddingBesideRead(t *testing.T, record storedSearchRecord, outcome string, held time.Duration) {
	t.Helper()
	names := searchStepNames(record.Steps)
	embedAt, readAt, waitAt, statementAt := slices.Index(names, searchStepEmbed), slices.Index(names, searchStepBM25Read),
		slices.Index(names, searchStepEmbedWait), slices.Index(names, searchStepStatement)
	if embedAt < 0 || readAt < embedAt || waitAt < readAt || statementAt < waitAt {
		t.Fatalf("the record's steps are %v, want embed, then bm25_read, then embed_wait, then statement", names)
	}
	if got := record.Steps[embedAt]; got.Outcome != outcome || record.EmbedUS == nil || *record.EmbedUS != got.US {
		t.Errorf("the embedding's step is %+v and embed_us %v, want outcome %s and embed_us its time", got, record.EmbedUS, outcome)
	}
	// The embedding is held from when the count's end reaches the test, a little before the search
	// starts its wait, so the wait holds most of held, not all of it.
	if got := record.Steps[waitAt]; got.Outcome != searchOutcomeOK || got.US < held.Microseconds()/2 {
		t.Errorf("the wait for the embedding is %+v, want outcome ok and at least half the %s the embedding was held after the read", got, held)
	}
	requireStepsWithinTotal(t, "a search whose embedding ran beside its read", record)
}

// embeddingHeldPastTheRead is how long these tests hold the embedding after the read has
// answered: long enough that a statement step counting the wait too passes the search's total.
const embeddingHeldPastTheRead = 150 * time.Millisecond

// A full search of the present makes its BM25 read while its query is being embedded, so the
// embedder's time and the read's overlap rather than add: here the embedder answers only once the
// read has answered, and the search answers by meaning, unmarked, from its one read.
func TestAFullSearchReadsItsKeywordCandidatesWhileItsQueryIsEmbedded(t *testing.T) {
	t.Parallel()
	response, record, reads := embedBesideRead(t, newGatedQueryEmbedder("sextant", nil), embeddingHeldPastTheRead)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the full search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	if record.Shape != searchShapeMeaningEvery || record.FallbackReason != nil || record.Embedder == nil {
		t.Errorf("the record's shape is %q, fallback %v and vector set %v, want %q with no fallback and the embedder's set",
			record.Shape, deref(record.FallbackReason), record.Embedder, searchShapeMeaningEvery)
	}
	if reads != 1 {
		t.Errorf("the search made %d BM25 reads, want one", reads)
	}
	requireEmbeddingBesideRead(t, record, searchOutcomeOK, embeddingHeldPastTheRead)
}

// A full search whose query embedding fails once its BM25 read has answered answers by keywords
// from that same read, marked embedder_unavailable as a search whose embedding failed always is,
// rather than making the read a second time.
func TestAFullSearchWhoseEmbeddingFailsAfterItsReadAnswersByKeywordsFromThatRead(t *testing.T) {
	t.Parallel()
	response, record, reads := embedBesideRead(t, newGatedQueryEmbedder("sextant", errors.New("the model service refused the query")), 0)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its keyword hits marked %q",
			len(answer.Results), answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if record.Shape != searchShapeKeywordDegraded || deref(record.FallbackReason) != searchFallbackEmbedFailed || record.Embedder != nil {
		t.Errorf("the record's shape is %q, fallback %q and vector set %v, want %q, %q and none",
			record.Shape, deref(record.FallbackReason), record.Embedder, searchShapeKeywordDegraded, searchFallbackEmbedFailed)
	}
	if reads != 1 {
		t.Errorf("the search made %d BM25 reads, want one: the keyword statement reads the read the meaning one would have", reads)
	}
	requireEmbeddingBesideRead(t, record, searchOutcomeFailed, 0)
}

// bm25ReadWaits waits until the BM25 read a search started after mark among trace's statements
// waits on a lock, and answers its backend.
func bm25ReadWaits(t *testing.T, database *store.Store, trace *statementTrace, mark int) uint32 {
	t.Helper()
	var pid uint32
	testwait.Until(t, "the search's BM25 read to wait on search_items", func() (string, bool) {
		events := trace.recorded()[mark:]
		at := slices.IndexFunc(events, func(event statementTraceEvent) bool {
			return !event.ended && isBM25ReadSQL(event.sql)
		})
		if at < 0 {
			return "it has not begun", false
		}
		pid = events[at].pid
		state, waiting := searchBackendState(t, database, pid)
		return fmt.Sprintf("backend %d runs it, %s, waiting on a lock: %t", pid, state, waiting), waiting
	})
	return pid
}

// heldBM25Read is a full search heldReadSearch serves, whose BM25 read waits on a lock of
// search_items the test holds.
type heldBM25Read struct {
	// cancel ends the search's request, as a client that leaves does.
	cancel context.CancelFunc
	// pid is the backend the read waits on, and mark the length of trace before the search began.
	pid  uint32
	mark int
	// release lets go of the lock.
	release  func()
	served   *server
	database *store.Store
	trace    *statementTrace
	// answered carries the search's answer.
	answered <-chan *httptest.ResponseRecorder
}

// heldReadSearch serves a full search of sextant whose BM25 read waits on a lock of search_items
// the test holds, on a server whose embedder holds the query's embedding until the search ends it
// (a gatedQueryEmbedder whose gate never opens), so the embedding's step spans the read and what
// follows it, as a slow model service's does. The test drains search_items_queue itself and then
// marks the server as one whose worker drains it (Deps.SearchItemsWorkerRuns), so the search's own
// drain, which writes search_items, does not run and wait on the lock before the read.
func heldReadSearch(t *testing.T) heldBM25Read {
	t.Helper()
	trace := &statementTrace{}
	embedder := newGatedQueryEmbedder("sextant", nil)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: trace, clock: clocktest.Held()})
	endSearchStatementsAt(t, served, time.Hour)
	served.searchFallbackBudget = pastTheRun
	createInteractionIssue(t, handler, "HELDREAD", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	served.deps.SearchItemsWorkerRuns = true
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	ctx, cancel := context.WithCancel(t.Context())
	mark := len(trace.recorded())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, searchAs("/api/v1/search?q=sextant", "alice", "").WithContext(ctx))
		answered <- recorder
	}()
	return heldBM25Read{
		cancel: cancel, pid: bm25ReadWaits(t, database, trace, mark), mark: mark, release: release,
		served: served, database: database, trace: trace, answered: answered,
	}
}

// endRead ends the waiting read with pg_cancel_backend, which Postgres answers with the error of a
// statement_timeout (searchStatementEnded), and returns once the read's statement has ended with
// an error on its backend (statementTrace). It waits for that end and not for the backend to leave
// the lock's queue: the search's keyword fallback can take the same backend back from the pool and
// wait on the same lock before pg_stat_activity is read, and that backend then waits until the
// test lets the lock go.
func (h heldBM25Read) endRead(t *testing.T) {
	t.Helper()
	var cancelled bool
	if err := h.database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(h.pid)).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the BM25 read on backend %d: cancelled %t, %v", h.pid, cancelled, err)
	}
	testwait.Until(t, "the cancelled read to end", func() (string, bool) {
		ended := slices.ContainsFunc(h.trace.recorded()[h.mark:], func(event statementTraceEvent) bool {
			return event.ended && event.err != nil && event.pid == h.pid && isBM25ReadSQL(event.sql)
		})
		return fmt.Sprintf("the read on backend %d has ended with an error: %t", h.pid, ended), ended
	})
}

// A search whose BM25 read Postgres ends falls back to a keyword read, and its record says
// meaning_timeout, as a search whose meaning statement Postgres ended does: the embedding it made
// beside the read, which it never collected, is a step of the record and decides neither its
// fallback reason nor its embed_us, and no embed_wait step follows, since the search waited for no
// vector. The test ends the waiting read (endRead), then lets the keyword read take the lock.
func TestASearchWhoseBM25ReadTimedOutRecordsItsMeaningTimeoutNotItsEmbedding(t *testing.T) {
	t.Parallel()
	held := heldReadSearch(t)
	held.endRead(t)
	held.release()
	answer := testwait.Receive(t, "the search to answer", held.answered)
	held.served.detached.Wait()
	if got := decodeBody[displaymodel.SearchResponse](t, answer); answer.Code != http.StatusOK || got.Degraded != contracts.SearchDegradedMeaningTimeout {
		t.Fatalf("the search answered %d degraded %q, want 200 marked %q", answer.Code, got.Degraded, contracts.SearchDegradedMeaningTimeout)
	}
	record := oneSearchRecord(t, held.database, "words = $1", "sextant")
	names := searchStepNames(record.Steps)
	embedAt := slices.Index(names, searchStepEmbed)
	if deref(record.FallbackReason) != searchFallbackMeaningTimeout || record.EmbedUS != nil || embedAt < 0 || slices.Contains(names, searchStepEmbedWait) {
		t.Errorf("the record's fallback reason is %q, embed_us %v and steps %v, want %q, none, and an embed step with no embed_wait",
			deref(record.FallbackReason), record.EmbedUS, names, searchFallbackMeaningTimeout)
	}
	requireStepsWithinTotal(t, "a search whose BM25 read timed out", record)
}

// A search whose client leaves while its BM25 read waits still names its shape on its record, as
// accesslog.NoteSearch promises for a search whose statement then fails or is closed: the shape is
// noted before the read.
func TestASearchItsClientLeavesDuringItsBM25ReadNamesItsShape(t *testing.T) {
	t.Parallel()
	held := heldReadSearch(t)
	held.cancel()
	testwait.Receive(t, "the search its client left to end", held.answered)
	held.release()
	held.served.detached.Wait()
	record := oneSearchRecord(t, held.database, "words = $1", "sextant")
	if record.Shape != searchShapeMeaningEvery || record.Status != searchOutcomeCanceled {
		t.Errorf("the search its client left records the shape %q and the status %s, want %q and %s",
			record.Shape, record.Status, searchShapeMeaningEvery, searchOutcomeCanceled)
	}
}
