package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bm25ReadSQLStart is how the statement of the BM25 read (searchBM25ReadSQL) begins.
const bm25ReadSQLStart = "select list, kind, id, written_at"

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
	return context.WithValue(ctx, bm25ReadTraceKey{}, r.armed.Load() && strings.HasPrefix(data.SQL, bm25ReadSQLStart))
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
			return !event.ended && strings.HasPrefix(event.sql, bm25ReadSQLStart)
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
			return event.ended && event.err != nil && event.pid == h.pid && strings.HasPrefix(event.sql, bm25ReadSQLStart)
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

// meaningTransactionTracer is bm25ReadTracer that also follows each transaction a search opens
// through beginMeaningRead, which it tells by the frames of the transaction's begin
// (meaningCatalogOpenerOf): once armed, how many such transactions began, and how many of them are
// open, each until the commit or rollback on its connection.
type meaningTransactionTracer struct {
	*bm25ReadTracer
	mu    sync.Mutex
	begun int
	open  map[*pgx.Conn]bool
}

func newMeaningTransactionTracer() *meaningTransactionTracer {
	return &meaningTransactionTracer{bm25ReadTracer: newBM25ReadTracer(), open: map[*pgx.Conn]bool{}}
}

func (r *meaningTransactionTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	word := strings.ToLower(strings.TrimSpace(data.SQL))
	begins := word == "begin" || strings.HasPrefix(word, "begin ")
	opener := ""
	if begins {
		opener, _ = meaningCatalogOpenerOf()
	}
	r.mu.Lock()
	if begins || word == "commit" || word == "rollback" {
		delete(r.open, conn)
	}
	if opener == meaningCatalogSearchOpener && r.armed.Load() {
		r.begun++
		r.open[conn] = true
	}
	r.mu.Unlock()
	return r.bm25ReadTracer.TraceQueryStart(ctx, conn, data)
}

// transactions is how many meaning transactions began since the tracer was armed, and how many of
// them are open.
func (r *meaningTransactionTracer) transactions() (begun, open int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.begun, len(r.open)
}

// embeddingHeldSearch is a full search of sextant that heldEmbeddingSearch serves, whose read and
// capped count have answered while its query's embedding is held, on database. release lets the
// embedding answer.
type embeddingHeldSearch struct {
	database *store.Store
	release  func()
	tracer   *meaningTransactionTracer
	answered <-chan *httptest.ResponseRecorder
}

// heldEmbeddingSearch serves a full search of sextant as alice on a server whose embedder holds the
// query's embedding until the test lets it go (gatedQueryEmbedder) and whose pool's tracer follows
// the search's meaning transactions (meaningTransactionTracer), after an issue of BESIDE that holds
// the word and whatever stage writes once that issue's writes have landed, and answers once the
// search's read and capped count have answered with the embedding still held. The server's clock is
// held (clocktest.Held), so the embedding's own bound (searchEmbedTimeout) never ends it on a slow
// machine. A test that fails before it releases the embedding releases it in its cleanup, before
// the server's, so the search ends and gives its connection back.
func heldEmbeddingSearch(t *testing.T, stage func(handler http.Handler, served *server)) embeddingHeldSearch {
	t.Helper()
	embedder := newGatedQueryEmbedder("sextant", nil)
	tracer := newMeaningTransactionTracer()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: tracer, clock: clocktest.Held()})
	var once sync.Once
	release := func() { once.Do(func() { close(embedder.gate) }) }
	t.Cleanup(release)
	createInteractionIssue(t, handler, "BESIDE", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, served)
	if stage != nil {
		stage(handler, served)
	}
	tracer.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "")) }()
	testwait.Receive(t, "the search's query embedding to start", embedder.entered)
	testwait.Receive(t, "the search's BM25 read to answer while its query embedding is held", tracer.answered)
	testwait.Receive(t, "the search's capped count to answer while its query embedding is held", tracer.counted)
	return embeddingHeldSearch{database: database, release: release, tracer: tracer, answered: answered}
}

// heldTransactionWait is how long requireNoTransactionWhileHeld lets the search take to end its
// read's transaction once its capped count has answered: past what a rollback takes under load, and
// short of the 4.5 s bound at which Postgres would end a transaction the search kept open.
const heldTransactionWait = 3 * time.Second

// requireNoTransactionWhileHeld fails t unless, with the embedding still held, the search ends the
// transaction of its read and count within heldTransactionWait and has begun no other: a search
// that waits for the embedding inside that transaction keeps it open while the embedder holds the
// embedding, and one that begins its statement's transaction before the embedding answers waits
// inside that one.
func (h embeddingHeldSearch) requireNoTransactionWhileHeld(t *testing.T) {
	t.Helper()
	for waited := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		begun, open := h.tracer.transactions()
		if begun == 1 && open == 0 {
			return
		}
		if time.Since(waited) > heldTransactionWait {
			t.Fatalf("%s after the search's capped count answered, with its query embedding held, the search had begun %d meaning transactions "+
				"and %d stayed open, want its read's alone, ended: the search waits for its embedding inside a transaction",
				heldTransactionWait, begun, open)
		}
	}
}

