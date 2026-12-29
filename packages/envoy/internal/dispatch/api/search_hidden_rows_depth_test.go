package api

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
	depthCrowd    = contracts.SearchKindDepth + 1
)

type depthWorld struct {
	side     string
	handler  http.Handler
	database *store.Store
	served   *server
	deps     Deps
	readable []string
	hidden   map[string]bool
	crowd    map[string][]string
	paths    map[string]int
}

func depthFilled(t *testing.T, key string, extra func(t *testing.T, handler http.Handler, database *store.Store, deps Deps)) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: key, Fill: func(_ context.Context, database *store.Store) error {
		handler, deps, served, stop := newStoppableTestServer(t, hiddenRowsServerOptions(t, database))
		defer stop()
		host := createInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
		for index := range depthReadings {
			createThreadComment(t, handler, host, map[string]any{"body": fmt.Sprintf(depthReadable, index+1)}, "alice")
		}
		createInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "")
		makeProjectPrivate(t, database, deps, "PRIV")
		seedMember(t, database, deps, hiddenRowsReader, "full", "")
		if extra != nil {
			extra(t, handler, database, deps)
		}
		awaitBackgroundWrites(t, served)
		drainSearchItems(t, context.Background(), database)
		return nil
	}}
}

func newDepthWorld(t *testing.T, side string, filled storetest.Filled) *depthWorld {
	t.Helper()
	database := storetest.OpenFilled(t, filled)
	return depthWorldOn(t, side, database, testServerOptions{})
}

func depthWorldOn(t *testing.T, side string, database *store.Store, options testServerOptions) *depthWorld {
	t.Helper()
	options.store, options.embedder, options.searchItemsWorkerRuns = database, hiddenRowsEmbedder{}, true
	handler, _, deps, served := newRegisteredTestServer(t, options)
	w := &depthWorld{side: side, handler: handler, database: database, served: served, deps: deps, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}}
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
	crowd := make([]string, depthCrowd)
	for index := range crowd {
		crowd[index] = "comment " + createThreadComment(t, w.handler, host, map[string]any{"body": fmt.Sprintf(depthHidden, name, index+1)}, "alice").ID
	}
	w.crowd[name] = crowd
	return crowd
}

func (w *depthWorld) changeCrowd(t *testing.T, name string) {
	t.Helper()
	for index, item := range w.crowd[name] {
		id := strings.SplitN(item, " ", 2)[1]
		wantStatus(t, w.side+": change "+item, dispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id,
			map[string]any{"body": fmt.Sprintf(depthChanged, name, index+1)}, "alice"), http.StatusOK)
	}
}

func (w *depthWorld) deleteCrowd(t *testing.T, items []string) {
	t.Helper()
	for _, item := range items {
		id := strings.SplitN(item, " ", 2)[1]
		wantStatus(t, w.side+": delete "+item, dispatchRequest(t, w.handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"), http.StatusOK)
		w.hidden[item] = true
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
	response := wantStatus(t, what, dispatchRequest(t, w.handler, http.MethodGet, target.target, nil, hiddenRowsReader), http.StatusOK)
	var answer depthAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target.target, "/api/v2/") {
		page := decodeBody[searchResultsV2](t, response)
		results, answer.total, answer.reachable, answer.capped, answer.degraded = page.Items, page.Total, page.Reachable, page.TotalCapped, page.Degraded
	} else {
		found := decodeBody[displaymodel.SearchResponse](t, response)
		results, answer.total, answer.reachable, answer.capped, answer.degraded = found.Results, found.Total, found.Reachable, found.TotalCapped, found.Degraded
	}
	for _, result := range results {
		answer.hits = append(answer.hits, result.Kind+" "+result.ID)
	}
	answer.rendering = fmt.Sprintf("total=%d total_capped=%t reachable=%d degraded=%q", answer.total, answer.capped, answer.reachable, answer.degraded)
	path := searchReadPath(t, w.database, w.served, what, response)
	if path != target.path {
		t.Errorf("%s read its keywords on the path %q, want %q", what, path, target.path)
	}
	w.paths[path]++
	return answer
}

type depthTarget struct{ target, path string }

func depthTargets(query, suffix string) []depthTarget {
	var targets []depthTarget
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		every := fmt.Sprintf("%s?q=%s%s&limit=%d", route, query, suffix, searchMaxLimit)
		targets = append(targets, depthTarget{every, hiddenRowsWide}, depthTarget{every + hiddenRowsSince(route), hiddenRowsNarrow})
	}
	return targets
}

type depthStep struct {
	name          string
	fixture, twin func(w *depthWorld, t *testing.T)
	below         bool
}

func runDepthWalk(t *testing.T, filled storetest.Filled, steps []depthStep) {
	withMeaningVectorArms(t, func(t *testing.T, options testServerOptions) {
		fixture := depthWorldOn(t, "fixture", options.store, options)
		twinDatabase := storetest.OpenFilled(t, filled)
		if options.meaningVectorArms {
			fillMeaningVectors(t, t.Context(), twinDatabase)
		}
		twin := depthWorldOn(t, "twin", twinDatabase, options)
		compareDepthWalk(t, fixture, twin, steps)
	}, func(t *testing.T) *store.Store { return storetest.OpenFilled(t, filled) })
}

func compareDepthWalk(t *testing.T, fixture, twin *depthWorld, steps []depthStep) {
	t.Helper()
	targets := depthTargets(depthQuery, "&keywords_only=true")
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
			awaitBackgroundWrites(t, w.served)
		})
		below = below || step.below
		read(step.name+", before the search items worker takes it", below)
		onBoth(step.name+", the search items worker takes it", func(t *testing.T, w *depthWorld) {
			drainSearchItems(t, t.Context(), w.database)
		})
		read(step.name+", after the search items worker takes it", below)
	}
	requireBothPaths(t, "the fixture's searches", fixture.paths)
}

// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth holds the depth of each kind's keyword list to the
// rows its reader may read, with depthCrowd strong rows that reader may not read of another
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
	filled := depthFilled(t, "the depth fixture with REVK's readable crowd (TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth)",
		func(t *testing.T, handler http.Handler, _ *store.Store, _ Deps) {
			relay := createInteractionIssue(t, handler, "REVK", hiddenRowsRelayTitle, "").Key
			for index := range depthCrowd {
				createThreadComment(t, handler, relay, map[string]any{"body": fmt.Sprintf(depthHidden, "relay", index+1)}, "alice")
			}
		})
	relayCrowd := func(w *depthWorld, t *testing.T) []string {
		return w.comments(t, `select 'comment ' || c.id::text from comments c join issues i on i.key = c.issue_key where i.project_key = 'REVK' and strpos(c.body, 'relay') > 0`)
	}
	runDepthWalk(t, filled, []depthStep{
		{name: "add PRIV's crowd", fixture: func(w *depthWorld, t *testing.T) {
			w.hide(w.postCrowd(t, "PRIV", "private"))
		}},
		{name: "change their text", fixture: func(w *depthWorld, t *testing.T) {
			w.changeCrowd(t, "private")
		}},
		{name: "take REVK away from the reader", below: true,
			fixture: func(w *depthWorld, t *testing.T) {
				makeProjectPrivate(t, w.database, w.deps, "REVK")
				w.hide(relayCrowd(w, t))
			},
			twin: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, relayCrowd(w, t)) }},
		{name: "delete PRIV's crowd", fixture: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, w.crowd["private"]) }},
	})
}

// TestACrowdMadeReadableFillsAKindsKeywordDepth is the control of
// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth: PRIV's crowd, made readable on a copy, is counted
// and fills the depth, and no weak readable comment is on the first page beside it.
func TestACrowdMadeReadableFillsAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	w := newDepthWorld(t, "control", depthFilled(t, "the depth fixture (TestACrowdMadeReadableFillsAKindsKeywordDepth)", nil))
	w.postCrowd(t, "PRIV", "private")
	accessWrite(t, w.database, "make PRIV public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	awaitBackgroundWrites(t, w.served)
	drainSearchItems(t, t.Context(), w.database)
	for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
		answer := w.search(t, target)
		if want := depthReadings + depthCrowd; answer.total != want || answer.reachable != contracts.SearchKindDepth {
			t.Errorf("%s answered %s once the crowd is readable, want total %d and reachable %d", target.target, answer.rendering, want, contracts.SearchKindDepth)
		}
		for _, item := range w.readable {
			if slices.Contains(answer.hits, item) {
				t.Errorf("%s answered the weak readable comment %s on its first page beside %d stronger crowd comments: the crowd does not match the query more strongly", target.target, item, depthCrowd)
			}
		}
	}
	requireBothPaths(t, "the control's searches", w.paths)
}

// TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepth deletes a readable crowd that fills
// the depth through the route, and holds each read to the weak readable comments alone, before the
// search items worker takes the deletes and after.
func TestRowsDeletedWhileReadableTakeNoPlaceInAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, hiddenRowsServerOptions(t, storetest.Open(t)))
	w := &depthWorld{side: "fixture", handler: handler, database: database, served: served, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}}
	host := createInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	for index := range depthReadings {
		w.readable = append(w.readable, "comment "+createThreadComment(t, handler, host, map[string]any{"body": fmt.Sprintf(depthReadable, index+1)}, "alice").ID)
	}
	w.postCrowd(t, "HOME", "withdrawn")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	readable := slices.Sorted(slices.Values(w.readable))
	for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
		if crowded := w.search(t, target); crowded.total != depthReadings+depthCrowd || crowded.reachable != contracts.SearchKindDepth {
			t.Fatalf("%s answered %s before the deletes, want total %d and reachable %d: the readable crowd fills the depth", target.target, crowded.rendering, depthReadings+depthCrowd, contracts.SearchKindDepth)
		}
	}
	w.deleteCrowd(t, w.crowd["withdrawn"])
	awaitBackgroundWrites(t, served)
	for _, phase := range []string{"before the search items worker takes the deletes", "after it takes them"} {
		if phase != "before the search items worker takes the deletes" {
			drainSearchItems(t, t.Context(), database)
		}
		for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
			answer := w.search(t, target)
			if hits := slices.Sorted(slices.Values(answer.hits)); !slices.Equal(hits, readable) || answer.total != depthReadings ||
				answer.reachable != depthReadings || answer.capped {
				t.Errorf("%s, %s answered %v, %s; want the readable comments %v alone, total and reachable %d", phase, target.target, hits, answer.rendering, readable, depthReadings)
			}
		}
	}
	requireBothPaths(t, "the fixture's searches", w.paths)
}

