//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var (
	searchIndexPaths     = []string{"/api/v1/search", "/api/v2/search-results"}
	searchIndexPastPaths = []string{"/api/v1/search", "/api/v1/search/results"}
)

type searchIndexAnswer struct {
	Results  []displaymodel.SearchResult `json:"results"`
	Items    []displaymodel.SearchResult `json:"items"`
	Degraded string                      `json:"degraded"`
}

func (a searchIndexAnswer) has(kind, id string) bool {
	return slices.ContainsFunc(append(a.Results, a.Items...), func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id })
}

type searchIndexWorld struct {
	*searchAtCutWorld
	project, comment string
	cut              asof.Cut
	lists            core.SearchKeywordListsForTest
}

func newSearchIndexWorld(t *testing.T, project string) searchIndexWorld {
	t.Helper()
	w := newSearchAtCutWorld(t, project, "Orrery calibration", "The orrery's gears and the orrery's case.")
	comment := w.Comment(t, "The orrery needs oiling before the demonstration.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	return searchIndexWorld{searchAtCutWorld: w, project: project, comment: comment, cut: cut}
}

func (w searchIndexWorld) onLists(lists core.SearchKeywordListsForTest) searchIndexWorld {
	w.lists, w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = lists, lists == oneList, lists == oneList
	return w
}

func (w searchIndexWorld) query(q, keywordsOnly string) string {
	return url.Values{"q": {q}, "project": {w.project}, "keywords_only": {keywordsOnly}}.Encode()
}

func (w searchIndexWorld) requireAnswersFrom(t *testing.T, built map[string]bool, state string) {
	t.Helper()
	complete := true
	for _, index := range store.PresentSearchIndexes() {
		complete = complete && built[index.Name]
	}
	mark := contracts.SearchDegradedIndexesBuilding
	if complete {
		mark = ""
	}
	names := built["search_items_name_bm25"] && built["search_items_name_bm25_issue"] && built["search_items_name_bm25_document"]
	shared := w.lists == oneList && built[searchkit.SearchBM25IndexForTest]
	wantIssue, wantComment := built["search_items_bm25_issue"] || names || shared, built["search_items_bm25_comment"] || shared
	for _, path := range searchIndexPaths {
		for _, kind := range []string{"", "comment", "issue"} {
			for _, keywordsOnly := range []string{"true", "false"} {
				query := w.query("orrery", keywordsOnly)
				if kind != "" {
					query += "&kind=" + kind
				}
				response := apitest.SearchRequestOn(t, w.handler, path, query)
				if response.Code != http.StatusOK {
					t.Fatalf("%s: GET %s?%s answered %d %s; want 200", state, path, query, response.Code, response.Body)
				}
				if keywordsOnly == "false" {
					continue
				}
				answer := apitest.DecodeBody[searchIndexAnswer](t, response)
				if answer.Degraded != mark || answer.has("issue", w.issue) != (wantIssue && kind != "comment") ||
					answer.has("comment", w.comment) != (wantComment && kind != "issue") {
					t.Fatalf("%s: GET %s?%s answered %+v; want issue %t, comment %t, degraded %q",
						state, path, query, answer, wantIssue && kind != "comment", wantComment && kind != "issue", mark)
				}
			}
		}
	}
	conditions := apitest.DecodeBody[searchIndexAnswer](t, apitest.SearchRequestOn(t, w.handler, "/api/v1/search", w.query("the -ferry", "true")))
	if want := built[searchkit.SearchBM25NewestIndexForTest]; conditions.has("issue", w.issue) != want || conditions.Degraded != mark {
		t.Fatalf("%s: a query of conditions alone answered %+v, degraded %q; want the issue %s %t, degraded %q",
			state, conditions.Results, conditions.Degraded, w.issue, want, mark)
	}
}

func (w searchIndexWorld) requirePastSearches(t *testing.T, state string) {
	t.Helper()
	for _, path := range searchIndexPastPaths {
		for _, keywordsOnly := range []string{"true", "false"} {
			target := testserver.WithAsOf(t, path+"?"+w.query("orrery", keywordsOnly), w.cut)
			if response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s at a past time answered %d %s; want 200, since a search at a past time reads no search index", state, target, response.Code, response.Body)
			}
		}
	}
}

