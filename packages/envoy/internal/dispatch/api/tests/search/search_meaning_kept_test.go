//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	keptHome   = "KHOME"
	keptSide   = "KSIDE"
	keptHidden = "KHIDE"
)

const (
	keptQuery      = "zephyrquill"
	keptAuthor     = "bob"
	keptStatus     = "backlog"
	keptDepth      = 8
	keptItems      = 26
	keptSideItems  = 14
	keptHiddenRows = 19
	keptWriters    = 4
	keptComments   = 3
	keptRunID      = "20261230164040"
)

var (
	keptMadeAt    = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	keptOld       = time.Date(2000, 6, 1, 0, 0, 0, 0, time.UTC)
	keptRecent    = time.Date(2001, 6, 1, 0, 0, 0, 0, time.UTC)
	keptRecentEnd = keptRecent.Add(10 * time.Minute)
	keptNewest    = keptRecent.Add(24 * time.Hour)
	keptNewestEnd = keptNewest.Add(10 * time.Minute)
)

var keptKinds = []string{"issue", "ask", "message"}

var keptReader = model.Viewer{Person: keptAuthor, Open: true, AnyPrivate: true, Sees: []string{keptHome, keptSide}}

type keptSeed struct {
	number                     int
	similarity                 int
	byAuthor, inStatus, recent bool
}

func (seed keptSeed) written() time.Time {
	if seed.recent {
		return keptRecent.Add(time.Duration(seed.number) * time.Minute)
	}
	return keptOld.Add(time.Duration(seed.number) * time.Minute)
}

func (seed keptSeed) text(what string) string {
	return "Kept " + what + " " + filteredMarker(8*(keptItems+1-seed.number), seed.similarity)
}

func keptSeeds(project string) []keptSeed {
	if project == keptHidden {
		seeds := make([]keptSeed, keptHiddenRows)
		for at := range seeds {
			seeds[at] = keptSeed{number: at + 1, similarity: 900 + at + 1, byAuthor: true, inStatus: true, recent: true}
		}
		return seeds
	}
	items := keptItems
	if project == keptSide {
		items = keptSideItems
	}
	seeds := make([]keptSeed, items)
	for at := range seeds {
		number := at + 1
		seed := keptSeed{number: number, similarity: 300 + 10*number}
		switch {
		case number <= 3:
			seed.byAuthor = true
		case number <= 6:
			seed.inStatus = true
		case number <= 9:
			seed.recent = true
		case number <= 12:
			seed.byAuthor, seed.inStatus, seed.recent = true, true, true
		}
		if project == keptSide {
			seed.similarity++
		}
		seeds[at] = seed
	}
	return seeds
}

func keptBaseFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, keptBaseUsers)
	return storetest.Filled{
		Key: "issues, asks and messages of which a rare author, a rare status and a short span of dates each keep a few, and a hidden project",
		Fill: func(_ context.Context, database *store.Store) error {
			started := time.Now()
			options := filteredServerOptions(t, database)
			options.SearchItemsWorkerRuns = false
			handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
			defer stop()
			writeKeptBase(t, handler, database, deps, served)
			t.Logf("wrote the kept-items template in %v", time.Since(started).Round(time.Millisecond))
			return nil
		},
	}
}

func createKeptIssue(t testing.TB, handler http.Handler, project, title, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "force": true}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's issue %q: status=%d body=%s", login, title, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, response).Key
}

func createKeptAsk(t testing.TB, handler http.Handler, issue, question, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's ask %q: status=%d body=%s", login, question, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, response).ID
}

func writeKeptBase(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) {
	t.Helper()
	type thread struct{ triage, backlog string }
	threads := map[string]thread{}
	written := map[string]map[string]time.Time{"issue": {}, "ask": {}, "message": {}}
	projects := []string{keptHome, keptSide, keptHidden}
	for _, project := range projects {
		triage, backlog := keptSeed{number: 0}, keptSeed{number: -1}
		own := thread{
			triage:  apitest.CreateInteractionIssue(t, handler, project, "Kept thread of the new", "").Key,
			backlog: createKeptIssue(t, handler, project, "Kept thread of the backlog", "alice"),
		}
		apitest.SetIssueStatus(t, handler, own.backlog, keptStatus)
		for number := range keptComments {
			apitest.SearchComment(t, handler, own.triage, "alice", keptSeed{number: number + 1, similarity: 300}.text("comment"))
		}
		written["issue"][own.triage], written["issue"][own.backlog] = triage.written(), backlog.written()
		threads[project] = own
	}
	testserver.SeedMember(t, database, deps, keptAuthor, "full", "")
	var mu sync.Mutex
	write := func(project string, seed keptSeed) {
		login, issue := "alice", threads[project].triage
		if seed.byAuthor {
			login = keptAuthor
		}
		if seed.inStatus {
			issue = threads[project].backlog
		}
		key := createKeptIssue(t, handler, project, seed.text("issue"), login)
		if seed.inStatus {
			apitest.SetIssueStatus(t, handler, key, keptStatus)
		}
		ask := createKeptAsk(t, handler, issue, seed.text("question")+"?", login)
		body := seed.text("message") + "."
		if project == keptHome && seed.number == 1 {
			body += " Run " + keptRunID + " passed."
		}
		message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": body}, login).ID
		mu.Lock()
		defer mu.Unlock()
		written["issue"][key], written["ask"][ask], written["message"][message] = seed.written(), seed.written(), seed.written()
	}
	var writers sync.WaitGroup
	for _, project := range projects {
		seeds := keptSeeds(project)
		for first := range keptWriters {
			writers.Go(func() {
				for at := first; at < len(seeds); at += keptWriters {
					write(project, seeds[at])
				}
			})
		}
	}
	writers.Wait()
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	for kind, update := range map[string]string{
		"issue":   `update issues set created_at = $3, updated_at = w.at, title = title from unnest($1::text[], $2::timestamptz[]) as w(id, at) where key = w.id`,
		"ask":     `update asks set created_at = greatest($3, w.at), edited_at = null from unnest($1::text[], $2::timestamptz[]) as w(id, at) where asks.id = w.id::uuid`,
		"message": `update messages set created_at = greatest($3, w.at), edited_at = null from unnest($1::text[], $2::timestamptz[]) as w(id, at) where messages.id = w.id::uuid`,
	} {
		var ids []string
		var at []time.Time
		for id, when := range written[kind] {
			ids, at = append(ids, id), append(at, when)
		}
		apitest.SeedExec(t, database, "each "+kind+"'s written time", update, ids, at, keptMadeAt)
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	apitest.DrainSearchItems(t, context.Background(), database)
	buildWalkTwinGraphs(t, database, projects...)
	testserver.MakeProjectPrivate(t, database, deps, keptHidden)
}

type keptRow struct {
	kind, id, project, author, status string
	written                           time.Time
}

type keptFilter struct {
	name           string
	author, status bool
	since, until   time.Time
}

func (f keptFilter) passes(row keptRow) bool {
	return (!f.author || row.author == keptAuthor) && (!f.status || row.status == keptStatus) &&
		(f.since.IsZero() || !row.written.Before(f.since)) && (f.until.IsZero() || row.written.Before(f.until))
}

const keptSingleFilters = 3

var keptFilters = []keptFilter{
	{name: "a rare author", author: true},
	{name: "a rare status", status: true},
	{name: "a short span of dates", since: keptRecent, until: keptRecentEnd},
	{name: "a status and a date", status: true, since: keptRecent},
	{name: "an author, a status and a span of dates", author: true, status: true, since: keptRecent, until: keptRecent.Add(12 * time.Minute)},
}

type keptWorld struct {
	database *store.Store
	handler  http.Handler
	served   *api.ServerForTest
	whole    *api.ServerForTest
	clock    *clocktest.Fake
	rows     []keptRow
	depth    atomic.Int64

	mu       sync.Mutex
	items    map[string][]string
	hold     func(core.MeaningItemSeenForTest) []string
	searches int
}

func newKeptWorld(t *testing.T) *keptWorld {
	t.Helper()
	database := storetest.OpenFilled(t, keptBaseFilled(t))
	markMeaningVectorGraphsResident(t, database)
	w := &keptWorld{database: database, clock: clocktest.New(time.Now())}
	w.depth.Store(keptDepth)
	options := filteredServerOptions(t, database)
	options.Clock = w.clock
	w.handler, _, _, w.served = testserver.NewRegisteredTestServer(t, options)
	options = filteredServerOptions(t, database)
	options.Clock, options.MeaningVectorExactWindows = w.clock, 1<<30
	_, _, _, w.whole = testserver.NewRegisteredTestServer(t, options)
	(*api.ServerSearchBoundForTest(w.served)), (*api.ServerSearchBoundForTest(w.whole)) = apitest.SharedWaitBound(t), apitest.SharedWaitBound(t)
	w.served.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.L, kind.OneProjectDepth = int(w.depth.Load()), int(w.depth.Load())
		return kind
	}
	w.served.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeenForTest) []string {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, project := range core.MeaningItemSeenProjectsForTest(&seen) {
			w.items[project] = append(w.items[project], searchkit.MeaningItemMarkerForTest[core.MeaningItemSeenKindForTest(&seen)])
		}
		if w.hold != nil {
			return w.hold(seen)
		}
		return nil
	}
	w.readRows(t)
	return w
}

