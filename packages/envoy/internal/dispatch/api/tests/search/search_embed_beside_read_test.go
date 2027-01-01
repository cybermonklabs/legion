//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const bm25ReadSQLStart = "select list, kind, id, written_at"

func isBM25ReadSQL(sql string) bool {
	return strings.HasSuffix(sql, searchkit.SearchBM25ReadOrderForTest)
}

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
		for path := range searchkit.SearchBM25PathsForTest {
			if read := testserver.Bm25ReadOn(parameters, path); read != "" {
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
	if count := searchkit.SearchParametersBm25CountForTest(conditionSearch("orrery")); isBM25ReadSQL(count) {
		t.Errorf("the tracer takes the capped count for the BM25 read: %q", count[:min(60, len(count))])
	}
	explaintest.RequireControlFails(t, "a test of the read's opening select", "the control",
		"a test that finds each form of the read from one that misses the forms with a CTE", nil,
		func(tb testing.TB) {
			requireFound(tb, "the control", func(sql string) bool { return strings.HasPrefix(sql, bm25ReadSQLStart) })
		})
}

const bm25CountSQLStart = "select count(*) from (select 1 from search_items s"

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

type gatedQueryEmbedder struct {
	apitest.FakeEmbedder
	text    string
	fail    error
	entered chan struct{}
	gate    chan struct{}
}

func newGatedQueryEmbedder(text string, fail error) *gatedQueryEmbedder {
	return &gatedQueryEmbedder{
		FakeEmbedder: apitest.FakeEmbedder{Vectors: map[string][]float32{text: apitest.QueryVector()}},
		text:         text, fail: fail, entered: make(chan struct{}, 1), gate: make(chan struct{}),
	}
}

func (e *gatedQueryEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || texts[0] != e.text {
		return e.FakeEmbedder.Embed(ctx, texts, kind)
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
	return e.FakeEmbedder.Embed(ctx, texts, kind)
}

func embedBesideRead(t *testing.T, e *gatedQueryEmbedder, held time.Duration) (*httptest.ResponseRecorder, testserver.StoredSearchRecord) {
	t.Helper()
	reads := newBM25ReadTracer()
	fake := clocktest.New(time.Now())
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e, EmbedBudget: searchkit.SearchEmbedBudgetForTest},
		Tracer:            reads,
		Clock:             fake,
	})
	apitest.CreateInteractionIssue(t, handler, "BESIDE", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, srv)
	reads.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", ""))
	}()
	testwait.Receive(t, "the search's query embedding to start", e.entered)
	testwait.Receive(t, "the search's BM25 read to answer while its query embedding is held", reads.answered)
	testwait.Receive(t, "the search's capped count to answer while its query embedding is held", reads.counted)
	fake.AwaitArmedAt(t, "the search to wait for its query embedding", fake.Now().Add(searchkit.SearchEmbedBudgetForTest))
	testwait.Span(t, held, "the search's record times its wait for the embedding on the real clock, so the embedding is held for the time that record must show")
	close(e.gate)
	response := testwait.Receive(t, "the full search", answered)
	id := apitest.DecodeBody[displaymodel.SearchResponse](t, apitest.WantStatus(t, "the full search", response, http.StatusOK)).SearchID
	api.ServerDetachedForTest(srv).Wait()
	return response, oneSearchRecord(t, database, "id = $1::uuid", id)
}

func requireEmbeddingBesideRead(t *testing.T, record testserver.StoredSearchRecord, outcome string, held time.Duration) {
	t.Helper()
	names := searchStepNames(record.Steps)
	embedAt, readAt, waitAt, statementAt := slices.Index(names, searchkit.SearchStepEmbedForTest), slices.Index(names, searchkit.SearchStepBM25ReadForTest),
		slices.Index(names, searchkit.SearchStepEmbedWaitForTest), slices.Index(names, searchkit.SearchStepStatementForTest)
	if embedAt < 0 || readAt < embedAt || waitAt < readAt || statementAt < waitAt {
		t.Fatalf("the record's steps are %v, want embed, then bm25_read, then embed_wait, then statement", names)
	}
	if got := record.Steps[embedAt]; got.Outcome != outcome || record.EmbedUS == nil || *record.EmbedUS != got.US {
		t.Errorf("the embedding's step is %+v and embed_us %v, want outcome %s and embed_us its time", got, record.EmbedUS, outcome)
	}
	if got := record.Steps[waitAt]; got.Outcome != core.SearchOutcomeOKForTest || got.US < held.Microseconds() {
		t.Errorf("the wait for the embedding is %+v, want outcome ok and at least the %s the embedding was held once the search waited for it", got, held)
	}
	requireStepsWithinTotal(t, "a search whose embedding ran beside its read", record)
}

