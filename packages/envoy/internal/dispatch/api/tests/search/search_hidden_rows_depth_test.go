//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	depthQuery    = "sextant"
	depthReadable = "A sextant reading noted in the long harbour log among many other plain words of the watch, entry %d."
	depthHidden   = "Sextant sextant sextant sextant sextant %s %d."
	depthChanged  = "Sextant sextant sextant sextant sextant sextant %s revised %d."
	depthReadings = 3
)

type depthOfLists struct {
	crowd     int
	reachable map[string]int
	past      int
}

var depthsOfLists = map[core.SearchKeywordListsForTest]depthOfLists{
	kindLists: {crowd: contracts.SearchKindDepth + 1, past: contracts.SearchKindDepth + 10,
		reachable: map[string]int{hiddenRowsWide: contracts.SearchKindDepth, hiddenRowsNarrow: contracts.SearchKindDepth}},
	oneList: {crowd: searchkit.SearchKeywordListScanForTest + 1, past: core.SearchKeywordListRows + 1,
		reachable: map[string]int{hiddenRowsWide: core.SearchKeywordListRows, hiddenRowsNarrow: contracts.SearchKindDepth}},
}

type depthWorld struct {
	side     string
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	deps     core.Deps
	readable []string
	hidden   map[string]bool
	crowd    map[string][]string
	paths    map[string]int
	lists    core.SearchKeywordListsForTest
	reader   depthReader
}

type depthReader struct {
	name     string
	wideRows int
	targets  func(query, suffix string) []depthTarget
}

var depthFullMember = depthReader{name: hiddenRowsReader, targets: depthTargets}

func (w *depthWorld) requireReached(t *testing.T, target depthTarget, answer depthAnswer, least int) {
	t.Helper()
	t.Logf("REACHED %s: %s as %s on %s: %s, want at least %d", w.side, target.target, w.reader.name, pathOf(w.lists, target.path), answer.rendering, least)
	if answer.reachable < least {
		t.Errorf("%s: %s reached %d rows, want at least %d: the fixture does not fill the depth, so it tests nothing", w.side, target.target, answer.reachable, least)
	}
}

func depthFilled(t *testing.T, key string, extra func(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps)) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: key, Fill: func(_ context.Context, database *store.Store) error {
		handler, deps, served, stop := testserver.NewStoppableTestServer(t, hiddenRowsServerOptions(t, database))
		defer stop()
		host := apitest.CreateInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
		for index := range depthReadings {
			apitest.CreateThreadComment(t, handler, host, map[string]any{"body": fmt.Sprintf(depthReadable, index+1)}, "alice")
		}
		apitest.CreateInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "")
		testserver.MakeProjectPrivate(t, database, deps, "PRIV")
		testserver.SeedMember(t, database, deps, hiddenRowsReader, "full", "")
		if extra != nil {
			extra(t, handler, database, deps)
		}
		testserver.AwaitBackgroundWrites(t, served)
		apitest.DrainSearchItems(t, context.Background(), database)
		return nil
	}}
}

func newDepthWorld(t *testing.T, side string, filled storetest.Filled, lists core.SearchKeywordListsForTest) *depthWorld {
	t.Helper()
	database := storetest.OpenFilled(t, filled)
	return depthWorldOn(t, side, database, testserver.TestServerOptions{}, lists)
}

func depthWorldOn(t *testing.T, side string, database *store.Store, options testserver.TestServerOptions, lists core.SearchKeywordListsForTest) *depthWorld {
	t.Helper()
	options.SearchOneKeywordList, options.SearchOneListRestricted = lists == oneList, lists == oneList
	options.Store, options.Embedder, options.SearchItemsWorkerRuns = database, hiddenRowsEmbedder{}, true
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, options)
	w := &depthWorld{side: side, handler: handler, database: database, served: served, deps: deps, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}, lists: lists, reader: depthFullMember}
	w.readable = w.comments(t, `select 'comment ' || id::text from comments where strpos(body, 'harbour log') > 0 order by id`)
	if len(w.readable) != depthReadings {
		t.Fatalf("%s holds %d readable comments, want %d", side, len(w.readable), depthReadings)
	}
	return w
}

