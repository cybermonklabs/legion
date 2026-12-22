package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The depth fixtures' words. Each readable comment holds "sextant" once in a long body, and each
// hidden comment holds it five times in a short one, so every hidden row matches the query more
// strongly than every readable row: a kind's keyword scan that applied the reader's access after
// its depth of 100 would fill that depth with hidden rows and drop the readable ones.
const (
	depthQuery    = "sextant"
	depthReadable = "A sextant reading noted in the long harbour log among many other plain words of the watch, entry %d."
	depthHidden   = "Sextant sextant sextant sextant sextant %s %d."
	depthChanged  = "Sextant sextant sextant sextant sextant sextant %s revised %d."
	depthReadings = 3
	depthCrowd    = contracts.SearchKindDepth + 1
)

// depthWorld is one database of a depth fixture with its server: the readable comments its reader
// reads, each comment that reader may not read on it now, and its searches counted by the path
// each read its keywords on.
type depthWorld struct {
	side     string
	handler  http.Handler
	database *store.Store
	served   *server
	deps     Deps
	readable []string
	hidden   map[string]bool
	// crowd is the comments of each crowd the fixture holds, by name.
	crowd map[string][]string
	paths map[string]int
}

// depthFilled is a depth fixture's base: HOME with its host issue and the readable comments, PRIV
// private to alice with its host issue, bob a full member, and what extra writes, all taken by the
// search items worker.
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
	handler, _, deps, served := newRegisteredTestServer(t, hiddenRowsServerOptions(t, database))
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

// postCrowd writes depthCrowd comments of alice's named name on project's host issue, through the
// route, each matching the query more strongly than any readable comment, and answers them.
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

// depthAnswer is a search's answer: its hits and its counts.
type depthAnswer struct {
	hits                []string
	total, reachable    int
	capped              bool
	degraded, rendering string
}

// search is bob's answer to target on w, whose record must name target's path for its keywords'
// read.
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

// depthTarget is a search of a depth fixture and the path its keywords must be read on.
type depthTarget struct{ target, path string }

// depthTargets are bob's searches of query on each route, each page as long as a page may be,
// with suffix after the query (keywords_only=true, or nothing for a full search): of every
// project, which an open reader's search reads on the wide path, and of the items updated since
// 2000, every item of the fixtures, which a date filter takes off the wide path to the
// narrow-rescored one, since its projects, every project, hold all of search_items.
func depthTargets(query, suffix string) []depthTarget {
	var targets []depthTarget
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		every := fmt.Sprintf("%s?q=%s%s&limit=%d", route, query, suffix, searchMaxLimit)
		targets = append(targets, depthTarget{every, hiddenRowsWide}, depthTarget{every + hiddenRowsSince(route), hiddenRowsNarrowRescored})
	}
	return targets
}

// depthStep is one step of a depth walk. below says that from this step on the comment kind
// holds fewer readable matches than its depth, so the readable hits and reachable must be the
// twin's and the readable comments themselves; before it, word statistics may pick which
// readable hits fall within the depth, and only the counts are held.
type depthStep struct {
	name          string
	fixture, twin func(w *depthWorld, t *testing.T)
	below         bool
}

