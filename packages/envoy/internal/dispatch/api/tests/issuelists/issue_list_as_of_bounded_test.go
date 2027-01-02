//go:build testhooks

package issuelists_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"

	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const mainListingProgressGrouped = `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`

var mainListingOpenAsks = `left join lateral (
		select count(*) as total
		from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a
		where a.issue_key = i.key and a.row_open
	) open_asks on true`

// mainListingAtCut is main's text of a listing at a cut from before the lists read an untouched
// issue from its row: it builds every issue from its events before it filters one.
func mainListingAtCut(projectFilter, order string, paged bool) string {
	filters := strings.Replace(lists.IssueListFiltersForTest, lists.IssueListProjectFilterForTest, projectFilter, 1)
	rowColumns, rows, seed, from := lists.IssueListRowColumnsForTest, "filtered", "filtered i", "filtered i"
	pageTerms, total, progress := "", "", mainListingProgressGrouped
	if paged {
		rowColumns, rows, seed = `i.key, i.status, i.rank, i.created_at`, "listed", "subjects s join issues i on i.key = s.key"
		from, progress = "listed join issues i on i.key = listed.key", issuekit.IssueProgressLateralAtCutForTest
		total = "(select count(*) from filtered) as total, listed.in_page,\n"
		pageTerms = `, page as (
		select i.key from filtered i
		order by ` + order + `
		limit $18 offset $19
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`
	}
	reads := lists.ListingReadsAtCutForTest
	chain := refs.IssueComponentChainOn(lists.ListingChainAtCutForTest)
	values := strings.Replace(lists.ListingReadsValueTermsForTest(&reads), refs.IssueComponentOwnerTermsByKey(chain), refs.IssueComponentOwnerTerms(chain), 1)
	priorities := `priority_candidates as (
		select i.key from issues i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + lists.IssueListOpenFilterForTest + `
	), ` + refs.IssuePriorityTermsOver("priority_candidates", "priority_inherited") + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
	return `with recursive ` + lists.ListingReadsFilterTermsForTest(&reads) + `, ` + priorities + `, filtered as (
		select ` + rowColumns + `
		from issues i
		` + filters + `
	)` + pageTerms + `, subjects as (
		select key from ` + rows + `
	), ` + refs.IssueChainTerm(lists.ListingChainAtCutForTest, seed) + `, ` + lists.ListingReadsAdvancesTermsForTest(&reads) + `, ` + values + `
	select ` + total + lists.IssueSummaryColumnsForTest(issuekit.IssueAdvancesColumnsForTest, lists.ListingReadsValuesForTest(&reads)) + `
	from ` + from + `
	` + lists.IssueSummaryJoinsForTest(lists.ListingReadsValuesForTest(&reads), mainListingOpenAsks, progress, lists.IssueMovedJoinForTest) + `
	order by ` + order
}

func mainAtCutListing() string {
	return strings.Replace(mainListingAtCut(lists.IssueListProjectFilterForTest, apiissues.IssueListOrderForTest, true), issuekit.IssueProgressLateralAtCutForTest, mainListingProgressGrouped, 1)
}

func withListingCut(args []any, cut asof.Cut) []any {
	return slices.Insert(slices.Clone(args), lists.IssueListFiltersParametersForTest, any(cut.Time()))
}

func listingAtCutPageArgs(project string, limit, offset int) []any {
	return []any{
		project, []string{}, "", nil, []string{}, false, []int16{}, false,
		nil, nil, []string{}, false, false, false, false, "", "",
		limit, offset,
	}
}

func atCutListingRows(t *testing.T, database *store.Store, statement string, args []any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the listing at the cut: %v", err)
	}
	defer rows.Close()
	var answer [][]any
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of the listing at the cut: %v", err)
		}
		answer = append(answer, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of the listing at the cut: %v", err)
	}
	return rowTexts(answer)
}

var listingNoiseTables = []string{"issues", "events", "issue_links"}

func vacuumCutTables(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) `+strings.Join(listingNoiseTables, ", ")); err != nil {
		t.Fatalf("vacuum and analyze the tables the bulk writes: %v", err)
	}
}

