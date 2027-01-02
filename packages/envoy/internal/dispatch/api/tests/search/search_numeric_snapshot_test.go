//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func numericSnapshotFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "numeric snapshot grants with ZULU-1 and empty public ALPHA", Fill: func(ctx context.Context, database *store.Store) error {
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
			apitest.IssueEmbeddingText("Visible roster", "Crew notes."): apitest.AngledVector(0.9, 2),
		}}
		handler, deps, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
		defer stop()
		visible := apitest.CreateInteractionIssue(t, handler, "ZULU", "Visible roster", "Crew notes.")
		if visible.Key != "ZULU-1" {
			t.Fatalf("visible issue = %s, want ZULU-1", visible.Key)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
			map[string]string{"key": "ALPHA", "name": "Empty public project"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create empty ALPHA: status=%d body=%s", response.Code, response.Body.String())
		}
		testserver.SeedMember(t, database, deps, "bob", "full", "")
		testserver.AwaitBackgroundWrites(t, served)
		apitest.ProcessAllPending(t, database, embedder)
		apitest.DrainSearchItems(t, ctx, database)
		testserver.SafeHorizon(t, served)
		return nil
	}}
}

func numericSnapshotHistoricalFilled(t *testing.T, base storetest.Filled) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "numeric snapshot grants with both issues before the cut", From: &base,
		Fill: func(ctx context.Context, database *store.Store) error {
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
				apitest.IssueEmbeddingText("Hidden roster", "Other crew notes."): apitest.AngledVector(0.9, 3),
			}}
			handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
			defer stop()
			if hidden := apitest.CreateSearchIssue(t, handler, "ALPHA", "Hidden roster", "Other crew notes."); hidden != "ALPHA-1" {
				t.Fatalf("historical hidden issue = %s, want ALPHA-1", hidden)
			}
			testserver.AwaitBackgroundWrites(t, served)
			apitest.ProcessAllPending(t, database, embedder)
			apitest.DrainSearchItems(t, ctx, database)
			testserver.SafeHorizon(t, served)
			return nil
		}}
}

type numericSnapshotArm struct {
	name, shape, degraded  string
	keywords, historical   bool
	embedderError, timeout bool
}

type numericSnapshotTrace struct {
	*apitest.StatementTrace
}

type numericSnapshotBatchKey struct{}

type numericSnapshotBatch struct {
	pid      uint32
	sqls     []string
	answered int
}

func (n numericSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = n.StatementTrace.TraceBatchStart(ctx, conn, data)
	batch := &numericSnapshotBatch{pid: conn.PgConn().PID()}
	for _, queued := range data.Batch.QueuedQueries {
		batch.sqls = append(batch.sqls, queued.SQL)
	}
	return context.WithValue(ctx, numericSnapshotBatchKey{}, batch)
}

func (n numericSnapshotTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(numericSnapshotBatchKey{}).(*numericSnapshotBatch); ok {
		batch.answered++
	}
	n.StatementTrace.TraceBatchQuery(ctx, conn, data)
}

func (n numericSnapshotTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	n.StatementTrace.TraceBatchEnd(ctx, conn, data)
	batch, ok := ctx.Value(numericSnapshotBatchKey{}).(*numericSnapshotBatch)
	if !ok || data.Err == nil || batch.answered >= len(batch.sqls) {
		return
	}
	n.Mu.Lock()
	defer n.Mu.Unlock()
	n.Events = append(n.Events, apitest.StatementTraceEvent{Ended: true, Pid: batch.pid, Sql: batch.sqls[batch.answered], Err: data.Err})
}

type numericSnapshotWorld struct {
	testserver.ProjectAccessFixture
	hook             *apitest.AfterTheViewerRead
	trace            *apitest.StatementTrace
	meaning, keyword string
}