func dropSearchIndex(t *testing.T, database *store.Store, name string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "drop index "+name); err != nil {
		t.Fatalf("drop %s: %v", name, err)
	}
}

func buildSearchIndex(t *testing.T, database *store.Store, index store.SearchIndex) {
	t.Helper()
	var config string
	if err := database.Pool.QueryRow(context.Background(), `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
		from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace
		where c.oid = search_items_bm25_config()`).Scan(&config); err != nil {
		t.Fatalf("read the BM25 text configuration for %s: %v", index.Name, err)
	}
	statement := strings.ReplaceAll(index.Statement, "__dispatch_bm25_config__", config)
	if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
		t.Fatalf("build %s: %v", index.Name, err)
	}
}

// A search of the present reads the bm25, GIN and btree indexes of search_items, which a boot on a
// large table builds in the background while it serves (cmd/dispatch's buildSearchIndexesAtBoot).
// The test drops every index the build builds and builds them
// one at a time in the build's own order (store.SearchIndexes), and before each build and after the
// last a search of the present answers from the indexes built so far (requireAnswersFrom), marked
// indexes_building until the last of the twelve it reads (store.PresentSearchIndexes) but
// store.SearchAuthorIndex is built, since the filtered count pass's indexes follow them. A search at a past time reads none of them
// and answers 200 throughout.
func TestASearchOfThePresentAnswersWhileItsSearchIndexesAreBuilt(t *testing.T) {
	t.Parallel()
	aSearchOfThePresentAnswersWhileItsSearchIndexesAreBuilt(t, kindLists)
}

// TestASearchOfThePresentAnswersWhileItsSearchIndexesAreBuiltOnTheOneKeywordList builds the same indexes with
// DISPATCH_SEARCH_KEYWORD_LIST=one, where the index over every kind finds the issue and the comment too.
func TestASearchOfThePresentAnswersWhileItsSearchIndexesAreBuiltOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aSearchOfThePresentAnswersWhileItsSearchIndexesAreBuilt(t, oneList)
}

func aSearchOfThePresentAnswersWhileItsSearchIndexesAreBuilt(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	w := newSearchIndexWorld(t, "RIDXB").onLists(lists)
	indexes := store.SearchIndexes()
	for _, index := range indexes {
		dropSearchIndex(t, w.database, index.Name)
	}
	w.requirePastSearches(t, "with every search index missing")
	built := map[string]bool{store.SearchAuthorIndex: true}
	for step := 0; ; step++ {
		w.requireAnswersFrom(t, built, fmt.Sprintf("with the first %d of the search indexes built", step))
		if step == len(indexes) {
			break
		}
		buildSearchIndex(t, w.database, indexes[step])
		built[indexes[step].Name] = true
	}
	w.requirePastSearches(t, "with every search index built")
}

// With any one of the search indexes missing and every other built, as when one build failed and
// left its index INVALID for the next try to build again, a search of the present answers from the
// others (requireAnswersFrom): the issue through its title or its own bm25 index, whichever is
// there, and the comment once its own index is.
func TestASearchOfThePresentAnswersWithAnyOneSearchIndexMissing(t *testing.T) {
	t.Parallel()
	aSearchOfThePresentAnswersWithAnyOneSearchIndexMissing(t, kindLists)
}

// TestASearchOfThePresentAnswersWithAnyOneSearchIndexMissingOnTheOneKeywordList drops the same indexes with
// DISPATCH_SEARCH_KEYWORD_LIST=one, where the index over every kind finds the issue and the comment too.
func TestASearchOfThePresentAnswersWithAnyOneSearchIndexMissingOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aSearchOfThePresentAnswersWithAnyOneSearchIndexMissing(t, oneList)
}