func (w *keptWorld) readRows(t *testing.T) {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), `
		select 'issue', i.key, i.project_key, i.created_by ->> 'id', i.status, i.updated_at from issues i where i.title not like 'Kept thread%'
		union all
		select 'ask', k.id::text, i.project_key, k.author ->> 'id', i.status, coalesce(k.edited_at, k.created_at)
		  from asks k join issues i on i.key = k.issue_key
		union all
		select 'message', m.id::text, i.project_key, m.author ->> 'id', i.status, coalesce(m.edited_at, m.created_at)
		  from messages m join issues i on i.key = m.issue_key where m.deleted_at is null`)
	if err != nil {
		t.Fatalf("read the fixture's rows: %v", err)
	}
	w.rows, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (keptRow, error) {
		var read keptRow
		err := row.Scan(&read.kind, &read.id, &read.project, &read.author, &read.status, &read.written)
		return read, err
	})
	if err != nil {
		t.Fatalf("read the fixture's rows: %v", err)
	}
}

func (w *keptWorld) keeps(kind string, projects []string, filter keptFilter) []string {
	var ids []string
	for _, row := range w.rows {
		if row.kind == kind && slices.Contains(projects, row.project) && filter.passes(row) {
			ids = append(ids, row.id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (w *keptWorld) sinceTheNewest(t *testing.T, kind string, count int) keptFilter {
	t.Helper()
	var written []time.Time
	for _, row := range w.rows {
		if row.kind == kind && row.project == keptHome {
			written = append(written, row.written)
		}
	}
	slices.SortFunc(written, func(a, b time.Time) int { return b.Compare(a) })
	if len(written) <= count {
		t.Fatalf("%s holds %d rows of kind %s, want more than %d", keptHome, len(written), kind, count)
	}
	return keptFilter{name: fmt.Sprintf("the newest %d", count), since: written[count-1]}
}

type keptAnswer struct {
	what     string
	ids      []string
	degraded string
	items    map[string][]string
	passes   []string
	times    []time.Duration
}

func (w *keptWorld) search(t *testing.T, served *api.ServerForTest, viewer model.Viewer, kind, project string, filter keptFilter) keptAnswer {
	t.Helper()
	w.mu.Lock()
	w.searches++
	searches := w.searches
	w.mu.Unlock()
	return w.searchText(t, served, viewer, fmt.Sprintf("%s kprun%d", keptQuery, searches), kind, project, filter)
}

func (w *keptWorld) searchText(t *testing.T, served *api.ServerForTest, viewer model.Viewer, text, kind, project string, filter keptFilter) keptAnswer {
	t.Helper()
	w.mu.Lock()
	w.items = map[string][]string{}
	w.mu.Unlock()
	kinds, known := search.ParseSearchKindsForTest(strings.Fields(kind))
	if !known {
		t.Fatalf("no search kind %q", kind)
	}
	parameters := searchkit.SearchParameters{Text: text, Project: project, Kinds: kinds, Limit: search.SearchMaxLimitForTest,
		Viewer: viewer, Who: model.Actor{Kind: "user", ID: keptAuthor}, Clock: w.clock}
	if filter.author {
		parameters.Author = keptAuthor
	}
	if filter.status {
		parameters.Status = keptStatus
	}
	if !filter.since.IsZero() {
		parameters.Since = &filter.since
	}
	if !filter.until.IsZero() {
		parameters.Until = &filter.until
	}
	got := keptAnswer{what: fmt.Sprintf("the %s search of %s for %s", kind, filteredScope(project), filter.name)}
	answered := make(chan filteredRan, 1)
	ctx := core.WithHeldViewer(t.Context(), viewer)
	go func() {
		answer, err := api.ServerRunSearchForTest(served, ctx, directSearchOrigin(), parameters)
		answered <- filteredRan{answer, err}
	}()
	ran := testwait.Receive(t, got.what, answered)
	api.ServerDetachedForTest(served).Wait()
	if ran.err != nil {
		t.Fatalf("%s failed: %v", got.what, ran.err)
	}
	for _, result := range ran.answer.Results {
		got.ids = append(got.ids, result.ID)
	}
	got.degraded = ran.answer.Degraded
	w.mu.Lock()
	got.items = w.items
	w.mu.Unlock()
	record := searchRecordThroughAPI(t, w.handler, oneSearchRecord(t, w.database, "words = $1", parameters.Text).ID)
	for _, step := range record.Steps {
		if step.Name == searchkit.SearchStepFilteredPassForTest {
			got.passes, got.times = append(got.passes, step.Path+" "+step.Outcome), append(got.times, time.Duration(step.US)*time.Microsecond)
		}
	}
	return got
}

func (w *keptWorld) readWhole(t *testing.T, kind, project string, filter keptFilter) []string {
	t.Helper()
	whole := w.search(t, w.whole, keptReader, kind, project, filter)
	want := w.keeps(kind, keptProjects(project), filter)
	if len(want) == 0 || !slices.Equal(slices.Sorted(slices.Values(whole.ids)), want) || whole.degraded != "" {
		t.Fatalf("%s, every vector read, answered %v marked %q, want the rows that pass, %v", whole.what, whole.ids, whole.degraded, want)
	}
	return whole.ids
}

func keptProjects(project string) []string {
	if project == "" {
		return []string{keptHome, keptSide}
	}
	return []string{project}
}

func keptFiltersOf(kind string) []keptFilter {
	switch kind {
	case "issue":
		return append(slices.Clone(keptFilters[:keptSingleFilters]), keptFilters[len(keptFilters)-1])
	case "ask":
		return keptFilters
	}
	return keptFilters[:keptSingleFilters]
}

func (got keptAnswer) require(t *testing.T, ids []string, pass string, projects []string, items ...string) {
	t.Helper()
	if !slices.Equal(got.ids, ids) || got.degraded != "" {
		t.Errorf("%s answered\n  %v marked %q\nwant\n  %v unmarked", got.what, got.ids, got.degraded, ids)
	}
	if !slices.Equal(got.passes, []string{pass}) {
		t.Errorf("%s records the passes %v, want %q", got.what, got.passes, pass)
	}
	if len(got.items) != len(projects) {
		t.Errorf("%s read the projects of %v, want %v", got.what, got.items, projects)
	}
	for _, project := range projects {
		if !slices.Equal(got.items[project], items) {
			t.Errorf("%s read %s by %v, want %v", got.what, project, got.items[project], items)
		}
	}
}

func (w *keptWorld) dropAPassIndex(t *testing.T) {
	t.Helper()
	requireFilteredIndexesReady(t, w.database, true)
	apitest.SeedExec(t, w.database, "drop a pass index", `drop index public.search_items_project_kind_author`)
	requireFilteredIndexesReady(t, w.database, false)
}

func (w *keptWorld) mostVectors(t *testing.T, kind, project string) int {
	t.Helper()
	graph, _ := store.MeaningGraphKindOf(kind)
	reach, err := store.ReadMeaningReach(t.Context(), w.database.Pool, []string{project}, []store.MeaningGraphKind{graph})
	if err != nil {
		t.Fatalf("read the reach of %s's %s vectors: %v", project, kind, err)
	}
	return int(searchkit.MeaningWalkBreakEvenVectorsForTest(int(w.depth.Load()), reach[kind][project].Copies))
}

// An issue, ask or message search whose filter keeps few items of a project reads those items'
// vectors alone: it answers, unmarked, what a server that reads every vector answers, and starts no
// walk, no count of a walk that ended short and no full read, for an author, a status, a span of
// dates and, for issues and asks, all of them together. So does a filter by an author and a status,
// or by an author and dates of issues, where the author has more items than the list may hold. Each
// issue was made long before the dates its last change lies in. A deleted message whose item and
// vector are still there is left out. The control is a search of each kind with an index of the
// listing gone: it walks the project's graph, ends short, reads every vector of the project and
// answers the same.
func TestAFilterThatKeepsFewItemsReadsThoseItemsAlone(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	each := func(t *testing.T, kind, project string, filters []keptFilter, check func(t *testing.T, filter keptFilter)) {
		for _, filter := range filters {
			t.Run(fmt.Sprintf("%s, %s, %s", kind, filter.name, filteredScope(project)), func(t *testing.T) { check(t, filter) })
		}
	}
	for at, kind := range keptKinds {
		alone := func(project string) func(t *testing.T, filter keptFilter) {
			return func(t *testing.T, filter keptFilter) {
				ids := w.readWhole(t, kind, project, filter)
				w.search(t, w.served, keptReader, kind, project, filter).require(t, ids, kind+" "+core.SearchOutcomeOK, keptProjects(project), "kept")
			}
		}
		each(t, kind, keptHome, keptFiltersOf(kind), alone(keptHome))
		each(t, kind, "", keptFilters[at:at+1], alone(""))
	}
	for _, kind := range keptKinds {
		t.Run(kind+", of an author of more items than the list may hold", func(t *testing.T) {
			defer w.depth.Store(keptDepth)
			w.depth.Store(2)
			author := keptFilter{name: "an author", author: true}
			few := []keptFilter{{name: "an author and a status", author: true, status: true}, keptFilters[len(keptFilters)-1]}
			if kind == "issue" {
				few = append(few, keptFilter{name: "an author and a date", author: true, since: keptRecent.Add(9 * time.Minute)})
			}
			for _, filter := range few {
				ids := w.readWhole(t, kind, keptHome, filter)
				if most, all := w.mostVectors(t, kind, keptHome), len(w.keeps(kind, []string{keptHome}, author)); len(ids) > most || all <= most {
					t.Fatalf("%s keeps %d of the author's %d rows and the list may hold %d, want the bound between them", filter.name, len(ids), all, most)
				}
				w.search(t, w.served, keptReader, kind, keptHome, filter).require(t, ids, kind+" "+core.SearchOutcomeOK, []string{keptHome}, "kept")
			}
		})
	}
	t.Run("a deleted message", func(t *testing.T) {
		ids := w.readWhole(t, "message", keptHome, keptFilters[0])
		apitest.SeedExec(t, w.database, "leave a deleted message's vector and item in place", `alter table messages disable trigger user`)
		apitest.SeedExec(t, w.database, "delete a message", `update messages set deleted_at = now() where id = $1::uuid`, ids[0])
		w.readRows(t)
		w.search(t, w.served, keptReader, "message", keptHome, keptFilters[0]).require(t, ids[1:], "message "+core.SearchOutcomeOK, []string{keptHome}, "kept")
	})
	for _, changed := range []struct {
		name, kind, table, change string
		filter                    keptFilter
	}{
		{"an ask of another author than its item", "ask", "asks", `update asks set author = jsonb_set(author, '{id}', '"alice"') where id::text = $1`, keptFilters[0]},
		{"an ask of another date than its item", "ask", "asks", `update asks set edited_at = '1999-01-01' where id::text = $1`, keptFilters[2]},
		{"an issue of another author than its item", "issue", "issues", `update issues set created_by = jsonb_set(created_by, '{id}', '"alice"') where key = $1`, keptFilters[0]},
	} {
		t.Run(changed.name, func(t *testing.T) {
			ids := w.readWhole(t, changed.kind, keptHome, changed.filter)
			apitest.SeedExec(t, w.database, "leave the item as it was written", `alter table `+changed.table+` disable trigger user`)
			apitest.SeedExec(t, w.database, "change the "+changed.kind, changed.change, ids[0])
			w.readRows(t)
			w.search(t, w.served, keptReader, changed.kind, keptHome, changed.filter).require(t, ids[1:], changed.kind+" "+core.SearchOutcomeOK, []string{keptHome}, "kept")
		})
	}
	w.dropAPassIndex(t)
	t.Run("control: an index of the listing gone", func(t *testing.T) {
		for at, kind := range keptKinds {
			each(t, kind, keptHome, keptFilters[at:at+1], func(t *testing.T, filter keptFilter) {
				w.search(t, w.served, keptReader, kind, keptHome, filter).require(t, w.readWhole(t, kind, keptHome, filter),
					kind+" "+core.MeaningFilteredIndexesMissingForTest.String(), []string{keptHome}, "kept", "walk", "short")
			})
		}
	})
}

// A search for a bare number of ten digits or more, such as a run's id, with no kind named reads its
// page by a statement of its own. With a filter that keeps few items it reads its issues, asks and
// messages from the filter's lists, as a search for words does, and answers all of them. The message
// that holds the number leads, though its vector is the farthest from the query of the messages that
// the filter keeps. The control is the same search with an index of the listing gone: it answers the
// same items by walks that end short, and is marked, as its comments cannot be counted either.
func TestASearchForABareNumberReadsAFiltersItemsAlone(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	author := keptFilters[0]
	var want []string
	for _, kind := range keptKinds {
		want = append(want, w.readWhole(t, kind, keptHome, author)...)
	}
	holder := want[len(want)-1]
	slices.Sort(want)
	reads := func(text, degraded string) (keptAnswer, map[string]int) {
		got := w.searchText(t, w.served, keptReader, text, "", keptHome, author)
		if len(got.ids) == 0 || got.ids[0] != holder || !slices.Equal(slices.Sorted(slices.Values(got.ids)), want) || got.degraded != degraded {
			t.Errorf("the search for %q answered\n  %v marked %q\nwant %s first of\n  %v marked %q", text, got.ids, got.degraded, holder, want, degraded)
		}
		by := map[string]int{}
		for _, item := range got.items[keptHome] {
			by[item]++
		}
		return got, by
	}
	if got, by := reads(keptRunID, ""); by["kept"] != len(keptKinds) || by["walk"]+by["short"] != 0 {
		t.Errorf("the search for a bare number read %v, want each of %v from its list and no walk", got.items, keptKinds)
	}
	w.dropAPassIndex(t)
	if got, by := reads(keptRunID+" ", contracts.SearchDegradedMeaningPartial); by["short"] != len(keptKinds) {
		t.Errorf("control: with an index of the listing gone the search read %v, want each of %v by a walk that ends short", got.items, keptKinds)
	}
}

// The read of a filter's items hands up no more rows than a search takes from an arm, and those are
// the nearest: the statement that a search of each kind sends, with that limit lowered below what the
// filter keeps, answers the first of the rows that it answers as sent.
func TestAFiltersItemsPastTheRowLimitAnswerTheNearest(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	tracer := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer = w.clock, tracer
	_, _, _, served := testserver.NewRegisteredTestServer(t, options)
	const rows = 5
	limit := *searchkit.SearchWindowLimitForTest()
	for _, kind := range keptKinds {
		tracer.take()
		filter := w.sinceTheNewest(t, kind, 2*rows)
		w.search(t, served, keptReader, kind, keptHome, filter)
		sent := slices.DeleteFunc(tracer.take(), func(sent forcedWalkSent) bool { return !strings.HasPrefix(sent.sql, "/* meaning kept ") })
		if len(sent) != 1 || strings.Count(sent[0].sql, limit) != 1 {
			t.Fatalf("the %s search of %s sent %d reads of its items, want 1 that names %q once", kind, filter.name, len(sent), limit)
		}
		answered := func(sql string) []string {
			current, ids := vectorPartsRun(t, vectorPartsTx(t, w.database), explaintest.Statement{SQL: sql, Args: forcedWalkArgs(sent[0].args)})
			if !current {
				t.Fatalf("the read of the %s items finds an index of the listing gone", kind)
			}
			return ids
		}
		all := answered(sent[0].sql)
		if len(all) != 2*rows {
			t.Fatalf("the read of the %s items of %s answers %d rows, want %d", kind, filter.name, len(all), 2*rows)
		}
		if got := answered(strings.Replace(sent[0].sql, limit, fmt.Sprintf("limit %d", rows), 1)); !slices.Equal(got, all[:rows]) {
			t.Errorf("the read of the %s items with a limit of %d answers\n  %v\nwant the nearest,\n  %v", kind, rows, got, all[:rows])
		}
	}
}

type sentRead struct {
	explaintest.Statement
	settings []string
}

func (r *forcedWalkTracer) read(t *testing.T, marker string) sentRead {
	t.Helper()
	all := r.take()
	at := slices.IndexFunc(all, func(sent forcedWalkSent) bool { return strings.HasPrefix(sent.sql, marker) })
	if at < 0 {
		t.Fatalf("the search sent no statement that starts with %q", marker)
	}
	read := sentRead{Statement: explaintest.Statement{SQL: all[at].sql, Args: forcedWalkArgs(all[at].args)}}
	for _, sent := range all[:at] {
		arguments := forcedWalkArgs(sent.args)
		if sent.pid != all[at].pid || len(arguments) != 2 || !strings.HasPrefix(fmt.Sprint(arguments[0]), "enable_") {
			continue
		}
		read.settings = append(read.settings, fmt.Sprintf("set local %s = %s", arguments[0], arguments[1]))
	}
	return read
}

func (r sentRead) plan(t *testing.T, database *store.Store) json.RawMessage {
	t.Helper()
	return explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, r.SQL, append([]string{"set local plan_cache_mode = force_custom_plan"}, r.settings...), r.Args...)
}

func (w *keptWorld) traced(t *testing.T) (*api.ServerForTest, *forcedWalkTracer) {
	t.Helper()
	tracer := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer = w.clock, tracer
	_, _, _, served := testserver.NewRegisteredTestServer(t, options)
	served.MeaningGraphTuning = w.served.MeaningGraphTuning
	return served, tracer
}

func (w *keptWorld) sent(t *testing.T, served *api.ServerForTest, tracer *forcedWalkTracer, kind string, filter keptFilter) sentRead {
	t.Helper()
	tracer.take()
	w.search(t, served, keptReader, kind, keptHome, filter)
	return tracer.read(t, "/* meaning kept ")
}

func (r sentRead) with(values map[string]string, since, from, to time.Time) sentRead {
	arguments := slices.Clone(r.Args)
	for at, argument := range arguments {
		switch value := argument.(type) {
		case string:
			arguments[at] = cmp.Or(values[value], value)
		case *time.Time:
			if value != nil && value.Equal(since) {
				arguments[at] = &from
			} else if value != nil {
				arguments[at] = &to
			}
		}
	}
	return sentRead{Statement: explaintest.Statement{SQL: r.SQL, Args: arguments}, settings: r.settings}
}

type itemsRead struct {
	name     string
	control  bool
	byAuthor bool
	most     int
	sent     sentRead
	cost     itemsCost
}

type itemsCost struct {
	rows, pages, lookups float64
}

func itemsReads(name string, few sentRead, since time.Time) []*itemsRead {
	with := func(author, status string, from, to time.Time) sentRead {
		return few.with(map[string]string{keptAuthor: author, keptStatus: status}, since, from, to)
	}
	reads := []*itemsRead{{name: name, sent: few}, {name: name + ", most items", sent: with("alice", "triage", keptMadeAt, keptNewestEnd)}}
	if !since.IsZero() {
		reads = append(reads, &itemsRead{name: name + ", the newest items", sent: with(keptAuthor, keptStatus, keptNewest, keptNewestEnd)})
	}
	return reads
}

func (r *itemsRead) measure(t *testing.T, database *store.Store) (itemsCost, json.RawMessage) {
	t.Helper()
	plan := r.sent.plan(t, database)
	top := explaintest.Nodes(t, plan)[0]
	cost := itemsCost{pages: top.SharedHitBlocks + top.SharedReadBlocks}
	for _, scan := range explaintest.ScanReads(t, plan) {
		cost.rows += scan.RowsRead
		if slices.Contains(itemsRelations, scan.Relation) {
			cost.lookups += scan.Node.Loops
		}
	}
	return cost, plan
}

var itemsRelations = []string{"issues", "search_items"}

var rangeOfAuthor = regexp.MustCompile(strings.NewReplacer("COLUMNS", regexp.QuoteMeta("(s.project_key, s.kind, (s."+store.FilteredPassAuthorIDSQL+"))"), "VALUES", `\([^(),]+, '[a-z]+', q\.author_filter\)`).Replace(
	`COLUMNS >= \((?P<project>[^(),]+), (?P<kind>'[a-z]+'), q\.author_filter\) and COLUMNS <= VALUES`))

func scansOfAnyProject(t *testing.T, plan json.RawMessage) []string {
	t.Helper()
	var scans []string
	for _, scan := range explaintest.IndexScans(t, plan) {
		items, issues := strings.HasPrefix(scan.Index, "search_items"), strings.HasPrefix(scan.Index, "issues")
		if (items || issues) && !strings.Contains(scan.Cond, "project_key") && !(issues && strings.Contains(scan.Cond, "(key = ")) {
			scans = append(scans, scan.String()+" "+scan.Cond)
		}
	}
	return scans
}

func (r *itemsRead) requireOwnItems(t *testing.T, plan json.RawMessage) {
	t.Helper()
	if r.control {
		return
	}
	for _, relation := range itemsRelations {
		if scans := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(scans) > 0 {
			t.Errorf("%s reads %s by %v, which starts from no project and no key\n%s", r.name, relation, scans, explaintest.Outline(t, plan))
		}
	}
	if scans := scansOfAnyProject(t, plan); len(scans) > 0 {
		t.Errorf("%s reads by %v, which name no project\n%s", r.name, scans, explaintest.Outline(t, plan))
	}
	items := 0.0
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation == "search_items" {
			items += scan.RowsRead
		}
	}
	if r.most > 0 && items > float64(r.most) {
		t.Errorf("%s reads %.0f items, want at most the %d after which it stops\n%s", r.name, items, r.most, explaintest.Outline(t, plan))
	}
	if r.byAuthor && !slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
		return scan.Index == "search_items_project_kind_author" && strings.Contains(scan.Cond, store.FilteredPassAuthorIDSQL)
	}) {
		t.Errorf("%s finds no item by the author in its index\n%s", r.name, explaintest.Outline(t, plan))
	}
}