func newNumericSnapshotWorld(t *testing.T, filled storetest.Filled, arm numericSnapshotArm) *numericSnapshotWorld {
	t.Helper()
	hook, trace := &apitest.AfterTheViewerRead{}, &apitest.StatementTrace{}
	database := storetest.OpenFilled(t, filled)
	options := testserver.TestServerOptions{Store: database, Tracer: multitracer.New(hook, numericSnapshotTrace{trace})}
	if !arm.keywords {
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"1": apitest.QueryVector()}}
		options.Embedder = embedder
		if arm.embedderError {
			options.Embedder = apitest.RefusingQueryEmbedder{FakeEmbedder: embedder, Refused: "1"}
		}
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	kinds, _ := apisearch.ParseSearchKindsForTest([]string{"issue"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "1", Kinds: kinds})
	world := &numericSnapshotWorld{ProjectAccessFixture: testserver.ProjectAccessFixture{
		Handler: handler, Database: database, Served: served,
	}, hook: hook, trace: trace}
	if arm.historical {
		database.TextVersionsReachMargin = apitest.AsOfReachMargin
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
		world.Cut = apitest.DatabaseCut(t, database)
		apitest.FillTextVersionsPast(t, database, world.Cut)
		versions, err := database.TextVersionsAt(t.Context(), world.Cut.Time(), store.RoleStatementTimeout)
		if err != nil {
			t.Fatalf("read the numeric fixture's keyword versions at %s: %v", world.Cut, err)
		}
		(*searchkit.SearchParametersVersionsForTest(&parameters)) = &versions
		world.meaning, _ = searchkit.MeaningStatementAtACutForTest(parameters)
	} else {
		read, err := database.SearchRead(t.Context(), database.Pool)
		if err != nil {
			t.Fatalf("read the numeric fixture's ranking: %v", err)
		}
		(*searchkit.SearchParametersBuiltinForTest(&parameters)), (*searchkit.SearchParametersMissingIndexesForTest(&parameters)) = read.Builtin, read.Missing
		world.meaning = searchkit.SearchStatementsMeaningForTest(searchkit.SearchParametersStatementsForTest(parameters))
	}
	world.keyword = searchkit.SearchParametersKeywordStatementForTest(parameters)
	if arm.historical {
		var err error
		if world.meaning, err = asof.Bind(world.meaning, world.Cut); err != nil {
			t.Fatalf("bind the numeric meaning statement to %s: %v", world.Cut, err)
		}
		if world.keyword, err = asof.Bind(world.keyword, world.Cut); err != nil {
			t.Fatalf("bind the numeric keyword statement to %s: %v", world.Cut, err)
		}
	}
	if arm.timeout {
		const bound = 100 * time.Millisecond
		if arm.historical {
			splitSearchStatementsAtACut(t, served, time.Hour, apitest.PastTheRun)
			served.MeaningStatementBound = bound
		} else {
			testserver.EndSearchStatementsAt(t, served, time.Hour)
			(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
			served.MeaningStatementBound = bound
		}
	}
	return world
}

