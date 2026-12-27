package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func numericSnapshotFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "numeric snapshot grants with ZULU-1 and empty public ALPHA", Fill: func(ctx context.Context, database *store.Store) error {
		embedder := &fakeEmbedder{vectors: map[string][]float32{
			issueEmbeddingText("Visible roster", "Crew notes."): angledVector(0.9, 2),
		}}
		handler, deps, served, stop := newStoppableTestServer(t, testServerOptions{store: database, embedder: embedder})
		defer stop()
		visible := createInteractionIssue(t, handler, "ZULU", "Visible roster", "Crew notes.")
		if visible.Key != "ZULU-1" {
			t.Fatalf("visible issue = %s, want ZULU-1", visible.Key)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
			map[string]string{"key": "ALPHA", "name": "Empty public project"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create empty ALPHA: status=%d body=%s", response.Code, response.Body.String())
		}
		seedMember(t, database, deps, "bob", "full", "")
		awaitBackgroundWrites(t, served)
		processAllPending(t, database, embedder)
		drainSearchItems(t, ctx, database)
		safeHorizon(t, served)
		return nil
	}}
}

func numericSnapshotHistoricalFilled(t *testing.T, base storetest.Filled) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "numeric snapshot grants with both issues before the cut", From: &base,
		Fill: func(ctx context.Context, database *store.Store) error {
			embedder := &fakeEmbedder{vectors: map[string][]float32{
				issueEmbeddingText("Hidden roster", "Other crew notes."): angledVector(0.9, 3),
			}}
			handler, _, served, stop := newStoppableTestServer(t, testServerOptions{store: database, embedder: embedder})
			defer stop()
			if hidden := createSearchIssue(t, handler, "ALPHA", "Hidden roster", "Other crew notes."); hidden != "ALPHA-1" {
				t.Fatalf("historical hidden issue = %s, want ALPHA-1", hidden)
			}
			awaitBackgroundWrites(t, served)
			processAllPending(t, database, embedder)
			drainSearchItems(t, ctx, database)
			safeHorizon(t, served)
			return nil
		}}
}

type numericSnapshotArm struct {
	name, shape, degraded         string
	keywords, historical          bool
	embedderError, timeout, hedge bool
}

type numericSnapshotWorld struct {
	projectAccessFixture
	hook             *afterTheViewerRead
	trace            *statementTrace
	meaning, keyword string
}

func newNumericSnapshotWorld(t *testing.T, filled storetest.Filled, arm numericSnapshotArm) *numericSnapshotWorld {
	t.Helper()
	hook, trace := &afterTheViewerRead{}, &statementTrace{}
	database := storetest.OpenFilled(t, filled)
	options := testServerOptions{store: database, tracer: multitracer.New(hook, trace)}
	if !arm.keywords {
		embedder := &fakeEmbedder{vectors: map[string][]float32{"1": queryVector()}}
		options.embedder = embedder
		if arm.embedderError {
			options.embedder = refusingQueryEmbedder{fakeEmbedder: embedder, refused: "1"}
		}
	}
	if arm.hedge {
		options.searchHedgeAfter = 50 * time.Millisecond
	}
	handler, database, _, served := newRegisteredTestServer(t, options)
	kinds, _ := parseSearchKinds([]string{"issue"})
	parameters := searchParameters{text: "1", kinds: kinds}
	world := &numericSnapshotWorld{projectAccessFixture: projectAccessFixture{
		handler: handler, database: database, served: served,
	}, hook: hook, trace: trace}
	if arm.historical {
		database.TextVersionsReachMargin = asOfReachMargin
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
		world.cut = databaseCut(t, database)
		fillTextVersionsPast(t, database, world.cut)
		versions, err := database.TextVersionsAt(t.Context(), world.cut.Time())
		if err != nil {
			t.Fatalf("read the numeric fixture's keyword versions at %s: %v", world.cut, err)
		}
		parameters.versions = &versions
		world.meaning, _ = meaningStatementAtACut(parameters, false)
	} else {
		read, err := database.SearchRead(t.Context(), database.Pool)
		if err != nil {
			t.Fatalf("read the numeric fixture's ranking: %v", err)
		}
		parameters.builtin, parameters.missingIndexes = read.Builtin, read.Missing
		world.meaning = parameters.statements().meaningEvery
	}
	world.keyword = parameters.keywordStatement()
	if arm.historical {
		var err error
		if world.meaning, err = asof.Bind(world.meaning, world.cut); err != nil {
			t.Fatalf("bind the numeric meaning statement to %s: %v", world.cut, err)
		}
		if world.keyword, err = asof.Bind(world.keyword, world.cut); err != nil {
			t.Fatalf("bind the numeric keyword statement to %s: %v", world.cut, err)
		}
	}
	if arm.timeout {
		bound := 100 * time.Millisecond
		if arm.hedge {
			bound = time.Hour
		}
		if arm.historical {
			splitSearchStatementsAtACut(t, served, time.Hour, searchKeywordBudgetAtACut)
		} else {
			endSearchStatementsAt(t, served, time.Hour)
			served.searchFallbackBudget = searchKeywordBudgetAtACut
		}
		trace.boundStart(world.meaning, bound)
	}
	return world
}