func addItems(t *testing.T, database *store.Store, kinds []string, project string, first, count int, rank, author, status string, written time.Time) {
	t.Helper()
	apitest.SeedExec(t, database, fmt.Sprintf("%d more items of %s", count, project), `
		with made as (
			insert into issues select r.* from generate_series($2::int, $2 + $3 - 1) n
			  join issues t on t.key = (select i.key from issues i where i.project_key = $1 order by i.number limit 1)
			  cross join lateral jsonb_populate_record(t, jsonb_build_object('key', $1 || '-' || n, 'number', n, 'rank', $4 || lpad(n::text, 9, '0'),
				'created_by', jsonb_build_object('kind', 'user', 'id', $5::text), 'status', $6::text, 'created_at', $7::timestamptz, 'updated_at', $7 + n * interval '1 millisecond')) r
			returning key, project_key, created_by, updated_at),
		times as (insert into issue_list_times (key, updated_at) select m.key, m.updated_at from made m)
		insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, text, search)
		select k.kind, case k.kind when 'issue' then m.key else md5(k.kind || m.key)::uuid::text end, m.project_key, m.key, m.created_by, m.updated_at, k.kind, m.key, 'listed', ''
		  from made m cross join unnest($8::text[]) as k(kind) order by k.kind, m.updated_at`,
		project, first, count, rank, author, status, written, kinds)
	if slices.Contains(kinds, "document") {
		apitest.SeedExec(t, database, "the documents of those items", `
			insert into artifacts select r.* from search_items s cross join (select * from artifacts where kind = 'doc' limit 1) a
			  cross join lateral jsonb_populate_record(a::artifacts, jsonb_build_object('id', s.id, 'slug', s.id, 'ref_key', null,
				'project_key', s.project_key, 'issue_key', s.issue_key, 'is_primary', false, 'role', null, 'created_by', s.author)) r
			 where s.kind = 'document' and s.text = 'listed'
			on conflict (id) do nothing`)
	}
	if slices.Contains(kinds, "comment") {
		apitest.SeedExec(t, database, "the comments of those items", `
			insert into comments select r.* from search_items s cross join (select * from comments where deleted_at is null and artifact_id is null limit 1) c
			  cross join lateral jsonb_populate_record(c::comments, jsonb_build_object('id', s.id, 'issue_key', s.issue_key, 'author', s.author, 'created_at', s.written_at, 'edited_at', null)) r
			 where s.kind = 'comment' and s.text = 'listed'
			on conflict (id) do nothing`)
	}
}