// runDepthWalk walks steps on a fixture and its twin, both copies of filled, reading every
// search, on each path, before the search items worker takes each step and after.
func runDepthWalk(t *testing.T, filled storetest.Filled, steps []depthStep) {
	fixture, twin := newDepthWorld(t, "fixture", filled), newDepthWorld(t, "twin", filled)
	read := func(phase string, below bool) {
		t.Run(phase, func(t *testing.T) {
			for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
				got, want := fixture.search(t, target), twin.search(t, target)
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
	below := false
	for _, step := range steps {
		if step.fixture != nil {
			step.fixture(fixture, t)
		}
		if step.twin != nil {
			step.twin(twin, t)
		}
		below = below || step.below
		for _, w := range []*depthWorld{fixture, twin} {
			awaitBackgroundWrites(t, w.served)
		}
		read(step.name+", before the search items worker takes it", below)
		for _, w := range []*depthWorld{fixture, twin} {
			drainSearchItems(t, t.Context(), w.database)
		}
		read(step.name+", after the search items worker takes it", below)
	}
	requireEachPath(t, "the fixture's searches", fixture.paths, hiddenRowsWide, hiddenRowsNarrowRescored)
}

// seedConversationCrowd stores, on a conversation's file, depthCrowd comments of no project that
// match the query more strongly than any readable comment, as no route makes them; their owner's
// rule admits no open reader while PRIV is private.
func (w *depthWorld) seedConversationCrowd(t *testing.T) {
	t.Helper()
	var file string
	if err := w.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'log-png', 'log.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("%s: store a conversation's file: %v", w.side, err)
	}
	crowd := w.comments(t, `
		insert into comments (artifact_id, author, body)
		select $1, '{"kind":"user","id":"alice"}', format($2, 'conversation', n) from generate_series(1, $3::int) n
		returning 'comment ' || id::text
	`, file, strings.ReplaceAll(strings.ReplaceAll(depthHidden, "%s", "%1$s"), "%d", "%2$s"), depthCrowd)
	w.crowd["conversation"] = crowd
	w.hide(crowd)
}

// TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth holds the depth of each kind's keyword list to the
// rows its reader may read, with each class of row that reader may not read, depthCrowd strong
// of each, beside depthReadings weak readable comments: the readable comments and reachable are the
// twin's, and the readable comments themselves, at each step at which the comment kind holds fewer
// readable matches than its depth, and total and total_capped are the twin's at every step, before
// the search items worker takes each step and after. Each path scans each kind through an index
// of its own and applies the reader's access in that scan, so every read runs on both: bob's
// search of every project on the wide path and his search of the items updated since 2000 on the
// narrow-rescored one, each asserting the path its record names, and each subtest fails unless its
// searches read both.
//
//   - Another project, no project and access taken away: REVK's crowd is readable until the step
//     that makes REVK private, which the twin deletes through the route at that step; PRIV's crowd
//     and a crowd of no project are written on the fixture, changed, and PRIV's deleted.
//   - Author-only, read on its own state from the keywords_only search: alice's crowd in HOME, each
//     kept to her, written, changed and deleted on the fixture.
//   - Deleted while readable: a readable crowd deleted through the route, read against the readable
//     comments alone, before the worker takes the deletes and after.
//   - The control: PRIV's crowd and the crowd of no project, made readable on a copy, are counted
//     and fill the depth, and no readable comment is on the first page beside them.
func TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	t.Run("another project, no project and access taken away", func(t *testing.T) {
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
			{name: "add PRIV's crowd and a crowd of no project", fixture: func(w *depthWorld, t *testing.T) {
				w.hide(w.postCrowd(t, "PRIV", "private"))
				w.seedConversationCrowd(t)
			}},
			{name: "change their text", fixture: func(w *depthWorld, t *testing.T) {
				w.changeCrowd(t, "private")
				seedExec(t, w.database, "the crowd of no project, its text changed",
					`update comments set body = body || ' Revised.', edited_at = now() where artifact_id is not null and strpos(body, 'conversation') > 0`)
			}},
			{name: "take REVK away from the reader", below: true,
				fixture: func(w *depthWorld, t *testing.T) {
					makeProjectPrivate(t, w.database, w.deps, "REVK")
					w.hide(relayCrowd(w, t))
				},
				twin: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, relayCrowd(w, t)) }},
			{name: "delete PRIV's crowd", fixture: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, w.crowd["private"]) }},
		})
	})
	t.Run("author-only", func(t *testing.T) {
		t.Parallel()
		filled := depthFilled(t, "the depth fixture (TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth)", nil)
		runDepthWalk(t, filled, []depthStep{
			{name: "add alice's author-only crowd", below: true, fixture: func(w *depthWorld, t *testing.T) {
				crowd := w.postCrowd(t, "HOME", "reserved")
				for _, item := range crowd {
					reserveForItsAuthor(t, w.database, graphstore.KindComment, strings.SplitN(item, " ", 2)[1])
				}
				w.hide(crowd)
			}},
			{name: "change their text", fixture: func(w *depthWorld, t *testing.T) { w.changeCrowd(t, "reserved") }},
			{name: "delete them", fixture: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, w.crowd["reserved"]) }},
		})
	})
	t.Run("control: the crowds made readable on a copy fill the depth ahead of the readable comments", func(t *testing.T) {
		t.Parallel()
		w := newDepthWorld(t, "control", depthFilled(t, "the depth fixture (TestHiddenRowsTakeNoPlaceInAKindsKeywordDepth)", nil))
		w.postCrowd(t, "PRIV", "private")
		w.seedConversationCrowd(t)
		accessWrite(t, w.database, "make PRIV public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, w.deps.Events, "PRIV", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		awaitBackgroundWrites(t, w.served)
		drainSearchItems(t, t.Context(), w.database)
		for _, target := range depthTargets(depthQuery, "&keywords_only=true") {
			answer := w.search(t, target)
			if want := depthReadings + 2*depthCrowd; answer.total != want || answer.reachable != contracts.SearchKindDepth {
				t.Errorf("%s answered %s once the crowds are readable, want total %d and reachable %d", target.target, answer.rendering, want, contracts.SearchKindDepth)
			}
			for _, item := range w.readable {
				if slices.Contains(answer.hits, item) {
					t.Errorf("%s answered the weak readable comment %s on its first page beside %d stronger crowd comments: the crowds do not match the query more strongly", target.target, item, 2*depthCrowd)
				}
			}
		}
		requireEachPath(t, "the control's searches", w.paths, hiddenRowsWide, hiddenRowsNarrowRescored)
	})
	t.Run("deleted while readable", func(t *testing.T) {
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
		requireEachPath(t, "the fixture's searches", w.paths, hiddenRowsWide, hiddenRowsNarrowRescored)
	})
}

