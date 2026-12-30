//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var listingStatements = slices.Concat(statements(*api.ListingTextsNowForTest(&api.ListingTextsV1ForTest)), statements(*api.ListingTextsRoutedForTest(&api.ListingTextsV1ForTest)), plainV2KeysTexts(), []string{api.PriorityListingTextsKeysForTest(&api.PriorityListingsForTest)}, priorityPageStatements,
	statements(*api.ListingTextsNowForTest(&api.ListingTextsV1LimitedForTest)), statements(*api.ListingTextsRoutedForTest(&api.ListingTextsV1LimitedForTest)), []string{api.PriorityListingTextsKeysForTest(&api.PriorityListingsLimitedForTest)})

var priorityPageStatements = []string{
	api.PriorityListingTextsAtOffsetForTest(&api.PriorityListingsForTest), api.PriorityListingTextsAfterForTest(&api.PriorityListingsForTest),
	api.PriorityListingTextsAtOffsetForTest(&api.PriorityListingsLimitedForTest), api.PriorityListingTextsAfterForTest(&api.PriorityListingsLimitedForTest),
}

var keyedListingCounts = map[string]string{
	api.ListingTextKeysForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))):        api.ListingTextCountForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))),
	api.ListingTextPageForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))):        api.ListingTextCountForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))),
	api.ListingTextKeysForTest(api.ListingTextPairPinnedForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))):       api.ListingTextCountForTest(api.ListingTextPairPinnedForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))),
	api.ListingTextPageForTest(api.ListingTextPairPinnedForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))):       api.ListingTextCountForTest(api.ListingTextPairPinnedForTest(api.ListingTextsNowForTest(&api.ListingTextsV1ForTest))),
	api.PriorityListingTextsKeysForTest(&api.PriorityListingsForTest):                                                          api.PriorityListingTextsCountForTest(&api.PriorityListingsForTest),
	api.PriorityListingTextsAtOffsetForTest(&api.PriorityListingsForTest):                                                      api.PriorityListingTextsCountForTest(&api.PriorityListingsForTest),
	api.PriorityListingTextsAfterForTest(&api.PriorityListingsForTest):                                                         api.PriorityListingTextsCountForTest(&api.PriorityListingsForTest),
	api.ListingTextKeysForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1LimitedForTest))): api.ListingTextCountForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1LimitedForTest))),
	api.ListingTextPageForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1LimitedForTest))): api.ListingTextCountForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&api.ListingTextsV1LimitedForTest))),
	api.PriorityListingTextsKeysForTest(&api.PriorityListingsLimitedForTest):                                                   api.PriorityListingTextsCountForTest(&api.PriorityListingsLimitedForTest),
	api.PriorityListingTextsAtOffsetForTest(&api.PriorityListingsLimitedForTest):                                               api.PriorityListingTextsCountForTest(&api.PriorityListingsLimitedForTest),
}

var listingReadStatements = slices.Concat(listingStatements, slices.Collect(maps.Values(keyedListingCounts)), []string{api.IssueFactsQueryForTest, api.IssueRowsQueryForTest})

func plainV2KeysTexts() []string {
	var texts []string
	for key, text := range core.V2IssueListBuiltByKeyForTest {
		if !core.V2IssueFilterSetHasFilterForTest(*core.V2IssueListTextKeyFiltersForTest(&key)) && !core.V2IssueListTextKeyCountForTest(&key) && !core.V2IssueListTextKeyRoutesForTest(&key) {
			texts = append(texts, text)
		}
	}
	return texts
}

func plainV2CountTexts() []string {
	var texts []string
	for key, text := range core.V2IssueListBuiltByKeyForTest {
		if !core.V2IssueFilterSetHasFilterForTest(*core.V2IssueListTextKeyFiltersForTest(&key)) && core.V2IssueListTextKeyCountForTest(&key) {
			texts = append(texts, text)
		}
	}
	return texts
}