func aSearchOfThePresentAnswersWithAnyOneSearchIndexMissing(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	w := newSearchIndexWorld(t, "RIDXO").onLists(lists)
	for _, missing := range store.SearchIndexes() {
		dropSearchIndex(t, w.database, missing.Name)
		built := map[string]bool{store.SearchAuthorIndex: true}
		for _, index := range store.SearchIndexes() {
			if index != missing {
				built[index.Name] = true
			}
		}
		w.requireAnswersFrom(t, built, "with "+missing.Name+" alone missing")
		buildSearchIndex(t, w.database, missing)
	}
}

// With the GIN index missing, total counts only candidates the search can reach. A kind with
// one more match than its candidate depth makes a full-table count distinguishable.
func TestMissingGINCountsOnlyReachableHits(t *testing.T) {
	t.Parallel()
	missingGINCountsOnlyReachableHits(t, kindLists)
}

// TestMissingGINCountsOnlyReachableHitsOnTheOneKeywordList counts the same hits with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestMissingGINCountsOnlyReachableHitsOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	missingGINCountsOnlyReachableHits(t, oneList)
}

func missingGINCountsOnlyReachableHits(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	w := newSearchIndexWorld(t, "RIDXL").onLists(lists)
	for range contracts.SearchKindDepth {
		w.searchAtCutWorld.Comment(t, "Orrery calibration")
	}
	dropSearchIndex(t, w.database, searchkit.SearchBM25CountIndexForTest)
	query := w.query("orrery", "true") + "&kind=comment&limit=1"
	answer := apitest.SearchResponseOn(t, w.handler, "/api/v1/search", query)
	if answer.Total != contracts.SearchKindDepth || answer.Reachable != contracts.SearchKindDepth || answer.TotalCapped {
		t.Fatalf("missing GIN: total=%d reachable=%d capped=%t; want %d reachable hits", answer.Total, answer.Reachable, answer.TotalCapped, contracts.SearchKindDepth)
	}
}

// With the GIN index missing, the total counts each fused hit once, including a named issue
// whose text fails an excluded-word condition. The unpaginated count must equal reachable hits.
func TestMissingGINCountsFusedHitsOnce(t *testing.T) {
	t.Parallel()
	missingGINCountsFusedHitsOnce(t, kindLists)
}

// TestMissingGINCountsFusedHitsOnceOnTheOneKeywordList counts the same hits with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestMissingGINCountsFusedHitsOnceOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	missingGINCountsFusedHitsOnce(t, oneList)
}

func missingGINCountsFusedHitsOnce(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	w := newSearchIndexWorld(t, "RIDXC").onLists(lists)
	dropSearchIndex(t, w.database, searchkit.SearchBM25CountIndexForTest)
	ctx := context.Background()
	if err := api.ServerDrainSearchItemsBeforeSearchForTest(w.served, ctx); err != nil {
		t.Fatal(err)
	}
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := api.ServerRunKeywordSearchForTest(w.served, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: w.issue + " -calibration", Project: "RIDXC", OwnKeys: []string{w.issue},
		Limit: 20, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing, Lists: lists,
	}), searchkit.SearchStatementBoundForTest)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Results) != 1 || answer.Results[0].ID != w.issue ||
		answer.Total != 1 || answer.Reachable != 1 || answer.TotalCapped {
		t.Fatalf("named issue with excluded word: %+v; want one reachable hit counted once", answer)
	}

	since, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	for name, fields := range map[string]searchkit.SearchParametersFieldsForTest{
		"several projects":            {Projects: []string{"RIDXC", "ELSE"}},
		"an author and a date window": {Project: "RIDXC", Author: "alice", Since: &since, Until: &until},
	} {
		fields.Text, fields.Limit, fields.Viewer, fields.MissingIndexes = "orrery", 20, apitest.EveryProjectViewer, missing
		answer, err := api.ServerRunKeywordSearchForTest(w.served, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), *searchkit.NewSearchParametersForTest(fields), searchkit.SearchStatementBoundForTest)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(answer.Results) == 0 || answer.Total != len(answer.Results) || answer.Reachable != len(answer.Results) {
			t.Errorf("%s: %+v; want each reachable hit counted once", name, answer)
		}
	}
}