// A filter that keeps more items than the bound costs its search the list of them and no vector: the
// read that a search of each kind sends reads vectors for as many items as the bound allows, and none
// with one item more.
func TestAFilterPastTheBoundReadsNoVectorOfItsItems(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	served, tracer := w.traced(t)
	for _, kind := range keptKinds {
		most := w.mostVectors(t, kind, keptHome)
		for _, side := range []struct {
			items int
			reads bool
		}{{most, true}, {most + 1, false}} {
			sent := w.sent(t, served, tracer, kind, w.sinceTheNewest(t, kind, side.items))
			read := 0.0
			plan := sent.plan(t, w.database)
			for _, scan := range explaintest.ScanReads(t, plan) {
				if strings.HasPrefix(scan.Relation, "meaning_vectors") {
					read += scan.RowsRead
				}
			}
			if read > 0 != side.reads {
				t.Errorf("the read of %d %s items visits %.0f vectors with a bound of %d, want some: %t\n%s", side.items, kind, read, most, side.reads, explaintest.Outline(t, plan))
			}
		}
	}
}

func keepItemsWithoutWords(t *testing.T, database *store.Store) {
	t.Helper()
	if err := storetest.RunScript(t.Context(), database.Pool, `do $$ declare i record; begin
		for i in select indexname from pg_indexes where tablename = 'search_items' and indexdef ~ 'USING (bm25|gin)' loop execute format('drop index public.%I', i.indexname); end loop; end $$`); err != nil {
		t.Fatalf("drop the word indexes, which no read of items takes: %v", err)
	}
	for _, table := range []string{"issues", "search_items", "artifacts", "comments"} {
		apitest.SeedExec(t, database, "write "+table+" without its triggers", `alter table `+table+` disable trigger user`)
	}
}