func (w *numericSnapshotWorld) Read(t *testing.T, arm numericSnapshotArm, route, login string, atGate func()) apitest.ProjectAccessAnswer {
	t.Helper()
	target := route + "?q=1&kind=issue"
	if arm.keywords {
		target += "&keywords_only=true"
	}
	if arm.historical {
		target = testserver.WithAsOf(t, target, w.Cut)
	}
	search := func() <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- apitest.ServeSearch(w.Handler, apitest.SearchAs(target, login, "")) }()
		return answered
	}
	release := func() {}
	var response *httptest.ResponseRecorder
	mark := len(w.trace.Recorded())
	switch {
	case atGate != nil && arm.timeout:
		gate := apitest.NewStatementTraceHold(t)
		w.hook.Ran.Store(false)
		w.hook.Act = gate.Wait
		w.hook.Armed.Store(true)
		answered := search()
		testwait.Receive(t, "the gate viewer read to finish", gate.Reached())
		atGate()
		release = apitest.HoldMeaningStatements(t, w.Database)
		gate.Release()
		response = testwait.Receive(t, "the search to answer", answered)
	case atGate != nil:
		w.hook.Ran.Store(false)
		w.hook.Act = atGate
		w.hook.Armed.Store(true)
		response = apitest.ServeSearch(w.Handler, apitest.SearchAs(target, login, ""))
	case arm.timeout:
		release = apitest.HoldMeaningStatements(t, w.Database)
		response = testwait.Receive(t, "the search to answer", search())
	default:
		response = apitest.ServeSearch(w.Handler, apitest.SearchAs(target, login, ""))
	}
	release()
	answer := numericSnapshotAnswer(t, target, response)
	if arm.historical && response.Header().Get(contracts.DispatchAsOfHeader) != w.Cut.String() {
		t.Errorf("%s answered at %q, want %s", target, response.Header().Get(contracts.DispatchAsOfHeader), w.Cut)
	}
	events := w.trace.Recorded()[mark:]
	w.requireBranch(t, arm, events)
	api.ServerDetachedForTest(w.Served).Wait()
	record := oneSearchRecord(t, w.Database, "id = $1::uuid", apitest.SearchIDOf(t, target, response))
	if record.Shape != arm.shape || answer.Degraded != arm.degraded {
		t.Errorf("%s ran shape %q, degraded=%q; want shape %q, degraded=%q",
			target, record.Shape, answer.Degraded, arm.shape, arm.degraded)
	}
	if arm.timeout && (core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackMeaningTimeout ||
		!slices.ContainsFunc(record.Steps, func(step searchkit.SearchStep) bool {
			return step.Name == searchkit.SearchStepKeywordFallbackForTest && step.Outcome == core.SearchOutcomeOK
		})) {
		t.Errorf("%s records fallback=%q steps=%+v; want a successful keyword fallback after meaning_timeout",
			target, core.DerefForTest(record.FallbackReason), record.Steps)
	}
	if arm.embedderError && (core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackEmbedFailed ||
		!slices.ContainsFunc(record.Steps, func(step searchkit.SearchStep) bool {
			return step.Name == searchkit.SearchStepEmbedForTest && step.Outcome == core.SearchOutcomeFailed
		})) {
		t.Errorf("%s records fallback=%q steps=%+v; want the embedder-error keyword answer", target, core.DerefForTest(record.FallbackReason), record.Steps)
	}
	return answer
}

func (w *numericSnapshotWorld) requireBranch(t *testing.T, arm numericSnapshotArm, events []apitest.StatementTraceEvent) {
	t.Helper()
	meaningStarts, keywordStarts := 0, 0
	for _, event := range events {
		if !event.Ended && event.Sql == w.meaning {
			meaningStarts++
		}
		if !event.Ended && event.Sql == w.keyword {
			keywordStarts++
		}
	}
	wantMeaning, wantKeyword := 1, 0
	if arm.keywords || arm.embedderError {
		wantMeaning, wantKeyword = 0, 1
	} else if arm.timeout {
		wantKeyword = 1
	}
	if arm.timeout && !arm.historical && meaningStarts == 0 {
		wantMeaning = 0
	}
	if meaningStarts != wantMeaning || keywordStarts != wantKeyword {
		t.Fatalf("branch %s started meaning=%d keyword=%d, want %d and %d: %+v",
			arm.name, meaningStarts, keywordStarts, wantMeaning, wantKeyword, events)
	}
	keywordStarted, keywordEnded := statementTraceAt(events, w.keyword, false), statementTraceAt(events, w.keyword, true)
	if wantKeyword == 1 && (keywordEnded < 0 || events[keywordEnded].Err != nil) {
		t.Fatalf("branch %s did not finish its keyword statement successfully: %+v", arm.name, events)
	}
	meaningStarted, meaningEnded := statementTraceAt(events, w.meaning, false), statementTraceAt(events, w.meaning, true)
	if arm.timeout && wantMeaning == 0 {
		meaningStarted, meaningEnded = 0, slices.IndexFunc(events, func(event apitest.StatementTraceEvent) bool {
			return event.Ended && searchkit.SearchStatementEnded(event.Err)
		})
	}
	if arm.timeout {
		if meaningEnded < meaningStarted || !searchkit.SearchStatementEnded(events[meaningEnded].Err) {
			t.Fatalf("branch %s did not end its meaning statement or the reads of its meaning queue at its bound: %+v", arm.name, events)
		}
		if keywordStarted <= meaningEnded {
			t.Fatalf("the post-timeout fallback started keywords before meaning ended: %+v", events)
		}
	} else if wantMeaning == 1 && (meaningEnded < 0 || events[meaningEnded].Err != nil) {
		t.Fatalf("branch %s did not finish its meaning statement successfully: %+v", arm.name, events)
	}
	if arm.embedderError {
		meaningScan := false
		for at := keywordStarted - 1; at >= 0; at-- {
			event := events[at]
			if event.Ended || event.Pid != events[keywordStarted].Pid {
				continue
			}
			if apitest.SearchTransactionBegins(event.Sql) {
				break
			}
			meaningScan = meaningScan || strings.Contains(event.Sql, "set local hnsw.ef_search = 400")
		}
		if !meaningScan {
			t.Fatalf("the embedder-error keyword answer ran outside the meaning transaction: %+v", events)
		}
	}
}