// The persisted search record identifies partial results while an index is missing.
func TestMissingIndexIsRecorded(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXR")
	dropSearchIndex(t, w.database, searchkit.SearchBM25CountIndexForTest)
	response := apitest.SearchRequestOn(t, w.handler, "/api/v1/search", w.query("orrery", "true"))
	id := apitest.SearchIDOf(t, "search with missing index", response)
	testserver.AwaitBackgroundWrites(t, w.served)
	record := oneSearchRecord(t, w.database, "id = $1::uuid", id)
	if !slices.ContainsFunc(record.Steps, func(step searchkit.SearchStepForTest) bool {
		return step.Name == "search_indexes" && step.Outcome == contracts.SearchDegradedIndexesBuilding
	}) {
		t.Fatalf("search record steps %+v do not identify the missing index", record.Steps)
	}
}

// The background build (RunSearchIndexBuild) builds nothing while another session holds the
// build's key, says so, and tries again on its fixed interval: on a fake clock the test moves past
// one interval, it reads the catalog, finds the indexes still missing, tries the key again and finds
// it held again; once the key is free, the next interval's try builds every index, and the task
// ends. A search of the present answers 200 marked indexes_building while the key holds the build
// off, with no index to read the issue through, and finds the issue, unmarked, once the task has
// ended.
func TestTheBackgroundSearchIndexBuildTriesAgainUntilTheKeyIsFree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateInteractionIssue(t, handler, "RIDXT", "Orrery calibration", "")
	ctx := context.Background()
	for _, index := range store.SearchIndexes() {
		if _, err := database.Pool.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	before, err := database.MissingSearchIndexes(ctx)
	if err != nil || before == 0 {
		t.Fatalf("with every search index dropped, MissingSearchIndexes answered %b, %v; want missing indexes and no error", before, err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.SearchIndexLockKey); err != nil {
		t.Fatalf("hold the search index build's key: %v", err)
	}
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	taskCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiMoveSearch.RunSearchIndexBuildOnForTest(taskCtx, fake, slog.New(&logtest.Recorder{}), database, retry)
	}()
	query := url.Values{"q": {"orrery"}, "project": {"RIDXT"}, "keywords_only": {"true"}}.Encode()
	for try := 1; try <= 2; try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the background build's wait after its try %d, which the held key turned away", try), 1)
		select {
		case <-done:
			t.Fatalf("the task ended after try %d while the key was held; want it waiting to try again", try)
		default:
		}
		response := apitest.SearchRequestOn(t, handler, "/api/v1/search", query)
		if response.Code != http.StatusOK {
			t.Fatalf("a search while the key holds the build off answered %d %s; want 200 marked %s", response.Code, response.Body, contracts.SearchDegradedIndexesBuilding)
		}
		if answer := apitest.DecodeBody[searchIndexAnswer](t, response); answer.Degraded != contracts.SearchDegradedIndexesBuilding || len(answer.Results) != 0 {
			t.Fatalf("a search while the key holds the build off answered %+v, degraded %q; want no hit, marked %s", answer.Results, answer.Degraded, contracts.SearchDegradedIndexesBuilding)
		}
		if missing, err := database.MissingSearchIndexes(ctx); err != nil || missing != before {
			t.Fatalf("after try %d with the key held, MissingSearchIndexes answered %b, %v; want %b, as before the first try, and no error", try, missing, err, before)
		}
		if try == 2 {
			var freed bool
			if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.SearchIndexLockKey).Scan(&freed); err != nil || !freed {
				t.Fatalf("let the key go: %t, %v", freed, err)
			}
		}
		fake.Advance(retry)
	}
	testwait.Receive(t, "the background build to end once the key is free", done)
	if ready, err := database.SearchIndexesReady(ctx); err != nil || !ready {
		t.Fatalf("after the background build ended, SearchIndexesReady answered %t, %v; want true", ready, err)
	}
	if body := apitest.SearchResponse(t, handler, query); len(body.Results) != 1 || body.Degraded != "" {
		t.Fatalf("after the background build, q=orrery answered %+v, degraded %q; want the issue, unmarked", body.Results, body.Degraded)
	}
}

