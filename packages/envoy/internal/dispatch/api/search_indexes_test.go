package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchIndexesBuildingText is what a search of the present answers while the search indexes are
// still being built (searchIndexesReady).
const searchIndexesBuildingText = "the search indexes are still being built, which took 18 to 20 minutes at production's size; after a first rollout, expect up to about 30 minutes, then try again"

// The search paths a search of the present refuses on while an index it reads is missing, and the
// ones that take a past time (as_of), which /api/v2/search-results does not declare.
var (
	searchIndexPaths     = []string{"/api/v1/search", "/api/v2/search-results"}
	searchIndexPastPaths = []string{"/api/v1/search", "/api/v1/search/results"}
)

// A search of the present reads the bm25 and GIN indexes of search_items, which a boot on a large
// table builds in the background while it serves (cmd/dispatch's buildSearchIndexesAtBoot). With
// one of them missing, a search of the present answers 503 SEARCH_ITEMS_NOT_FILLED saying the
// indexes are still being built, on both versions, with and without keywords_only, where the bm25
// read that names the missing index would otherwise fail. A search at a past time reads none of
// them and answers 200 throughout, with and without keywords_only. Once BuildSearchIndexes has
// built the missing index, the same searches of the present answer 200 and find the issue.
func TestASearchOfThePresentWaitsForTheSearchIndexes(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "RIDXB", "Orrery calibration", "The orrery's gears and the orrery's case.")
	cut := w.cut(t)
	w.fill(t, cut)
	ctx := context.Background()
	missing := store.SearchIndexes()[0].Name
	if _, err := w.database.Pool.Exec(ctx, "drop index "+missing); err != nil {
		t.Fatalf("drop %s: %v", missing, err)
	}
	present := func(keywordsOnly string) string {
		return url.Values{"q": {"orrery"}, "project": {"RIDXB"}, "keywords_only": {keywordsOnly}}.Encode()
	}
	requirePastSearches := func(when string) {
		t.Helper()
		for _, path := range searchIndexPastPaths {
			for _, keywordsOnly := range []string{"true", "false"} {
				target := withAsOf(t, path+"?"+present(keywordsOnly), cut)
				if response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
					t.Fatalf("%s: GET %s at a past time answered %d %s; want 200, since a search at a past time reads no search index", when, target, response.Code, response.Body)
				}
			}
		}
	}
	for _, path := range searchIndexPaths {
		for _, keywordsOnly := range []string{"true", "false"} {
			response := searchRequestOn(t, w.handler, path, present(keywordsOnly))
			code, text := refusalOf(t, response)
			if response.Code != http.StatusServiceUnavailable || code != "SEARCH_ITEMS_NOT_FILLED" || !strings.Contains(text, searchIndexesBuildingText) {
				t.Fatalf("GET %s?%s with %s missing answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED saying %q",
					path, present(keywordsOnly), missing, response.Code, response.Body, searchIndexesBuildingText)
			}
		}
	}
	requirePastSearches("with " + missing + " missing")

	built, err := w.database.BuildSearchIndexes(ctx)
	if err != nil || len(built) != 1 || built[0] != missing {
		t.Fatalf("the build built %q, %v; want %s alone", built, err, missing)
	}
	for _, path := range searchIndexPaths {
		for _, keywordsOnly := range []string{"true", "false"} {
			response := searchRequestOn(t, w.handler, path, present(keywordsOnly))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s?%s after the build answered %d %s; want 200", path, present(keywordsOnly), response.Code, response.Body)
			}
		}
	}
	if body := searchResponseOn(t, w.handler, "/api/v1/search", present("true")); len(body.Results) == 0 || body.Results[0].ID != w.issue {
		t.Fatalf("after the build, q=orrery answered %+v; want the issue %s first", body.Results, w.issue)
	}
	requirePastSearches("after the build")
}