func numericSnapshotAnswer(t *testing.T, target string, response *httptest.ResponseRecorder) apitest.ProjectAccessAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var answer apitest.ProjectAccessAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, "/api/v2/") {
		page := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
		results, answer.Total, answer.Reachable, answer.Degraded = page.Items, page.Total, page.Reachable, page.Degraded
	} else {
		page := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		results, answer.Total, answer.Reachable, answer.Degraded = page.Results, page.Total, page.Reachable, page.Degraded
	}
	for _, result := range results {
		answer.Hits = append(answer.Hits, result.Kind+" "+result.ID)
		answer.Named = append(answer.Named, result.Owner.Project, result.Owner.Key, result.Href)
		answer.Ranks = append(answer.Ranks, fmt.Sprintf("%s %.9f", result.Kind, result.Rank))
	}
	return answer
}

func requireNumericSnapshotAnswer(t *testing.T, what string, got, want apitest.ProjectAccessAnswer) {
	t.Helper()
	if !slices.Equal(got.Hits, want.Hits) || !slices.Equal(got.Named, want.Named) ||
		!slices.Equal(got.Ranks, want.Ranks) || got.Total != want.Total ||
		got.Reachable != want.Reachable || got.Degraded != want.Degraded {
		t.Errorf("%s changes the published answer: got=%+v want=%+v", what, got, want)
	}
}