func requireNoItemOfAnotherProjectVisited(t *testing.T, database *store.Store, kinds []string, home, other string, reads []*itemsRead) {
	t.Helper()
	const own, hidden = 500, 12_000
	const mostRows, mostPages = 4 * own, 3 * own / 20
	keepItemsWithoutWords(t, database)
	if err := storetest.RunScript(t.Context(), database.Pool, `do $$ declare i record; begin
		for i in select indexname from pg_indexes where tablename in ('issues', 'search_items') and indexdef ~ 'USING btree \(project_key' and indexdef !~ 'WHERE' loop
			execute format('alter index public.%I set (fillfactor = 10)', i.indexname); end loop; end $$`); err != nil {
		t.Fatalf("leave room in the indexes that start with the project: %v", err)
	}
	addItems(t, database, kinds, home, 100_000, own, "z", "alice", "triage", keptMadeAt)
	apitest.SeedExec(t, database, "build the indexes of issues with that room", `reindex table issues`)
	apitest.SeedExec(t, database, "build the indexes of items with that room", `reindex table search_items`)
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) issues, issue_list_times, search_items, artifacts, comments`); err != nil {
		t.Fatalf("vacuum the listed tables: %v", err)
	}
	var current bool
	if err := database.Pool.QueryRow(t.Context(), "select "+store.FilteredPassIndexesCurrentSQL).Scan(&current); err != nil || !current {
		t.Fatalf("the indexes of a read of items are current: %t, %v, want them all", current, err)
	}
	for _, read := range reads {
		var plan json.RawMessage
		read.cost, plan = read.measure(t, database)
		read.requireOwnItems(t, plan)
	}
	addItems(t, database, kinds, home, 200_000, own/100, "z", keptAuthor, keptStatus, keptNewest)
	addItems(t, database, kinds, other, 100_000, hidden/3, "0", keptAuthor, keptStatus, keptRecent)
	addItems(t, database, kinds, other, 200_000, hidden/3, "0", keptAuthor, keptStatus, keptNewest)
	addItems(t, database, kinds, other, 300_000, hidden/3, "0", "alice", "triage", keptMadeAt)
	for _, state := range []string{"before an analyze", "after an analyze"} {
		for _, read := range reads {
			cost, plan := read.measure(t, database)
			t.Logf("%s, %s: %.0f to %.0f rows, %.0f to %.0f pages in %.0f look-ups", read.name, state, read.cost.rows, cost.rows, read.cost.pages, cost.pages, cost.lookups)
			read.requireOwnItems(t, plan)
			if grew := cost.rows > read.cost.rows+mostRows || cost.pages > read.cost.pages+cost.lookups+mostPages; grew != read.control {
				t.Errorf("%s: %s, with %d items more in %s, the read visits %.0f rows in %.0f pages, and %.0f in %.0f without them, want it to grow: %t\n%s",
					read.name, state, hidden, other, cost.rows, cost.pages, read.cost.rows, read.cost.pages, read.control, explaintest.Outline(t, plan))
			}
		}
		apitest.SeedExec(t, database, "analyze", `analyze issues, issue_list_times, search_items, artifacts, comments`)
	}
}

// The read of a filter's items visits none of the items that a project outside the search holds, so
// neither its time nor the step it leaves in the search's record grows with them. The reads that
// searches of one project send, for filters that keep few of its items, most of them, or those
// newer than the planner knows of, are planned while the project holds nearly every item, after
// another project took many that pass each filter, and after an analyze told the planner of those.
// A plan that changes may visit each of the project's own items and issues in the table and by an
// index, which is far less than the other project holds. The indexes that start with the project
// are left with much room, so that no plan takes one because it is the smallest. An index can
// become one level taller, so each look-up may visit one page more. Each read reaches an item or an
// issue by a condition of an index, since a scan without one visits every project's, an author's
// few items by the author, and by dates alone no more items than those after which it stops. The
// control is a read whose test of the project no index can serve: it visits the other project's
// items.
func TestTheReadOfAFiltersItemsVisitsNoItemOfAnotherProject(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	served, tracer := w.traced(t)
	var reads []*itemsRead
	for _, kind := range keptKinds {
		for _, filter := range keptFilters {
			of := itemsReads(kind+", "+filter.name, w.sent(t, served, tracer, kind, filter), filter.since)
			of[0].byAuthor = filter.author && !filter.status && filter.since.IsZero()
			if kind != "issue" && !filter.author && !filter.status {
				for _, read := range of {
					read.most = w.mostVectors(t, kind, keptHome) + 1
				}
			}
			reads = append(reads, of...)
		}
	}
	anywhere := w.sent(t, served, tracer, "ask", keptFilters[0])
	anywhere.SQL = rangeOfAuthor.ReplaceAllString(anywhere.SQL, "(nullif(s.project_key = $project, false) is not null) and s.kind = $kind")
	reads = append(reads, &itemsRead{name: "control: the project tested by no index", control: true, sent: anywhere})
	requireNoItemOfAnotherProjectVisited(t, w.database, keptKinds, keptHome, keptHidden, reads)
}

// A filter's items are read alone while they hold at most as many vectors as the bound, and past it
// the arm walks its graph as it does without the listing, unmarked. On both sides of the bound the
// other way answers the same: the listing's read answers every row that passes, and the walk the
// nearest of them, as many as its depth: a shallower walk moves the bound below the smaller filter,
// and a deeper one past the greater. Each walk explores the whole graph here, because one that
// explores as many vectors as its depth is approximate and can miss a near one. The fixture's
// vectors have one order by their first dimensions, which the graphs hold in half precision, and by
// all of them, and lie further apart than that rounds. The bound counts vectors: a message whose
// text takes several windows counts once for each.
func TestAFilterIsReadFromItsItemsUpToTheWalksBreakEven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		depth  int
		copies int64
		most   int64
	}{{1000, 53_000, 4203}, {1000, 400_000, 20_000}, {1000, 525_642, 26_282}, {150, 27_496, 1172}} {
		if most := searchkit.MeaningWalkBreakEvenVectorsForTest(row.depth, row.copies); most != row.most {
			t.Errorf("a walk of depth %d over %d vectors breaks even at %d, want %d", row.depth, row.copies, most, row.most)
		}
	}
	w := newKeptWorld(t)
	w.hold = func(seen core.MeaningItemSeenForTest) []string {
		if core.MeaningItemSeenKindForTest(&seen) != searchkit.MeaningWalkItemForTest {
			return nil
		}
		return []string{"set local hnsw.ef_search = 1000"}
	}
	for _, kind := range keptKinds {
		t.Run(kind, func(t *testing.T) {
			defer w.depth.Store(keptDepth)
			most := w.mostVectors(t, kind, keptHome)
			for _, side := range []struct{ rows, keptAt, walkAt int }{{most, keptDepth, keptDepth - 2}, {most + 1, 2 * keptDepth, keptDepth}} {
				filter := w.sinceTheNewest(t, kind, side.rows)
				ids := w.readWhole(t, kind, keptHome, filter)
				if len(ids) != side.rows || side.rows <= side.walkAt {
					t.Fatalf("%s keeps %d rows, want %d, more than the walk's depth %d", filter.name, len(ids), side.rows, side.walkAt)
				}
				w.depth.Store(int64(side.keptAt))
				w.search(t, w.served, keptReader, kind, keptHome, filter).require(t, ids, kind+" "+core.SearchOutcomeOK, []string{keptHome}, "kept")
				w.depth.Store(int64(side.walkAt))
				w.search(t, w.served, keptReader, kind, keptHome, filter).require(t, ids[:side.walkAt],
					kind+" "+core.MeaningFilteredRowBoundForTest.String(), []string{keptHome}, "kept", "walk")
			}
		})
	}
	t.Run("a message of several vectors", func(t *testing.T) {
		few := w.sinceTheNewest(t, "message", w.mostVectors(t, "message", keptHome))
		ids := w.readWhole(t, "message", keptHome, few)
		w.search(t, w.served, keptReader, "message", keptHome, few).require(t, ids, "message "+core.SearchOutcomeOK, []string{keptHome}, "kept")
		added := w.mostVectors(t, "message", keptHome)
		apitest.SeedExec(t, w.database, "more windows of one message", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select e.kind, split_part(e.id, '#', 1) || '#k' || n, 'another window of the message', md5(n::text), md5(n::text), e.model, e.embedding, now(), e.covers, e.project_key
			  from embeddings e cross join generate_series(1, $2::int) n
			 where e.kind = 'message_block' and split_part(e.id, '#', 1) = 'message/' || $1`, ids[0], added)
		apitest.SeedExec(t, w.database, "analyze the added windows", `analyze meaning_vectors`)
		if most := w.mostVectors(t, "message", keptHome); most < len(ids) || most >= len(ids)+added {
			t.Fatalf("the bound is %d with %d messages of %d vectors, want it between them", most, len(ids), len(ids)+added)
		}
		got := w.search(t, w.served, keptReader, "message", keptHome, few)
		if got.degraded != "" || !slices.Equal(got.passes, []string{"message " + core.MeaningFilteredRowBoundForTest.String()}) || !slices.Contains(got.items[keptHome], "walk") {
			t.Errorf("%s with %d vectors of %d messages read %v, recorded %v and is marked %q, want the walk, past the bound and unmarked",
				got.what, len(ids)+added, len(ids), got.items, got.passes, got.degraded)
		}
	})
}

// The record of a search of several projects names one of its lists, with that list's own time: the
// list that ended worst, however fast, and the slowest of lists that ended alike, whichever of them
// is read last.
func TestTheRecordNamesOneListWithItsOwnTime(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.served.MeaningQueueHelpers = -1
	const slow, fast = 800 * time.Millisecond, 5 * time.Millisecond
	author, status := keptFilters[0], keptFilters[1]
	for _, row := range []struct {
		name       string
		filter     keptFilter
		home, side time.Duration
		sideItems  []string
		outcome    string
		took       time.Duration
	}{
		{"a fast list past its bound beside a slow whole one", status, slow, fast, []string{"kept", "walk", "short"}, core.MeaningFilteredRowBoundForTest.String(), fast},
		{"two whole lists, the first slower", author, slow, fast, []string{"kept"}, core.SearchOutcomeOK, slow},
		{"two whole lists, the second slower", author, fast, slow, []string{"kept"}, core.SearchOutcomeOK, slow},
	} {
		t.Run(row.name, func(t *testing.T) {
			w.hold = func(seen core.MeaningItemSeenForTest) []string {
				if core.MeaningItemSeenKindForTest(&seen) == searchkit.MeaningKeptItemForTest {
					w.clock.Advance(map[string]time.Duration{keptHome: row.home, keptSide: row.side}[core.MeaningItemSeenProjectsForTest(&seen)[0]])
				}
				return nil
			}
			got := w.search(t, w.served, keptReader, "issue", "", row.filter)
			if !slices.Equal(got.items[keptHome], []string{"kept"}) || !slices.Equal(got.items[keptSide], row.sideItems) {
				t.Fatalf("%s read %v, want a whole list of %s, and %v of %s", got.what, got.items, keptHome, row.sideItems, keptSide)
			}
			if !slices.Equal(got.passes, []string{"issue " + row.outcome}) || !slices.Equal(got.times, []time.Duration{row.took}) {
				t.Errorf("%s records %v in %v, want one list, issue %s in %v", got.what, got.passes, got.times, row.outcome, row.took)
			}
		})
	}
}