// TestAListAtACutAnswersWhatItAnsweredFromTheEventsAlone holds each filter, order and page of a
// list at a cut to the statement that built every issue from its events, at a cut that some issues
// changed after and at one that none did. Two issues' rows hold another closing time than their
// events, as rows in production do, one an earlier and one a later, and each filter of the closing
// time falls between the two times of one of them. Of a page past the last issue only the total is
// held: its one row holds whichever issue comes first, which the API does not show.
func TestAListAtACutAnswersWhatItAnsweredFromTheEventsAlone(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, other = "AOLT", "AOLU"
	for _, key := range []string{project, other} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "A list at a cut " + key}, "alice")
	}
	patch := func(key string, body map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
	}
	parent := apitest.CreateAtCutIssue(t, handler, project, "A parent", map[string]any{"priority": 1, "labels": []string{"Bug"}})
	newParent := apitest.CreateAtCutIssue(t, handler, project, "Another parent", nil)
	keys := []string{}
	for index := range 8 {
		fields := map[string]any{"labels": []string{"bug", "Legion"}[:index%3]}
		if index%2 == 0 {
			fields["parent"] = parent
		}
		if index%4 == 1 {
			fields["priority"] = 2
		}
		keys = append(keys, apitest.CreateAtCutIssue(t, handler, []string{project, project, project, other}[index%4], fmt.Sprintf("Issue %d", index), listFieldsIn(index%4 == 3, fields)))
	}
	abroad := apitest.CreateAtCutIssue(t, handler, other, "A parent of another project", map[string]any{"priority": 1})
	between := apitest.CreateAtCutIssue(t, handler, project, "A parent with no priority of its own", map[string]any{"parent": abroad})
	below := []string{}
	for index := range 3 {
		below = append(below, apitest.CreateAtCutIssue(t, handler, project, fmt.Sprintf("Two below the other project %d", index), map[string]any{"parent": between}))
	}
	patch(keys[0], map[string]any{"status": "done"})
	patch(keys[5], map[string]any{"status": "done"})
	patch(keys[2], map[string]any{"status": "in_progress"})
	first := apitest.CutAfterSettling(t, database, settle)
	patch(keys[1], map[string]any{"status": "todo", "labels": []string{"bug"}})
	patch(keys[2], map[string]any{"parent": newParent})
	patch(keys[2], map[string]any{"status": "done"})
	patch(keys[4], map[string]any{"priority": 1, "labels": []string{}})
	patch(parent, map[string]any{"priority": 3})
	late := apitest.CreateAtCutIssue(t, handler, project, "Created after the first cut", map[string]any{"parent": parent, "labels": []string{"bug"}})
	patch(abroad, map[string]any{"priority": 2})
	patch(between, map[string]any{"parent": newParent})
	patch(below[0], map[string]any{"parent": late})
	patch(below[1], map[string]any{"parent": nil})
	second := apitest.CutAfterSettling(t, database, settle)
	closedAs := func(key, moved string) time.Time {
		t.Helper()
		var closed time.Time
		if err := database.Pool.QueryRow(t.Context(), `update issues i set closed_at = i.closed_at + $2::interval from issues was
			where i.key = $1 and was.key = i.key returning was.closed_at`, key, moved).Scan(&closed); err != nil {
			t.Fatalf("move the closing time of %s: %v", key, err)
		}
		return closed
	}
	beforeOne, afterOther := closedAs(keys[0], "-4 seconds").Add(-2*time.Second), closedAs(keys[5], "4 seconds").Add(2*time.Second)

	filters := []struct {
		name string
		set  func(args []any)
	}{
		{"no filter", func([]any) {}},
		{"one status", func(args []any) { args[1] = []string{"done"} }},
		{"one parent", func(args []any) { args[2] = parent }},
		{"changed since the first cut", func(args []any) { args[3] = first.Time() }},
		{"one label", func(args []any) {
			picks := labelfold.Of([]string{"bug"})
			args[4] = picks.Keys
			args[15], args[16] = picks.From, picks.To
		}},
		{"open", func(args []any) { args[5] = true }},
		{"one priority, inherited too", func(args []any) { args[6] = []int16{1} }},
		{"no priority, open", func(args []any) { args[7], args[5] = true, true }},
		{"closed since", func(args []any) { args[8] = beforeOne }},
		{"closed before", func(args []any) { args[9] = afterOther }},
	}
	reached := map[string]bool{}
	for index, cut := range []asof.Cut{first, second} {
		for _, texts := range []struct {
			name, projectFilter, order, project string
			head                                lists.ListingTextsForTest
		}{
			{"every project", lists.IssueListProjectFilterForTest, apiissues.IssueListOrderForTest, "", lists.ListingTextsV1ForTest},
			{"one project", lists.IssueListProjectFilterForTest, apiissues.IssueListOrderForTest, project, lists.ListingTextsV1ForTest},
			{"one project in the board order", `(i.project_key = $1::text)`, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), project, lists.RankProjectListingsV1ForTest},
		} {
			for _, filter := range filters {
				for _, page := range [][2]int{{0, 0}, {3, 0}, {3, 2}, {3, 90}} {
					paged := page[0] > 0
					args := listingAtCutPageArgs(texts.project, page[0], page[1])
					filter.set(args)
					headText := lists.ListingTextsPagedAtCutForTest(&texts.head)
					if !paged {
						args, headText = args[:lists.IssueListFiltersParametersForTest], lists.ListingTextsAtCutForTest(&texts.head)
					}
					head := atCutListingRows(t, database, apitest.BoundAtCut(t, headText, cut), withListingCut(args, cut))
					main := atCutListingRows(t, database, apitest.BoundAtCut(t, mainListingAtCut(texts.projectFilter, texts.order, paged), cut), args)
					if paged {
						head, main = listingPage(head), listingPage(main)
					}
					requireSameAnswers(t, fmt.Sprintf("%s, %s, page %v, at cut %d", texts.name, filter.name, page, index+1), head, main)
					reached[filter.name] = reached[filter.name] || len(main) > 0
				}
			}
		}
	}
	for _, filter := range filters {
		if !reached[filter.name] {
			t.Errorf("the filter %q answered no issue at any cut: the fixture did not reach the comparison", filter.name)
		}
	}
}

