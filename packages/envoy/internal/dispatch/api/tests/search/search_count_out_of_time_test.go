//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type endlessCount struct {
	clockAhead
	pageTakes time.Duration
	held      atomic.Bool
	atCount   atomic.Pointer[func()]
	mu        sync.Mutex
	limits    []int64
}

func (c *endlessCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.held.Load() && strings.Contains(data.SQL, searchkit.SearchHeadlineSelectSQLForTest) {
		c.ahead.Add(int64(c.pageTakes))
	}
	return ctx
}

func (*endlessCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *endlessCount) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	const count = "select count(*) from ("
	for _, queued := range data.Batch.QueuedQueries {
		if !c.held.Load() || !strings.HasPrefix(queued.SQL, bm25CountSQLStart) {
			continue
		}
		queued.SQL = "select count(*) from (select pg_sleep(60)) held, (" + strings.TrimPrefix(queued.SQL, count)
		limit := int64(-1)
		if read, err := conn.PgConn().Exec(ctx, "select setting from pg_settings where name = 'statement_timeout'").ReadAll(); err == nil && len(read) == 1 && len(read[0].Rows) == 1 {
			limit, _ = strconv.ParseInt(string(read[0].Rows[0][0]), 10, 64)
		}
		c.mu.Lock()
		c.limits = append(c.limits, limit)
		c.mu.Unlock()
		if atCount := c.atCount.Load(); atCount != nil {
			(*atCount)()
			continue
		}
		_, _ = conn.PgConn().Exec(ctx, "set local statement_timeout = '200ms'").ReadAll()
	}
	return ctx
}

func (*endlessCount) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*endlessCount) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *endlessCount) heldLimits() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.limits)
}

type endlessCountWorld struct {
	*endlessCount
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
}

const (
	endlessCountWord     = "wick"
	endlessCountProject  = "LAMPS"
	endlessCountComments = contracts.SearchKindDepth + 20
)

func newEndlessCountWorld(t *testing.T, lists searchkit.SearchKeywordListsForTest) endlessCountWorld {
	t.Helper()
	const nearTitle, nearSpec = "Candle core replacement", "Swap the braided cord."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		endlessCountWord: apitest.QueryVector(),
		apitest.IssueEmbeddingText(nearTitle, nearSpec): apitest.AngledVector(0.95, 2),
	}}
	count := &endlessCount{pageTakes: searchkit.SearchStatementBound * 6 / 10}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: count, Clock: count.clock(),
		SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, EmbedBudget: apitest.PastTheRun, SearchOneKeywordList: lists == oneList, SearchOneListRestricted: lists == oneList}})
	parent := apitest.CreateInteractionIssue(t, handler, endlessCountProject, "Harbour pilot roster", "The pilot boards at dawn.").Key
	apitest.CreateSearchIssue(t, handler, endlessCountProject, nearTitle, nearSpec)
	testserver.AwaitBackgroundWrites(t, served)
	apitest.SeedExec(t, database, "write more matching comments than the pages reach", `
		insert into comments (id, issue_key, author, body)
		select gen_random_uuid(), $1, $2::jsonb, 'The lighthouse lamp needs a new '||$3::text||', note '||n
		  from generate_series(1, $4::int) n`, parent, searchItemsAuthorJSON, endlessCountWord, endlessCountComments)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.ProcessAllPending(t, database, embedder)
	(*api.ServerSearchFallbackBudgetForTest(served)) = time.Nanosecond
	return endlessCountWorld{count, handler, database, served}
}

func (w endlessCountWorld) search(keywordsOnly bool, offset int) *httptest.ResponseRecorder {
	query := url.Values{"q": {endlessCountWord}, "project": {endlessCountProject}, "keywords_only": {strconv.FormatBool(keywordsOnly)}, "offset": {strconv.Itoa(offset)}}
	return apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), "alice", ""))
}