func (w *depthWorld) comments(t *testing.T, query string, args ...any) []string {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %s: %v", w.side, query, err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %s: %v", w.side, query, err)
	}
	return items
}

func (w *depthWorld) host(t *testing.T, project string) string {
	t.Helper()
	var key string
	if err := w.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1 order by number limit 1`, project).Scan(&key); err != nil {
		t.Fatalf("%s: read %s's host issue: %v", w.side, project, err)
	}
	return key
}

func (w *depthWorld) postCrowd(t *testing.T, project, name string) []string {
	t.Helper()
	host := w.host(t, project)
	if w.lists == oneList {
		w.crowd[name] = seedDepthCrowd(t, w.database, host, name)
		return w.crowd[name]
	}
	crowd := make([]string, depthsOfLists[w.lists].crowd)
	for index := range crowd {
		crowd[index] = "comment " + apitest.CreateThreadComment(t, w.handler, host, map[string]any{"body": fmt.Sprintf(depthHidden, name, index+1)}, "alice").ID
	}
	w.crowd[name] = crowd
	return crowd
}

func seedDepthCrowd(t *testing.T, database *store.Store, host, name string) []string {
	t.Helper()
	count := depthsOfLists[oneList].crowd
	rows, err := database.Pool.Query(t.Context(), `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', format($2, $3::text, n) from generate_series(1, $4::int) n
		returning 'comment ' || id::text`, host, strings.ReplaceAll(depthHidden, "%d", "%s"), name, count)
	if err != nil {
		t.Fatalf("write %d comments on %s: %v", count, host, err)
	}
	crowd, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("write %d comments on %s: %v", count, host, err)
	}
	return crowd
}

func (w *depthWorld) requireCrowd(t *testing.T, project string) {
	t.Helper()
	var matching int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from search_items where project_key = $1 and search @@ plainto_tsquery('english', $2)`,
		project, depthQuery).Scan(&matching); err != nil || matching < depthsOfLists[w.lists].crowd {
		t.Errorf("%s: %d rows of %s match %q (error %v), want at least the %d that fill the first scan of the keyword list", w.side, matching, project, depthQuery, err, depthsOfLists[w.lists].crowd)
	}
}

func (w *depthWorld) changeCrowd(t *testing.T, name string) {
	t.Helper()
	if w.lists == oneList {
		apitest.SeedExec(t, w.database, "change the text of the crowd "+name, `
			update comments set body = format($1, $2::text, n)
			  from unnest($3::text[]) with ordinality changed(item, n) where 'comment ' || id::text = item`,
			strings.ReplaceAll(depthChanged, "%d", "%s"), name, w.crowd[name])
		return
	}
	for index, item := range w.crowd[name] {
		id := strings.SplitN(item, " ", 2)[1]
		apitest.WantStatus(t, w.side+": change "+item, apitest.DispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id,
			map[string]any{"body": fmt.Sprintf(depthChanged, name, index+1)}, "alice"), http.StatusOK)
	}
}