func TestTheSearchIndexTaskRetriesAtInfoWhileGraphsBuild(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "GRIDX", "Orrery calibration", "")
	query := url.Values{"q": {"orrery"}, "project": {"GRIDX"}, "keywords_only": {"true"}}.Encode()
	for _, index := range store.SearchIndexes() {
		if _, err := database.Pool.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock_shared($1)", store.MeaningGraphBuildsKey); err != nil {
		t.Fatalf("hold the meaning graph builds' key: %v", err)
	}
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	taskCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiMoveSearch.RunSearchIndexBuildOnForTest(taskCtx, fake, slog.New(&logtest.Recorder{}), database, retry)
	}()
	fake.AwaitArmed(t, "the background build's wait after the try that graph builds stopped", 1)
	if missing, err := database.MissingSearchIndexes(ctx); err != nil || missing == 0 {
		t.Fatalf("with graph builds running, MissingSearchIndexes answered %b, %v; want missing indexes and no error", missing, err)
	}
	if body := apitest.SearchResponse(t, handler, query); len(body.Results) != 0 || body.Degraded != contracts.SearchDegradedIndexesBuilding {
		t.Fatalf("while graph builds run, q=orrery answered %+v, degraded %q; want no hit, marked %s", body.Results, body.Degraded, contracts.SearchDegradedIndexesBuilding)
	}
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock_shared($1)", store.MeaningGraphBuildsKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	fake.Advance(retry)
	testwait.Receive(t, "the background build to end once the graph builds have ended", done)
	if ready, err := database.SearchIndexesReady(ctx); err != nil || !ready {
		t.Fatalf("after the background build ended, SearchIndexesReady answered %t, %v; want true", ready, err)
	}
	if body := apitest.SearchResponse(t, handler, query); len(body.Results) != 1 || body.Results[0].ID != issue.Key || body.Degraded != "" {
		t.Fatalf("after graph builds ended, q=orrery answered %+v, degraded %q; want %s, unmarked", body.Results, body.Degraded, issue.Key)
	}
}

func TestTheSearchIndexBuildWaitsForAPartialIndexBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	end := apitest.StartPartialIndexScan(t, database, "scanned_scan", "scanned")
	records := &logtest.Recorder{}
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	taskCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiMoveSearch.RunSearchIndexBuildOnForTest(taskCtx, fake, slog.New(records), database, retry)
	}()
	fake.AwaitArmed(t, "the background build's wait after the round beside S", 1)
	if found, _ := apitest.IndexStands(t, database, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the round beside S; want no build started")
	}
	if waits := apitest.LinesOf(records, slog.LevelInfo, apiMoveSearch.SearchIndexBuildDeferredLineForTest); len(waits) != 1 {
		t.Fatalf("the round beside S wrote %d wait lines at INFO; want 1", len(waits))
	}
	for _, line := range []string{apiMoveSearch.SearchIndexBuildFailedLineForTest, apiMoveSearch.SearchIndexReadyFailedLineForTest} {
		if failed := apitest.LinesOf(records, slog.LevelError, line); len(failed) != 0 {
			t.Fatalf("the round beside S wrote %q at ERROR; want no failure", line)
		}
	}
	end()
	fake.Advance(retry)
	testwait.Receive(t, "the background build to end once S has ended", done)
	if ready, err := database.SearchIndexesReady(ctx); err != nil || !ready {
		t.Fatalf("after the background build ended, SearchIndexesReady answered %t, %v; want true", ready, err)
	}
	if built := apitest.LinesOf(records, slog.LevelInfo, apiMoveSearch.SearchIndexesBuiltLineForTest); len(built) != 1 {
		t.Fatalf("the task wrote %d built lines; want 1", len(built))
	}
}

