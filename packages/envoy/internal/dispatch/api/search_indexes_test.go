package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
}

func newSearchIndexWorld(t *testing.T, project string) searchIndexWorld {
	t.Helper()
	w := newSearchAtCutWorld(t, project, "Orrery calibration", "The orrery's gears and the orrery's case.")
	comment := w.comment(t, "The orrery needs oiling before the demonstration.")
	cut := w.cut(t)
	w.fill(t, cut)
	return searchIndexWorld{searchAtCutWorld: w, project: project, comment: comment, cut: cut}
}

func (w searchIndexWorld) query(q, keywordsOnly string) string {
	return url.Values{"q": {q}, "project": {w.project}, "keywords_only": {keywordsOnly}}.Encode()
}

func (w searchIndexWorld) requireAnswersFrom(t *testing.T, built map[string]bool, state string) {
	t.Helper()
	complete := len(built) == len(store.SearchIndexes())
	for _, index := range store.SearchIndexes() {
		complete = complete && built[index.Name]
	}
	mark := contracts.SearchDegradedIndexesBuilding
	if complete {
		mark = ""
	}
	names := built["search_items_name_bm25"] && built["search_items_name_bm25_issue"] && built["search_items_name_bm25_document"]
	wantIssue, wantComment := built["search_items_bm25_issue"] || names, built["search_items_bm25_comment"]
	for _, path := range searchIndexPaths {
		for _, kind := range []string{"", "comment", "issue"} {
			for _, keywordsOnly := range []string{"true", "false"} {
				query := w.query("orrery", keywordsOnly)
				if kind != "" {
					query += "&kind=" + kind
				}
				response := searchRequestOn(t, w.handler, path, query)
				if response.Code != http.StatusOK {
					t.Fatalf("%s: GET %s?%s answered %d %s; want 200", state, path, query, response.Code, response.Body)
				}
				if keywordsOnly == "false" {
					continue
				}
				answer := decodeBody[searchIndexAnswer](t, response)
				if answer.Degraded != mark || answer.has("issue", w.issue) != (wantIssue && kind != "comment") ||
					answer.has("comment", w.comment) != (wantComment && kind != "issue") {
					t.Fatalf("%s: GET %s?%s answered %+v; want issue %t, comment %t, degraded %q",
						state, path, query, answer, wantIssue && kind != "comment", wantComment && kind != "issue", mark)
				}
			}
		}
	}
	conditions := decodeBody[searchIndexAnswer](t, searchRequestOn(t, w.handler, "/api/v1/search", w.query("the -ferry", "true")))
	if want := built[searchBM25NewestIndex]; conditions.has("issue", w.issue) != want || conditions.Degraded != mark {
		t.Fatalf("%s: a query of conditions alone answered %+v, degraded %q; want the issue %s %t, degraded %q",
			state, conditions.Results, conditions.Degraded, w.issue, want, mark)
	}
}

func (w searchIndexWorld) requirePastSearches(t *testing.T, state string) {
	t.Helper()
	for _, path := range searchIndexPastPaths {
		for _, keywordsOnly := range []string{"true", "false"} {
			target := withAsOf(t, path+"?"+w.query("orrery", keywordsOnly), w.cut)
			if response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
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

func TestASearchOfThePresentAnswersWhileItsSearchIndexesAreBuilt(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXB")
	indexes := store.SearchIndexes()
	for _, index := range indexes {
		dropSearchIndex(t, w.database, index.Name)
	}
	w.requirePastSearches(t, "with every search index missing")
	built := map[string]bool{}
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

func TestASearchOfThePresentAnswersWithAnyOneSearchIndexMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXO")
	for _, missing := range store.SearchIndexes() {
		dropSearchIndex(t, w.database, missing.Name)
		built := map[string]bool{}
		for _, index := range store.SearchIndexes() {
			if index != missing {
				built[index.Name] = true
			}
		}
		w.requireAnswersFrom(t, built, "with "+missing.Name+" alone missing")
		if missing.Name == searchBM25CountIndex {
			answer := searchResponseOn(t, w.handler, "/api/v1/search", w.query("orrery", "true"))
			if answer.Total != answer.Reachable || answer.Total != len(answer.Results) || answer.TotalCapped {
				t.Fatalf("missing GIN: total=%d reachable=%d hits=%d capped=%t", answer.Total, answer.Reachable, len(answer.Results), answer.TotalCapped)
			}
		}
		buildSearchIndex(t, w.database, missing)
	}
}

func TestMissingGINCountsOnlyReachableHits(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXL")
	for range contracts.SearchKindDepth {
		w.searchAtCutWorld.comment(t, "Orrery calibration")
	}
	dropSearchIndex(t, w.database, searchBM25CountIndex)
	query := w.query("orrery", "true") + "&kind=comment&limit=1"
	answer := searchResponseOn(t, w.handler, "/api/v1/search", query)
	if answer.Total != contracts.SearchKindDepth || answer.Reachable != contracts.SearchKindDepth || answer.TotalCapped {
		t.Fatalf("missing GIN: total=%d reachable=%d capped=%t; want %d reachable hits", answer.Total, answer.Reachable, answer.TotalCapped, contracts.SearchKindDepth)
	}
}

func TestMissingGINCountsFusedHitsOnce(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXC")
	dropSearchIndex(t, w.database, searchBM25CountIndex)
	ctx := context.Background()
	if err := w.served.drainSearchItemsBeforeSearch(ctx); err != nil {
		t.Fatal(err)
	}
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := w.served.runKeywordSearch(withHeldViewer(ctx, everyProjectViewer), searchParameters{
		text: w.issue + " -calibration", project: "RIDXC", ownKeys: []string{w.issue},
		limit: 20, viewer: everyProjectViewer, missingIndexes: missing,
	}, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Results) != 1 || answer.Results[0].ID != w.issue ||
		answer.Total != 1 || answer.Reachable != 1 || answer.TotalCapped {
		t.Fatalf("named issue with excluded word: %+v; want one reachable hit counted once", answer)
	}
}

func TestMissingIndexIsRecorded(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXR")
	dropSearchIndex(t, w.database, searchBM25CountIndex)
	response := searchRequestOn(t, w.handler, "/api/v1/search", w.query("orrery", "true"))
	id := searchIDOf(t, "search with missing index", response)
	awaitBackgroundWrites(t, w.served)
	record := oneSearchRecord(t, w.database, "id = $1::uuid", id)
	if !slices.ContainsFunc(record.Steps, func(step searchStep) bool {
		return step.Name == "search_indexes" && step.Outcome == contracts.SearchDegradedIndexesBuilding
	}) {
		t.Fatalf("search record steps %+v do not identify the missing index", record.Steps)
	}
}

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
		if response.Code != http.StatusOK {
			t.Fatalf("a search while the key holds the build off answered %d %s; want 200 marked %s", response.Code, response.Body, contracts.SearchDegradedIndexesBuilding)
		}
		if answer := decodeBody[searchIndexAnswer](t, response); answer.Degraded != contracts.SearchDegradedIndexesBuilding || len(answer.Results) != 0 {
			t.Fatalf("a search while the key holds the build off answered %+v, degraded %q; want no hit, marked %s", answer.Results, answer.Degraded, contracts.SearchDegradedIndexesBuilding)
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
	if body := searchResponse(t, handler, query); len(body.Results) != 1 || body.Degraded != "" {
		t.Fatalf("after the background build, q=orrery answered %+v, degraded %q; want the issue, unmarked", body.Results, body.Degraded)
	}
}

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