func listingPage(rows []string) []string {
	shown := slices.Clone(rows)
	for index, row := range rows {
		if fields := strings.Fields(row); fields[1] == "false" {
			shown[index] = fields[0] + " and no issue"
		}
	}
	return shown
}

func listFieldsIn(alone bool, fields map[string]any) map[string]any {
	if alone {
		delete(fields, "parent")
	}
	return fields
}

const longProjectKey = "AOLW"

type longProject struct {
	handler        http.Handler
	database       *store.Store
	recorder       *testserver.EventReads
	settle         func()
	parent         string
	lists, listsV2 string
	cut            asof.Cut
	template       cutBulkTemplate
	next           int
}

func newLongProject(t *testing.T) *longProject {
	t.Helper()
	w := &longProject{
		recorder: &testserver.EventReads{}, next: 1001,
		lists: "/api/v1/issues?project=" + longProjectKey, listsV2: "/api/v2/projects/" + longProjectKey + "/issues?limit=50",
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Tracer: w.recorder})
	w.handler, w.database = handler, database
	w.settle = func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	}
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": longProjectKey, "name": "A long project"}, "alice")
	w.parent = apitest.CreateAtCutIssue(t, handler, longProjectKey, "A parent", map[string]any{"labels": []string{"legion"}, "priority": 1})
	for index := range 3 {
		key := apitest.CreateAtCutIssue(t, handler, longProjectKey, fmt.Sprintf("A listed issue %d", index), map[string]any{"parent": w.parent, "labels": []string{"legion"}})
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, "alice")
	}
	return w
}

func (w *longProject) takeCut(t *testing.T) {
	t.Helper()
	w.cut = apitest.CutAfterSettling(t, w.database, w.settle)
	w.template = readCutBulkTemplate(t, w.database)
}