// TestTheSearchIndexBuildGetsItsTurnBeforeTheMeaningGraphs runs both loops of a worker process on a
// database that misses a search index and whose one partition awaits its five graphs. The graph
// loop's first pass builds nothing and says at INFO that it waits for the index, so the search
// build's first try finds every key free and builds it, and the graph loop's next pass, a minute
// later, builds the graphs.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestTheSearchIndexBuildGetsItsTurnBeforeTheMeaningGraphs(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TURN', 'Turn', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'; drop index search_items_kind_written_at`); err != nil {
		t.Fatal(err)
	}
	standing := func() (names []string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}') from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indisvalid and (i.indrelid = 'public.meaning_vectors_p_turn'::regclass and c.relname like '%hnsw' or c.relname = 'search_items_kind_written_at')`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	loops, stop := context.WithCancel(ctx)
	graphs, search := clocktest.New(time.Now()), clocktest.New(time.Now())
	graphsDone, searchDone := make(chan struct{}), make(chan struct{})
	defer func() {
		stop()
		testwait.Receive(t, "the graph loop to stop", graphsDone)
	}()
	go func() {
		defer close(graphsDone)
		apiMoveSearch.RunMeaningVectorIndexBuildOnForTest(loops, graphs, database, store.GraphBuildBudget{})
	}()
	graphs.AwaitArmed(t, "the graph loop's wait after its first pass", 1)
	if names := standing(); len(names) != 0 {
		t.Fatalf("after the graph loop's first pass %q stand, want no graph beside a missing search index", names)
	}
	if lines := apitest.LinesOf(records, slog.LevelInfo, apiMoveSearch.MeaningVectorIndexBuildDeferredLineForTest); len(lines) != 1 {
		t.Errorf("the graph loop's first pass wrote %d lines that it waits, want 1", len(lines))
	}
	go func() {
		defer close(searchDone)
		apiMoveSearch.RunSearchIndexBuildOnForTest(loops, search, slog.New(records), database, time.Minute)
	}()
	testwait.Receive(t, "the search build to end with every index built", searchDone)
	if names := standing(); !slices.Equal(names, []string{"search_items_kind_written_at"}) {
		t.Fatalf("once the search build ended %q stand, want search_items_kind_written_at alone", names)
	}
	graphs.Advance(time.Minute)
	graphs.AwaitArmed(t, "the graph loop's wait after its second pass", 1)
	if names := standing(); len(names) != 1+len(store.MeaningGraphKinds) {
		t.Fatalf("after the graph loop's second pass %q stand, want the search index and the partition's %d graphs", names, len(store.MeaningGraphKinds))
	}
}