func (w *numericSnapshotWorld) timedAnswer(t *testing.T, arm numericSnapshotArm, mark int, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if arm.hedge {
		meaning, early := statementWaitsOrSearchAnswers(t, w.database, w.trace, mark, w.meaning, answered)
		if early != nil {
			t.Fatalf("the search answered %d %s before its meaning statement waited on embeddings", early.Code, early.Body.String())
		}
		testwait.Until(t, "the hedge's keyword statement to end", func() (string, bool) {
			return "it has not ended", statementTraceAt(w.trace.recorded()[mark:], w.keyword, true) >= 0
		})
		var cancelled bool
		if err := w.database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(meaning)).Scan(&cancelled); err != nil || !cancelled {
			t.Fatalf("cancel the meaning statement on backend %d: cancelled %t, %v", meaning, cancelled, err)
		}
	}
	return testwait.Receive(t, "the search to answer", answered)
}

func (w *numericSnapshotWorld) read(t *testing.T, arm numericSnapshotArm, route, login string, atGate func()) projectAccessAnswer {
	t.Helper()
	target := route + "?q=1&kind=issue"
	if arm.keywords {
		target += "&keywords_only=true"
	}
	if arm.historical {
		target = withAsOf(t, target, w.cut)
	}
	search := func() <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- serveSearch(w.handler, searchAs(target, login, "")) }()
		return answered
	}
	release := func() {}
	var response *httptest.ResponseRecorder
	mark := len(w.trace.recorded())
	switch {
	case atGate != nil && arm.timeout:
		gate := newStatementTraceHold(t)
		w.hook.ran.Store(false)
		w.hook.act = func() { gate.wait(0) }
		w.hook.armed.Store(true)
		answered := search()
		testwait.Receive(t, "the gate viewer read to finish", gate.reached())
		atGate()
		release = holdMeaningStatements(t, w.database)
		gate.release()
		response = w.timedAnswer(t, arm, mark, answered)
	case atGate != nil:
		w.hook.ran.Store(false)
		w.hook.act = atGate
		w.hook.armed.Store(true)
		response = serveSearch(w.handler, searchAs(target, login, ""))
	case arm.timeout:
		release = holdMeaningStatements(t, w.database)
		response = w.timedAnswer(t, arm, mark, search())
	default:
		response = serveSearch(w.handler, searchAs(target, login, ""))
	}
	release()
	answer := numericSnapshotAnswer(t, target, response)
	if arm.historical && response.Header().Get(contracts.DispatchAsOfHeader) != w.cut.String() {
		t.Errorf("%s answered at %q, want %s", target, response.Header().Get(contracts.DispatchAsOfHeader), w.cut)
	}
	events := w.trace.recorded()[mark:]
	w.requireBranch(t, arm, events)
	w.served.detached.Wait()
	record := oneSearchRecord(t, w.database, "id = $1::uuid", searchIDOf(t, target, response))
	if record.Shape != arm.shape || answer.degraded != arm.degraded {
		t.Errorf("%s ran shape %q, degraded=%q; want shape %q, degraded=%q",
			target, record.Shape, answer.degraded, arm.shape, arm.degraded)
	}
	if arm.timeout && (deref(record.FallbackReason) != searchFallbackMeaningTimeout ||
		!slices.ContainsFunc(record.Steps, func(step searchStep) bool {
			return step.Name == searchStepKeywordFallback && step.Outcome == searchOutcomeOK
		})) {
		t.Errorf("%s records fallback=%q steps=%+v; want a successful keyword fallback after meaning_timeout",
			target, deref(record.FallbackReason), record.Steps)
	}
	if arm.embedderError && (deref(record.FallbackReason) != searchFallbackEmbedFailed ||
		!slices.ContainsFunc(record.Steps, func(step searchStep) bool {
			return step.Name == searchStepEmbed && step.Outcome == searchOutcomeFailed
		})) {
		t.Errorf("%s records fallback=%q steps=%+v; want the embedder-error keyword answer", target, deref(record.FallbackReason), record.Steps)
	}
	return answer
}