func (w *longProject) add(t *testing.T, count int, title, parent string, fromTheCut ...string) {
	t.Helper()
	bulk := cutBulk{project: longProjectKey, first: w.next, count: count, title: `'` + title + ` ' || n`}
	for _, offset := range fromTheCut {
		bulk.states = append(bulk.states, cutBulkState{at: w.cut.Literal() + offset, parent: parent, blocked: `'{}'::text[]`})
	}
	bulk.Write(t, w.database, w.template)
	w.next += count
	vacuumCutTables(t, w.database)
}

func (w *longProject) events(t *testing.T, target string) apitest.RowsRead {
	t.Helper()
	return w.recorder.ReadAtTheCut(t, w.handler, w.database, target, w.cut, "events")
}

func (w *longProject) requireNoMoreEvents(t *testing.T, targets []string, lengthen func()) {
	t.Helper()
	apitest.RequireNoMoreWork(t, targets, 0, func(target string) apitest.RowsRead { return w.events(t, target) }, lengthen)
}

const beforeTheCut, afterTheCut = ` - interval '3 hours'`, ` + interval '1 second'`

// TestAListAtACutBuildsNoIssueThatNobodyTouched: a filtered list at a cut reads no more rows of
// events once its project has thousands more issues that it does not list, with their parents, and
// that nobody touched since the cut, and neither does the /api/v2 read of one issue.
// The first count is of a project that already holds as many. It counts events alone, since the list
// filters the rows of its whole project's issues.
func TestAListAtACutBuildsNoIssueThatNobodyTouched(t *testing.T) {
	t.Parallel()
	w := newLongProject(t)
	w.takeCut(t)
	w.requireNoMoreEvents(t, []string{
		w.lists + "&open=true&label=legion", w.lists + "&priority=1", w.lists + "&open=true&priority=1&limit=50", w.lists + "&parent=" + w.parent,
		w.lists + "&status=in_progress", w.lists + "&status=in_progress&limit=50", "/api/v1/issues?label=legion&limit=2&order=rank",
		w.listsV2 + "&open=true&label=legion", w.listsV2 + "&priority=1", w.listsV2 + "&open=true&priority=1&sort=rank", w.listsV2 + "&parent=" + w.parent,
		w.listsV2 + "&status=in_progress", "/api/v2/issues?label=legion&limit=2", "/api/v2/issues?key=" + w.parent,
		"/api/v2/issues/" + w.parent + "?include=blocks,comment_count,open_asks,children,progress,approval_gate",
	}, func() {
		w.add(t, 2000, "An unlisted issue", groupParent(longProjectKey, w.next), beforeTheCut)
	})
}

