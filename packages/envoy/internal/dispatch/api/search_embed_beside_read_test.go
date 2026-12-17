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
	"github.com/sjawhar/envoy/internal/testwait"
)

// bm25ReadTracer watches the server's pool for the BM25 read (searchBM25ReadSQL's statement):
// once armed, it counts each read that answered, and closes answered at the first. pgx traces a
// query's end once its rows are read and closed, so answered closes after the read has answered
// whole. Arming it after the test's writes keeps reads their checks make out of the count.
type bm25ReadTracer struct {
	armed    atomic.Bool
	reads    atomic.Int32
	once     sync.Once
	answered chan struct{}
}

func newBM25ReadTracer() *bm25ReadTracer { return &bm25ReadTracer{answered: make(chan struct{})} }

type bm25ReadTraceKey struct{}

func (r *bm25ReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, bm25ReadTraceKey{}, r.armed.Load() && strings.HasPrefix(data.SQL, "select list, kind, id, written_at"))
}

func (r *bm25ReadTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(bm25ReadTraceKey{}).(bool); read && data.Err == nil {
		r.reads.Add(1)
		r.once.Do(func() { close(r.answered) })
	}
}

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
// embedding until the server's pool has answered the search's BM25 read, and held after that, then
// lets it answer: so the search answers at all only by making its read while its query is still
// being embedded, and waits held or longer for the embedding after its read. The server's clock is
// held (clocktest.Held), so the embedding's own bound (searchEmbedTimeout) never ends it on a slow
// machine. It answers the search's answer, its stored record, and how many BM25 reads it made.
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
	time.Sleep(held)
	close(e.gate)
	response := testwait.Receive(t, "the full search", answered)
	id := searchIDOf(t, "the full search", response)
	srv.detached.Wait()
	return response, oneSearchRecord(t, database, "id = $1::uuid", id), reads.reads.Load()
}

// requireEmbeddingBesideRead fails t unless record lists the query's embedding where it began,
// before the BM25 read it ran beside, then the read, then the wait for the embedding the read
// left (embed_wait), at least held, then the statement; the embedding's step with outcome and the
// record's embed_us its time; and every step but the embedding within the search's whole time,
// which a statement step that also counted the wait would pass by about held.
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
	// The embedding is held from when the read's end reaches the test, a little before the search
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
			return !event.ended && strings.HasPrefix(event.sql, "select list, kind, id, written_at")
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

// heldReadSearch serves a full search of sextant whose BM25 read waits on a lock of search_items
// the test holds, on a server whose embedder answers at once, and answers the request's cancel,
// the read's backend, the release of the lock, the server and its store, and a channel the search
// answers on. The test drains search_items_queue itself and then marks the server as one whose
// worker drains it (Deps.SearchItemsWorkerRuns), so the search's own drain, which writes
// search_items, does not run and wait on the lock before the read.
func heldReadSearch(t *testing.T) (context.CancelFunc, uint32, func(), *server, *store.Store, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	trace := &statementTrace{}
	embedder := &fakeEmbedder{vectors: map[string][]float32{"sextant": queryVector()}}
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
	return cancel, bm25ReadWaits(t, database, trace, mark), release, served, database, answered
}

// A search whose BM25 read Postgres ends falls back to a keyword read, and its record says
// meaning_timeout, as a search whose meaning statement Postgres ended does: the embedding it made
// beside the read, which it never collected, is a step of the record and decides neither its
// fallback reason nor its embed_us, and no embed_wait step follows, since the search waited for no
// vector. The test ends the waiting read with pg_cancel_backend, which Postgres answers with the
// error of a statement_timeout (searchStatementEnded), then lets the keyword read take the lock.
func TestASearchWhoseBM25ReadTimedOutRecordsItsMeaningTimeoutNotItsEmbedding(t *testing.T) {
	t.Parallel()
	_, pid, release, served, database, answered := heldReadSearch(t)
	var cancelled bool
	if err := database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(pid)).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the BM25 read on backend %d: cancelled %t, %v", pid, cancelled, err)
	}
	testwait.Until(t, "the cancelled read to leave the lock's queue", func() (string, bool) {
		state, waiting := searchBackendState(t, database, pid)
		return fmt.Sprintf("backend %d is %s, waiting on a lock: %t", pid, state, waiting), !waiting
	})
	release()
	answer := testwait.Receive(t, "the search to answer", answered)
	served.detached.Wait()
	if got := decodeBody[displaymodel.SearchResponse](t, answer); answer.Code != http.StatusOK || got.Degraded != contracts.SearchDegradedMeaningTimeout {
		t.Fatalf("the search answered %d degraded %q, want 200 marked %q", answer.Code, got.Degraded, contracts.SearchDegradedMeaningTimeout)
	}
	record := oneSearchRecord(t, database, "words = $1", "sextant")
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
	cancel, _, release, served, database, answered := heldReadSearch(t)
	cancel()
	testwait.Receive(t, "the search its client left to end", answered)
	release()
	served.detached.Wait()
	record := oneSearchRecord(t, database, "words = $1", "sextant")
	if record.Shape != searchShapeMeaningEvery || record.Status != searchOutcomeCanceled {
		t.Errorf("the search its client left records the shape %q and the status %s, want %q and %s",
			record.Shape, record.Status, searchShapeMeaningEvery, searchOutcomeCanceled)
	}
}