// pastDepthReadable is how many readable issues of HOME hold the past-depth fixture's word in
// their titles, and as many others in their specs alone.
const pastDepthReadable = contracts.SearchKindDepth + 10

// pastDepthFilled is the base of the fixture whose issue kind holds more readable matches than
// its depth, the title matches and the body matches different issues: pastDepthReadable issues
// whose title holds "lighthouse" and as many whose spec alone holds it, written straight into the
// tables, since what the fixture tests is the keyword read over them and the routes would run a
// gate and a check for each.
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
// while hidden issues matching the word more strongly are added and changed: issues of PRIV, and
// author-only issues of alice's in HOME. Each read names none of them, and total and
// total_capped are the twin's, before the search items worker takes each step and after, on the
// wide path and on the narrow-rescored one, each read asserting the path its record names; past the
// depth, which readable hits it reaches may follow word statistics, so the hits and reachable are
// not held.
func TestHiddenRowsChangeNoCountPastAKindsKeywordDepth(t *testing.T) {
	t.Parallel()
	filled := pastDepthFilled(t)
	fixture, twin := newDepthWorld(t, "fixture", filled), newDepthWorld(t, "twin", filled)
	const hiddenIssues = 30
	steps := []struct {
		name  string
		write func(t *testing.T)
	}{
		{"add issues of PRIV and author-only issues of alice's", func(t *testing.T) {
			seedExec(t, fixture.database, "PRIV's issues", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'PRIV-' || (1000 + n), 'PRIV', 1000 + n, 'Concealed lighthouse lighthouse lighthouse ' || n, '{"kind":"user","id":"alice"}', 'P' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, hiddenIssues)
			seedExec(t, fixture.database, "alice's issues in HOME", `
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'HOME-' || (5000 + n), 'HOME', 5000 + n, 'Concealed lighthouse lighthouse reserved ' || n, '{"kind":"user","id":"alice"}', 'R' || lpad(n::text, 4, '0')
				  from generate_series(1, $1::int) n`, hiddenIssues)
			nodes := make([]graphstore.Node, hiddenIssues)
			for index := range nodes {
				key := fmt.Sprintf("HOME-%d", 5001+index)
				nodes[index] = graphstore.Node{Kind: graphstore.KindIssue, ID: key, Supertag: graphstore.KindIssue, State: graphstore.StateLive,
					Project: "HOME", MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent}
				fixture.hidden["issue "+key] = true
				fixture.hidden[fmt.Sprintf("issue PRIV-%d", 1001+index)] = true
			}
			if err := pgx.BeginFunc(t.Context(), fixture.database.Pool, func(tx pgx.Tx) error {
				return graphseedtest.SeedAuthorOnly(t.Context(), tx, nodes...)
			}); err != nil {
				t.Fatalf("keep alice's issues to her: %v", err)
			}
		}},
		{"change their text", func(t *testing.T) {
			seedExec(t, fixture.database, "the hidden issues, retitled",
				`update issues set title = title || ' lighthouse revised' where (project_key = 'PRIV' and number > 1000) or (project_key = 'HOME' and number > 5000)`)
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
	requireEachPath(t, "the fixture's searches", fixture.paths, hiddenRowsWide, hiddenRowsNarrowRescored)
}

// capReadable is the decided count cap, as a number here so that a change of the constant fails
// the test that holds the choice.
const capReadable = decidedSearchCountCap

// TestTheCountCapCountsOnlyRowsItsReaderMayRead holds the capped count to the rows its reader may
// read: with exactly capReadable messages bob may read that hold the word, beside more than
// capReadable+1 that he may not, in PRIV and kept to alice in HOME, every route answers total
// capReadable and total_capped false, keywords_only and with its meaning arms; with one more
// readable match it answers total_capped true. A count that read capReadable+1 rows and then
// applied access would answer total_capped true at the first count. The count is one statement on
// every path of the keyword read (searchParameters.bm25Count, over the GIN index
// search_items_search), so the path does not change what this holds; each search still runs on
// both, asserting the path its record names, so that a count a later change splits by path is held
// on each.
func TestTheCountCapCountsOnlyRowsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: hiddenRowsEmbedder{}})
	w := &depthWorld{side: "the cap fixture", handler: handler, database: database, served: served, hidden: map[string]bool{}, crowd: map[string][]string{},
		paths: map[string]int{}}
	host := createInteractionIssue(t, handler, "HOME", hiddenRowsHostTitle, "").Key
	private := createInteractionIssue(t, handler, "PRIV", hiddenRowsPrivateTitle, "").Key
	makeProjectPrivate(t, database, deps, "PRIV")
	seedMember(t, database, deps, hiddenRowsReader, "full", "")
	seedSextantMessagesBySQL(t, database, host, capReadable)
	seedSextantMessagesBySQL(t, database, private, capReadable+2)
	var reserved []string
	rows, err := database.Pool.Query(t.Context(), `
		insert into messages (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}'::jsonb, 'Sextant reading kept ' || n || '.' from generate_series(1, $2::int) n
		returning id::text`, host, capReadable+2)
	if err == nil {
		reserved, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("write alice's messages to keep to her: %v", err)
	}
	nodes := make([]graphstore.Node, len(reserved))
	for index, id := range reserved {
		nodes[index] = graphstore.Node{Kind: graphstore.KindMessage, ID: id, Supertag: graphstore.KindMessage, State: graphstore.StateLive,
			MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent}
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return graphseedtest.SeedAuthorOnly(t.Context(), tx, nodes...)
	}); err != nil {
		t.Fatalf("keep alice's messages to her: %v", err)
	}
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
	check(fmt.Sprintf("with %d readable matches beside %d bob may not read", capReadable, 2*(capReadable+2)), false)
	seedSextantMessagesBySQL(t, database, host, 1)
	drainSearchItems(t, t.Context(), database)
	check(fmt.Sprintf("with %d readable matches", capReadable+1), true)
	requireEachPath(t, "the cap fixture's searches", w.paths, hiddenRowsWide, hiddenRowsNarrowRescored)
}