// The time that a list of a filter's items takes is none of the time that a walk of a graph not
// recorded warm has: a search whose list takes longer than that and passes its bound still answers
// what its walk finds, unmarked. The control is a search whose cold walks have no time at all: it
// answers nothing and is marked.
func TestAListThatPassesItsBoundLeavesAColdGraphItsWalk(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.hold = func(seen core.MeaningItemSeenForTest) []string {
		if core.MeaningItemSeenKindForTest(&seen) == searchkit.MeaningKeptItemForTest {
			w.clock.Advance(searchkit.MeaningColdBudgetForTest + 100*time.Millisecond)
			return nil
		}
		return []string{"set local hnsw.ef_search = 1000"}
	}
	for _, kind := range keptKinds {
		t.Run(kind, func(t *testing.T) {
			filter := w.sinceTheNewest(t, kind, w.mostVectors(t, kind, keptHome)+1)
			ids := w.readWhole(t, kind, keptHome, filter)[:keptDepth]
			graph, _ := store.MeaningGraphKindOf(kind)
			apitest.SeedExec(t, w.database, "forget that the graph was read", `delete from public.meaning_vectors_residency where graph_oid = to_regclass('public.' || $1)`,
				store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(keptHome), graph.Key))
			pass := kind + " " + core.MeaningFilteredRowBoundForTest.String()
			w.search(t, w.served, keptReader, kind, keptHome, filter).require(t, ids, pass, []string{keptHome}, "kept", "walk")
			w.served.MeaningColdBudget = time.Nanosecond
			defer func() { w.served.MeaningColdBudget = 0 }()
			if got := w.search(t, w.served, keptReader, kind, keptHome, filter); len(got.ids) != 0 || got.degraded != contracts.SearchDegradedMeaningPartial {
				t.Errorf("control: %s, with no time for a cold walk, answered %v marked %q, want nothing, %s", got.what, got.ids, got.degraded, contracts.SearchDegradedMeaningPartial)
			}
		})
	}
}

// Nor does other work that ends before that walk take any of its time. With one connection, the issues'
// list passes its bound, then a list, a count or an exact read of another kind takes longer than a cold
// walk has and completes, and the issues' cold walk still answers what it answers from a warm graph.
func TestWorkBeforeAColdGraphsWalkTakesNoneOfItsTime(t *testing.T) {
	t.Parallel()
	for _, work := range []struct {
		name, kind string
		item       core.MeaningItemKindForTest
	}{
		{"a list of messages", "message", searchkit.MeaningKeptItemForTest},
		{"a count of comments", "comment", searchkit.MeaningPassItemForTest},
		{"an exact read of the counted comments", "comment", searchkit.MeaningCodeItemForTest},
	} {
		t.Run(work.name, func(t *testing.T) {
			requireColdWalkAfter(t, work.kind, work.item)
		})
	}
}

// A list takes half of its share of the search's time, so that the walk after it has as much, and
// puts back each planner setting that it changed, which its transaction would keep.
func TestAListLeavesTheWalkAfterItTimeAndThePlannersSettings(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	served, tracer := w.traced(t)
	for _, kind := range keptKinds {
		tracer.take()
		w.search(t, served, keptReader, kind, keptHome, w.sinceTheNewest(t, kind, w.mostVectors(t, kind, keptHome)+1))
		sent := tracer.take()
		find := func(marker string) int {
			at := slices.IndexFunc(sent, func(sent forcedWalkSent) bool { return strings.HasPrefix(sent.sql, "/* meaning "+marker+" ") })
			if at < 0 {
				t.Fatalf("the %s search sent no %s", kind, marker)
			}
			return at
		}
		settings := func(of forcedWalkSent, sent []forcedWalkSent) map[string]string {
			set := map[string]string{}
			for _, one := range sent {
				if arguments := forcedWalkArgs(one.args); one.pid == of.pid && len(arguments) == 2 && strings.Contains(one.sql, "set_config") {
					set[fmt.Sprint(arguments[0])] = fmt.Sprint(arguments[1])
				}
			}
			return set
		}
		list, walk := find("kept"), find("walk")
		before, after := settings(sent[list], sent[:list]), settings(sent[list], sent[list+1:])
		reserve := int(searchkit.MeaningShareReserveForTest.Milliseconds())
		half, err := strconv.Atoi(before["statement_timeout"])
		whole, walkErr := strconv.Atoi(settings(sent[walk], sent[:walk])["statement_timeout"])
		if err != nil || walkErr != nil || half < 1 || max(2*half+reserve-whole, whole-reserve-2*half) > 1 {
			t.Errorf("a list of %ss may take %d ms, and the walk after it, at the same time, %d (%v, %v), want half of that less the reserve of %d", kind, half, whole, err, walkErr, reserve)
		}
		changed := 0
		for name, value := range before {
			if strings.HasPrefix(name, "enable_") && value == "off" {
				changed++
				if after[name] != "on" {
					t.Errorf("a list of %ss leaves %s %q, want it on again", kind, name, after[name])
				}
			}
		}
		if changed == 0 {
			t.Errorf("a list of %ss changed no planner setting, want some", kind)
		}
	}
}