func (w *numericSnapshotWorld) requireBranch(t *testing.T, arm numericSnapshotArm, events []statementTraceEvent) {
	t.Helper()
	meaningStarts, keywordStarts := 0, 0
	for _, event := range events {
		if !event.ended && event.sql == w.meaning {
			meaningStarts++
		}
		if !event.ended && event.sql == w.keyword {
			keywordStarts++
		}
	}
	wantMeaning, wantKeyword := 1, 0
	if arm.keywords || arm.embedderError {
		wantMeaning, wantKeyword = 0, 1
	} else if arm.timeout {
		wantKeyword = 1
	}
	if meaningStarts != wantMeaning || keywordStarts != wantKeyword {
		t.Fatalf("branch %s started meaning=%d keyword=%d, want %d and %d: %+v",
			arm.name, meaningStarts, keywordStarts, wantMeaning, wantKeyword, events)
	}
	keywordStarted, keywordEnded := statementTraceAt(events, w.keyword, false), statementTraceAt(events, w.keyword, true)
	if wantKeyword == 1 && (keywordEnded < 0 || events[keywordEnded].err != nil) {
		t.Fatalf("branch %s did not finish its keyword statement successfully: %+v", arm.name, events)
	}
	meaningStarted, meaningEnded := statementTraceAt(events, w.meaning, false), statementTraceAt(events, w.meaning, true)
	if arm.timeout {
		if meaningEnded < meaningStarted || !searchStatementEnded(events[meaningEnded].err) {
			t.Fatalf("branch %s did not end its meaning statement at its bound: %+v", arm.name, events)
		}
		if arm.hedge {
			if keywordStarted >= meaningEnded {
				t.Fatalf("the hedge did not start keywords while meaning ran: %+v", events)
			}
		} else if keywordStarted <= meaningEnded {
			t.Fatalf("the post-timeout fallback started keywords before meaning ended: %+v", events)
		}
	} else if wantMeaning == 1 && (meaningEnded < 0 || events[meaningEnded].err != nil) {
		t.Fatalf("branch %s did not finish its meaning statement successfully: %+v", arm.name, events)
	}
	if arm.embedderError {
		meaningScan := false
		for at := keywordStarted - 1; at >= 0; at-- {
			event := events[at]
			if event.ended || event.pid != events[keywordStarted].pid {
				continue
			}
			if searchTransactionBegins(event.sql) {
				break
			}
			meaningScan = meaningScan || strings.Contains(event.sql, "set local hnsw.ef_search = 400")
		}
		if !meaningScan {
			t.Fatalf("the embedder-error keyword answer ran outside the meaning transaction: %+v", events)
		}
	}
}

func numericSnapshotAnswer(t *testing.T, target string, response *httptest.ResponseRecorder) projectAccessAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var answer projectAccessAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, "/api/v2/") {
		page := decodeBody[searchResultsV2](t, response)
		results, answer.total, answer.reachable, answer.degraded = page.Items, page.Total, page.Reachable, page.Degraded
	} else {
		page := decodeBody[displaymodel.SearchResponse](t, response)
		results, answer.total, answer.reachable, answer.degraded = page.Results, page.Total, page.Reachable, page.Degraded
	}
	for _, result := range results {
		answer.hits = append(answer.hits, result.Kind+" "+result.ID)
		answer.named = append(answer.named, result.Owner.Project, result.Owner.Key, result.Href)
		answer.ranks = append(answer.ranks, fmt.Sprintf("%s %.9f", result.Kind, result.Rank))
	}
	return answer
}

func requireNumericSnapshotAnswer(t *testing.T, what string, got, want projectAccessAnswer) {
	t.Helper()
	if !slices.Equal(got.hits, want.hits) || !slices.Equal(got.named, want.named) ||
		!slices.Equal(got.ranks, want.ranks) || got.total != want.total ||
		got.reachable != want.reachable || got.degraded != want.degraded {
		t.Errorf("%s changes the published answer: got=%+v want=%+v", what, got, want)
	}
}