func TestNumericLeadKeysUseTheirAnsweringTransactionsGrants(t *testing.T) {
	t.Parallel()
	for _, arm := range []numericSnapshotArm{
		{name: "captured keyword", keywords: true, shape: searchkit.SearchShapeKeywordForTest},
		{name: "meaning answer", shape: searchkit.SearchShapeMeaningEveryForTest + searchkit.SearchShapeVectorsForTest},
		{name: "embedder-error keyword in meaning transaction", embedderError: true,
			shape: searchkit.SearchShapeKeywordDegradedForTest, degraded: contracts.SearchDegradedEmbedderUnavailable},
		{name: "post-timeout keyword fallback", timeout: true,
			shape: searchkit.SearchShapeMeaningEveryForTest + searchkit.SearchShapeVectorsForTest, degraded: contracts.SearchDegradedMeaningTimeout},
		{name: "historical keyword", keywords: true, historical: true, shape: searchkit.SearchShapeKeywordForTest},
		{name: "historical meaning", historical: true, shape: searchkit.SearchShapeMeaningAsOfForTest},
		{name: "historical fallback", historical: true, timeout: true,
			shape: searchkit.SearchShapeMeaningAsOfForTest, degraded: contracts.SearchDegradedMeaningTimeout},
	} {
		routes := []string{"/api/v1/search", "/api/v2/search-results"}
		if arm.historical {
			routes = []string{"/api/v1/search", "/api/v1/search/results"}
		}
		for _, route := range routes {
			t.Run(arm.name+" "+route, func(t *testing.T) {
				// Not parallel: historical fallback holds a SQL deadline while other cases open databases.
				if !arm.historical || !arm.timeout {
					t.Parallel()
				}
				filled := numericSnapshotFilled(t)
				historical := numericSnapshotHistoricalFilled(t, filled)
				baseline := newNumericSnapshotWorld(t, filled, arm)
				before := baseline.Read(t, arm, route, "bob", nil)
				if !slices.Equal(before.Hits, []string{"issue ZULU-1"}) ||
					!slices.Equal(before.Named, []string{"", "ZULU-1", "/issues/ZULU-1"}) || before.Total != 1 || before.Reachable != 1 {
					t.Fatalf("no-hidden baseline=%+v; want only actual ZULU-1, total=1, reachable=1", before)
				}
				if arm.keywords && !arm.historical && !slices.Equal(before.Ranks, []string{"issue 1.500000000"}) {
					t.Fatalf("captured keyword baseline=%+v; want ZULU-1 at published rank 1.500000000", before)
				}
				world := baseline
				var ownerBefore apitest.ProjectAccessAnswer
				if arm.historical {
					world = newNumericSnapshotWorld(t, historical, arm)
					ownerBefore = world.Read(t, arm, route, "alice", nil)
					if !slices.Equal(ownerBefore.Hits, []string{"issue ALPHA-1", "issue ZULU-1"}) ||
						ownerBefore.Total != 2 || ownerBefore.Reachable != 2 {
						t.Fatalf("owner before the historical gate=%+v; want actual ALPHA-1 and ZULU-1 at the cut, total/reachable=2", ownerBefore)
					}
				}
				hidden := ""
				got := world.Read(t, arm, route, "bob", func() {
					apitest.TakeProjectFromTheReader(t, world.Database, api.ServerDepsForTest(world.Served).Events, "ALPHA")
					if arm.historical {
						hidden = "ALPHA-1"
					} else {
						hidden = apitest.CreateSearchIssue(t, world.Handler, "ALPHA", "Hidden roster", "Other crew notes.")
					}
					testserver.AwaitBackgroundWrites(t, world.Served)
				})
				if !world.hook.Ran.Load() || hidden != "ALPHA-1" {
					t.Fatalf("gate hook ran=%t created=%s; want true and ALPHA-1", world.hook.Ran.Load(), hidden)
				}
				requireNumericSnapshotAnswer(t, "the numeric key after access was revoked", got, before)
				requireNumericSnapshotAnswer(t, "fresh grants", world.Read(t, arm, route, "bob", nil), before)
				owner := world.Read(t, arm, route, "alice", nil)
				if !slices.Equal(owner.Hits, []string{"issue ALPHA-1", "issue ZULU-1"}) ||
					!slices.Equal(owner.Ranks, []string{before.Ranks[0], "issue 1.333333333"}) ||
					owner.Total != 2 || owner.Reachable != 2 || owner.Degraded != before.Degraded ||
					!slices.Equal(owner.Named, []string{"", "ALPHA-1", "/issues/ALPHA-1", "", "ZULU-1", "/issues/ZULU-1"}) {
					t.Errorf("owner control=%+v; want actual ALPHA-1 then ZULU-1 at the branch's first rank and 1.333333333, total/reachable=2", owner)
				}
				if arm.historical {
					requireNumericSnapshotAnswer(t, "the owner at the cut after the current grant changed", owner, ownerBefore)
				}
				testserver.AwaitBackgroundWrites(t, world.Served)
			})
		}
	}
}