const embeddingHeldPastTheRead = 20 * time.Millisecond

func TestAFullSearchReadsItsKeywordCandidatesWhileItsQueryIsEmbedded(t *testing.T) {
	t.Parallel()
	response, record := embedBesideRead(t, newGatedQueryEmbedder("sextant", nil), embeddingHeldPastTheRead)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != "" || len(answer.Results) == 0 {
		t.Fatalf("the full search answered %d hits degraded %q, want its hits by meaning, unmarked", len(answer.Results), answer.Degraded)
	}
	if record.Shape != searchkit.SearchShapeMeaningEveryForTest || record.FallbackReason != nil || record.Embedder == nil {
		t.Errorf("the record's shape is %q, fallback %v and vector set %v, want %q with no fallback and the embedder's set",
			record.Shape, core.DerefForTest(record.FallbackReason), record.Embedder, searchkit.SearchShapeMeaningEveryForTest)
	}
	requireEmbeddingBesideRead(t, record, core.SearchOutcomeOKForTest, embeddingHeldPastTheRead)
}

func TestASearchAtACutRanksItsWordsWhileItsQueryIsEmbedded(t *testing.T) {
	t.Parallel()
	embedder, trace := newGatedQueryEmbedder("sextant", nil), &apitest.StatementTrace{}
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, Tracer: trace, CutStatementBound: apitest.PastTheRun})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	issue := apitest.CreateInteractionIssue(t, handler, "BESIDE", "Sextant calibration", "The sextant drifts by a degree.")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The sextant needs oil."}, "alice")
	apitest.EmbedWindowsAs(t, database, &embedder.FakeEmbedder, "message_block", "message/"+message.ID, apitest.QueryVector())
	apitest.ProcessAllPending(t, database, embedder)
	testserver.AwaitBackgroundWrites(t, srv)
	testserver.SafeHorizon(t, srv)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	target := testserver.WithAsOf(t, "/api/v1/search/results?q=sextant", cut)
	read := func(response *httptest.ResponseRecorder) displaymodel.SearchResponse {
		t.Helper()
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" {
			t.Fatalf("the search answered without its query's embedding: %q", answer.Degraded)
		}
		answer.TookMS, answer.SearchID = 0, ""
		for at := range answer.Results {
			// A post's marks are the present's, read after the page.
			answer.Results[at].DeletedAt, answer.Results[at].DeletedBy = nil, nil
		}
		return answer
	}
	close(embedder.gate)
	before := read(apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "")))
	testwait.Receive(t, "the first search's query embedding", embedder.entered)
	embedder.gate = make(chan struct{})
	mark := len(trace.Recorded())
	sent := func(part string, ended bool) int {
		return slices.IndexFunc(trace.Recorded()[mark:], func(event apitest.StatementTraceEvent) bool {
			return event.Ended == ended && strings.Contains(event.Sql, part)
		})
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "")) }()
	testwait.Receive(t, "the search's query embedding to start", embedder.entered)
	testwait.Until(t, "the words to be ranked while the query embedding is held", func() (string, bool) {
		at := sent("'standing', (select", true)
		return fmt.Sprintf("their statement ended at %d of the search's", at), at >= 0
	})
	if at := sent("meaning_ask_candidates", false); at >= 0 {
		t.Errorf("the page's statement was sent at %d, before the query was embedded", at)
	}
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+message.ID, nil, "alice")
	close(embedder.gate)
	held := read(testwait.Receive(t, "the search at the cut", answered))
	after := read(apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "")))
	names := func(answer displaymodel.SearchResponse, id string) bool {
		return slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == id })
	}
	if !names(before, issue.Key) || !names(before, message.ID) || names(after, message.ID) {
		t.Fatalf("the search answers %+v before the message's delete and %+v after it, want the message in the first alone", before.Results, after.Results)
	}
	if !reflect.DeepEqual(held, before) {
		t.Errorf("a message deleted between the words and the page changed the answer:\ngot  %+v\nwant %+v", held, before)
	}
}