// The list of a filter that tests items and their issues starts from the first set that is no
// larger than the list may hold, the author's items or those of the dates, and otherwise from the
// issues. At every bound from one to past those sets it holds each item that passes once, and says
// that it is past its bound from one item or vector more, and holds no item whose issue has left the
// project. Each set is the first at some bound, and
// the author's items and those of the dates also where the filter's other test drops some of them.
// The plan shows that the list holds the items that pass and no other, though a later test of the
// filter would drop them, that it reads the items of the dates only where the author's do not lead,
// and that it starts from the issues only where neither set leads.
func TestAListIsWholeFromWhicheverSetItStarts(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	served, tracer := w.traced(t)
	first := func(what, query string, into []any, arguments ...any) {
		t.Helper()
		if err := w.database.Pool.QueryRow(t.Context(), query, arguments...).Scan(into...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, table := range []string{"issues", "asks", "messages", "search_items"} {
		apitest.SeedExec(t, w.database, "write "+table+" without its triggers", `alter table `+table+` disable trigger user`)
	}
	apitest.SeedExec(t, w.database, "an issue that went to another project before its items did, with an ask and a message on it", `
		with moved as (update issues set project_key = $2, number = number + 100000 where key = (select key from issues where project_key = $1 and status = $3
		                 and created_by ->> 'id' = 'alice' and title not like 'Kept thread%' order by updated_at limit 1) returning key),
		     items as (update search_items s set issue_key = moved.key from moved where (s.kind, s.id) in (
		                 select distinct on (s.kind) s.kind, s.id from search_items s join issues i on i.key = s.issue_key
		                  where s.project_key = $1 and s.kind in ('ask', 'message') and s.author ->> 'id' = 'alice' and i.status = $3
		                  order by s.kind, s.written_at) returning s.kind, s.id, s.issue_key),
		     ask as (update asks a set issue_key = items.issue_key from items where items.kind = 'ask' and items.id = a.id::text)
		update messages m set issue_key = items.issue_key from items where items.kind = 'message' and items.id = m.id::text`, keptHome, keptSide, keptStatus)
	for _, kind := range keptKinds {
		graph, _ := store.MeaningGraphKindOf(kind)
		changed, starts := "s.written_at", []string{"dates", "issues"}
		filters := []keptFilter{{name: "an author and a status", author: true, status: true},
			{name: "an author, a status and dates", author: true, status: true, since: keptOld, until: keptNewestEnd}}
		if kind == "issue" {
			changed, starts = "i.updated_at", []string{"issues"}
			filters = append(filters, keptFilter{name: "an author and dates", author: true, since: keptOld, until: keptNewestEnd})
		} else {
			filters = append(filters, keptFilter{name: "a status and dates", status: true, since: keptOld, until: keptNewestEnd})
		}
		for _, filter := range filters {
			var status string
			writers, wanted := []string{""}, slices.Clone(starts)
			if filter.author {
				writers, wanted = []string{"alice", keptAuthor}, append(wanted, "author")
			}
			if filter.status {
				status = keptStatus
			}
			spans := [][2]time.Time{{keptMadeAt, keptNewestEnd}}
			if filter.since.IsZero() {
				wanted = slices.DeleteFunc(wanted, func(start string) bool { return start == "dates" })
			} else {
				spans = append(spans, [2]time.Time{keptOld.Add(5 * time.Minute), keptOld.Add(15 * time.Minute)}, [2]time.Time{keptNewest, keptNewestEnd})
			}
			if filter.author && slices.Contains(wanted, "dates") {
				wanted = append(wanted, "dates, dropping", "author, dropping")
			}
			sent := w.sent(t, served, tracer, kind, filter)
			var started, planned []string
			for at := range len(spans) * len(writers) {
				span, writer := spans[at/len(writers)], writers[at%len(writers)]
				what := fmt.Sprintf("%ss of %s (%s), from %s to %s", kind, filter.name, writer, span[0].Format(time.DateTime), span[1].Format(time.DateTime))
				var written, dated, items, others, outside int
				var want []string
				first("read the items that pass", `
					with own as (select s.id, s.written_at, $3 = '' or s.author ->> 'id' = $3 as mine, i.project_key = $1 and ($4 = '' or i.status = $4) as listed, `+changed+` >= $5 and `+changed+` < $6 as within
					               from search_items s join issues i on i.key = s.issue_key where s.project_key = $1 and s.kind = $2)
					select count(*) filter (where mine), count(*) filter (where written_at >= $5 and written_at < $6), count(*) filter (where mine and listed and within),
					       count(*) filter (where not mine and listed and within), count(*) filter (where mine and listed and not within),
					       (select coalesce(array_agg(v.owner_id order by v.owner_id), '{}') from meaning_vectors v join own on own.id = v.owner_id where mine and listed and within and v.project_key = $1 and v.kind = $7)
					  from own`,
					[]any{&written, &dated, &items, &others, &outside, &want}, keptHome, kind, writer, status, span[0], span[1], graph.VectorKind)
				read := sent.with(map[string]string{keptAuthor: writer}, filter.since, span[0], span[1])
				for bound := 1; bound <= max(written, dated)+2; bound++ {
					start := "issues"
					switch {
					case filter.author && written <= bound:
						start = "author"
					case slices.Contains(wanted, "dates") && dated <= bound:
						start = "dates"
					}
					read.Args[len(read.Args)-1] = int64(bound)
					current, got, past := read.list(t, w.database)
					if !current || past != (max(items, len(want)) > bound) || !past && !slices.Equal(got, want) {
						t.Errorf("%s, at most %d, from the %s: the list is past its bound %t and holds %v, want %t (%d items) and %v", what, bound, start, past, got, max(items, len(want)) > bound, items, want)
					}
					if once := start + " of " + what; !slices.Contains(planned, once) {
						planned = append(planned, once)
						plan := read.plan(t, w.database)
						if fromIssues := slices.ContainsFunc(explaintest.ScanReads(t, plan), func(scan explaintest.ScanRead) bool {
							return scan.Relation == "issues" && scan.Node.Loops > 0 && !strings.Contains(scan.Node.IndexCond+scan.Node.RecheckCond, "(key = ")
						}); fromIssues != (start == "issues") {
							t.Errorf("%s, at most %d: the list starts from the issues: %t, want it to start from the %s\n%s", what, bound, fromIssues, start, explaintest.Outline(t, plan))
						}
						if ran := ranList(t, plan, "_kept_written"); slices.Contains(wanted, "dates") && ran != (start != "author") {
							t.Errorf("%s, at most %d: the list reads the items of the dates: %t, want them read only where the author has more items than it may hold\n%s", what, bound, ran, explaintest.Outline(t, plan))
						}
						held := -1
						for _, node := range explaintest.Nodes(t, plan) {
							if strings.HasSuffix(node.SubplanName, "_kept_items") {
								held = int(node.Rows)
							}
						}
						if listed := min(items, bound+1); held != listed {
							t.Errorf("%s, at most %d, from the %s: the list holds %d items, want the %d that pass\n%s", what, bound, start, held, listed, explaintest.Outline(t, plan))
						}
					}
					if !past && len(want) > 0 {
						started = append(started, start)
					}
					if start == "dates" && others > 0 || start == "author" && outside > 0 {
						started = append(started, start+", dropping")
					}
				}
			}
			for _, start := range wanted {
				if !slices.Contains(started, start) {
					t.Errorf("%ss of %s: no list starts from the %s, want one that holds a vector, or that drops an item of the set", kind, filter.name, start)
				}
			}
		}
	}
}

func ranList(t *testing.T, plan json.RawMessage, list string) bool {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return slices.ContainsFunc(nodes, func(node explaintest.Node) bool {
		if node.Relation != "search_items" || node.Loops == 0 {
			return false
		}
		for node.Parent >= 0 && !strings.HasSuffix(node.SubplanName, list) {
			node = nodes[node.Parent]
		}
		return strings.HasSuffix(node.SubplanName, list)
	})
}

func (r sentRead) list(t *testing.T, database *store.Store) (current bool, owners []string, past bool) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the list's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, setting := range r.settings {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var text string
	if err := tx.QueryRow(t.Context(), r.SQL, r.Args...).Scan(&current, &text); err != nil {
		t.Fatalf("run the list: %v", err)
	}
	var rows []struct {
		Owner string `json:"meaning_owner"`
	}
	if err := json.Unmarshal([]byte(text), &rows); err != nil {
		t.Fatalf("read the list's rows: %v", err)
	}
	for _, row := range rows {
		owners = append(owners, row.Owner)
	}
	slices.Sort(owners)
	return current, owners, text == "null"
}

// Nor does a read by an author visit another project's items where they are the cheaper ones to
// scan: a hidden project holds 7 of 10 items, one author wrote 19 of 20 in each project, and the
// table lies in the order of kind and time. Each kind's list, below its bound and past it, and the
// count of comments then scan at most as many items of the kind as the searched project has, with
// pages that cost what a disk's do and what an SSD's do. The control is the author's list with one
// test for the project and one for the kind, which PostgreSQL answers from an index that starts with
// the kind; the check of index conditions finds it too.
func TestTheItemsOfAnAuthorOfNearlyAllAreReadInTheirProjectAlone(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	served, tracer := w.traced(t)
	served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
		*core.MeaningFilteredBudgetPassRowsForTest(&budget) = math.MaxInt32
		return budget
	}
	const own, hidden = 6_000, 14_000
	author := keptFilter{name: "an author", author: true}
	var reads []*itemsRead
	for _, kind := range append(slices.Clone(keptKinds), "comment") {
		for _, filter := range []keptFilter{author, {name: "an author and a date", author: true, since: keptNewest}, {name: "an author and a status", author: true, status: true},
			{name: "an author, a status and a date", author: true, status: true, since: keptNewest}} {
			name := kind + ", " + filter.name
			if kind == "comment" {
				tracer.take()
				w.search(t, served, keptReader, kind, keptHome, filter)
				reads = append(reads, &itemsRead{name: name, sent: tracer.read(t, "/* meaning pass ")})
				continue
			}
			sent := w.sent(t, served, tracer, kind, filter)
			bound := len(sent.Args) - 1
			if most, is := sent.Args[bound].(int64); !is || most != int64(w.mostVectors(t, kind, keptHome)) {
				t.Fatalf("the last argument of %s is %v, want the list's bound", name, sent.Args[bound])
			}
			for _, most := range []int64{own / 60, own / 6, math.MaxInt32} {
				of := sent
				of.Args = slices.Clone(sent.Args)
				of.Args[bound] = most
				reads = append(reads, &itemsRead{name: fmt.Sprintf("%s, at most %d", name, most), sent: of})
			}
			if filter == author {
				apart := reads[len(reads)-1].sent
				apart.SQL = rangeOfAuthor.ReplaceAllString(apart.SQL, "s.project_key = $project and s.kind = $kind")
				reads = append(reads, &itemsRead{name: "control: " + name + ", the project and the kind tested apart", control: true, sent: apart})
			}
		}
	}
	keepItemsWithoutWords(t, w.database)
	kinds := append(slices.Clone(keptKinds), "comment")
	for _, in := range []struct {
		project string
		items   int
	}{{keptHidden, hidden}, {keptHome, own}} {
		addItems(t, w.database, kinds, in.project, 100_000, in.items/20, "z", "alice", "triage", keptMadeAt)
		addItems(t, w.database, kinds, in.project, 200_000, in.items*9/10, "z", keptAuthor, "triage", keptMadeAt)
		addItems(t, w.database, kinds, in.project, 300_000, in.items/20, "z", keptAuthor, keptStatus, keptNewest)
	}
	apitest.SeedExec(t, w.database, "an index in the order of kind and time", `create index items_by_kind on search_items (kind, written_at, id)`)
	apitest.SeedExec(t, w.database, "lay the items out in that order", `cluster search_items using items_by_kind`)
	apitest.SeedExec(t, w.database, "drop that index", `drop index items_by_kind`)
	if _, err := w.database.Pool.Exec(t.Context(), `vacuum (analyze) issues, issue_list_times, search_items, comments`); err != nil {
		t.Fatalf("vacuum the listed tables: %v", err)
	}
	most := map[string]float64{}
	rows, err := w.database.Pool.Query(t.Context(), `select kind, count(*)::float8 from search_items where project_key = $1 group by kind`, keptHome)
	if err != nil {
		t.Fatalf("count the project's items: %v", err)
	}
	var kind string
	var items float64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &items}, func() error { most[kind] = items; return nil }); err != nil {
		t.Fatalf("count the project's items: %v", err)
	}
	for _, cost := range []string{"4", "1.1"} {
		strayed := 0
		for _, read := range reads {
			of := read.sent
			of.settings = append(slices.Clone(of.settings), "set local random_page_cost = "+cost)
			plan := of.plan(t, w.database)
			kind, _, _ := strings.Cut(strings.TrimPrefix(read.name, "control: "), ",")
			visited := 0.0
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "search_items" {
					visited = max(visited, scan.RowsRead)
				}
			}
			t.Logf("%s, a random page at %s: a scan visits %.0f of the %.0f items of the project", read.name, cost, visited, most[kind])
			read.requireOwnItems(t, plan)
			switch {
			case read.control && visited > most[kind]:
				strayed++
				if len(scansOfAnyProject(t, plan)) == 0 {
					t.Errorf("%s, a random page at %s: a scan visits %.0f items, and each index condition names a project\n%s", read.name, cost, visited, explaintest.Outline(t, plan))
				}
			case !read.control && (visited == 0 || visited > most[kind]):
				t.Errorf("%s, a random page at %s: a scan visits %.0f items, want some and at most the %.0f of the project\n%s", read.name, cost, visited, most[kind], explaintest.Outline(t, plan))
			}
		}
		if cost == "1.1" && strayed == 0 {
			t.Errorf("control: with the project and the kind tested apart, a random page at %s, no list visits more items than the project has, so this data cannot show such a read", cost)
		}
	}
}