// A search of the present counts its matches once its page is read, under what is left of its bound.
// A count that runs out of that time costs the search its exact total alone: it answers the hits it
// answers beside a count that ends, with the number its pages reach as the total and total_capped set,
// and it is not degraded. Its record is ok and holds a statement_count that timed out. A page with no
// hits has nothing to answer beside such a count, so that search stays 503 SEARCH_TIMEOUT.
//
// The tracer makes the count sleep for 60 s and lowers its limit to 200 ms, once it has read the limit
// that the search set. The server's clock moves ahead by 6/10 of the bound as the page statement starts.
// The same searches with a count that ends are the control: 120 comments hold the word, 100 of them are
// within reach, and a search by meaning also finds an issue that does not hold the word.
// If this test fails because it is brittle, delete it.
func TestASearchKeepsItsPageWhereItsCountRunsOutOfTime(t *testing.T) {
	t.Parallel()
	for name, lists := range map[string]searchkit.SearchKeywordListsForTest{"a list for each kind": kindLists, "one list": oneList} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newEndlessCountWorld(t, lists)
			for _, keywordsOnly := range []bool{true, false} {
				t.Run("keywords_only="+strconv.FormatBool(keywordsOnly), func(t *testing.T) {
					near := 1
					if keywordsOnly {
						near = 0
					}
					w.held.Store(false)
					whole := apitest.DecodeBody[displaymodel.SearchResponse](t, w.search(keywordsOnly, 0))
					if whole.Total != endlessCountComments+near || whole.TotalCapped || whole.Reachable != contracts.SearchKindDepth+near ||
						len(whole.Results) != searchkit.SearchDefaultLimit || whole.Degraded != "" {
						t.Fatalf("beside a count that ends the search answered %d hits, total %d (capped %t), reachable %d, degraded %q; want %d hits, total %d, reachable %d",
							len(whole.Results), whole.Total, whole.TotalCapped, whole.Reachable, whole.Degraded, searchkit.SearchDefaultLimit, endlessCountComments+near, contracts.SearchKindDepth+near)
					}

					before := len(w.heldLimits())
					w.held.Store(true)
					response := w.search(keywordsOnly, 0)
					id := apitest.SearchIDOf(t, "a search whose count does not end", response)
					got := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
					if !slices.Equal(searchResultIDs(got), searchResultIDs(whole)) || got.Degraded != "" {
						t.Errorf("the search answered %v, degraded %q; want the hits it answers beside a count that ends: %v", searchResultIDs(got), got.Degraded, searchResultIDs(whole))
					}
					if got.Reachable != whole.Reachable || got.Total != whole.Reachable || !got.TotalCapped {
						t.Errorf("the search answered total %d (capped %t), reachable %d; want total and reachable %d, capped", got.Total, got.TotalCapped, got.Reachable, whole.Reachable)
					}
					left := (api.ServerStatementBoundForTest(w.served) - w.pageTakes).Milliseconds()
					if limits := w.heldLimits()[before:]; len(limits) != 1 || limits[0] < 1 || limits[0] > left {
						t.Errorf("the count ran under the statement timeouts %v ms, want one of 1 to %d ms: what the page left of the bound", limits, left)
					}
					record := awaitSearchRecord(t, w.database, "a search whose count does not end", id)
					counted := slices.IndexFunc(record.Steps, func(step searchkit.SearchStepForTest) bool { return step.Name == searchkit.SearchStepCountForTest })
					if record.Status != core.SearchOutcomeOKForTest || record.Total == nil || *record.Total != got.Total ||
						counted < 0 || record.Steps[counted].Outcome != core.SearchOutcomeTimedOutForTest {
						t.Errorf("the record holds status %q, total %v and steps %+v; want ok, %d and a %s that timed out",
							record.Status, record.Total, record.Steps, got.Total, searchkit.SearchStepCountForTest)
					}

					past := w.search(keywordsOnly, 2*endlessCountComments)
					if past.Code != http.StatusServiceUnavailable || !strings.Contains(past.Body.String(), `"SEARCH_TIMEOUT"`) {
						t.Errorf("a page past the last hit answered %d %s beside a count that does not end, want 503 SEARCH_TIMEOUT", past.Code, past.Body.String())
					}
				})
			}
		})
	}
}

// The deadline of a search's own context may pass while it counts, and the search still answers its
// page. A caller who leaves while it counts gets the error that says so.
func TestASearchWhoseContextEndsWhileItCounts(t *testing.T) {
	t.Parallel()
	w := newEndlessCountWorld(t, kindLists)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: endlessCountWord, Project: endlessCountProject, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	viewed := core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer)
	search := func(ctx context.Context, end func()) (displaymodel.SearchResponse, error) {
		w.atCount.Store(&end)
		page, err := api.ServerRunKeywordSearchForTest(w.served, ctx, parameters, searchkit.SearchStatementBoundForTest)
		return page.SearchResponse, err
	}

	whole, err := search(viewed, func() {})
	if err != nil || len(whole.Results) != searchkit.SearchDefaultLimit || whole.Total != endlessCountComments || whole.TotalCapped {
		t.Fatalf("beside a count that ends the search answered %d hits, total %d (capped %t) and %v; want %d hits of %d",
			len(whole.Results), whole.Total, whole.TotalCapped, err, searchkit.SearchDefaultLimit, endlessCountComments)
	}

	w.held.Store(true)
	trace := searchkit.NewSearchTrace()
	deadline := &apitest.HeldDeadline{Context: searchkit.WithSearchTrace(viewed, trace), Passed: make(chan struct{})}
	got, err := search(deadline, deadline.Pass)
	if err != nil {
		t.Fatalf("a search whose deadline passes while it counts: %v, want its page", err)
	}
	if !slices.Equal(searchResultIDs(got), searchResultIDs(whole)) || got.Total != contracts.SearchKindDepth || got.Reachable != contracts.SearchKindDepth || !got.TotalCapped {
		t.Errorf("a search whose deadline passes while it counts answered %d hits, total %d (capped %t), reachable %d; want the %d hits it answers beside a count that ends, total and reachable %d, capped",
			len(got.Results), got.Total, got.TotalCapped, got.Reachable, len(whole.Results), contracts.SearchKindDepth)
	}
	steps := searchkit.SearchTraceStepsForTest(trace)
	counted := slices.IndexFunc(steps, func(step searchkit.SearchStepForTest) bool { return step.Name == searchkit.SearchStepCountForTest })
	if counted < 0 || steps[counted].Outcome != core.SearchOutcomeTimedOutForTest {
		t.Errorf("a search whose deadline passes while it counts records the steps %+v, want a %s that timed out", steps, searchkit.SearchStepCountForTest)
	}

	left, leave := context.WithCancel(viewed)
	defer leave()
	if got, err := search(left, leave); !errors.Is(err, context.Canceled) {
		t.Errorf("a search whose caller leaves while it counts answered %d hits and %v, want the error that the caller left", len(got.Results), err)
	}
}