func statements(texts api.ListingTextPairForTest) []string {
	return []string{api.ListingTextKeysForTest(api.ListingTextPairEveryForTest(&texts)), api.ListingTextPageForTest(api.ListingTextPairEveryForTest(&texts)), api.ListingTextKeysForTest(api.ListingTextPairPinnedForTest(&texts)), api.ListingTextPageForTest(api.ListingTextPairPinnedForTest(&texts))}
}

func isPriorityPageText(statement string) bool {
	return slices.Contains(priorityPageStatements, statement)
}

func listingRequest(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, target string) (*httptest.ResponseRecorder, apitest.SpeedStatement) {
	t.Helper()
	return requestStatement(t, handler, trace, target, listingStatements)
}

func listingStatementsSent(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, target string) (*httptest.ResponseRecorder, []apitest.SpeedStatement) {
	t.Helper()
	return statementsSent(t, handler, trace, target, listingReadStatements)
}

func requestStatement(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, target string, texts []string) (*httptest.ResponseRecorder, apitest.SpeedStatement) {
	t.Helper()
	response, matched := statementsSent(t, handler, trace, target, texts)
	if len(matched) != 1 {
		t.Fatalf("%s sent %d of the statements read here, want one", target, len(matched))
	}
	return response, matched[0]
}

func statementsSent(t *testing.T, handler http.Handler, trace *testserver.SpeedTrace, target string, texts []string) (*httptest.ResponseRecorder, []apitest.SpeedStatement) {
	t.Helper()
	trace.Take()
	request := httptest.NewRequestWithContext(context.WithValue(context.Background(), apitest.CountedRead{}, true), http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	sent, _ := trace.Take()
	return response, slices.DeleteFunc(sent, func(statement apitest.SpeedStatement) bool { return !slices.Contains(texts, statement.Sql) })
}

func newGeneralListingServer(t *testing.T, database *store.Store) (http.Handler, *testserver.SpeedTrace) {
	t.Helper()
	trace := &testserver.SpeedTrace{}
	handler, _, _, general := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
	(*api.ServerPriorityPageOffForTest(general)) = true
	return handler, trace
}

func archivePriorityMembers(t *testing.T, database *store.Store, priority string, openOnly bool) {
	t.Helper()
	open := ""
	failure := "move three of %s's members outside the lifecycle: %d rows (%v)"
	if openOnly {
		open = " and m.closed_at is null"
		failure = "move three open members of %s outside the lifecycle: %d rows (%v)"
	}
	if tag, err := database.Pool.Exec(context.Background(), `
		update issues set status = 'archived'
		where key in (select m.issue_key from priority_members m
			where m.priority_id = $1`+open+` order by m.issue_key limit 3)`, priority); err != nil || tag.RowsAffected() != 3 {
		t.Fatalf(failure, priority, tag.RowsAffected(), err)
	}
}

type forcedPlan struct {
	mode    string
	handler http.Handler
	server  *api.ServerForTest
	trace   *testserver.SpeedTrace
}

func newForcedPlan(t *testing.T, database *store.Store, mode string) forcedPlan {
	t.Helper()
	trace := &testserver.SpeedTrace{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: apitest.PlanCacheStore(t, database, mode, 1), Tracer: trace, Identity: apitest.HeaderIdentity(database),
	})
	return forcedPlan{mode: mode, handler: handler, server: served, trace: trace}
}

func beginAsRequest(served *api.ServerForTest) (pgx.Tx, error) {
	return api.ServerDepsForTest(served).Store.Pool.Begin(testserver.AsRequest(served))
}

func requestBackend(t *testing.T, served *api.ServerForTest) uint32 {
	t.Helper()
	tx, err := beginAsRequest(served)
	if err != nil {
		t.Fatalf("begin on the one connection the server's requests run on: %v", err)
	}
	backend := tx.Conn().PgConn().PID()
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("give the one connection the server's requests run on back: %v", err)
	}
	return backend
}

func (p forcedPlan) Read(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, p.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, p.mode, response.Code, response.Body.String())
	}
	return response
}