// A full search of the present waits for its query's embedding outside every transaction: its
// read and capped count run in a transaction it ends once they have answered, and its statement's
// transaction begins only once the embedding has answered (runMeaningSearch). Here the embedder
// holds the embedding past the count; while it does, the search holds no transaction open and has
// begun no second one, and it answers by meaning from its two transactions once the embedding is
// let go.
func TestAFullSearchWaitsForItsQueryEmbeddingOutsideEveryTransaction(t *testing.T) {
	t.Parallel()
	held := heldEmbeddingSearch(t, nil)
	held.requireNoTransactionWhileHeld(t)
	held.release()
	answer := decodeBody[displaymodel.SearchResponse](t, testwait.Receive(t, "the full search", held.answered))
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the full search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	if begun, open := held.tracer.transactions(); begun != 2 || open != 0 {
		t.Errorf("the search began %d meaning transactions and left %d open, want two, its read's and its statement's, both ended", begun, open)
	}
}

// A full search of the present answers no item deleted between its read's transaction and its
// statement's: the statement's transaction checks the read's candidates on its own snapshot before
// the page reads them (keepBM25Read), since the page's keyword arms trust the read's tests and a
// document's arm tests no delete (searchBM25Legs). Here the read finds a project document that
// holds the word, which the test then marks deleted while the query's embedding is held, and the
// search answers the issue that holds the word and not the document. A statement's transaction that
// took the read's candidates as the read answered them answers the deleted document.
func TestAFullSearchLeavesOutAnItemDeletedWhileItsQueryWasEmbedded(t *testing.T) {
	t.Parallel()
	var document model.Artifact
	held := heldEmbeddingSearch(t, func(handler http.Handler, served *server) {
		document = createProjectDocument(t, handler, "BESIDE", "Sextant log", "# Sextant\n\nThe sextant log the delete marks.\n")
		awaitBackgroundWrites(t, served)
		found := searchResponse(t, handler, url.Values{"q": {"sextant"}, "keywords_only": {"true"}}.Encode())
		if !slices.ContainsFunc(found.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == document.ID }) {
			t.Fatalf("a search by keywords before the delete answered %+v, want the document %s, or this test reads nothing", found.Results, document.ID)
		}
	})
	held.requireNoTransactionWhileHeld(t)
	seedExec(t, held.database, "the document's delete mark", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, document.ID)
	held.release()
	answer := decodeBody[displaymodel.SearchResponse](t, testwait.Receive(t, "the full search", held.answered))
	if answer.Degraded != "" || !slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "issue" }) {
		t.Fatalf("the full search answered %+v degraded %q, want the issue by meaning, unmarked", answer.Results, answer.Degraded)
	}
	if slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == document.ID }) {
		t.Errorf("the full search answered the document %s, deleted after its read and before its statement", document.ID)
	}
}

// The check a meaning statement's transaction makes of a read another transaction made
// (keepBM25Read) keeps every candidate of the read where nothing was written between the two, in
// every form of the read: the exact read, the capped read of a phrase, and the capped read of plain
// words, which a search by keywords runs after its exact read ran out. The fixture holds an issue
// whose text holds the word and whose search_items vector the test leaves without it, as an item
// of the recipe's fixture was (searchBM25CappedBodyScan): the capped read of plain words, whose
// scans test no word on a row's vector, keeps it, and the check keeps it too. A check that tested
// the word on the vector would drop it.
func TestTheCheckOfAReadKeepsEveryCandidateWhereNothingWasWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "KEEP", "Sextant drift calibration", "The sextant drift needs calibration.")
	lacking := createInteractionIssue(t, handler, "LACK", "Sextant almanac", "The sextant almanac.")
	drainSearchItems(t, ctx, database)
	seedExec(t, database, "a vector without the word", `update search_items set search = to_tsvector('english', 'almanac') where kind = 'issue' and id = $1`, lacking.Key)
	served := directServer(deps)
	for _, row := range []struct {
		name, q string
		read    func(context.Context, pgx.Tx, searchParameters, time.Time) (searchBM25Read, error)
		lacking bool
	}{
		{"the exact read", "sextant", readBM25, false},
		{"the capped read of a phrase", `"sextant drift"`, readBM25, false},
		{"the capped read of plain words", "sextant", readCappedBM25, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			parameters := searchParameters{text: row.q, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
			var read, kept searchBM25Read
			if err := served.beginMeaningRead(ctx, parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
				var err error
				read, err = row.read(ctx, tx, parameters, deadline)
				return err
			}); err != nil {
				t.Fatalf("run the read: %v", err)
			}
			if len(read.ids) == 0 || slices.Contains(read.ids, lacking.Key) != row.lacking {
				t.Fatalf("the read kept %v, want some candidate, and the issue whose vector lacks the word (%s) only in the capped read of plain words",
					read.ids, lacking.Key)
			}
			if err := served.beginMeaningRead(ctx, parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
				var err error
				kept, err = keepBM25Read(ctx, tx, parameters, read)
				return err
			}); err != nil {
				t.Fatalf("run the check: %v", err)
			}
			if !slices.Equal(kept.ids, read.ids) || !slices.Equal(kept.kinds, read.kinds) || !slices.Equal(kept.lists, read.lists) {
				t.Errorf("the check kept %v %v of the read's %v %v, want every candidate: nothing was written between the two transactions",
					kept.kinds, kept.ids, read.kinds, read.ids)
			}
		})
	}
}