// The background build (RunSearchIndexBuild) builds nothing while another session holds the
// build's key, says so, and tries again on its fixed interval: on a fake clock the test moves past
// one interval, it reads the catalog, finds the indexes still missing, tries the key again and finds
// it held again; once the key is free, the next interval's try builds every index, and the task
// ends. A search of the present answers 503 while the key holds the build off and 200 once the
// task has ended.
func TestTheBackgroundSearchIndexBuildTriesAgainUntilTheKeyIsFree(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "RIDXT", "Orrery calibration", "")
	ctx := context.Background()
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
		runSearchIndexBuildOn(taskCtx, fake, database, retry)
	}()
	query := url.Values{"q": {"orrery"}, "project": {"RIDXT"}, "keywords_only": {"true"}}.Encode()
	for try := 1; try <= 2; try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the background build's wait after its try %d, which the held key turned away", try), 1)
		select {
		case <-done:
			t.Fatalf("the task ended after try %d while the key was held; want it waiting to try again", try)
		default:
		}
		response := searchRequestOn(t, handler, "/api/v1/search", query)
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SEARCH_ITEMS_NOT_FILLED" {
			t.Fatalf("a search while the key holds the build off answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED", response.Code, response.Body)
		}
		if on := searchIndexCount(t, database); on != 0 {
			t.Fatalf("after try %d with the key held, %d search indexes are on search_items; want none", try, on)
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
	if body := searchResponse(t, handler, query); len(body.Results) != 1 {
		t.Fatalf("after the background build, q=orrery answered %+v; want the issue", body.Results)
	}
}

// Search readiness and the worker's synchronous drain are deployment bookkeeping even when
// requested by a viewer who sees no item. The drain must not lose hidden owners' queued updates,
// and the request store must still hide those owners. A process with its worker running skips it.
func TestSearchReadinessAndQueueDrainUseSystemBookkeeping(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	seedSearchItemsParent(t, database)
	served := directServer(deps)
	ctx := store.WithViewer(t.Context(), model.Viewer{AnyPrivate: true})
	if err := served.searchItemsReady(ctx); err != nil {
		t.Fatalf("read the fill's readiness: %v", err)
	}
	if err := served.searchIndexesReady(ctx); err != nil {
		t.Fatalf("read the indexes' readiness: %v", err)
	}
	if err := served.drainSearchItemsBeforeSearch(ctx); err != nil {
		t.Fatalf("drain the worker's queue for a viewer who sees no project: %v", err)
	}
	if rows := storedSearchItems(t, database, "where kind = 'issue' and id = $1", "SRCH-1"); len(rows) != 1 {
		t.Fatalf("the worker's drain stored %v, want SRCH-1 despite the caller's empty sight", rows)
	}
	var visible int
	if err := storetest.Request(t, database).Pool.QueryRow(ctx, "select count(*) from issues where key = 'SRCH-1'").Scan(&visible); err != nil {
		t.Fatal(err)
	}
	if visible != 0 {
		t.Errorf("the request store reads %d SRCH-1 rows, want none for this viewer", visible)
	}

	searchItemsCommit(t, database, "queue another issue", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "A later issue")})
	served.deps.SearchItemsWorkerRuns = true
	if err := served.drainSearchItemsBeforeSearch(ctx); err != nil {
		t.Fatalf("skip the drain while the process's worker runs: %v", err)
	}
	if rows := storedSearchItems(t, database, "where kind = 'issue' and id = $1", "SRCH-2"); len(rows) != 0 {
		t.Errorf("the search drained %v while its process's worker runs, want SRCH-2 left queued", rows)
	}
}

// searchIndexCount is how many of store.SearchIndexes the catalog holds on search_items, valid or
// not.
func searchIndexCount(t *testing.T, database *store.Store) int {
	t.Helper()
	names := make([]string, 0, len(store.SearchIndexes()))
	for _, index := range store.SearchIndexes() {
		names = append(names, index.Name)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass and c.relname = any($1::text[])`, names).Scan(&count); err != nil {
		t.Fatalf("count the search indexes on search_items: %v", err)
	}
	return count
}