func (w *depthWorld) deleteCrowd(t *testing.T, items []string) {
	t.Helper()
	w.hide(items)
	if w.lists == oneList {
		apitest.SeedExec(t, w.database, "delete the crowd but its first comment, as the route deletes one", `
			update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = author
			 where 'comment ' || id::text = any($1::text[])`, items[1:])
		items = items[:1]
	}
	for _, item := range items {
		id := strings.SplitN(item, " ", 2)[1]
		apitest.WantStatus(t, w.side+": delete "+item, apitest.DispatchRequest(t, w.handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"), http.StatusOK)
	}
}

func (w *depthWorld) hide(items []string) {
	for _, item := range items {
		w.hidden[item] = true
	}
}

type depthAnswer struct {
	hits                []string
	total, reachable    int
	capped              bool
	degraded, rendering string
}

func (w *depthWorld) search(t *testing.T, target depthTarget) depthAnswer {
	t.Helper()
	what := w.side + ": GET " + target.target
	response := apitest.WantStatus(t, what, apitest.DispatchRequest(t, w.handler, http.MethodGet, target.target, nil, w.reader.name), http.StatusOK)
	var answer depthAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target.target, "/api/v2/") {
		page := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
		results, answer.total, answer.reachable, answer.capped, answer.degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		results, answer.total, answer.reachable, answer.capped, answer.degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	for _, result := range results {
		answer.hits = append(answer.hits, result.Kind+" "+result.ID)
	}
	answer.rendering = fmt.Sprintf("total=%d total_capped=%t reachable=%d degraded=%q", answer.total, answer.capped, answer.reachable, answer.degraded)
	path := searchReadPath(t, w.database, w.served, what, response)
	if want := pathOf(w.lists, target.path); path != want {
		t.Errorf("%s read its keywords on the path %q, want %q", what, path, want)
	}
	w.paths[path]++
	return answer
}

type depthTarget struct{ target, path string }

func depthTargets(query, suffix string) []depthTarget {
	var targets []depthTarget
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		every := fmt.Sprintf("%s?q=%s%s&limit=%d", route, query, suffix, apiMoveSearch.SearchMaxLimitForTest)
		targets = append(targets, depthTarget{every, hiddenRowsWide}, depthTarget{every + hiddenRowsSince(route), hiddenRowsNarrow})
	}
	return targets
}

type depthStep struct {
	name          string
	fixture, twin func(w *depthWorld, t *testing.T)
	below         bool
	crowds        []string
}

func runDepthWalk(t *testing.T, filled storetest.Filled, steps []depthStep, lists core.SearchKeywordListsForTest, reader depthReader) {
	testserver.WithMeaningVectorArms(t, func(t *testing.T, options testserver.TestServerOptions) {
		options.KeywordListWideRows = reader.wideRows
		fixture := depthWorldOn(t, "fixture", options.Store, options, lists)
		twinDatabase := storetest.OpenFilled(t, filled)
		if options.MeaningVectorArms {
			apitest.FillMeaningVectors(t, t.Context(), twinDatabase)
		}
		twin := depthWorldOn(t, "twin", twinDatabase, options, lists)
		fixture.reader, twin.reader = reader, reader
		compareDepthWalk(t, fixture, twin, steps)
	}, func(t *testing.T) *store.Store { return storetest.OpenFilled(t, filled) })
}

func compareDepthWalk(t *testing.T, fixture, twin *depthWorld, steps []depthStep) {
	t.Helper()
	targets := fixture.reader.targets(depthQuery, "&keywords_only=true")
	read := func(phase string, below bool) {
		t.Run(phase, func(t *testing.T) {
			var answered, wanted []depthAnswer
			onBothSides(t,
				func(t *testing.T) {
					for _, target := range targets {
						answered = append(answered, fixture.search(t, target))
					}
				},
				func(t *testing.T) {
					for _, target := range targets {
						wanted = append(wanted, twin.search(t, target))
					}
				})
			for index := range min(len(answered), len(wanted)) {
				target, got, want := targets[index], answered[index], wanted[index]
				for _, side := range []struct {
					w      *depthWorld
					answer depthAnswer
				}{{fixture, got}, {twin, want}} {
					for _, hit := range side.answer.hits {
						if side.w.hidden[hit] {
							t.Errorf("%s: %s answered %s, which the reader may not read", side.w.side, target.target, hit)
						}
					}
				}
				if got.total != want.total || got.capped != want.capped || got.degraded != want.degraded {
					t.Errorf("%s answered %s where the twin answered %s", target.target, got.rendering, want.rendering)
				}
				if !below {
					fixture.requireReached(t, target, got, depthsOfLists[fixture.lists].reachable[target.path])
					twin.requireReached(t, target, want, depthsOfLists[twin.lists].reachable[target.path])
					continue
				}
				readable := slices.Sorted(slices.Values(fixture.readable))
				if hits := slices.Sorted(slices.Values(got.hits)); !slices.Equal(hits, readable) || got.reachable != want.reachable || got.reachable != len(readable) {
					t.Errorf("%s answered %v, %s, below the depth; want the readable comments %v and reachable %d, the twin's %s",
						target.target, hits, got.rendering, readable, len(readable), want.rendering)
				}
				if hits := slices.Sorted(slices.Values(want.hits)); !slices.Equal(hits, readable) {
					t.Errorf("the twin's %s answered %v, want the readable comments %v", target.target, hits, readable)
				}
			}
		})
	}
	onBoth := func(what string, run func(t *testing.T, w *depthWorld)) {
		if !t.Run(what, func(t *testing.T) {
			onBothSides(t, func(t *testing.T) { run(t, fixture) }, func(t *testing.T) { run(t, twin) })
		}) {
			t.FailNow()
		}
	}
	below := false
	for _, step := range steps {
		onBoth(step.name, func(t *testing.T, w *depthWorld) {
			write := step.fixture
			if w == twin {
				write = step.twin
			}
			if write != nil {
				write(w, t)
			}
			testserver.AwaitBackgroundWrites(t, w.served)
		})
		below = below || step.below
		read(step.name+", before the search items worker takes it", below)
		onBoth(step.name+", the search items worker takes it", func(t *testing.T, w *depthWorld) {
			apitest.DrainSearchItems(t, t.Context(), w.database)
			if w == fixture {
				for _, project := range step.crowds {
					w.requireCrowd(t, project)
				}
			}
		})
		read(step.name+", after the search items worker takes it", below)
		if below && fixture.lists == oneList {
			onBoth(step.name+", the indexes are written out", func(t *testing.T, w *depthWorld) { spillSearchIndexes(t, w.database) })
			read(step.name+", after the indexes are written out", below)
		}
	}
	requireBothPathsOf(t, "the fixture's searches", fixture.paths, fixture.lists)
}

// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth holds the depth of each kind's keyword list to the
// rows its reader may read, with a crowd of strong rows that reader may not read of another
// project, and as many of a project taken away, beside depthReadings weak readable comments: the
// readable comments and reachable are the twin's, and the readable comments themselves, at each
// step at which the comment kind holds fewer readable matches than its depth, and total and
// total_capped are the twin's at every step, before the search items worker takes each step and
// after. REVK's crowd is readable until the step that makes REVK private, which the twin deletes
// through the route at that step; PRIV's crowd is written on the fixture, changed and deleted.
//
// Each path scans each kind through an index of its own and applies the reader's access in that
// scan, so every read of this test, of TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepth
// and of TestACrowdMadeReadableFillsAKindsKeywordDepth runs on both: bob's search of every project
// on the wide path and his search of the items updated since 2000 on the narrow one, each asserting
// the path its record names, and each test fails unless its searches read both.
func TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	hiddenRowsTakeNoPlaceInTheKeywordDepth(t, kindLists)
}

// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepthOnTheOneKeywordList walks the same steps with
// DISPATCH_SEARCH_KEYWORD_LIST=one, beside a crowd larger than the first scan of the one list. Where
// fewer rows match than the list holds, the reads run once more with the indexes written out: before
// that the rows are noted in search_items_unwritten, so the read finds them without the scan, and only
// after it does the scan alone keep the crowd out.
func TestHiddenRowsTakeNoPlaceInAKindsKeywordDepthOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	hiddenRowsTakeNoPlaceInTheKeywordDepth(t, oneList)
}

func hiddenRowsTakeNoPlaceInTheKeywordDepth(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	crowd := depthsOfLists[lists].crowd
	filled := depthFilled(t, fmt.Sprintf("the depth fixture with REVK's readable crowd of %d (TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth)", crowd),
		func(t *testing.T, handler http.Handler, database *store.Store, _ core.Deps) {
			relay := apitest.CreateInteractionIssue(t, handler, "REVK", hiddenRowsRelayTitle, "").Key
			if lists == oneList {
				seedDepthCrowd(t, database, relay, "relay")
				return
			}
			for index := range crowd {
				apitest.CreateThreadComment(t, handler, relay, map[string]any{"body": fmt.Sprintf(depthHidden, "relay", index+1)}, "alice")
			}
		})
	relayCrowd := func(w *depthWorld, t *testing.T) []string {
		return w.comments(t, `select 'comment ' || c.id::text from comments c join issues i on i.key = c.issue_key where i.project_key = 'REVK' and strpos(c.body, 'relay') > 0`)
	}
	runDepthWalk(t, filled, []depthStep{
		{name: "add PRIV's crowd", crowds: []string{"PRIV", "REVK"}, fixture: func(w *depthWorld, t *testing.T) {
			w.hide(w.postCrowd(t, "PRIV", "private"))
		}},
		{name: "change their text", crowds: []string{"PRIV", "REVK"}, fixture: func(w *depthWorld, t *testing.T) {
			w.changeCrowd(t, "private")
		}},
		{name: "take REVK away from the reader", below: true, crowds: []string{"PRIV", "REVK"},
			fixture: func(w *depthWorld, t *testing.T) {
				testserver.MakeProjectPrivate(t, w.database, w.deps, "REVK")
				w.hide(relayCrowd(w, t))
			},
			twin: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, relayCrowd(w, t)) }},
		{name: "delete PRIV's crowd", crowds: []string{"REVK"}, fixture: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, w.crowd["private"]) }},
	}, lists, depthFullMember)
}