// TestAFinishedSearchIndexChangeKeepsNoFirstTry: two workers change a search index's definition. The
// second has read that the replacement, <name>_next, is needed, and records its first try only after
// the first has swapped the names, which deletes that row. Once the second's build task has ended,
// no such row stands: where its pass finds every index built, and where another session holds the
// build's key, so that the task ends a minute later, at its read of the catalog.
func TestAFinishedSearchIndexChangeKeepsNoFirstTry(t *testing.T) {
	t.Parallel()
	const index = "search_items_kind_written_at"
	for _, row := range []struct {
		name string
		held bool
	}{
		{"its pass finds every index built", false},
		{"it reads that another process built them", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(testwait.Context(t))
			defer stop()
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, "drop index "+index+"; create index "+index+" on search_items (kind)"); err != nil {
				t.Fatal(err)
			}
			firstTries := func() (names []string) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, "select coalesce(array_agg(index_name order by index_name), '{}') from index_build_declarations where version = 0").Scan(&names); err != nil {
					t.Fatal(err)
				}
				return names
			}
			arrived, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			insert := &apitest.HoldConversationStatement{Prefix: "insert into public.index_build_declarations"}
			hold := func() {
				close(arrived)
				<-resume
			}
			insert.Before.Store(&hold)
			second := storetest.TracedStore(t, database, insert)
			fake := clocktest.New(time.Now())
			done := make(chan struct{})
			go func() {
				defer close(done)
				apiMoveSearch.RunSearchIndexBuildOnForTest(ctx, fake, slog.New(&logtest.Recorder{}), second, time.Minute)
			}()
			testwait.Receive(t, "the second worker's insert, after its read of the names", arrived)
			if built, err := database.BuildSearchIndexes(ctx); err != nil || len(built) != 1 {
				t.Fatalf("the first worker's pass built %+v, %v; want %s alone", built, err, index)
			}
			if names := firstTries(); len(names) != 0 {
				t.Fatalf("the first tries %q stand after the swap of the names; want none", names)
			}
			if row.held {
				holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Close(context.Background())
				if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.SearchIndexLockKey); err != nil {
					t.Fatal(err)
				}
				release()
				fake.AwaitArmed(t, "the second worker's wait after the pass that found the key held", 1)
				if names := firstTries(); !slices.Equal(names, []string{index + "_next"}) {
					t.Fatalf("the first tries %q stand after the second worker's pass; want the replacement's, so that this case can fail", names)
				}
				fake.Advance(time.Minute)
			}
			release()
			testwait.Receive(t, "the second worker's build task to end", done)
			if names := firstTries(); len(names) != 0 {
				t.Errorf("the first tries %q stand once both workers are done; want none", names)
			}
		})
	}
}

func TestTheSearchIndexBuildLoopLogsNoFailureForAGiveWay(t *testing.T) {
	t.Parallel()
	const index = "search_items_kind_written_at"
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, "drop index "+index); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	if _, err := holder.Exec(ctx, "begin isolation level repeatable read; select 1"); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	fake := clocktest.New(time.Now())
	loop, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		apiMoveSearch.RunSearchIndexBuildOnForTest(loop, fake, slog.New(records), database, time.Minute)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the loop to end with the test", done)
	})
	testwait.Until(t, "the build to wait for the snapshot and be cancelled", func() (bool, bool) {
		var cancelled bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select pg_cancel_backend(pid) from pg_stat_progress_create_index
			where index_relid = to_regclass($1) and phase = 'waiting for old snapshots'), false)`, "public."+index).Scan(&cancelled); err != nil {
			t.Fatal(err)
		}
		return cancelled, cancelled
	})
	fake.AwaitArmed(t, "the loop's wait after the give-way", 1)
	gaveWay := 0
	for _, record := range records.Records() {
		if record.Level >= slog.LevelWarn {
			t.Errorf("the loop wrote %q at %s for a give-way; want nothing at WARN or above", record.Message, record.Level)
		}
		if record.Level == slog.LevelInfo && strings.Contains(record.Message, "gave way to a migration") {
			gaveWay++
		}
	}
	if gaveWay != 1 {
		t.Errorf("the loop wrote %d give-way lines at INFO; want 1", gaveWay)
	}
	if _, err := holder.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Minute)
	testwait.Receive(t, "the loop to end once the index stands", done)
	if found, _ := apitest.IndexStands(t, database, index); !found {
		t.Fatalf("%s does not stand after the next round", index)
	}
}
