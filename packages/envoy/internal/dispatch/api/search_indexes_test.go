package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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

// The search paths a search of the present answers on while an index it reads is missing, and the
// ones that take a past time (as_of), which /api/v2/search-results does not declare.
var (
	searchIndexPaths     = []string{"/api/v1/search", "/api/v2/search-results"}
	searchIndexPastPaths = []string{"/api/v1/search", "/api/v1/search/results"}
)

// searchIndexAnswer is a search's answer on either version: /api/v1 names its hits results and
// /api/v2 names them items, and both carry degraded.
type searchIndexAnswer struct {
	Results  []displaymodel.SearchResult `json:"results"`
	Items    []displaymodel.SearchResult `json:"items"`
	Degraded string                      `json:"degraded"`
}

// has is whether the answer holds the hit of kind and id.
func (a searchIndexAnswer) has(kind, id string) bool {
	return slices.ContainsFunc(append(a.Results, a.Items...), func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id })
}

// searchIndexWorld is a world whose project holds an issue titled and specified with orrery and a
// comment on it that holds orrery too, so a search for orrery finds an issue and a comment, each
// through its own kind's index, and the past time cut, up to which the text versions are filled.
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

// query is the query string of a search of the project for q, with keywords_only as given.
func (w searchIndexWorld) query(q, keywordsOnly string) string {
	return url.Values{"q": {q}, "project": {w.project}, "keywords_only": {keywordsOnly}}.Encode()
}

// requireAnswersFrom holds every search of the present to answer from the indexes built holds
// (each index's name, true where it is built and valid), as searchIndexesValid reads them: 200 on
// both versions, with and without keywords_only. A keywords_only search, which no meaning mark
// can reach, is marked indexes_building unless every index is built. It finds the issue once its
// own bm25 index is built, or by its title once the three name indexes are, and the comment once
// the comments' bm25 index is; and a query of conditions alone (`the -ferry`) answers the issue
// once the btree index of each kind's newest items is built.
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
		for _, keywordsOnly := range []string{"true", "false"} {
			response := searchRequestOn(t, w.handler, path, w.query("orrery", keywordsOnly))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s?%s answered %d %s; want 200, from the indexes that are built", state, path, w.query("orrery", keywordsOnly), response.Code, response.Body)
			}
			if keywordsOnly == "false" {
				continue
			}
			answer := decodeBody[searchIndexAnswer](t, response)
			if answer.Degraded != mark {
				t.Fatalf("%s: GET %s?%s answered degraded %q; want %q", state, path, w.query("orrery", keywordsOnly), answer.Degraded, mark)
			}
			if answer.has("issue", w.issue) != wantIssue || answer.has("comment", w.comment) != wantComment {
				t.Fatalf("%s: GET %s?%s answered %+v; want the issue %s %t and the comment %s %t",
					state, path, w.query("orrery", keywordsOnly), append(answer.Results, answer.Items...), w.issue, wantIssue, w.comment, wantComment)
			}
		}
	}
	conditions := decodeBody[searchIndexAnswer](t, searchRequestOn(t, w.handler, "/api/v1/search", w.query("the -ferry", "true")))
	if want := built["search_items_kind_written_at"]; conditions.has("issue", w.issue) != want || conditions.Degraded != mark {
		t.Fatalf("%s: a query of conditions alone answered %+v, degraded %q; want the issue %s %t, degraded %q",
			state, conditions.Results, conditions.Degraded, w.issue, want, mark)
	}
}

// requirePastSearches holds a search at the world's past time to answer 200 on every path that
// takes one, with and without keywords_only, since a search at a past time reads no search index.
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

// dropSearchIndex drops the search index name from search_items.
func dropSearchIndex(t *testing.T, database *store.Store, name string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "drop index "+name); err != nil {
		t.Fatalf("drop %s: %v", name, err)
	}
}

// buildSearchIndex builds index on search_items with its own statement.
func buildSearchIndex(t *testing.T, database *store.Store, index store.SearchIndex) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), index.Statement); err != nil {
		t.Fatalf("build %s: %v", index.Name, err)
	}
}

// A search of the present reads the bm25, GIN and btree indexes of search_items, which a boot on a
// large table builds in the background while it serves (cmd/dispatch's buildSearchIndexesAtBoot),
// as after the deploy of 2026-12-12 that added them, when every search of the present refused with
// 503 SEARCH_ITEMS_NOT_FILLED for the whole build. The test drops every one of them and builds them
// one at a time in the build's own order (store.SearchIndexes), and before each build and after the
// last a search of the present answers from the indexes built so far (requireAnswersFrom), marked
// indexes_building until the last is built. A search at a past time reads none of them and answers
// 200 throughout.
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

// With any one of the search indexes missing and every other built, as when one build failed and
// left its index INVALID for the next try to build again, a search of the present answers from the
// others (requireAnswersFrom): the issue through its title or its own bm25 index, whichever is
// there, the comment once its own index is, the scores of every candidate on its own kind's index
// while search_items_bm25 is missing, and no count while search_items_search is.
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
		buildSearchIndex(t, w.database, missing)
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
	if body := searchResponse(t, handler, query); len(body.Results) != 1 {
		t.Fatalf("after the background build, q=orrery answered %+v; want the issue", body.Results)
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