// TestAListAtACutBuildsOnlyWhatChangedSince: a filtered list at a cut reads no more rows of events
// once thousands more issues that nobody touched stand below a parent that changed after the cut, or
// a few stand deep below one of another project. Of a project where thousands of issues changed after
// the cut, a filtered list reads no more rows than the whole list does.
func TestAListAtACutBuildsOnlyWhatChangedSince(t *testing.T) {
	t.Parallel()
	w := newLongProject(t)
	top := apitest.CreateAtCutIssue(t, w.handler, longProjectKey, "A parent that changes after the cut", nil)
	changed := apitest.CreateAtCutIssue(t, w.handler, longProjectKey, "A child of it that changes too", map[string]any{"parent": top})
	const abroad = "AOLV"
	apitest.AsOfWrite(t, w.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": abroad, "name": "The project of some parents"}, "alice")
	outside := apitest.CreateAtCutIssue(t, w.handler, abroad, "A parent outside that changes after the cut", nil)
	oneBelow := apitest.CreateAtCutIssue(t, w.handler, abroad, "One below it", map[string]any{"parent": outside})
	twoBelow := apitest.CreateAtCutIssue(t, w.handler, abroad, "Another below it", map[string]any{"parent": outside})
	threeBelow := apitest.CreateAtCutIssue(t, w.handler, abroad, "Below the other", map[string]any{"parent": twoBelow})
	apitest.CreateAtCutIssue(t, w.handler, longProjectKey, "Two below the parent outside", map[string]any{"parent": oneBelow})
	w.takeCut(t)
	for _, key := range []string{top, changed, outside} {
		apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": "Changed after the cut"}, "alice")
	}
	w.settle()

	w.requireNoMoreEvents(t, []string{
		w.lists + "&priority=1", w.lists + "&priority=3&limit=50", "/api/v1/issues?priority=3&limit=50",
	}, func() {
		w.add(t, 2000, "A child of a changed parent", `'`+changed+`'`, beforeTheCut)
	})

	lengthened := false
	w.requireNoMoreEvents(t, []string{w.lists + "&priority=3&limit=50"}, func() {
		if lengthened {
			w.add(t, 5, "Three below the parent outside", `'`+threeBelow+`'`, beforeTheCut)
		}
		lengthened = true
	})

	w.add(t, 2000, "An issue that changes after the cut", `null`, beforeTheCut, afterTheCut)
	every := w.events(t, w.lists+"&limit=50")
	if every.Rows < 2000 {
		t.Fatalf("a list of a project where 2,000 issues changed since the cut read %.0f rows of events, want each of them built", every.Rows)
	}
	for _, filter := range []string{"&priority=2&limit=50", "&priority=2&open=true&limit=50"} {
		if filtered := w.events(t, w.lists+filter); filtered.Rows > every.Rows {
			t.Errorf("the list with %s read %.0f rows of events and the list without %.0f: it builds an issue that changed more than once\n%s",
				filter, filtered.Rows, every.Rows, strings.Join(filtered.Scans, "\n"))
		}
	}
}

// TestAListAtACutReadsNoAskOrDocumentOfAnotherIssue: a list of hundreds of issues at a cut reads no
// more rows of asks and of artifacts once issues that it does not list have hundreds more of them.
// For so many issues the planner can take a read of a whole table to be the cheaper join.
func TestAListAtACutReadsNoAskOrDocumentOfAnotherIssue(t *testing.T) {
	t.Parallel()
	recorder := &testserver.EventReads{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Tracer: recorder})
	const project, other = "AOLQ", "AOLR"
	for key, name := range map[string]string{project: "A project with a long list", other: "The project of the other issues"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}, "alice")
	}
	listed := apitest.CreateAtCutIssue(t, handler, project, "A listed issue", nil)
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+listed, map[string]any{"status": "in_progress"}, "alice")
	cut := apitest.CutAfterSettling(t, database, func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	})
	template := readCutBulkTemplate(t, database)
	standing := []cutBulkState{{at: cut.Literal() + ` - interval '3 hours'`, parent: `null`, blocked: `'{}'::text[]`}}
	seed := func(project, title string, first, count int) {
		cutBulk{project: project, first: first, count: count, title: title, states: standing}.Write(t, database, template)
		apitest.SeedExec(t, database, "a document of each", `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			select key, project_key, 'spec', 'spec.md', 'doc', true, created_by, created_at from issues where project_key = $1 and number >= $2`, project, first)
		apitest.SeedExec(t, database, "an ask of each", `with asked as (
				insert into asks (id, issue_key, author, question, created_at, state)
				select gen_random_uuid(), key, '{"kind":"session","id":"another-agent"}', 'A question?', $3::timestamptz, 'open'
				from issues where project_key = $1 and number >= $2 returning id, issue_key, author, question, created_at
			), written as (
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select issue_key, 2, 'ask.opened', author, jsonb_build_object('id', id, 'issue_key', issue_key, 'author', author, 'question', question,
					'options', '[]'::jsonb, 'created_at', created_at, 'state', 'open'), false, created_at
				from asked
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at) select id, created_at from written`, project, first, cut.Time().Add(-2*time.Hour))
	}
	seed(project, `'A listed issue ' || n`, 1001, 300)
	next := 1001
	lists := "/api/v1/issues?project=" + project
	apitest.RequireNoMoreWork(t, []string{lists + "&limit=250", lists}, 0, func(target string) apitest.RowsRead {
		return recorder.ReadAtTheCut(t, handler, database, target, cut, "asks", "artifacts")
	}, func() {
		seed(other, `'An unlisted issue ' || n`, next, 500)
		next += 500
		vacuumCutTables(t, database)
		if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) asks, artifacts`); err != nil {
			t.Fatal(err)
		}
	})
}

func TestTheListingAtACutReadsBlocksInProportionToItsPage(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "AOLB"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "A listing at a cut, bounded"}, "alice")
	parentA := apitest.CreateAtCutIssue(t, handler, project, "A parent", nil)
	parentB := apitest.CreateAtCutIssue(t, handler, project, "Another parent", nil)
	apitest.CreateAtCutIssue(t, handler, project, "A child of the first parent", map[string]any{"parent": parentA})
	apitest.CreateAtCutIssue(t, handler, project, "A child of the second parent", map[string]any{"parent": parentB})
	moved := apitest.CreateAtCutIssue(t, handler, project, "A child moved to the second parent before the cut", map[string]any{"parent": parentA})
	closed := apitest.CreateAtCutIssue(t, handler, project, "A closed child of the first parent", map[string]any{"parent": parentA})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": parentB}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	cut := apitest.CutAfterSettling(t, database, settle)

	head := apitest.BoundAtCut(t, lists.ListingTextsPagedAtCutForTest(&lists.ListingTextsV1ForTest), cut)
	oracle := apitest.BoundAtCut(t, mainAtCutListing(), cut)
	args := listingAtCutPageArgs(project, 50, 0)
	headArgs := withListingCut(args, cut)

	template := readCutBulkTemplate(t, database)
	before := func(hours int) string { return fmt.Sprintf(`%s - interval '%d hours'`, cut.Literal(), hours) }
	for _, key := range []string{"AOLN", "AOLM"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "Unrelated " + key}, "alice")
	}
	seed := func(proj string, first, count int) {
		last := first + count - 1
		cutBulk{project: proj, first: first, count: count, title: `'An unrelated issue ' || n`, states: []cutBulkState{
			{at: before(3), parent: groupParent(proj, first), blocked: nextBlocker(proj, first, last)},
		}}.Write(t, database, template)
	}

	seed("AOLN", 1, boundedSeedIssues)
	vacuumCutTables(t, database)
	issues := apitest.CountRows(t, database, `select count(*) from issues`)
	headBefore, _ := apitest.SharedBlocks(t, database, head, headArgs...)
	oracleBefore, _ := apitest.SharedBlocks(t, database, oracle, args...)
	t.Logf("before the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issues, headBefore, oracleBefore)

	each := 5*int(issues) + 1
	seed("AOLN", int(boundedSeedIssues)+1, each)
	seed("AOLM", 1, each)
	vacuumCutTables(t, database)
	issuesAfter := apitest.CountRows(t, database, `select count(*) from issues`)
	if issuesAfter-issues < 10*issues {
		t.Fatalf("the noise added %d issues, fewer than ten times the %d before it", issuesAfter-issues, issues)
	}
	requireLastEventsCurrent(t, database)
	headAfter, _ := apitest.SharedBlocks(t, database, head, headArgs...)
	oracleAfter, _ := apitest.SharedBlocks(t, database, oracle, args...)
	t.Logf("after the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issuesAfter, headAfter, oracleAfter)

	requireSameAnswers(t, "the listing of "+project+" at the cut after the noise",
		atCutListingRows(t, database, head, headArgs), atCutListingRows(t, database, oracle, args))

	// The allowance is under a third of what a sequential scan of the issues heap gains over the
	// noise: at a seed of 1,500 issues the heap grows from 307 blocks to 828.
	bound := func(before float64) float64 { return before + boundedSeedIssues/10 }
	hold := func(tb testing.TB, name string, blocksBefore, blocksAfter float64) {
		tb.Helper()
		if limit := bound(blocksBefore); blocksAfter > limit {
			tb.Errorf("%s read %.0f shared blocks after the noise, want at most %.0f (%.0f before it): it grows with the database, not with the page",
				name, blocksAfter, limit, blocksBefore)
		}
	}
	hold(t, "the listing at the cut", headBefore, headAfter)
	explaintest.RequireControlFails(t, "the grouped oracle at the cut", "a control",
		"a listing whose blocks grow with its page, from one that scans every issue in the database",
		fmt.Appendf(nil, "the grouped oracle read %.0f shared blocks before the noise and %.0f after", oracleBefore, oracleAfter),
		func(tb testing.TB) { hold(tb, "the grouped oracle at the cut", oracleBefore, oracleAfter) })
}