// TestACrowdMadeReadableFillsAKindsKeywordDepth is the control of
// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth: PRIV's crowd, made readable on a copy, is counted
// and fills the depth, and no weak readable comment is on the first page beside it.
func TestACrowdMadeReadableFillsAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	aCrowdMadeReadableFillsTheKeywordDepth(t, kindLists)
}

// TestACrowdMadeReadableFillsAKindsKeywordDepthOnTheOneKeywordList is the control of
// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepthOnTheOneKeywordList.
func TestACrowdMadeReadableFillsAKindsKeywordDepthOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aCrowdMadeReadableFillsTheKeywordDepth(t, oneList)
}

func aCrowdMadeReadableFillsTheKeywordDepth(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	depth := depthsOfLists[lists]
	w := newDepthWorld(t, "control", depthFilled(t, "the depth fixture (TestACrowdMadeReadableFillsAKindsKeywordDepth)", nil), lists)
	w.postCrowd(t, "PRIV", "private")
	apitest.AccessWrite(t, w.database, "make PRIV public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	testserver.AwaitBackgroundWrites(t, w.served)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
		answer := w.search(t, target)
		if want := min(depthReadings+depth.crowd, decidedSearchCountCap); answer.total != want || answer.reachable != depth.reachable[target.path] {
			t.Errorf("%s answered %s once the crowd is readable, want total %d and reachable %d", target.target, answer.rendering, want, depth.reachable[target.path])
		}
		for _, item := range w.readable {
			if slices.Contains(answer.hits, item) {
				t.Errorf("%s answered the weak readable comment %s on its first page beside %d stronger crowd comments: the crowd does not match the query more strongly", target.target, item, depth.crowd)
			}
		}
	}
	requireBothPathsOf(t, "the control's searches", w.paths, lists)
}

// TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepth deletes a readable crowd that fills
// the depth through the route, and holds each read to the weak readable comments alone, before the
// search items worker takes the deletes and after.
func TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	rowsDeletedWhileReadableTakeNoPlace(t, kindLists)
}

// TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepthOnTheOneKeywordList deletes a crowd
// larger than the first scan of the one list, with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepthOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	rowsDeletedWhileReadableTakeNoPlace(t, oneList)
}

func rowsDeletedWhileReadableTakeNoPlace(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	depth := depthsOfLists[lists]
	options := hiddenRowsServerOptions(t, storetest.Open(t))
	options.SearchOneKeywordList, options.SearchOneListRestricted = lists == oneList, lists == oneList
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	w := &depthWorld{side: "fixture", handler: handler, database: database, served: served, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}, lists: lists, reader: depthFullMember}
	host := apitest.CreateInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	for index := range depthReadings {
		w.readable = append(w.readable, "comment "+apitest.CreateThreadComment(t, handler, host, map[string]any{"body": fmt.Sprintf(depthReadable, index+1)}, "alice").ID)
	}
	w.postCrowd(t, "HOME", "withdrawn")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	readable := slices.Sorted(slices.Values(w.readable))
	for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
		if crowded, want := w.search(t, target), min(depthReadings+depth.crowd, decidedSearchCountCap); crowded.total != want || crowded.reachable != depth.reachable[target.path] {
			t.Fatalf("%s answered %s before the deletes, want total %d and reachable %d: the readable crowd fills the depth", target.target, crowded.rendering, want, depth.reachable[target.path])
		}
	}
	w.deleteCrowd(t, w.crowd["withdrawn"])
	testserver.AwaitBackgroundWrites(t, served)
	for _, phase := range []string{"before the search items worker takes the deletes", "after it takes them"} {
		if phase != "before the search items worker takes the deletes" {
			apitest.DrainSearchItems(t, t.Context(), database)
		}
		for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
			answer := w.search(t, target)
			if hits := slices.Sorted(slices.Values(answer.hits)); !slices.Equal(hits, readable) || answer.total != depthReadings ||
				answer.reachable != depthReadings || answer.capped {
				t.Errorf("%s, %s answered %v, %s; want the readable comments %v alone, total and reachable %d", phase, target.target, hits, answer.rendering, readable, depthReadings)
			}
		}
	}
	requireBothPathsOf(t, "the fixture's searches", w.paths, lists)
}