const pastDepthReadable = contracts.SearchKindDepth + 10

func pastDepthFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return depthFilled(t, "the past-depth fixture (TestHiddenRowsChangeNoCountPastAKindsKeywordDepth)",
		func(t *testing.T, _ http.Handler, database *store.Store, _ Deps) {
			seedExec(t, database, "HOME's issues whose titles hold the word", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'HOME-' || (1000 + n), 'HOME', 1000 + n, 'Lighthouse lantern ' || n, '{"kind":"user","id":"alice"}', 'L' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			seedExec(t, database, "HOME's issues whose specs alone hold the word", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'HOME-' || (3000 + n), 'HOME', 3000 + n, 'Harbour survey ' || n, '{"kind":"user","id":"alice"}', 'S' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			seedExec(t, database, "their specs", `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select 'HOME-' || (3000 + n), 'HOME', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'
				  from generate_series(1, $1::int) n`, pastDepthReadable)
			seedExec(t, database, "their specs' versions", `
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
	filled := pastDepthFilled(t)
	fixture, twin := newDepthWorld(t, "fixture", filled), newDepthWorld(t, "twin", filled)
	const hiddenIssues = 30
	steps := []struct {
		name  string
		write func(t *testing.T)
	}{
		{"add issues of PRIV", func(t *testing.T) {
			seedExec(t, fixture.database, "PRIV's issues", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'PRIV-' || (1000 + n), 'PRIV', 1000 + n, 'Concealed lighthouse lighthouse lighthouse ' || n, '{"kind":"user","id":"alice"}', 'P' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, hiddenIssues)
			for index := range hiddenIssues {
				fixture.hidden[fmt.Sprintf("issue PRIV-%d", 1001+index)] = true
			}
		}},
		{"change their text", func(t *testing.T) {
			seedExec(t, fixture.database, "the hidden issues, retitled",
				`update issues set title = title || ' lighthouse revised' where project_key = 'PRIV' and number > 1000`)
		}},
	}
	for _, step := range steps {
		step.write(t)
		for _, phase := range []string{"before the search items worker takes it", "after the search items worker takes it"} {
			if phase != "before the search items worker takes it" {
				drainSearchItems(t, t.Context(), fixture.database)
				drainSearchItems(t, t.Context(), twin.database)
			}
			t.Run(step.name+", "+phase, func(t *testing.T) {
				for _, target := range depthTargets("lighthouse", "&keywords_only=true") {
					got, want := fixture.search(t, target), twin.search(t, target)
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
	requireBothPaths(t, "the fixture's searches", fixture.paths)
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
	withMeaningVectorArms(t, theCountCapCountsOnlyRowsItsReaderMayRead)
}

func theCountCapCountsOnlyRowsItsReaderMayRead(t *testing.T, options testServerOptions) {
	options.embedder = hiddenRowsEmbedder{}
	handler, database, deps, served := newRegisteredTestServer(t, options)
	w := &depthWorld{side: "the cap fixture", handler: handler, database: database, served: served, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}}
	host := createInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	private := createInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "").Key
	makeProjectPrivate(t, database, deps, "PRIV")
	seedMember(t, database, deps, hiddenRowsReader, "full", "")
	seedSextantMessagesBySQL(t, database, host, capReadable)
	seedSextantMessagesBySQL(t, database, private, capReadable+2)
	drainThenAnalyze(t, t.Context(), database, "analyze search_items")
	check := func(state string, capped bool) {
		t.Helper()
		for _, target := range append(depthTargets("sextant", "&keywords_only=true"), depthTargets("sextant", "")...) {
			got := w.search(t, target)
			if got.total != capReadable || got.capped != capped {
				t.Errorf("%s, %s answered %s, want total %d and total_capped %t", state, target.target, got.rendering, capReadable, capped)
			}
		}
	}
	check(fmt.Sprintf("with %d readable matches beside %d bob may not read", capReadable, capReadable+2), false)
	seedSextantMessagesBySQL(t, database, host, 1)
	drainSearchItems(t, t.Context(), database)
	check(fmt.Sprintf("with %d readable matches", capReadable+1), true)
	requireBothPaths(t, "the cap fixture's searches", w.paths)
}