type forcedPlanReading struct {
	top             apitest.AnalyzedNode
	serialized      float64
	plan            string
	jit, mode       string
	generic, custom int64
}

func (p forcedPlan) explain(t *testing.T, statement apitest.SpeedStatement, runs int) forcedPlanReading {
	t.Helper()
	ctx := context.Background()
	tx, err := beginAsRequest(p.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var reading forcedPlanReading
	if err := tx.QueryRow(ctx, "select current_setting('jit'), current_setting('plan_cache_mode')").Scan(&reading.jit, &reading.mode); err != nil {
		t.Fatalf("read the connection's settings: %v", err)
	}
	reading.generic, reading.custom = plannedRuns(t, tx, statement)
	ran, other := reading.custom, reading.generic
	if p.mode == "force_generic_plan" {
		ran, other = reading.generic, reading.custom
	}
	if reading.mode != p.mode || ran < int64(runs) || other != 0 {
		t.Fatalf("the connection runs plan_cache_mode = %s and ran the listing under %d generic and %d custom plans, want %s and all of %d runs under the plan it names: the runs were not all on that connection under that plan",
			reading.mode, reading.generic, reading.custom, p.mode, runs)
	}
	analysed(t, tx, statement, &reading)
	if reading.buffers() == 0 {
		t.Fatalf("the listing's plan under %s reads no shared buffer: the plan was not read, so nothing was measured", p.mode)
	}
	return reading
}

func (p forcedPlan) explainPlanted(t *testing.T, statement apitest.SpeedStatement) forcedPlanReading {
	t.Helper()
	tx, err := beginAsRequest(p.server)
	if err != nil {
		t.Fatalf("begin on the one connection the forced plan's requests run on: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	reading := forcedPlanReading{mode: p.mode}
	analysed(t, tx, statement, &reading)
	return reading
}

func analysed(t *testing.T, tx pgx.Tx, statement apitest.SpeedStatement, reading *forcedPlanReading) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "prepare forced_plan_statement as "+statement.Sql); err != nil {
		t.Fatalf("prepare the statement: %v", err)
	}
	defer func() {
		if _, err := tx.Exec(ctx, "deallocate forced_plan_statement"); err != nil {
			t.Errorf("deallocate the statement: %v", err)
		}
	}()
	var raw []byte
	const afterTheCatalogReads = 2
	for range afterTheCatalogReads {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, serialize, format json) execute forced_plan_statement"+speedLiterals(t, statement.Arguments)).Scan(&raw); err != nil {
			t.Fatalf("explain the statement under %s: %v", reading.mode, err)
		}
	}
	var plans []explainedPlan
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the statement's plan under %s: %d plans, %v", reading.mode, len(plans), err)
	}
	reading.top, reading.plan = plans[0].Plan, string(raw)
	reading.serialized = plans[0].Serialization.SharedHitBlocks + plans[0].Serialization.SharedReadBlocks
}

type explainedPlan struct {
	Plan          apitest.AnalyzedNode `json:"Plan"`
	Serialization struct {
		SharedHitBlocks  float64 `json:"Shared Hit Blocks"`
		SharedReadBlocks float64 `json:"Shared Read Blocks"`
	} `json:"Serialization"`
}

func plannedRuns(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, statement apitest.SpeedStatement) (generic, custom int64) {
	t.Helper()
	if err := q.QueryRow(context.Background(), "select generic_plans, custom_plans from pg_prepared_statements where statement = $1",
		statement.Sent).Scan(&generic, &custom); err != nil {
		t.Fatalf("read how the connection planned the listing: %v", err)
	}
	return generic, custom
}

func (r forcedPlanReading) buffers() float64 {
	return r.top.SharedHitBlocks + r.top.SharedReadBlocks
}

const warmReads = 10

func (p forcedPlan) warm(t *testing.T, target string, began time.Time, budget time.Duration) int {
	t.Helper()
	made := 1
	for ; made < warmReads && time.Since(began) < budget; made++ {
		p.Read(t, target)
	}
	return made
}