func TestAFullSearchWhoseEmbeddingFailsAfterItsReadAnswersByKeywordsFromThatRead(t *testing.T) {
	t.Parallel()
	response, record := embedBesideRead(t, newGatedQueryEmbedder("sextant", errors.New("the model service refused the query")), 0)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
		t.Fatalf("the search answered %d hits degraded %q, want its keyword hits marked %q",
			len(answer.Results), answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if record.Shape != searchkit.SearchShapeKeywordDegradedForTest || core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackEmbedFailedForTest || record.Embedder != nil {
		t.Errorf("the record's shape is %q, fallback %q and vector set %v, want %q, %q and none",
			record.Shape, core.DerefForTest(record.FallbackReason), record.Embedder, searchkit.SearchShapeKeywordDegradedForTest, searchkit.SearchFallbackEmbedFailedForTest)
	}
	requireEmbeddingBesideRead(t, record, searchkit.SearchOutcomeFailedForTest, 0)
}

func bm25ReadWaits(t *testing.T, database *store.Store, trace *apitest.StatementTrace, mark int) uint32 {
	t.Helper()
	var pid uint32
	testwait.Until(t, "the search's BM25 read to wait on search_items", func() (string, bool) {
		events := trace.Recorded()[mark:]
		at := slices.IndexFunc(events, func(event apitest.StatementTraceEvent) bool {
			return !event.Ended && isBM25ReadSQL(event.Sql)
		})
		if at < 0 {
			return "it has not begun", false
		}
		pid = events[at].Pid
		state, waiting := searchBackendState(t, database, pid)
		return fmt.Sprintf("backend %d runs it, %s, waiting on a lock: %t", pid, state, waiting), waiting
	})
	return pid
}

type heldBM25Read struct {
	cancel   context.CancelFunc
	pid      uint32
	mark     int
	release  func()
	served   *api.ServerForTest
	database *store.Store
	trace    *apitest.StatementTrace
	answered <-chan *httptest.ResponseRecorder
}

func heldReadSearch(t *testing.T, fail error, fallback time.Duration) heldBM25Read {
	t.Helper()
	trace := &apitest.StatementTrace{}
	embedder := newGatedQueryEmbedder("sextant", fail)
	if fail != nil {
		close(embedder.gate)
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
		Tracer:            trace,
		Clock:             clocktest.Held(),
	})
	testserver.EndSearchStatementsAt(t, served, time.Hour)
	(*api.ServerSearchFallbackBudgetForTest(served)) = fallback
	apitest.CreateInteractionIssue(t, handler, "HELDREAD", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	api.ServerDepsForTest(served).SearchItemsWorkerRuns = true
	embedded := make(chan struct{})
	(*api.ServerQueryEmbeddingEndedForTest(served)) = sync.OnceFunc(func() { close(embedded) })
	release := apitest.HoldLock(t, database, "lock table search_items in access exclusive mode")
	ctx, cancel := context.WithCancel(t.Context())
	mark := len(trace.Recorded())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, apitest.SearchAs("/api/v1/search?q=sextant", "alice", "").WithContext(ctx))
		answered <- recorder
	}()
	if fail != nil {
		testwait.Receive(t, "the query embedding to fail", embedded)
	}
	return heldBM25Read{
		cancel: cancel, pid: bm25ReadWaits(t, database, trace, mark), mark: mark, release: release,
		served: served, database: database, trace: trace, answered: answered,
	}
}

