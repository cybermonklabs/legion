//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var twoCallQueryEmbedMS = []int{
	201, 205, 215, 215, 218, 219, 221, 223, 226, 227,
	229, 230, 232, 235, 239, 245, 270, 303, 320, 335,
	361, 362, 363, 364, 365, 365, 366, 367, 367, 368,
	368, 369, 369, 370, 370, 370, 371, 372, 372, 373,
	374, 374, 375, 376, 376, 377, 378, 379, 379, 380,
	381, 381, 382, 383, 383, 383, 384, 385, 385, 386,
	387, 387, 388, 388, 389, 390, 390, 391, 392, 392,
	393, 394, 396, 398, 399, 401, 404, 408, 416, 420,
	429, 440, 509, 614, 671, 711, 751, 779, 791, 809,
	819, 822, 829, 834, 836, 840, 847, 868, 875, 911,
}

const (
	keywordOnlyPercentMax = 1
	neverAnswers          = time.Hour
	queryEmbeddingCalls   = 2
)

type clockedQueryEmbedder struct {
	apitest.FakeEmbedder
	clock     *clocktest.Fake
	text      string
	delay     atomic.Int64
	began     chan time.Time
	answered  chan struct{}
	answering []time.Time
}

func (e *clockedQueryEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || texts[0] != e.text {
		return e.FakeEmbedder.Embed(ctx, texts, kind)
	}
	began := e.clock.Now()
	timer := e.clock.NewTimerAt(began.Add(time.Duration(e.delay.Load())))
	defer timer.Stop()
	e.began <- began
	select {
	case <-timer.C():
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() {
		select {
		case e.answered <- struct{}{}:
		default:
		}
	}()
	return e.FakeEmbedder.Embed(ctx, texts, kind)
}

type budgetFixture struct {
	clock    *clocktest.Fake
	embedder *clockedQueryEmbedder
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
}

func newBudgetFixture(t *testing.T, tracer pgx.QueryTracer) budgetFixture {
	t.Helper()
	fake := clocktest.New(time.Now())
	embedder := &clockedQueryEmbedder{
		FakeEmbedder: apitest.FakeEmbedder{Vectors: map[string][]float32{"sextant": apitest.QueryVector()}},
		clock:        fake, text: "sextant",
		began: make(chan time.Time, queryEmbeddingCalls), answered: make(chan struct{}, queryEmbeddingCalls),
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
		Tracer:            tracer,
		Clock:             fake,
	})
	*api.ServerEmbedBudgetForTest(served) = searchkit.SearchEmbedBudgetForTest
	apitest.CreateInteractionIssue(t, handler, "BUDGET", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.EndSearchStatementsAt(t, served, time.Hour)
	testserver.AwaitBackgroundWrites(t, served)
	return budgetFixture{clock: fake, embedder: embedder, handler: handler, database: database, served: served}
}

func (f budgetFixture) search(t *testing.T, delay time.Duration) (time.Time, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	began := f.start(t, delay, func() {
		answered <- apitest.ServeSearch(f.handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", ""))
	})
	return began, answered
}

func (f budgetFixture) start(t *testing.T, delay time.Duration, search func()) time.Time {
	t.Helper()
	f.embedder.delay.Store(int64(delay))
	go search()
	f.embedder.answering = f.embedder.answering[:0]
	var began time.Time
	for call := range queryEmbeddingCalls {
		at := testwait.Receive(t, "each call of the search's query embedding to begin", f.embedder.began)
		if call == 0 || at.Before(began) {
			began = at
		}
		f.embedder.answering = append(f.embedder.answering, at.Add(delay))
	}
	return began
}

func (f budgetFixture) awaitBudget(t *testing.T, began time.Time) time.Time {
	t.Helper()
	budget := began.Add(searchkit.SearchEmbedBudgetForTest)
	calls := 0
	for _, at := range f.embedder.answering {
		if at.Equal(budget) {
			calls++
		}
	}
	f.clock.AwaitArmedCountAt(t, "the search to wait for its query embedding within its budget", budget, calls+1)
	return budget
}

func (f budgetFixture) answer(t *testing.T, answered <-chan *httptest.ResponseRecorder) (displaymodel.SearchResponse, testserver.StoredSearchRecord) {
	t.Helper()
	response := testwait.Receive(t, "the search to answer", answered)
	id := apitest.SearchIDOf(t, "the search", response)
	api.ServerDetachedForTest(f.served).Wait()
	return apitest.DecodeBody[displaymodel.SearchResponse](t, response), oneSearchRecord(t, f.database, "id = $1::uuid", id)
}

func requireByMeaning(t *testing.T, what string, answer displaymodel.SearchResponse, record testserver.StoredSearchRecord) {
	t.Helper()
	if answer.Degraded != "" || len(answer.Results) == 0 || record.FallbackReason != nil || record.Embedder == nil {
		t.Errorf("%s: the search answered %d hits degraded %q, its record's fallback %q and vector set %v, want its hits by meaning, unmarked",
			what, len(answer.Results), answer.Degraded, core.DerefForTest(record.FallbackReason), record.Embedder)
	}
}

func requireKeywordsForTheBudget(t *testing.T, what string, answer displaymodel.SearchResponse, record testserver.StoredSearchRecord) {
	t.Helper()
	if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable || len(answer.Results) == 0 {
		t.Errorf("%s: the search answered %d hits degraded %q, want its keyword hits marked %q",
			what, len(answer.Results), answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if record.Shape != searchkit.SearchShapeKeywordDegradedForTest || core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackEmbedTimeoutForTest || record.Embedder != nil {
		t.Errorf("%s: the record's shape is %q, fallback %q and vector set %v, want %q, %q and none",
			what, record.Shape, core.DerefForTest(record.FallbackReason), record.Embedder, searchkit.SearchShapeKeywordDegradedForTest, searchkit.SearchFallbackEmbedTimeoutForTest)
	}
	if at := slices.Index(searchStepNames(record.Steps), searchkit.SearchStepEmbedWaitForTest); at < 0 || record.Steps[at].Outcome != core.SearchOutcomeTimedOutForTest {
		t.Errorf("%s: the record's steps are %+v, want an embed_wait step that timed out", what, record.Steps)
	}
}

// Exercise both server paths at the quantiles of the distinct-search pair minima.
// The frozen clock isolates the budget from the time taken by database reads.
// At equality either the embedding or the budget timer may win.
func TestSearchPathsAtDistinctQueryPairQuantiles(t *testing.T) {
	t.Parallel()
	f := newBudgetFixture(t, nil)
	keywordOnly := 0
	for _, ms := range twoCallQueryEmbedMS {
		delay := time.Duration(ms) * time.Millisecond
		began, answered := f.search(t, delay)
		budget := f.awaitBudget(t, began)
		embedded := began.Add(delay)
		what := fmt.Sprintf("an embedding of %s", delay)
		if embedded.After(budget) {
			f.clock.Set(budget)
			answer, record := f.answer(t, answered)
			requireKeywordsForTheBudget(t, what, answer, record)
			keywordOnly++
		} else if embedded.Equal(budget) {
			f.clock.Set(budget)
			answer, record := f.answer(t, answered)
			if answer.Degraded == "" {
				requireByMeaning(t, what, answer, record)
			} else {
				requireKeywordsForTheBudget(t, what, answer, record)
				keywordOnly++
			}
		} else {
			f.clock.Set(embedded)
			answer, record := f.answer(t, answered)
			requireByMeaning(t, what, answer, record)
		}
	}
	searches := len(twoCallQueryEmbedMS)
	t.Logf("a budget of %s answered %d of %d searches by keywords alone", searchkit.SearchEmbedBudgetForTest, keywordOnly, searches)
	if keywordOnly*100 > keywordOnlyPercentMax*searches {
		t.Errorf("a budget of %s answered %d of %d sampled quantile searches by keywords alone, more than %d%%",
			searchkit.SearchEmbedBudgetForTest, keywordOnly, searches, keywordOnlyPercentMax)
	}
}

// This historical distinct-query proxy is not a production loss guarantee or a
// measurement of the joint latency of two calls for the same query.
func TestSearchEmbedBudgetAgainstAllDistinctQueryPairMinima(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/search-embed-pair-minima-us.txt")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(data))
	if len(fields) != 1167 {
		t.Fatalf("sample contains %d pair minima, want 1167", len(fields))
	}
	over := 0
	for _, field := range fields {
		us, err := strconv.ParseInt(field, 10, 64)
		if err != nil || us < 0 {
			t.Fatalf("invalid sample duration %q", field)
		}
		if time.Duration(us)*time.Microsecond > searchkit.SearchEmbedBudgetForTest {
			over++
		}
	}
	t.Logf("%d of %d historical pair minima exceed %s (%.2f%%)", over, len(fields), searchkit.SearchEmbedBudgetForTest, 100*float64(over)/float64(len(fields)))
	if over*100 > keywordOnlyPercentMax*len(fields) {
		t.Errorf("historical sample exceeds %d%%", keywordOnlyPercentMax)
	}
}

// A search whose query embedding has not answered once its budget has passed answers by keywords
// from the one read it made, marked embedder_unavailable, and its record says why: embed_timeout,
// with an embed_wait step that timed out.
func TestASearchWhoseEmbeddingOutlastsItsBudgetAnswersByKeywordsMarked(t *testing.T) {
	t.Parallel()
	reads := newBM25ReadTracer()
	f := newBudgetFixture(t, reads)
	reads.armed.Store(true)
	began, answered := f.search(t, neverAnswers)
	f.clock.Set(f.awaitBudget(t, began))
	answer, record := f.answer(t, answered)
	requireKeywordsForTheBudget(t, "an embedding that never answers", answer, record)
	if got := reads.reads.Load(); got != 1 {
		t.Errorf("the search made %d BM25 reads, want one: its keyword statement reads the read it already made", got)
	}
	requireStepsWithinTotal(t, "a search whose embedding outlasted its budget", record)
}

func heldReadBudgetSearch(t *testing.T, f budgetFixture, trace *apitest.StatementTrace, delay time.Duration) (time.Time, <-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	apitest.DrainSearchItems(t, t.Context(), f.database)
	api.ServerDepsForTest(f.served).SearchItemsWorkerRuns = true
	release := apitest.HoldLock(t, f.database, "lock table search_items in access exclusive mode")
	mark := len(trace.Recorded())
	began, answered := f.search(t, delay)
	bm25ReadWaits(t, f.database, trace, mark)
	return began, answered, release
}

// A search takes its query embedding where it answers before the read and the capped count do,
// however long after the budget that is, as the related-item check takes its meaning half:
// here the read waits on a lock while the embedding's budget passes and the embedding answers, and
// the search then answers by meaning.
func TestASearchTakesAnEmbeddingThatAnsweredBeforeItsSlowReadPastTheBudget(t *testing.T) {
	t.Parallel()
	trace := &apitest.StatementTrace{}
	f := newBudgetFixture(t, trace)
	const delay = searchkit.SearchEmbedBudgetForTest + 300*time.Millisecond
	began, answered, release := heldReadBudgetSearch(t, f, trace, delay)
	f.clock.Set(began.Add(delay))
	testwait.Receive(t, "the query embedding to answer while the read waits", f.embedder.answered)
	release()
	answer, record := f.answer(t, answered)
	requireByMeaning(t, "an embedding that answered past its budget before the read", answer, record)
}

// A search whose read outlasts its embedding's budget, while the embedding has not answered,
// answers by keywords as soon as the read and the capped count have, without waiting longer for the
// embedding: here the clock passes the budget while the read waits on a lock and then stands still,
// and the search answers marked once the lock is let go.
func TestASearchWhoseReadOutlastsTheBudgetAnswersByKeywordsAtOnce(t *testing.T) {
	t.Parallel()
	trace := &apitest.StatementTrace{}
	f := newBudgetFixture(t, trace)
	began, answered, release := heldReadBudgetSearch(t, f, trace, neverAnswers)
	f.clock.Set(began.Add(searchkit.SearchEmbedBudgetForTest))
	release()
	answer, record := f.answer(t, answered)
	requireKeywordsForTheBudget(t, "an embedding still running when a slow read answered past its budget", answer, record)
}

type firstCallHeldEmbedder struct {
	apitest.FakeEmbedder
	text  string
	calls atomic.Int32
	ended chan struct{}
}

func (e *firstCallHeldEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery || texts[0] != e.text {
		return e.FakeEmbedder.Embed(ctx, texts, kind)
	}
	if e.calls.Add(1) == 1 {
		<-ctx.Done()
		close(e.ended)
		return nil, ctx.Err()
	}
	return e.FakeEmbedder.Embed(ctx, texts, kind)
}

// A search sends its query embedding to the embedder twice at once and takes the first answer
// (queryEmbedders): here the first call does not answer until the search ends it, and the
// second answers at once, so the search answers by meaning, unmarked, and ends the call that did
// not answer. The server's clock is held, so the embedding's budget never ends the wait: a search
// that sent one call would wait until only searchEmbedWaitReserve of its bound was left, and answer
// by keywords.
func TestASearchTakesTheFirstOfItsTwoQueryEmbeddingCalls(t *testing.T) {
	t.Parallel()
	e := &firstCallHeldEmbedder{FakeEmbedder: apitest.FakeEmbedder{Vectors: map[string][]float32{"sextant": apitest.QueryVector()}}, text: "sextant", ended: make(chan struct{})}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
		Clock:             clocktest.Held(),
	})
	apitest.CreateInteractionIssue(t, handler, "TWOCALLS", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, served)
	response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", ""))
	id := apitest.SearchIDOf(t, "the search", response)
	api.ServerDetachedForTest(served).Wait()
	requireByMeaning(t, "a search whose first embedding call ran long", apitest.DecodeBody[displaymodel.SearchResponse](t, response), oneSearchRecord(t, database, "id = $1::uuid", id))
	testwait.Receive(t, "the call that did not answer to be ended", e.ended)
	if got := e.calls.Load(); got != queryEmbeddingCalls {
		t.Errorf("the search sent %d calls for its query embedding, want %d", got, queryEmbeddingCalls)
	}
}

type answerRunSearch struct {
	response displaymodel.SearchResponse
	err      error
}

// An answer run's search (goingSearch) waits for its query embedding past searchEmbedBudget, within
// the embedding's own bound: the budget bounds a search a caller waits on, and an answer run waits
// within its own deadline, where an embedding cut at the budget would only give the model keyword
// hits. Here the embedding answers 1.5 s after it began, in
// production's slow group's tail. A search of a caller on the same server answers by keywords for
// its budget. The answer run's search has made its read and its capped count when the clock passes
// the budget, so it waits on the embedding there, and it answers by meaning once the embedding
// answers.
func TestAnAnswerRunsSearchWaitsForItsEmbeddingPastTheBudget(t *testing.T) {
	t.Parallel()
	reads := newBM25ReadTracer()
	f := newBudgetFixture(t, reads)
	const delay = 1500 * time.Millisecond

	began, answered := f.search(t, delay)
	f.clock.Set(f.awaitBudget(t, began))
	answer, record := f.answer(t, answered)
	requireKeywordsForTheBudget(t, "a caller's search whose embedding answers after 1.5 s", answer, record)

	reads.armed.Store(true)
	searched, searching := make(chan answerRunSearch, 1), make(chan uint64, 1)
	asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	ctx := core.WithRequestViewerForTest(context.Background(), model.BrowserActor("alice"))
	viewer, err := api.ServerRequestViewerForTest(f.served, ctx)
	if err != nil {
		t.Fatalf("the answer run's viewer: %v", err)
	}
	began = f.start(t, delay, func() {
		searching <- goroutinetest.ID()
		response, err := api.ServerRunSearchForTest(f.served, ctx, searchorigin.ForAnswerRun(asking), searchkit.SearchParameters{
			Text: "sextant", Limit: searchkit.SearchDefaultLimitForTest, Who: alice, Viewer: viewer, WaitForMeaning: true,
		})
		searched <- answerRunSearch{response, err}
	})
	testwait.Receive(t, "the answer run's capped count to answer while its embedding runs", reads.counted)
	f.clock.Set(began.Add(searchkit.SearchEmbedBudgetForTest))
	apitest.AwaitParked(t, "the answer run's search", <-searching, "select", "(*QueryEmbedding).collect", func() string {
		if len(searched) > 0 {
			return "the answer run's search ended at the budget of a caller's search, while its embedding still ran"
		}
		return ""
	})
	f.clock.Set(began.Add(delay))
	got := testwait.Receive(t, "the answer run's search to answer", searched)
	if got.err != nil {
		t.Fatalf("the answer run's search: %v", got.err)
	}
	api.ServerDetachedForTest(f.served).Wait()
	run := oneSearchRecord(t, f.database, "source = $1", searchorigin.AnswererSource)
	requireByMeaning(t, "an answer run's search whose embedding answers after 1.5 s", got.response, run)
	if at := slices.Index(searchStepNames(run.Steps), searchkit.SearchStepEmbedWaitForTest); at < 0 || run.Steps[at].Outcome != core.SearchOutcomeOKForTest {
		t.Errorf("the answer run's record's steps are %+v, want an embed_wait step that ended ok", run.Steps)
	}
}