// The walks of graphs not recorded warm have one second together, and it runs only while one of them
// does: the read that a walk sends and an exact read take none of it and give none back, and two walks
// side by side use it once. When it is used up, a walk has no time left.
func TestWalksOfColdGraphsHaveOneSecondTogether(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	arm := searchkit.MeaningVectorIssueArmForTest
	q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{Clock: clock}, []*searchkit.MeaningVectorArmKindForTest{arm}, nil, clock.Now().Add(time.Minute), "")
	queue := func(kind core.MeaningItemKindForTest, project string) {
		searchkit.MeaningQueueQueueForTest(q, searchkit.NewMeaningItemForTest(searchkit.MeaningItemFieldsForTest{Kind: kind, Arm: arm, Project: project, Cold: kind == searchkit.MeaningWalkItemForTest}))
	}
	takes := func(want core.MeaningItemKindForTest) *searchkit.MeaningItemForTest {
		t.Helper()
		item, ok := searchkit.MeaningQueueNextForTest(q, searchkit.MeaningConn0ForTest)
		if !ok || searchkit.MeaningItemKindFieldForTest(item) != want {
			t.Fatalf("the queue gave an item %t, want one of kind %s", ok, searchkit.MeaningItemMarkerForTest[want])
		}
		return item
	}
	ends := func(item *searchkit.MeaningItemForTest) {
		t.Helper()
		answer := searchkit.NewMeaningItemAnswerForTest(searchkit.MeaningItemAnswerFieldsForTest{Flag: true, Held: true, Rows: "[]"})
		if searchkit.MeaningQueueSettleForTest(q, t.Context(), searchkit.MeaningConn0ForTest, item, *answer, nil) {
			t.Fatalf("an item of kind %s ended the queue", searchkit.MeaningItemMarkerForTest[searchkit.MeaningItemKindFieldForTest(item)])
		}
	}
	left := func(when string, want time.Duration) {
		t.Helper()
		if got, ok := searchkit.MeaningQueueColdTimeoutForTest(q); got != want || ok != (want > 0) {
			t.Errorf("%s, a walk of a cold graph has %v (%t), want %v", when, got, ok, want)
		}
	}
	const second = searchkit.MeaningColdBudgetForTest
	left("before the first walk", second)

	queue(searchkit.MeaningWalkItemForTest, keptHome)
	walk := takes(searchkit.MeaningWalkItemForTest)
	clock.Advance(second / 2)
	left("while a walk has run for half a second", second/2)
	ends(walk)
	sent := takes(searchkit.MeaningShortItemForTest)
	clock.Advance(2 * second)
	ends(sent)
	left("after a slow read that the walk sent", second/2)

	queue(searchkit.MeaningExactItemForTest, keptHome)
	read := takes(searchkit.MeaningExactItemForTest)
	clock.Advance(2 * second)
	ends(read)
	left("after a slow exact read that no walk sent", second/2)

	queue(searchkit.MeaningWalkItemForTest, keptHome)
	queue(searchkit.MeaningWalkItemForTest, keptSide)
	first, other := takes(searchkit.MeaningWalkItemForTest), takes(searchkit.MeaningWalkItemForTest)
	clock.Advance(second / 4)
	ends(first)
	clock.Advance(second / 8)
	ends(other)
	left("after two walks side by side, a quarter and three eighths of a second long", second/8)
	ends(takes(searchkit.MeaningShortItemForTest))
	ends(takes(searchkit.MeaningShortItemForTest))

	queue(searchkit.MeaningWalkItemForTest, keptHome)
	last := takes(searchkit.MeaningWalkItemForTest)
	clock.Advance(second / 8)
	left("when the walks have run for a second together", 0)
	ends(last)
}

func requireColdWalkAfter(t *testing.T, other string, slowItem core.MeaningItemKindForTest) {
	t.Helper()
	w := newKeptWorld(t)
	w.served.MeaningQueueHelpers = -1
	w.served.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.L, kind.OneProjectDepth = keptItems, keptItems
		if kind.Key == "issue" {
			kind.L, kind.OneProjectDepth = keptDepth, keptDepth
		}
		return kind
	}
	var slow time.Duration
	var order []string
	w.hold = func(seen core.MeaningItemSeenForTest) []string {
		item := core.MeaningItemSeenKindForTest(&seen)
		order = append(order, core.MeaningItemSeenGraphForTest(&seen)+" "+searchkit.MeaningItemMarkerForTest[item])
		if item == slowItem && core.MeaningItemSeenGraphForTest(&seen) == other {
			w.clock.Advance(slow)
		}
		if item == searchkit.MeaningWalkItemForTest {
			return []string{"set local hnsw.ef_search = 1000"}
		}
		return nil
	}
	filter := w.sinceTheNewest(t, "issue", w.mostVectors(t, "issue", keptHome)+1)
	warm := w.search(t, w.served, keptReader, "issue "+other, keptHome, filter)
	issues := w.keeps("issue", keptProjects(keptHome), filter)
	found := 0
	for _, id := range warm.ids {
		if slices.Contains(issues, id) {
			found++
		}
	}
	if found != keptDepth || found == len(warm.ids) {
		t.Fatalf("%s, from warm graphs, answered %d issues in %d results, want %d and results of kind %s beside them", warm.what, found, len(warm.ids), keptDepth, other)
	}
	apitest.SeedExec(t, w.database, "forget that the issues' graph was read", `delete from public.meaning_vectors_residency where graph_oid = to_regclass('public.' || $1)`,
		store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(keptHome), "issue"))
	for _, slow = range []time.Duration{0, searchkit.MeaningColdBudgetForTest + 100*time.Millisecond} {
		order = nil
		got := w.search(t, w.served, keptReader, "issue "+other, keptHome, filter)
		if !slices.Equal(got.ids, warm.ids) || got.degraded != "" {
			t.Errorf("%s, an item of kind %s taking %v, answered\n  %v marked %q\nwant what warm graphs answer\n  %v unmarked", got.what, other, slow, got.ids, got.degraded, warm.ids)
		}
		list, before, walk := slices.Index(order, "issue kept"), slices.Index(order, other+" "+searchkit.MeaningItemMarkerForTest[slowItem]), slices.Index(order, "issue walk")
		if list < 0 || before < list || walk < before {
			t.Errorf("%s read %v, want the issues' list, then the %s item of kind %s, then the issues' walk", got.what, order, searchkit.MeaningItemMarkerForTest[slowItem], other)
		}
	}
}

// The items a filter keeps in a project its reader may not read change neither the rows, the path nor
// the mark of that reader's search, whether they lie below that project's bound or past it. The
// control is a reader of every project, whose search takes the hidden project's rows by each path.
func TestItemsAReaderMayNotReadMoveNoBoundOfTheirSearch(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	everyone := *model.ServerViewer
	for _, kind := range keptKinds {
		most := w.mostVectors(t, kind, keptHidden)
		for _, side := range []struct {
			name   string
			hidden int
			pass   string
			items  []string
		}{
			{"below", most, core.SearchOutcomeOK, []string{"kept"}},
			{"past", most + 1, core.MeaningFilteredRowBoundForTest.String(), []string{"kept", "walk"}},
		} {
			t.Run(kind+", "+side.name+" the hidden project's bound", func(t *testing.T) {
				filter := keptFilter{name: "an author and an end date", author: true, until: keptSeed{number: side.hidden + 1, recent: true}.written()}
				hidden, own := w.keeps(kind, []string{keptHidden}, filter), w.keeps(kind, []string{keptHome, keptSide}, filter)
				if len(hidden) != side.hidden || len(own) == 0 {
					t.Fatalf("the filter keeps %d hidden and %d readable rows, want %d and some", len(hidden), len(own), side.hidden)
				}
				ids := w.readWhole(t, kind, "", filter)
				w.search(t, w.served, keptReader, kind, "", filter).require(t, ids, kind+" "+core.SearchOutcomeOK, []string{keptHome, keptSide}, "kept")
				seen := w.search(t, w.served, everyone, kind, "", filter)
				if len(seen.ids) == 0 || !slices.Contains(hidden, seen.ids[0]) || !slices.Equal(seen.items[keptHidden], side.items) || !slices.Equal(seen.passes, []string{kind + " " + side.pass}) {
					t.Errorf("control: a reader of every project got %v, read %s by %v and recorded %v, want a hidden row first, %v and %s",
						seen.ids, keptHidden, seen.items[keptHidden], seen.passes, side.items, side.pass)
				}
			})
		}
	}
}

// A read of a filter's items that runs out of its time leaves the arm the walk and the full read it
// has without it: the search answers the same rows, unmarked, and its record names the timeout. It
// sleeps through its share of the time, half of the search's.
func TestAReadOfAFiltersItemsThatTimesOutLeavesTheArmComplete(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	(*api.ServerSearchBoundForTest(w.served)) = 6 * time.Second
	w.hold = func(seen core.MeaningItemSeenForTest) []string {
		if core.MeaningItemSeenKindForTest(&seen) != searchkit.MeaningKeptItemForTest {
			return nil
		}
		return []string{"select pg_sleep(10)"}
	}
	author := keptFilters[0]
	ids := w.readWhole(t, "message", keptHome, author)
	w.search(t, w.served, keptReader, "message", keptHome, author).require(t, ids, "message "+core.SearchOutcomeTimedOut,
		[]string{keptHome}, "kept", "walk", "short")
}