func (h heldBM25Read) endRead(t *testing.T) {
	t.Helper()
	var cancelled bool
	if err := h.database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(h.pid)).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the BM25 read on backend %d: cancelled %t, %v", h.pid, cancelled, err)
	}
	testwait.Until(t, "the cancelled read to end", func() (string, bool) {
		ended := slices.ContainsFunc(h.trace.Recorded()[h.mark:], func(event apitest.StatementTraceEvent) bool {
			return event.Ended && event.Err != nil && event.Pid == h.pid && isBM25ReadSQL(event.Sql)
		})
		return fmt.Sprintf("the read on backend %d has ended with an error: %t", h.pid, ended), ended
	})
}

func TestASearchWhoseBM25ReadTimedOutRecordsNoTimeOfItsEmbedding(t *testing.T) {
	t.Parallel()
	refused := errors.New("the model service refused the query")
	for _, row := range []struct {
		name         string
		fail         error
		fallback     time.Duration
		embedOutcome string
		status       int
		degraded     string
		code         string
		reason       string
	}{
		{"its embedding still runs", nil, apitest.PastTheRun, searchkit.SearchOutcomeCanceledForTest, http.StatusOK, contracts.SearchDegradedMeaningTimeout, "", searchkit.SearchFallbackMeaningTimeoutForTest},
		{"its embedding failed", refused, apitest.PastTheRun, searchkit.SearchOutcomeFailedForTest, http.StatusOK, contracts.SearchDegradedMeaningTimeout, "", searchkit.SearchFallbackMeaningTimeoutForTest},
		{"its embedding failed and no time is left for its keywords", refused, time.Nanosecond, searchkit.SearchOutcomeFailedForTest, http.StatusServiceUnavailable, "", apicode.SearchTimeout.V1Name(), searchkit.SearchFallbackEmbedFailedForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := heldReadSearch(t, row.fail, row.fallback)
			held.endRead(t)
			held.release()
			answer := testwait.Receive(t, "the search to answer", held.answered)
			api.ServerDetachedForTest(held.served).Wait()
			got := apitest.DecodeBody[displaymodel.SearchResponse](t, answer)
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != row.status || got.Degraded != row.degraded || code != row.code {
				t.Fatalf("the search answered %d, degraded %q and code %q, want %d, %q and %q", answer.Code, got.Degraded, code, row.status, row.degraded, row.code)
			}
			record := oneSearchRecord(t, held.database, "words = $1", "sextant")
			names := searchStepNames(record.Steps)
			embedAt := slices.Index(names, searchkit.SearchStepEmbedForTest)
			if embedAt < 0 || record.Steps[embedAt].Outcome != row.embedOutcome || slices.Contains(names, searchkit.SearchStepEmbedWaitForTest) {
				t.Fatalf("the record lists the steps %+v, want an embed step that ended %s and no embed_wait", record.Steps, row.embedOutcome)
			}
			if core.DerefForTest(record.FallbackReason) != row.reason || record.EmbedUS != nil {
				t.Errorf("the record's fallback reason is %q and embed_us %v, want %q and none: the search ended before it collected its embedding",
					core.DerefForTest(record.FallbackReason), record.EmbedUS, row.reason)
			}
			requireStepsWithinTotal(t, "a search whose BM25 read timed out", record)
		})
	}
}

func TestASearchItsClientLeavesDuringItsBM25ReadNamesItsShape(t *testing.T) {
	t.Parallel()
	held := heldReadSearch(t, nil, apitest.PastTheRun)
	held.cancel()
	testwait.Receive(t, "the search its client left to end", held.answered)
	held.release()
	api.ServerDetachedForTest(held.served).Wait()
	record := oneSearchRecord(t, held.database, "words = $1", "sextant")
	if record.Shape != searchkit.SearchShapeMeaningEveryForTest || record.Status != searchkit.SearchOutcomeCanceledForTest {
		t.Errorf("the search its client left records the shape %q and the status %s, want %q and %s",
			record.Shape, record.Status, searchkit.SearchShapeMeaningEveryForTest, searchkit.SearchOutcomeCanceledForTest)
	}
}