func TestNumericLeadKeysUseTheirAnsweringTransactionsGrants(t *testing.T) {
	t.Parallel()
	for _, arm := range []numericSnapshotArm{
		{name: "captured keyword", keywords: true, shape: searchShapeKeyword},
		{name: "meaning answer", shape: searchShapeMeaningEvery},
		{name: "embedder-error keyword in meaning transaction", embedderError: true,
			shape: searchShapeKeywordDegraded, degraded: contracts.SearchDegradedEmbedderUnavailable},
		{name: "post-timeout keyword fallback", timeout: true,
			shape: searchShapeMeaningEvery, degraded: contracts.SearchDegradedMeaningTimeout},
		{name: "hedge-winning keyword", timeout: true, hedge: true,
			shape: searchShapeMeaningEvery, degraded: contracts.SearchDegradedMeaningTimeout},
		{name: "historical keyword", keywords: true, historical: true, shape: searchShapeKeyword},
		{name: "historical meaning", historical: true, shape: searchShapeMeaningAsOf},
		{name: "historical fallback", historical: true, timeout: true,
			shape: searchShapeMeaningAsOf, degraded: contracts.SearchDegradedMeaningTimeout},
	} {
		routes := []string{"/api/v1/search", "/api/v2/search-results"}
		if arm.historical {
			routes = []string{"/api/v1/search", "/api/v1/search/results"}
		}
		for _, route := range routes {
			t.Run(arm.name+" "+route, func(t *testing.T) {
				t.Parallel()
				filled := numericSnapshotFilled(t)
				historical := numericSnapshotHistoricalFilled(t, filled)
				baseline := newNumericSnapshotWorld(t, filled, arm)
				before := baseline.read(t, arm, route, "bob", nil)
				if !slices.Equal(before.hits, []string{"issue ZULU-1"}) ||
					!slices.Equal(before.named, []string{"", "ZULU-1", "/issues/ZULU-1"}) || before.total != 1 || before.reachable != 1 {
					t.Fatalf("no-hidden baseline=%+v; want only actual ZULU-1, total=1, reachable=1", before)
				}
				if arm.keywords && !arm.historical && !slices.Equal(before.ranks, []string{"issue 1.500000000"}) {
					t.Fatalf("captured keyword baseline=%+v; want ZULU-1 at published rank 1.500000000", before)
				}
				world := baseline
				var ownerBefore projectAccessAnswer
				if arm.historical {
					world = newNumericSnapshotWorld(t, historical, arm)
					ownerBefore = world.read(t, arm, route, "alice", nil)
					if !slices.Equal(ownerBefore.hits, []string{"issue ALPHA-1", "issue ZULU-1"}) ||
						ownerBefore.total != 2 || ownerBefore.reachable != 2 {
						t.Fatalf("owner before the historical gate=%+v; want actual ALPHA-1 and ZULU-1 at the cut, total/reachable=2", ownerBefore)
					}
				}
				hidden := ""
				got := world.read(t, arm, route, "bob", func() {
					takeProjectFromTheReader(t, world.database, world.served.deps.Events, "ALPHA")
					if arm.historical {
						hidden = "ALPHA-1"
					} else {
						hidden = createSearchIssue(t, world.handler, "ALPHA", "Hidden roster", "Other crew notes.")
					}
					awaitBackgroundWrites(t, world.served)
				})
				if !world.hook.ran.Load() || hidden != "ALPHA-1" {
					t.Fatalf("gate hook ran=%t created=%s; want true and ALPHA-1", world.hook.ran.Load(), hidden)
				}
				requireNumericSnapshotAnswer(t, "the numeric key after access was revoked", got, before)
				requireNumericSnapshotAnswer(t, "fresh grants", world.read(t, arm, route, "bob", nil), before)
				owner := world.read(t, arm, route, "alice", nil)
				if !slices.Equal(owner.hits, []string{"issue ALPHA-1", "issue ZULU-1"}) ||
					!slices.Equal(owner.ranks, []string{before.ranks[0], "issue 1.333333333"}) ||
					owner.total != 2 || owner.reachable != 2 || owner.degraded != before.degraded ||
					!slices.Equal(owner.named, []string{"", "ALPHA-1", "/issues/ALPHA-1", "", "ZULU-1", "/issues/ZULU-1"}) {
					t.Errorf("owner control=%+v; want actual ALPHA-1 then ZULU-1 at the branch's first rank and 1.333333333, total/reachable=2", owner)
				}
				if arm.historical {
					requireNumericSnapshotAnswer(t, "the owner at the cut after the current grant changed", owner, ownerBefore)
				}
				awaitBackgroundWrites(t, world.served)
			})
		}
	}
}