func pastDepthFilled(t *testing.T, pastDepthReadable int) storetest.Filled {
	t.Helper()
	return depthFilled(t, fmt.Sprintf("the past-depth fixture of twice %d issues (TestHiddenRowsChangeNoCountPastAKindsKeywordDepth)", pastDepthReadable),
		func(t *testing.T, _ http.Handler, database *store.Store, _ core.Deps) {
			apitest.SeedExec(t, database, "HOME's issues whose titles hold the word", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'HOME-' || (1000 + n), 'HOME', 1000 + n, 'Lighthouse lantern ' || n, '{"kind":"user","id":"alice"}', 'L' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			apitest.SeedExec(t, database, "HOME's issues whose specs alone hold the word", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'HOME-' || (3000 + n), 'HOME', 3000 + n, 'Harbour survey ' || n, '{"kind":"user","id":"alice"}', 'S' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			apitest.SeedExec(t, database, "their specs", `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select 'HOME-' || (3000 + n), 'HOME', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			apitest.SeedExec(t, database, "their specs' versions", `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select a.id, 1, 'The keeper''s log of the lighthouse, entry ' || a.issue_key || '.', '[]'
				  from artifacts a where a.project_key = 'HOME' and a.slug = 'spec' and split_part(a.issue_key, '-', 2)::int > 3000`)
		})
}

// TestHiddenRowsChangeNoCountPastAKindsKeywordDepth holds the counts of a search whose issue kind
// holds more readable matches than its depth, in its titles and in its bodies apart, to the twin's
// while issues of PRIV matching the word more strongly are added and changed. Each read names none
// of them, and total and total_capped are the twin's, before the search items worker takes each step and after, on the
// wide path and on the narrow one, each read asserting the path its record names; past the depth,
// which readable hits it reaches may follow word statistics, so the hits and reachable are not
// held.
func TestHiddenRowsChangeNoCountPastAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	hiddenRowsChangeNoCountPastTheKeywordDepth(t, kindLists)
}

// TestHiddenRowsChangeNoCountPastAKindsKeywordDepthOnTheOneKeywordList holds the same counts with
// DISPATCH_SEARCH_KEYWORD_LIST=one, where more issues match than the one list holds.
func TestHiddenRowsChangeNoCountPastAKindsKeywordDepthOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	hiddenRowsChangeNoCountPastTheKeywordDepth(t, oneList)
}

func hiddenRowsChangeNoCountPastTheKeywordDepth(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	pastDepthReadable := depthsOfLists[lists].past
	filled := pastDepthFilled(t, pastDepthReadable)
	hiddenRowsChangeNoCountOf(t, newDepthWorld(t, "fixture", filled, lists), newDepthWorld(t, "twin", filled, lists), lists)
}

func hiddenRowsChangeNoCountOf(t *testing.T, fixture, twin *depthWorld, lists core.SearchKeywordListsForTest) {
	t.Helper()
	pastDepthReadable := depthsOfLists[lists].past
	const hiddenIssues = 30
	steps := []struct {
		name  string
		write func(t *testing.T)
	}{
		{"add issues of PRIV", func(t *testing.T) {
			apitest.SeedExec(t, fixture.database, "PRIV's issues", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'PRIV-' || (1000 + n), 'PRIV', 1000 + n, 'Concealed lighthouse lighthouse lighthouse ' || n, '{"kind":"user","id":"alice"}', 'P' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, hiddenIssues)
			for index := range hiddenIssues {
				fixture.hidden[fmt.Sprintf("issue PRIV-%d", 1001+index)] = true
			}
		}},
		{"change their text", func(t *testing.T) {
			apitest.SeedExec(t, fixture.database, "the hidden issues, retitled",
				`update issues set title = title || ' lighthouse revised' where project_key = 'PRIV' and number > 1000`)
		}},
	}
	for _, step := range steps {
		step.write(t)
		for _, phase := range []string{"before the search items worker takes it", "after the search items worker takes it"} {
			if phase != "before the search items worker takes it" {
				apitest.DrainSearchItems(t, t.Context(), fixture.database)
				apitest.DrainSearchItems(t, t.Context(), twin.database)
			}
			t.Run(step.name+", "+phase, func(t *testing.T) {
				for _, target := range fixture.reader.targets("lighthouse", "&keywords_only=true") {
					got, want := fixture.search(t, target), twin.search(t, target)
					least := depthsOfLists[lists].reachable[target.path]
					if target.path == hiddenRowsNarrow {
						least *= 2
					}
					fixture.requireReached(t, target, got, least)
					twin.requireReached(t, target, want, least)
					t.Logf("FIRST_PAGE the same as the twin's: %t; reachable %d, the twin's %d", slices.Equal(got.hits, want.hits), got.reachable, want.reachable)
					for _, hit := range got.hits {
						if fixture.hidden[hit] {
							t.Errorf("%s answered %s, which the reader may not read", target.target, hit)
						}
					}
					if got.total != want.total || got.capped != want.capped || got.degraded != want.degraded {
						t.Errorf("%s answered %s where the twin answered %s", target.target, got.rendering, want.rendering)
					}
					if want.total < 2*pastDepthReadable {
						t.Errorf("the twin's %s answered %s, want a total of at least %d: the fixture must hold more readable matches than the depth", target.target, want.rendering, 2*pastDepthReadable)
					}
				}
			})
		}
	}
	requireBothPathsOf(t, "the fixture's searches", fixture.paths, lists)
}

const capReadable = decidedSearchCountCap

// TestTheCountCapCountsOnlyRowsItsReaderMayRead holds the capped count to the rows its reader may
// read: with exactly capReadable messages bob may read that hold the word, beside more than
// capReadable+1 that he may not, in PRIV, every route answers total
// capReadable and total_capped false, keywords_only and with its meaning arms; with one more
// readable match it answers total_capped true. A count that read capReadable+1 rows and then
// applied access would answer total_capped true at the first count. The count is one statement on
// either path of the keyword read (searchParameters.bm25Count, over the GIN index
// search_items_search), so the path does not change what this holds; each search still runs on
// both, asserting the path its record names, so that a count a later change splits by path is held
// on each.
func TestTheCountCapCountsOnlyRowsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, theCountCapCountsOnlyRowsItsReaderMayRead(kindLists))
}

// TestTheCountCapCountsOnlyRowsItsReaderMayReadOnTheOneKeywordList holds the capped count with
// DISPATCH_SEARCH_KEYWORD_LIST=one, where the wide read counts the rows of its own scan and a search
// on the narrow path sends a count of its own.
func TestTheCountCapCountsOnlyRowsItsReaderMayReadOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, theCountCapCountsOnlyRowsItsReaderMayRead(oneList))
}

func theCountCapCountsOnlyRowsItsReaderMayRead(lists core.SearchKeywordListsForTest) func(*testing.T, testserver.TestServerOptions) {
	return func(t *testing.T, options testserver.TestServerOptions) {
		options.SearchOneKeywordList, options.SearchOneListRestricted = lists == oneList, lists == oneList
		requireTheCountCapOfReadableRows(t, options, lists)
	}
}

func requireTheCountCapOfReadableRows(t *testing.T, options testserver.TestServerOptions, lists core.SearchKeywordListsForTest) {
	t.Helper()
	requireTheCountCapOf(t, options, lists, depthFullMember)
}

func requireTheCountCapOf(t *testing.T, options testserver.TestServerOptions, lists core.SearchKeywordListsForTest, reader depthReader) {
	t.Helper()
	options.KeywordListWideRows = reader.wideRows
	options.Embedder = hiddenRowsEmbedder{}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	w := &depthWorld{side: "the cap fixture", handler: handler, database: database, served: served, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}, lists: lists, reader: depthFullMember}
	host := apitest.CreateInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	private := apitest.CreateInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "").Key
	testserver.MakeProjectPrivate(t, database, deps, "PRIV")
	testserver.SeedMember(t, database, deps, hiddenRowsReader, "full", "")
	if reader.name != hiddenRowsReader {
		testserver.SeedMember(t, database, deps, reader.name, "restricted", "HOME")
	}
	w.reader = reader
	seedSextantMessagesBySQL(t, database, host, capReadable)
	seedSextantMessagesBySQL(t, database, private, capReadable+2)
	apitest.DrainThenAnalyze(t, t.Context(), database, "analyze search_items")
	check := func(state string, capped bool) {
		t.Helper()
		for _, target := range append(w.reader.targets("sextant", "&keywords_only=true"), w.reader.targets("sextant", "")...) {
			got := w.search(t, target)
			w.requireReached(t, target, got, depthsOfLists[lists].reachable[target.path])
			if got.total != capReadable || got.capped != capped {
				t.Errorf("%s, %s answered %s, want total %d and total_capped %t", state, target.target, got.rendering, capReadable, capped)
			}
		}
	}
	check(fmt.Sprintf("with %d readable matches beside %d bob may not read", capReadable, capReadable+2), false)
	seedSextantMessagesBySQL(t, database, host, 1)
	apitest.DrainSearchItems(t, t.Context(), database)
	check(fmt.Sprintf("with %d readable matches", capReadable+1), true)
	requireBothPathsOf(t, "the cap fixture's searches", w.paths, lists)
}
