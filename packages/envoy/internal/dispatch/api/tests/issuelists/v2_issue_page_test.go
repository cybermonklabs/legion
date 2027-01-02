//go:build testhooks

package issuelists_test

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var (
	//go:embed testdata/listing-v2-574fc92a-plain-paged.sql
	v2GatheringPaged string
	//go:embed testdata/listing-v2-574fc92a-plain-pinned-paged.sql
	v2GatheringPinnedPaged string
	//go:embed testdata/listing-v2-574fc92a-plain-unpaged.sql
	v2GatheringUnpaged string
	//go:embed testdata/listing-v2-574fc92a-plain-pinned-unpaged.sql
	v2GatheringPinnedUnpaged string
	//go:embed testdata/listing-v2-574fc92a-ancestor-paged.sql
	v2GatheringAncestorPaged string
	//go:embed testdata/listing-v2-574fc92a-key-paged.sql
	v2GatheringKeyPaged string
	//go:embed testdata/listing-v2-574fc92a-changed-after-paged.sql
	v2GatheringChangedPaged string
	//go:embed testdata/listing-v2-574fc92a-changed-after-project-paged.sql
	v2GatheringChangedProjectPaged string
	//go:embed testdata/listing-v2-574fc92a-changed-after-examined.sql
	v2GatheringChangedExamined string
	//go:embed testdata/listing-v2-574fc92a-changed-after-project-examined.sql
	v2GatheringChangedProjectExamined string
)

const (
	v2PageLiveRole    = "implementer"
	v2PageLiveSession = "ses-v2-page"
)

const v2PageLimit = 250

var v2PageReaders = []string{issuelistseed.Login(0), issuelistseed.Login(1), issuelistseed.Login(2)}

type v2PageRelation struct {
	name, key string
	chained   bool
}

var v2PageRelations = []v2PageRelation{
	{name: "issue_links", key: "issue_key"},
	{name: "artifacts", key: "issue_key"},
	{name: "asks", key: "issue_key"},
	{name: "comments", key: "issue_key"},
	{name: "events", key: "issue_key"},
	{name: "issue_components", key: "issue_key", chained: true},
	{name: "issue_component_members", key: "issue_key", chained: true},
	{name: "priority_tuples", key: "from_id", chained: true},
}

func v2PageRelationNamed(name string) (v2PageRelation, bool) {
	at := slices.IndexFunc(v2PageRelations, func(relation v2PageRelation) bool { return relation.name == name })
	if at < 0 {
		return v2PageRelation{}, false
	}
	return v2PageRelations[at], true
}

var (
	v2PageTestedChains = []string{
		"priority_descent", "advances_spread", "advances_above", "filter_chain",
		"v2_cut_roots", "advances_tainted",
	}
	v2PageTestedAdvances = []string{"advances_relations", "filter_advances_current"}
	v2PageItemChains     = []string{"subjects_chain", "comp_chain", "repo_chain", "advances_chain", "priority_resolved_chain"}
)

type v2PageForm struct {
	name           string
	values         url.Values
	pinned         bool
	chains         bool
	filtered       lists.V2IssueFilterSetForTest
	across         bool
	count          string
	countArguments []any
	readable       bool
	board          bool
}

func (f v2PageForm) routeStatus() string { return f.values.Get("route_status") }

func v2PageForms(corpus issuelistseed.Corpus) []v2PageForm {
	parent := cmp.Or(corpus.ParentOf20, corpus.Root)
	priority := corpus.Priorities[0].ID
	depth := strconv.Itoa(refs.IssueDepthCap)
	moment := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	const issues = `select count(*) from issues i where i.project_key = any($1::text[])`
	stated := `with recursive stated as (
		select distinct on (t.from_id) t.from_id as key, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = $2
		order by t.from_id, t.seq desc
	), seeds as (
		select s.key from stated s
		where s.asserted and exists (
			select 1 from priority_nodes n where n.kind = 'priority' and n.id = $2 and n.state = 'live')
	)`
	return []v2PageForm{
		{name: "plain", count: issues},
		{name: "status", values: url.Values{"status": {"in_progress"}}, count: issues + ` and i.status = 'in_progress'`},
		{name: "parent", values: url.Values{"parent": {parent}}, count: issues + ` and i.parent_key = $2`, countArguments: []any{parent}},
		{
			name: "label", values: url.Values{"label": {"bug"}},
			count: issues + ` and exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug')`,
		},
		{name: "open", values: url.Values{"open": {"true"}}, count: issues + ` and i.closed_at is null`},
		{name: "moved", values: url.Values{"moved": {"true"}}, count: issues},
		{
			name: "pinned", values: url.Values{"pinned": {"true"}}, pinned: true,
			count:          issues + ` and exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = $2 and s.pinned)`,
			countArguments: []any{corpus.PinnedBy},
		},
		{
			name: "route_status=live", values: url.Values{"route_status": {model.RouteLive}},
			count:          issues + ` and i.closed_at is null and i.route = $2`,
			countArguments: []any{"role:" + v2PageLiveRole},
		},
		{
			name: "route_status=no_holder", values: url.Values{"route_status": {model.RouteNoHolder}},
			count:          issues + ` and i.closed_at is null and i.route is not null and i.route <> all($2::text[])`,
			countArguments: []any{[]string{"role:" + v2PageLiveRole, "session:" + v2PageLiveSession}},
		},
		{
			name: "updated", values: url.Values{"updated_from": {moment(corpus.UpdatedWindow.From)}, "updated_to": {moment(corpus.UpdatedWindow.To)}},
			count:          issues + ` and i.updated_at >= $2 and i.updated_at < $3`,
			countArguments: []any{corpus.UpdatedWindow.From, corpus.UpdatedWindow.To},
		},
		{
			name: "closed", values: url.Values{"closed_from": {moment(corpus.ClosedWindow.From)}, "closed_to": {moment(corpus.ClosedWindow.To)}},
			count:          issues + ` and i.closed_at >= $2 and i.closed_at < $3`,
			countArguments: []any{corpus.ClosedWindow.From, corpus.ClosedWindow.To},
		},
		{
			name: "priority", values: url.Values{"priority": {"0"}}, chains: true,
			count: `with recursive climb as (
				select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = any($1::text[])
				union all
				select c.start, p.parent_key, p.priority, c.depth + 1
				from climb c join issues p on p.key = c.parent_key
				where c.priority is null and c.depth < ` + depth + `
			)
			select count(distinct start) from climb where priority = 0`,
		},
		{
			name: "advances", values: url.Values{"advances": {priority}}, chains: true, readable: true,
			count: stated + `, below as (
				select s.key, 0 as depth from seeds s join issues i on i.key = s.key where i.project_key = any($3::text[])
				union all
				select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key
				where b.depth < ` + depth + ` and c.project_key = any($3::text[])
			)
			` + issues + ` and i.key in (select key from below)`,
			countArguments: []any{priority},
		},
		{
			name: "advances own", values: url.Values{"advances": {priority}, "own": {"true"}}, chains: true, readable: true,
			count: stated + `, above as (
				select s.key as start, p.key, p.parent_key, 1 as depth
				from seeds s join issues i on i.key = s.key join issues p on p.key = i.parent_key
				where p.project_key = any($3::text[])
				union all
				select a.start, p.key, p.parent_key, a.depth + 1
				from above a join issues p on p.key = a.parent_key
				where p.project_key = any($3::text[]) and a.depth < ` + depth + `
			)
			` + issues + ` and i.key in (select key from seeds)
				and not exists (select 1 from above a where a.start = i.key and a.key in (select key from seeds))`,
			countArguments: []any{priority},
		},
		{name: "q", values: url.Values{"q": {"Cursor"}}, board: true,
			count: issues + ` and (position('cursor' in lower(i.title)) > 0 or position('cursor' in lower(i.key)) > 0)`},
		v2PageQForm("q of a key's fragment", "P01-1"),
		v2PageQForm("q that no issue matches", "Zqxv"),
		{
			name: "roots", values: url.Values{"roots": {"true"}}, readable: true, board: true,
			count: issues + ` and (i.parent_key is null or not exists (
				select 1 from issues p where p.key = i.parent_key and p.project_key = any($2::text[])))`,
		},
		{
			name: "open_asks", values: url.Values{"open_asks": {"true"}}, board: true,
			count: issues + ` and i.closed_at is null and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')`,
		},
		{
			name: "unread", values: url.Values{"unread": {"true"}}, board: true,
			count: issues + ` and i.last_seq > coalesce((
				select m.last_read_seq from user_issue_state m where m.issue_key = i.key and m.login = $2), 0)`,
			countArguments: []any{issuelistseed.Login(0)},
		},
		{
			name: "check_in", values: url.Values{"check_in": {corpus.CheckInSession}}, board: true,
			count: issues + ` and exists (
				select 1 from check_ins c where c.issue_key = i.key and c.session_id = $2 and c.state <> 'removed')`,
			countArguments: []any{corpus.CheckInSession},
		},
		{name: "claim=unclaimed", values: url.Values{"claim": {"unclaimed"}}, board: true, count: issues + ` and i.claimed_by is null`},
		{
			name: "claim=takeable", values: url.Values{"claim": {"takeable"}}, board: true,
			count:          issues + ` and (i.claimed_by is null or (i.claimed_by->>'kind' = 'session' and i.claimed_by->>'id' <> $2))`,
			countArguments: []any{v2PageLiveSession},
		},
	}
}

func v2PageQForm(name, q string) v2PageForm {
	return v2PageForm{
		name: name, values: url.Values{"q": {q}}, board: true,
		count: `select count(*) from issues i where i.project_key = any($1::text[])
			and (position(lower($2) in lower(i.title)) > 0 or position(lower($2) in lower(i.key)) > 0)`,
		countArguments: []any{q},
	}
}

func v2PageFilteredForms(corpus issuelistseed.Corpus) []v2PageForm {
	return []v2PageForm{
		{name: "ancestor", values: url.Values{"ancestor": {cmp.Or(corpus.LargestSubtree, corpus.Root)}}, filtered: lists.V2IssueFilterSetForTest{Ancestor: true}},
		{name: "key", values: url.Values{"key": corpus.Keys}, filtered: lists.V2IssueFilterSetForTest{Key: true}},
		{name: "ref", values: url.Values{"ref": {corpus.Leaf}}, filtered: lists.V2IssueFilterSetForTest{Key: true}, across: true},
		{
			name: "changed_after", values: url.Values{"changed_after": {strconv.FormatInt(corpus.ChangedAfter, 10)}},
			filtered: lists.V2IssueFilterSetForTest{ChangedAfter: true},
		},
	}
}

func (f v2PageForm) countIn(t *testing.T, database *store.Store, projects, readable []string) int {
	t.Helper()
	arguments := append([]any{projects}, f.countArguments...)
	if f.readable {
		arguments = append(arguments, readable)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), f.count, arguments...).Scan(&count); err != nil {
		t.Fatalf("count the issues of %v the %s form keeps: %v", projects, f.name, err)
	}
	return count
}

type v2PageRoute struct {
	path    string
	project string
}

func v2PageRoutes(corpus issuelistseed.Corpus) []v2PageRoute {
	project := cmp.Or(corpus.PublicProject, corpus.LargestProject)
	return []v2PageRoute{{path: "/api/v2/issues"}, {path: "/api/v2/projects/" + project + "/issues", project: project}}
}

func (r v2PageRoute) Target(form v2PageForm, limit, offset int, cursor int64) string {
	values := url.Values{"limit": {strconv.Itoa(limit)}}
	for name, value := range form.values {
		values[name] = value
	}
	if form.filtered.ChangedAfter {
		values.Set("changed_after", strconv.FormatInt(cursor, 10))
	} else {
		values.Set("offset", strconv.Itoa(offset))
	}
	return r.path + "?" + values.Encode()
}

func (r v2PageRoute) projects() []string {
	if r.project == "" {
		return []string{}
	}
	return []string{r.project}
}

type v2PageCorpus struct {
	corpus   issuelistseed.Corpus
	database *store.Store
	handler  http.Handler
	served   *api.ServerForTest
}

func newV2PageCorpus(t *testing.T, profile issuelistseed.Profile) v2PageCorpus {
	t.Helper()
	roster := &apitest.FakeRoster{}
	roster.Set(v2PageLiveSession, v2PageLiveRole)
	database, corpus := openSeededCorpus(t, profile)
	apitest.SeedSession(t, database, v2PageLiveSession, corpus.LargestProject)
	handler, _, served := testserver.CachedRouteStatusServerOn(t, roster, database)
	api.ServerDepsForTest(served).Clock = clocktest.New(time.Now())
	vacuumV2PageCorpus(t, database)
	return v2PageCorpus{corpus: corpus, database: database, handler: handler, served: served}
}

func openSeededCorpus(t *testing.T, profile issuelistseed.Profile) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	database := storetest.OpenFilled(t, apitest.IssueListCorpus(profile))
	apitest.SeededCorpora.Lock()
	defer apitest.SeededCorpora.Unlock()
	return database, apitest.SeededCorpora.ByProfile[profile]
}

func vacuumV2PageCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, vacuum := range []string{`vacuum (analyze)`, `vacuum issues`} {
		if _, err := database.Pool.Exec(ctx, vacuum); err != nil {
			t.Fatalf("%s: %v", vacuum, err)
		}
	}
	var pages, allVisible int
	if err := database.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where relname = 'issues'`).Scan(&pages, &allVisible); err != nil {
		t.Fatalf("read the visibility of issues: %v", err)
	}
	t.Logf("issues after the vacuums: %d of %d pages all-visible", allVisible, pages)
}

func v2PageReadableProjects(t *testing.T, database *store.Store, reader string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select p.key from projects p join people r on r.email = $1
		where p.owner = $1
		   or exists (select 1 from project_access a
		              where a.project_key = p.key and a.principal_kind = 'person' and a.principal = $1)
		   or (p.visibility = 'public' and r.member_kind = 'full')
		order by p.key`, reader)
	if err != nil {
		t.Fatalf("read the projects %s may read: %v", reader, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the projects %s may read: %v", reader, err)
	}
	return projects
}

func readV2Page(t *testing.T, handler http.Handler, reader, target string) apitest.V2IssueListTestPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, reader, response.Code, response.Body.String())
	}
	return apitest.DecodeV2IssueListPage(t, response)
}

func v2NodeRows(node explaintest.Node) (read, rounding float64) {
	read = node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
	rounding = node.Loops * 0.005
	for _, removed := range []float64{node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck} {
		if removed > 0 {
			rounding += node.Loops * 0.5
		}
	}
	return read, rounding
}

type v2StatementPlan struct {
	kind    string
	nodes   []explaintest.Node
	terms   []string
	outline string
}

func readV2StatementPlans(t *testing.T, database *store.Store, statement apitest.SpeedStatement, settings ...string) []v2StatementPlan {
	t.Helper()
	ctx := t.Context()
	read := func(kind string, plan json.RawMessage) v2StatementPlan {
		nodes := explaintest.Nodes(t, plan)
		terms := make([]string, len(nodes))
		for at := range nodes {
			for up := at; up >= 0; up = nodes[up].Parent {
				name, ok := strings.CutPrefix(nodes[up].SubplanName, "CTE ")
				if !ok {
					name, ok = strings.CutPrefix(nodes[up].Subplan, "CTE ")
				}
				if ok {
					terms[at] = name
					break
				}
			}
		}
		return v2StatementPlan{kind: kind, nodes: nodes, terms: terms, outline: explaintest.Outline(t, plan)}
	}
	plans := []v2StatementPlan{read("custom", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.Sql, settings, statement.Arguments...))}
	if len(statement.Arguments) == 0 {
		return plans
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to explain on: %v", err)
	}
	defer connection.Release()
	parameters, literals := sqlParamsAndLiterals(t, statement.Arguments)
	return append(plans, read("generic", explaintest.AnalyzedGenericPlan(t, ctx, connection, "v2_page_generic", statement.Sql, parameters, literals, settings...)))
}

// The page of every project and the page of the largest project, at the first page and at a later
// page, each read on AccessTree's corpus with sequential scans off, at limit 7 and offset 500, and
// on Production's at limit 250 and offset 5,000 (TestTheV2PageReadsItsKeysThroughTheListOrderIndexOnProduction,
// a scale test, which issue_list_scale_test and the Job's scale-tests mode run with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set), analyzed, as person-0, who may read every issue: the page reads its keys in one
// statement and counts them in another, and each statement is run again under the plan made for its
// arguments and under the generic plan. The keys read scans issues_status_list_order, or
// issues_project_status_list_order for one project, reads at most the offset, the limit and one of its
// entries more, which shows that another page follows, and reads no row of any other relation or index;
// the count reads issues by an index-only scan, so it reads no row of the table, and reads no summary or
// component relation.
//
// By sort=created, up and down, the first page and the page that the next of the one at that offset
// names read issues_created_order, or issues_project_created_order, and no more entries than a first
// page does: the place in page_token is where the scan starts. They are read under the plan made for
// their arguments alone, which is the only one that the server asks for: each of these requests
// sends PlainReadSettings before its keys read. They are not read under the generic plan, since the
// generic plan also tests the filter by status that the request leaves out, and these two indexes
// hold no status.
//
// At the base, the page sends one statement, which gathers, sorts and counts every issue the
// filters keep and reads the page's summaries beside them: it sends no keys read, and this test
// fails naming the statement it sent and its scans of issues.
func TestTheV2PageReadsItsKeysThroughTheListOrderIndex(t *testing.T) {
	t.Parallel()
	v2PageReadsItsKeysThroughTheListOrderIndex(t, issuelistseed.AccessTree, 7, 500, "set local enable_seqscan = off")
}

func TestTheV2PageReadsItsKeysThroughTheListOrderIndexOnProduction(t *testing.T) {
	t.Parallel()
	requireIssueListScaleTests(t)
	v2PageReadsItsKeysThroughTheListOrderIndex(t, issuelistseed.Production, v2PageLimit, 5000)
}

func v2PageReadsItsKeysThroughTheListOrderIndex(t *testing.T, profile issuelistseed.Profile, limit, offset int, settings ...string) {
	t.Helper()
	database, corpus := openSeededCorpus(t, profile)
	rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{}, false)
	vacuumV2PageCorpus(t, database)
	names := testserver.V2TextNames()
	project := "/api/v2/projects/" + corpus.LargestProject + "/issues"
	type pageRead struct {
		name, target, index string
		offset              int
		customPlan          bool
	}
	at := func(path string, offset int, query string) string {
		return fmt.Sprintf("%s?limit=%d&offset=%d%s", path, limit, offset, query)
	}
	pages := []pageRead{
		{"the first page of every project", at("/api/v2/issues", 0, ""), "issues_status_list_order", 0, false},
		{fmt.Sprintf("the page of every project at offset %d", offset), at("/api/v2/issues", offset, ""), "issues_status_list_order", offset, false},
		{"the first page of " + corpus.LargestProject, at(project, 0, ""), "issues_project_status_list_order", 0, false},
		{fmt.Sprintf("the page of %s at offset %d", corpus.LargestProject, offset), at(project, offset, ""), "issues_project_status_list_order", offset, false},
	}
	for _, list := range []struct{ name, path, index string }{
		{"every project", "/api/v2/issues", "issues_created_order"},
		{corpus.LargestProject, project, "issues_project_created_order"},
	} {
		for _, sort := range []string{"created", "-created"} {
			deep := at(list.path, offset, "&sort="+sort)
			before, _ := rig.sendRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, deep, nil, issuelistseed.Login(0)))
			next := apitest.DecodeV2IssueListPage(t, before).Next
			if next == nil {
				t.Fatalf("%s names no next page", deep)
			}
			pages = append(pages,
				pageRead{"the first page of " + list.name + " by " + sort, at(list.path, 0, "&sort="+sort), list.index, 0, true},
				pageRead{fmt.Sprintf("the page of %s by %s that follows the one at offset %d", list.name, sort, offset), *next, list.index, 0, true})
		}
	}
	for _, page := range pages {
		target := page.target
		sentBefore := len(rig.sent.Statements())
		response, report := rig.measureRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, issuelistseed.Login(0)))
		if items := len(apitest.DecodeV2IssueListPage(t, response).Items); items != limit {
			t.Fatalf("%s (%s) answered %d issues, want a whole page of %d", page.name, target, items, limit)
		}
		var keys, counts []apitest.SpeedStatement
		var sent []string
		for _, statement := range report.Statements {
			name := cmp.Or(names[statement.Sql], "a text the /api/v2 builder does not write")
			sent = append(sent, name)
			switch {
			case strings.Contains(name, "_keys"):
				keys = append(keys, statement)
			case strings.HasSuffix(name, "_count"):
				counts = append(counts, statement)
			}
		}
		if len(keys) != 1 || len(counts) != 1 {
			t.Errorf("%s (%s) sent %v, want one read of the page's keys (a _keys text) and one count (a _count text); its scans of issues:\n%s",
				page.name, target, sent, report.summary())
			continue
		}
		if page.customPlan {
			requested := rig.sent.Statements()[sentBefore:]
			placeOf := func(sql string) int {
				return slices.IndexFunc(requested, func(s storetest.SentStatement) bool { return strings.TrimSpace(s.SQL) == strings.TrimSpace(sql) })
			}
			if asked := placeOf(lists.PlainReadSettings); asked < 0 || asked > placeOf(keys[0].Sql) {
				t.Errorf("%s (%s) asks for the plan made for its arguments at statement %d and reads its keys at statement %d, want PlainReadSettings before the keys: without it the server may read them under the generic plan, which this test does not judge",
					page.name, target, asked, placeOf(keys[0].Sql))
			}
		}
		bound := float64(page.offset + limit + 1)
		for _, plan := range readV2StatementPlans(t, database, keys[0], settings...) {
			if page.customPlan && plan.kind != "custom" {
				continue
			}
			t.Logf("%s (%s): the keys read under the %s plan:\n%s", page.name, target, plan.kind, plan.outline)
			entries, rounding := 0.0, 0.0
			for _, node := range plan.nodes {
				if node.Relation == "" || node.Type == "Bitmap Index Scan" {
					continue
				}
				switch read, off := v2NodeRows(node); {
				case node.Relation == issuesTable && node.Index == page.index:
					entries += read
					rounding += off
				case read > 0:
					t.Errorf("%s: the keys read under the %s plan reads %.0f rows by %s, want only entries of %s",
						page.name, plan.kind, read, node, page.index)
				}
			}
			if entries == 0 || entries-rounding > bound {
				t.Errorf("%s: the keys read under the %s plan reads %.0f entries of %s, want at least one and at most %.0f, its offset, its limit and the entry that shows a next page",
					page.name, plan.kind, entries, page.index, bound)
			}
		}
		for _, plan := range readV2StatementPlans(t, database, counts[0], settings...) {
			t.Logf("%s (%s): the count under the %s plan:\n%s", page.name, target, plan.kind, plan.outline)
			for _, node := range plan.nodes {
				if _, summary := v2PageRelationNamed(node.Relation); summary {
					t.Errorf("%s: the count under the %s plan reads %s, a relation of an item's summary or components", page.name, plan.kind, node)
				}
				if node.Relation == issuesTable && node.Type != "Index Only Scan" {
					t.Errorf("%s: the count under the %s plan reads issues by %s, want an index-only scan", page.name, plan.kind, node)
				}
			}
		}
	}
}

// On AccessTree's corpus, as its owner: a first page shorter than its limit answers as its total
// the number of its items and sends no count, for a q page and for the plain page of a project; a
// whole page of q, and a later page of q, read their keys and their window count in one walk of
// the list-order index (the _index_board_counted_keys text) and send no count text, and each total
// is the short first page's.
//
// At the base, a short first page sends a count beside its keys: this test fails naming what each
// page sent.
func TestAShortFirstV2PageCountsItsItemsAndAQPageCountsOnItsWalk(t *testing.T) {
	t.Parallel()
	database, corpus := openSeededCorpus(t, issuelistseed.AccessTree)
	rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{}, false)
	names := testserver.V2TextNames()
	read := func(target string) (apitest.V2IssueListTestPage, []string) {
		t.Helper()
		response, statements := rig.sendRequestThatMayReadNothing(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, corpus.Owner))
		var sent []string
		for _, statement := range statements {
			sent = append(sent, cmp.Or(names[statement.Sql], "a text the /api/v2 builder does not write"))
		}
		return apitest.DecodeV2IssueListPage(t, response), sent
	}
	counts := func(sent []string) int {
		return len(slices.DeleteFunc(slices.Clone(sent), func(name string) bool { return !strings.HasSuffix(name, "_count") }))
	}
	const q = "/api/v2/issues?q=PA-1"
	for _, short := range []string{q + "&limit=250", "/api/v2/issues?q=Zqxv&limit=50", "/api/v2/projects/" + corpus.PrivateProject + "/issues?limit=250"} {
		page, sent := read(short)
		if len(page.Items) >= page.Limit {
			t.Fatalf("%s answered %d issues, a whole page of %d: the corpus gives this form no short first page", short, len(page.Items), page.Limit)
		}
		if page.Total == nil || *page.Total != len(page.Items) || counts(sent) != 0 {
			t.Errorf("%s answered %d issues with total %v and sent %v, want the total %d and no _count text", short, len(page.Items), page.Total, sent, len(page.Items))
		}
	}
	first, _ := read(q + "&limit=250")
	for _, later := range []string{q + "&limit=50", q + "&limit=50&offset=100"} {
		page, sent := read(later)
		var keys []string
		for _, name := range sent {
			if strings.Contains(name, "_keys") {
				keys = append(keys, name)
			}
		}
		if len(keys) != 1 || !strings.HasSuffix(keys[0], "_index_board_counted_keys") || counts(sent) != 0 {
			t.Errorf("%s sent %v, want one _index_board_counted_keys text and no _count text", later, sent)
		}
		if page.Total == nil || first.Total == nil || *page.Total != *first.Total {
			t.Errorf("%s answered total %v, want %v, the short first page's", later, page.Total, first.Total)
		}
	}
}

// A route_status page in the status order, either way, on both routes, read as person-0 on
// AccessTree's corpus, and on Production's (TestARouteStatusPageReadsOnlyTheIssuesItsRosterKeepsOnProduction,
// a scale test, which issue_list_scale_test and the Job's scale-tests mode run with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set), with the listener stand-in's roster, for a state it lists issues in and for one it does
// not: it reads the keys and the routes of its candidates in one statement (a _routes text), and
// that statement answers only the issues the roster keeps in that state, as many as the page's
// total, so the read sorts and sends no open issue the roster drops.
//
// At the base, that statement answers every open issue the other filters keep, routed or not, and
// the server judges their routes in Go: it answers about a hundred times the page's total.
func TestARouteStatusPageReadsOnlyTheIssuesItsRosterKeeps(t *testing.T) {
	t.Parallel()
	routeStatusPageReadsOnlyTheIssuesItsRosterKeeps(t, issuelistseed.AccessTree)
}

func TestARouteStatusPageReadsOnlyTheIssuesItsRosterKeepsOnProduction(t *testing.T) {
	t.Parallel()
	requireIssueListScaleTests(t)
	routeStatusPageReadsOnlyTheIssuesItsRosterKeeps(t, issuelistseed.Production)
}

func routeStatusPageReadsOnlyTheIssuesItsRosterKeeps(t *testing.T, profile issuelistseed.Profile) {
	t.Helper()
	ctx := t.Context()
	database, corpus := openSeededCorpus(t, profile)
	roster := &apitest.FakeRoster{}
	roster.Set(v2PageLiveSession, v2PageLiveRole)
	apitest.SeedSession(t, database, v2PageLiveSession, corpus.LargestProject)
	rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{EnvoyURL: newFakeListenerServer(t, roster), Clock: clocktest.Held()}, false)
	vacuumV2PageCorpus(t, database)
	names := testserver.V2TextNames()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.LargestProject + "/issues"} {
		for _, sort := range []string{"status", "-status"} {
			for _, status := range []string{model.RouteLive, model.RouteNoHolder, model.RouteHolderUnresponsive} {
				target := fmt.Sprintf("%s?route_status=%s&sort=%s&limit=%d", path, status, sort, v2PageLimit)
				response, statements := rig.sendRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, issuelistseed.Login(0)))
				page := apitest.DecodeV2IssueListPage(t, response)
				if page.Total == nil {
					t.Fatalf("%s answered no total", target)
				}
				var routes []apitest.SpeedStatement
				var sent []string
				for _, statement := range statements {
					name := cmp.Or(names[statement.Sql], "a text the /api/v2 builder does not write")
					sent = append(sent, name)
					if strings.HasSuffix(name, "_routes") || strings.HasSuffix(name, "_routes_status_desc") {
						routes = append(routes, statement)
					}
				}
				if len(routes) != 1 {
					t.Errorf("%s sent %v, want one read of its candidates' keys and routes (a _routes text)", target, sent)
					continue
				}
				rows, err := database.Pool.Query(ctx, routes[0].Sql, routes[0].Arguments...)
				if err != nil {
					t.Fatalf("%s: run its routes read again: %v", target, err)
				}
				answered := 0
				for rows.Next() {
					answered++
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("%s: read its routes read's rows: %v", target, err)
				}
				if answered != *page.Total {
					t.Errorf("%s: its routes read answers %d issues, want the %d of its total, the issues the roster keeps in that state",
						target, answered, *page.Total)
				}
			}
		}
	}
}

// Each plain form of the /api/v2 list, on both routes, on the AccessTree and the Production
// corpora, read as each of person-0, person-1 and person-2 (the pinned form as person-0, whose pins
// the corpora hold) at limit 250: each page's total is the count
// of the issues the form keeps that the reader may read, which the test counts by a statement of
// its own (v2PageForm.count over v2PageReadableProjects), priority= by the priority each issue's
// whole parent chain resolves to, in any project, and it holds as many issues as that count leaves
// from its offset. AccessTree's answers are read through every page, Production's at their first,
// second, middle and last page, and both at a page past the end, which holds no issue and still
// answers the total. Every reader reads priority= from the stored tables, person-0 and person-1, who see
// both AccessTree's projects, advances= too, and person-2, who may not read PB, reads advances=
// through the cut chain.
// Each corpus is a test of its own, and Production one for each reader (this one is AccessTree),
// so that none holds Bazel's 60 s case cap.
// Production's three are scale tests: issue_list_scale_test and the Job's scale-tests mode run them with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests). The AccessTree test holds
// the same totals to the same counts as all three readers.
func TestEveryV2FormsTotalIsTheCountOfItsReadableIssues(t *testing.T) {
	t.Parallel()
	everyV2FormsTotal(t, issuelistseed.AccessTree, v2PageReaders)
}

//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestEveryV2FormsTotalIsTheCountOfItsReadableIssuesOnProductionAsPerson0(t *testing.T) {
	requireIssueListScaleTests(t)
	everyV2FormsTotal(t, issuelistseed.Production, v2PageReaders[0:1])
}

//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestEveryV2FormsTotalIsTheCountOfItsReadableIssuesOnProductionAsPerson1(t *testing.T) {
	requireIssueListScaleTests(t)
	everyV2FormsTotal(t, issuelistseed.Production, v2PageReaders[1:2])
}

//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestEveryV2FormsTotalIsTheCountOfItsReadableIssuesOnProductionAsPerson2(t *testing.T) {
	requireIssueListScaleTests(t)
	everyV2FormsTotal(t, issuelistseed.Production, v2PageReaders[2:3])
}

func everyV2FormsTotal(t *testing.T, profile issuelistseed.Profile, readers []string) {
	t.Helper()
	c := newV2PageCorpus(t, profile)
	for _, reader := range readers {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			readable := v2PageReadableProjects(t, c.database, reader)
			run, wait := apitest.SideBySide(t)
			defer wait()
			for _, route := range v2PageRoutes(c.corpus) {
				scope := readable
				if route.project != "" {
					if !slices.Contains(readable, route.project) {
						t.Fatalf("%s may not read %s, whose route the test reads as every reader", reader, route.project)
					}
					scope = route.projects()
				}
				for _, form := range v2PageForms(c.corpus) {
					if form.pinned && reader != c.corpus.PinnedBy {
						continue
					}
					run(form.name+" on "+route.path, func(t *testing.T) {
						want := form.countIn(t, c.database, scope, readable)
						last := max(want-1, 0) / v2PageLimit
						numbers := []int{0, 1, last / 2, last}
						if profile == issuelistseed.AccessTree {
							numbers = nil
							for number := range last + 1 {
								numbers = append(numbers, number)
							}
						}
						slices.Sort(numbers)
						for _, number := range slices.Compact(append(numbers, want/v2PageLimit+1)) {
							offset := number * v2PageLimit
							target := route.Target(form, v2PageLimit, offset, 0)
							page := readV2Page(t, c.handler, reader, target)
							if page.Total == nil || *page.Total != want {
								got := "null"
								if page.Total != nil {
									got = strconv.Itoa(*page.Total)
								}
								t.Fatalf("%s as %s: total %s, want %d, the issues of %v the %s form keeps", target, reader, got, want, scope, form.name)
							}
							if held := min(max(want-offset, 0), v2PageLimit); len(page.Items) != held {
								t.Fatalf("%s as %s: %d issues, want the %d of %d from its offset", target, reader, len(page.Items), held, want)
							}
						}
					})
				}
			}
		})
	}
}

// One page of each form of c-v2-tenfold's mix, the filtered ones (ancestor=, key=, ref=,
// changed_after=) among them, on both routes (ref= across every project alone, as only that route
// takes it), on Production's corpus as person-0, who may read every project; and one page of the
// changed_after=, priority=, advances=, advances= own= and roots= forms on both routes on AccessTree's
// corpus, as each of three readers who may read PA and not PB, the
// private project, whose chains the walks cut at PB and whose cut roots the stored texts read
// (v2ReaderCuts): a personal token of person-1, which names no project and so reads no private one,
// though person-1 is on PB's access list; person-2, a full member whom PB's access list does not
// name; and person-11
// (issuelistseed.LargestProjectReader), a restricted member on PA's access list alone. The first
// page of advances= reads the cut roots (v2_cut_roots), and every statement
// that reads them binds a reader who may not read every project (v2ReaderCuts).
// Each statement a page sent that names the issues or a relation of an item's summary, a filter's
// own read among them, is run again under the plan made for its arguments and under the generic
// plan, on AccessTree's corpus with sequential scans off, as its relations are small enough that the
// planner reads them whole however a statement is written. A statement that finds the event horizon
// and names events alone of these is left out (v2IssueScanMeasures): it reads the log's newest
// event, and no issue's.
// No statement reads a row of a relation of an item's summary (v2PageRelations), its
// components and its advances relations among them, but the page's items' own and, for the chained
// ones, those of the issues above them, nor more children than the page's items have, nor more of
// its items' own rows than the page holds where it reads for them, nor more blockers' rows than its
// items have, nor more issues up their parent chains than those chains hold; and the walks up the
// parent chains of the issues a request tests, and down from a cut reader's cut roots, and the
// advances relations of those issues, read a row only under priority= and advances=, whose answer
// an issue above decides, and the open asks of those issues (board_ask) only under open_asks=, whose
// answer they decide; and roots=, whose answer for a reader who may not read every project rests on
// the project of each candidate's parent, reads no issue beside its candidates, since it takes that
// project from the parent's key (R7). Each bound is what the corpus holds for the page
// (v2PageScope). Each form is read once more at its first page past the end, which holds no issue
// (for changed_after=, after the corpus's newest event), where none of its statements reads an
// item's summary, components, children or chain. Every form, on both routes, is also held to those
// bounds as person-0, AccessTree's pinner, who may read both projects: its visibility names them
// rather than every project, so its statements may carry v2_cut_roots, which reads no issue for it
// (v2ReaderCuts), and that run holds the bounds alone. The readers read beside each other, each
// through a server of its own, since the statements a server sends are captured for one reader.
// TestNoV2PageStatementReadsAnIssueOutsideItsPageOnProduction holds every form as Production's
// pinner: a scale test, which issue_list_scale_test and the Job's scale-tests mode run with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests).
//
// At the base, every form's statement reads issue_links, issue_components, issue_component_members
// and priority_tuples whole on production's corpus, and route_status reads every match's summary.
// At 917a2f790a, a page past the end of ancestor=, key= or ref= reads the summary, chain and
// components of a filtered issue it then drops, which carried the total of the page.
func TestNoV2PageStatementReadsAnIssueOutsideItsPage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run := newV2PageStatementRun(t, issuelistseed.AccessTree, true, func(database *store.Store, corpus issuelistseed.Corpus) {
		if err := issuelistseed.WriteLargestProjectReader(ctx, database.Pool, corpus); err != nil {
			t.Fatalf("write %s on %s: %v", issuelistseed.LargestProjectReader, corpus.LargestProject, err)
		}
	})
	run.cuts = true
	c := run.corpus
	for _, reader := range []struct {
		login string
		sees  []string
	}{{c.Outsider, []string{c.PublicProject}}, {issuelistseed.LargestProjectReader, []string{c.LargestProject}}} {
		if sees := v2PageReadableProjects(t, run.database, reader.login); !slices.Equal(sees, reader.sees) {
			t.Fatalf("%s may read %v, want %v alone", reader.login, sees, reader.sees)
		}
	}
	token := v2PageToken(t, run.rig.handler, c.Member)
	counted := httptest.NewRecorder()
	run.rig.handler.ServeHTTP(counted, token(t, "/api/v2/issues?limit=1"))
	if counted.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues with a personal token of %s: status=%d body=%.300s", c.Member, counted.Code, counted.Body.String())
	}
	var public int
	if err := run.database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1`, c.PublicProject).Scan(&public); err != nil {
		t.Fatalf("count the issues of %s: %v", c.PublicProject, err)
	}
	if total := apitest.DecodeV2IssueListPage(t, counted).Total; total == nil || *total != public {
		t.Fatalf("a personal token of %s counts %v issues across every project, want the %d of %s alone", c.Member, total, public, c.PublicProject)
	}
	var forms []v2PageForm
	for _, form := range slices.Concat(v2PageForms(c), v2PageFilteredForms(c)) {
		if form.chains || form.filtered.ChangedAfter || form.name == "roots" {
			forms = append(forms, form)
		}
	}
	for _, reader := range []struct {
		name    string
		request v2PageRequest
	}{
		{"a personal token of " + c.Member, token},
		{c.Outsider + ", whom " + c.PrivateProject + "'s access list does not name", v2PageBrowser(c.Outsider)},
		{issuelistseed.LargestProjectReader + ", on " + c.LargestProject + "'s access list alone", v2PageBrowser(issuelistseed.LargestProjectReader)},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			run.beside(t).Hold(t, v2PageRoutes(c), forms, reader.request)
		})
	}
	for _, route := range v2PageRoutes(c) {
		t.Run("every form on "+route.path+", as "+c.PinnedBy+", who may read every project", func(t *testing.T) {
			t.Parallel()
			pinner := run.beside(t)
			pinner.cuts = false
			pinner.Hold(t, []v2PageRoute{route}, slices.Concat(v2PageForms(c), v2PageFilteredForms(c)), v2PageBrowser(c.PinnedBy))
		})
	}
}

// TestNoV2PageStatementReadsAnIssueOutsideItsPageOnProduction is
// TestNoV2PageStatementReadsAnIssueOutsideItsPage's read of Production's corpus as person-0, its
// pinner, who may read every project: every form on both routes, held to the same bounds.
//
//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestNoV2PageStatementReadsAnIssueOutsideItsPageOnProduction(t *testing.T) {
	requireIssueListScaleTests(t)
	run := newV2PageStatementRun(t, issuelistseed.Production, false, nil)
	forms := slices.Concat(v2PageForms(run.corpus), v2PageFilteredForms(run.corpus))
	start, wait := apitest.SideBySide(t)
	defer wait()
	for _, route := range v2PageRoutes(run.corpus) {
		for half := range slices.Chunk(forms, (len(forms)+1)/2) {
			start(half[0].name+" and the forms after it on "+route.path, func(t *testing.T) {
				run.beside(t).Hold(t, []v2PageRoute{route}, half, v2PageBrowser(run.corpus.PinnedBy))
			})
		}
	}
}

type v2PageStatementRun struct {
	rig         *v2IssueScanRig
	server      testserver.TestServerOptions
	database    *store.Store
	corpus      issuelistseed.Corpus
	issues      map[string]apitest.StoredIssueMeta
	newestEvent int64
	settings    []string
	cuts        bool
}

func newV2PageStatementRun(t *testing.T, profile issuelistseed.Profile, disableSeqScan bool, write func(*store.Store, issuelistseed.Corpus)) v2PageStatementRun {
	t.Helper()
	database, corpus := openSeededCorpus(t, profile)
	roster := &apitest.FakeRoster{}
	roster.Set(v2PageLiveSession, v2PageLiveRole)
	apitest.SeedSession(t, database, v2PageLiveSession, corpus.LargestProject)
	server := testserver.TestServerOptions{EnvoyURL: newFakeListenerServer(t, roster), Clock: clocktest.Held()}
	rig := newV2IssueScanRig(t, database, server, disableSeqScan)
	if write != nil {
		write(database, corpus)
	}
	vacuumV2PageCorpus(t, database)
	run := v2PageStatementRun{rig: rig, server: server, database: database, corpus: corpus, issues: apitest.LoadStoredIssues(t, database)}
	if disableSeqScan {
		run.settings = []string{"set local enable_seqscan = off"}
	}
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(last_event_id), 0) from issue_last_event`).Scan(&run.newestEvent); err != nil {
		t.Fatalf("read the corpus's newest event: %v", err)
	}
	return run
}

type v2PageRequest func(t *testing.T, target string) *http.Request

func v2PageBrowser(login string) v2PageRequest {
	return func(t *testing.T, target string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	}
}

func v2PageToken(t *testing.T, handler http.Handler, login string) v2PageRequest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "v2-page-" + login}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint a personal token for %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	token := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, response).Token
	return func(t *testing.T, target string) *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "")
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
}

func (run v2PageStatementRun) beside(t *testing.T) v2PageStatementRun {
	t.Helper()
	run.rig = newV2IssueScanRig(t, run.database, run.server, run.rig.disableSeqScan)
	return run
}

func (run v2PageStatementRun) Hold(t *testing.T, routes []v2PageRoute, forms []v2PageForm, request v2PageRequest) {
	t.Helper()
	for _, route := range routes {
		for _, form := range forms {
			if form.across && route.project != "" {
				continue
			}
			target := route.Target(form, v2PageLimit, 0, run.corpus.ChangedAfter)
			response, statements := run.rig.sendRequest(t, request(t, target))
			first := apitest.DecodeV2IssueListPage(t, response)
			var page []string
			for _, item := range first.Items {
				page = append(page, item.Key)
			}
			t.Logf("%s: %d issues, %d statements", target, len(page), len(statements))
			scope := newV2PageScope(t, run.database, run.issues, page)
			cut := false
			for _, statement := range statements {
				cut = run.holdCutRoots(t, target, statement) || cut
				for _, plan := range readV2StatementPlans(t, run.database, statement, run.settings...) {
					scope.Hold(t, target, form, plan)
				}
			}
			if run.cuts && form.values.Has("advances") && !cut {
				t.Errorf("%s sent no statement that reads its reader's cut roots (v2_cut_roots)", target)
			}
			past := route.Target(form, v2PageLimit, 0, run.newestEvent)
			if !form.filtered.ChangedAfter {
				past = route.Target(form, v2PageLimit, (*first.Total/v2PageLimit+1)*v2PageLimit, 0)
			}
			response, statements = run.rig.sendRequestThatMayReadNothing(t, request(t, past))
			if items := apitest.DecodeV2IssueListPage(t, response).Items; len(items) != 0 {
				t.Errorf("%s, a page past the end, answered %d issues", past, len(items))
				continue
			}
			none := newV2PageScope(t, run.database, run.issues, nil)
			for _, statement := range statements {
				run.holdCutRoots(t, past, statement)
				for _, plan := range readV2StatementPlans(t, run.database, statement, run.settings...) {
					none.Hold(t, past, form, plan)
				}
			}
		}
	}
}

func (run v2PageStatementRun) holdCutRoots(t *testing.T, target string, statement apitest.SpeedStatement) bool {
	t.Helper()
	if !strings.Contains(statement.Sql, "v2_cut_roots as (") {
		return false
	}
	if !run.cuts {
		return true
	}
	if len(statement.Arguments) < 19 {
		t.Fatalf("%s: a statement that reads v2_cut_roots binds %d arguments, want the reader's visibility at $19", target, len(statement.Arguments))
	}
	var cuts bool
	if err := run.database.Pool.QueryRow(t.Context(), `select `+strings.ReplaceAll(lists.V2ReaderCutsForTest, "$19", "$1"), statement.Arguments[18]).Scan(&cuts); err != nil {
		t.Fatalf("%s: read whether the reader of a statement that reads v2_cut_roots may read every project: %v", target, err)
	}
	if !cuts {
		t.Errorf("%s: a statement that reads v2_cut_roots binds a reader (%s) who may read every project", target, statement.Arguments[18])
	}
	return true
}

type v2PageScope struct {
	page      []string
	relations map[string]float64
	children  float64
	blockers  float64
	chains    float64
}

func newV2PageScope(t *testing.T, database *store.Store, issues map[string]apitest.StoredIssueMeta, page []string) v2PageScope {
	t.Helper()
	var walks []string
	for _, key := range page {
		walks = append(walks, key)
		for at, depth := issues[key], 0; at.Parent != nil && depth < refs.IssueDepthCap; depth++ {
			parent, ok := issues[*at.Parent]
			if !ok {
				break
			}
			walks = append(walks, parent.Key)
			at = parent
		}
	}
	held := func(statement string, keys []string) map[string]float64 {
		rows, err := database.Pool.Query(t.Context(), statement, keys)
		if err != nil {
			t.Fatalf("count %q of the page's issues: %v", statement, err)
		}
		counts := map[string]float64{}
		for rows.Next() {
			var key string
			var count float64
			if err := rows.Scan(&key, &count); err != nil {
				t.Fatalf("count %q of the page's issues: %v", statement, err)
			}
			counts[key] = count
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("count %q of the page's issues: %v", statement, err)
		}
		return counts
	}
	scope := v2PageScope{page: page, relations: map[string]float64{}, chains: float64(len(walks))}
	for _, relation := range v2PageRelations {
		keys := page
		if relation.chained {
			keys = walks
		}
		counts := held(`select `+relation.key+`, count(*) from `+relation.name+` where `+relation.key+` = any($1::text[]) group by 1`, keys)
		for _, key := range keys {
			scope.relations[relation.name] += counts[key]
		}
	}
	for _, count := range held(`select parent_key, count(*) from issues where parent_key = any($1::text[]) group by 1`, page) {
		scope.children += count
	}
	for _, count := range held(`select issue_key, count(*) from issue_links where issue_key = any($1::text[]) and kind = 'blocked_by' group by 1`, page) {
		scope.blockers += count
	}
	return scope
}

func (p v2StatementPlan) Counts(at int) bool {
	above := p.nodes[at].Parent
	return above >= 0 && p.nodes[above].Type == "Aggregate"
}

func (s v2PageScope) Hold(t *testing.T, target string, form v2PageForm, plan v2StatementPlan) {
	t.Helper()
	type tally struct{ read, rounding float64 }
	relations, chains := map[string]tally{}, map[string]tally{}
	var children, tested, asked, items, blockers tally
	failed, readsForItems := false, false
	page := float64(len(s.page))
	lookups := func(node explaintest.Node, keys float64) {
		readsForItems = readsForItems || node.Loops > 0
		if node.Loops > keys {
			t.Errorf("%s (%s plan): %s looks up %.0f keys, where the page holds %.0f", target, plan.kind, node, node.Loops, keys)
			failed = true
		}
	}
	for at, node := range plan.nodes {
		if node.Relation == "" || node.Type == "Bitmap Index Scan" {
			continue
		}
		read, rounding := v2NodeRows(node)
		add := func(to *tally) { to.read, to.rounding = to.read+read, to.rounding+rounding }
		term := plan.terms[at]
		relation, summary := v2PageRelationNamed(node.Relation)
		switch {
		case summary && slices.Contains(v2PageTestedAdvances, term):
			add(&tested)
		case relation.name == "asks" && !plan.Counts(at):
			add(&asked)
		case summary:
			counted := relations[relation.name]
			add(&counted)
			relations[relation.name] = counted
			if relation.chained {
				lookups(node, s.chains)
			} else {
				lookups(node, page)
			}
		case node.Relation != issuesTable:
		case slices.Contains(v2PageTestedChains, term):
			add(&tested)
		case slices.Contains(v2PageItemChains, term):
			counted := chains[term]
			add(&counted)
			chains[term] = counted
			lookups(node, s.chains)
		case term == "" && (node.Alias == "c" || strings.HasPrefix(node.Alias, "c_")):
			add(&children)
			lookups(node, page)
		case term == "page_targets":
			add(&blockers)
			lookups(node, s.blockers)
		case term == "" && (node.Alias == "i" || strings.HasPrefix(node.Alias, "i_")):
			add(&items)
		case form.name == "roots" && (node.Alias == "i" || strings.HasPrefix(node.Alias, "i_")):
		case form.name == "roots" && node.Loops > 0:
			t.Errorf("%s (%s plan): %s reads issues beside its candidates, where roots= takes each parent's project from its key", target, plan.kind, node)
			failed = true
		}
	}
	if root := plan.nodes[0]; readsForItems && root.Rows*root.Loops > page {
		t.Errorf("%s (%s plan): answers %.0f rows and reads for the page's items, where the page holds %.0f", target, plan.kind, root.Rows*root.Loops, page)
		failed = true
	}
	if readsForItems && items.read-items.rounding > page {
		t.Errorf("%s (%s plan): reads %.0f issues by their own rows and reads for the page's items, where the page holds %.0f", target, plan.kind, items.read, page)
		failed = true
	}

	for _, relation := range v2PageRelations {
		if read := relations[relation.name]; read.read-read.rounding > s.relations[relation.name] {
			t.Errorf("%s (%s plan): reads %.0f rows of %s, where the page's items hold %.0f", target, plan.kind, read.read, relation.name, s.relations[relation.name])
			failed = true
		}
	}
	if children.read-children.rounding > s.children {
		t.Errorf("%s (%s plan): reads %.0f issues to count children, where the page's items have %.0f", target, plan.kind, children.read, s.children)
		failed = true
	}
	if blockers.read-blockers.rounding > s.blockers {
		t.Errorf("%s (%s plan): reads %.0f issues for blocked_by, where the page's items have %.0f blockers", target, plan.kind, blockers.read, s.blockers)
		failed = true
	}
	for term, read := range chains {
		if read.read-read.rounding > s.chains {
			t.Errorf("%s (%s plan): %s reads %.0f issues, where the walks up the page's %d items' chains read %.0f", target, plan.kind, term, read.read, len(s.page), s.chains)
			failed = true
		}
	}
	if tested.read > 0 && !form.chains {
		t.Errorf("%s (%s plan): reads %.0f rows up the parent chains, or of the advances relations, of the issues it tests, which only priority= and advances= read",
			target, plan.kind, tested.read)
		failed = true
	}
	if asked.read > 0 && !form.values.Has("open_asks") {
		t.Errorf("%s (%s plan): reads %.0f rows of asks to test the issues it reads, which only open_asks= reads", target, plan.kind, asked.read)
		failed = true
	}
	if failed {
		t.Logf("%s (%s plan):\n%s", target, plan.kind, plan.outline)
	}
}

// Every page of each form of c-v2-tenfold's mix, on both routes (ref= across every project alone),
// at limit 250 on Production's corpus and at limit 7 on AccessTree's, each read as person-0, who may
// read every project of both, answers the issues, in their order and with their fields, and the
// total that the texts the builder wrote at 574fc92a answer (v2GatheringPaged and those beside it)
// with the arguments answerIssueListV2 binds them; a route_status page, those of the unpaged text's
// answer that the roster keeps, cut to the page in Go as that text's reader cut them; and a
// changed_after page, read from the corpus's cursor through each page's changed_through until one
// is complete, also the changed_through and changed_complete those texts give at the server's
// horizon (changedAfterCursor). Every item carries its route's reach from the roster the server
// reads. The frozen texts are older than the rule that a row names and counts no issue its reader
// may not read, which changes nothing for a reader of every project; a reader who may not read
// AccessTree's private project is held to that rule by the filter tests
// (TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead and those beside it). The texts at
// 574fc92a hold none of the filters q, roots, open_asks, unread, claim and check_in, so their forms
// (board) are left out here; TestEveryV2FormsTotalIsTheCountOfItsReadableIssues counts them, and
// TestEachBoardFilterAnswersPBsMemberOnlyWhatItMayRead and the outsider's test beside it hold all
// but check_in to the access rule.
// Each corpus's two routes are a test each, so that none holds Bazel's 60 s case cap: this test is
// AccessTree's GET /api/v2/issues. Production's two are scale tests, which issue_list_scale_test
// and the Job's scale-tests mode run with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set
// (requireIssueListScaleTests). They read the gathering text's whole answer once for each form and
// hold each page to its slice of it, where AccessTree's read that text at each page's own offset.
func TestTheV2PageAnswersWhatTheGatheringTextAnswered(t *testing.T) {
	t.Parallel()
	v2PageAnswersWhatTheGatheringTextAnswered(t, issuelistseed.AccessTree, 7, func(routes []v2PageRoute) []v2PageRoute { return routes[:1] })
}

func TestTheV2PageAnswersWhatTheGatheringTextAnsweredInOneProject(t *testing.T) {
	t.Parallel()
	v2PageAnswersWhatTheGatheringTextAnswered(t, issuelistseed.AccessTree, 7, func(routes []v2PageRoute) []v2PageRoute { return routes[1:] })
}

//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestTheV2PageAnswersWhatTheGatheringTextAnsweredOnProductionAcrossProjects(t *testing.T) {
	requireIssueListScaleTests(t)
	v2PageAnswersWhatTheGatheringTextAnswered(t, issuelistseed.Production, v2PageLimit, func(routes []v2PageRoute) []v2PageRoute { return routes[:1] })
}

//nolint:paralleltest // its forms run side by side already, and a case beside them would share their processors.
func TestTheV2PageAnswersWhatTheGatheringTextAnsweredOnProductionInOneProject(t *testing.T) {
	requireIssueListScaleTests(t)
	v2PageAnswersWhatTheGatheringTextAnswered(t, issuelistseed.Production, v2PageLimit, func(routes []v2PageRoute) []v2PageRoute { return routes[1:] })
}

func v2PageAnswersWhatTheGatheringTextAnswered(t *testing.T, profile issuelistseed.Profile, limit int, routes func([]v2PageRoute) []v2PageRoute) {
	t.Helper()
	ctx := t.Context()
	c := newV2PageCorpus(t, profile)
	roster := api.ServerRouteRosterOrUnknownForTest(c.served, ctx, nil)
	if !core.RouteRosterAnsweredForTest(&roster) {
		t.Fatalf("the listener stand-in's roster reads unanswered (%s)", core.RouteRosterReasonForTest(&roster))
	}
	reader := issuelistseed.Login(0)
	viewer, err := access.Resolve(ctx, c.database.Pool, model.Actor{Kind: "user", ID: reader, Credential: core.PersonCredentialForTest, Proven: true})
	if err != nil {
		t.Fatalf("resolve %s: %v", reader, err)
	}
	run, wait := apitest.SideBySide(t)
	defer wait()
	for _, route := range routes(v2PageRoutes(c.corpus)) {
		for _, form := range slices.Concat(v2PageForms(c.corpus), v2PageFilteredForms(c.corpus)) {
			if form.pinned && reader != c.corpus.PinnedBy || form.across && route.project != "" || form.board {
				continue
			}
			run(form.name+" on "+route.path, func(t *testing.T) {
				compare := v2GatheringComparison{
					corpus: c, roster: roster, reader: reader, route: route, form: form, limit: limit, whole: profile != issuelistseed.AccessTree,
					arguments: v2GatheringArguments(t, route.projects(), form.values, access.VisibilityArgument(viewer)),
				}
				if form.filtered.ChangedAfter {
					compare.changedPages(t)
				} else {
					compare.pages(t)
				}
			})
		}
	}
}

type v2GatheringComparison struct {
	corpus    v2PageCorpus
	roster    core.RouteRosterForTest
	reader    string
	route     v2PageRoute
	form      v2PageForm
	limit     int
	whole     bool
	arguments []any
}

func (cmpr v2GatheringComparison) Read(t *testing.T, target string) lists.IssueListPageV2ForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, cmpr.corpus.handler, http.MethodGet, target, nil, cmpr.reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, cmpr.reader, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[lists.IssueListPageV2ForTest](t, response)
}

func (cmpr v2GatheringComparison) same(t *testing.T, target string, got, want []lists.IssueListItemV2ForTest) {
	t.Helper()
	gotItems, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode the page's items: %v", err)
	}
	wantItems, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode the gathering text's items: %v", err)
	}
	if string(gotItems) != string(wantItems) {
		t.Errorf("%s as %s answered\n%s\nwant the gathering text's\n%s", target, cmpr.reader, gotItems, wantItems)
	}
}

func (cmpr v2GatheringComparison) pages(t *testing.T) {
	t.Helper()
	paged, unpaged := v2GatheringPaged, v2GatheringUnpaged
	arguments := slices.Clone(cmpr.arguments)
	switch {
	case cmpr.form.filtered.Ancestor:
		paged = v2GatheringAncestorPaged
		arguments = append(arguments, cmpr.form.values.Get("ancestor"))
	case cmpr.form.values.Has("ref"):
		paged = v2GatheringKeyPaged
		arguments = append(arguments, []string{cmpr.form.values.Get("ref")})
	case cmpr.form.filtered.Key:
		paged = v2GatheringKeyPaged
		arguments = append(arguments, lists.DedupeTrimmedKeysForTest(cmpr.form.values["key"]))
	case cmpr.form.pinned:
		paged, unpaged = v2GatheringPinnedPaged, v2GatheringPinnedUnpaged
		arguments = append(arguments, cmpr.reader)
	}
	status := cmpr.form.routeStatus()
	var routed []lists.IssueListItemV2ForTest
	if status != "" {
		routed, _ = v2GatheringRead(t, cmpr.corpus.database, unpaged, arguments, false)
		v2AttachRosterJudgement(routed, cmpr.roster, api.ServerClockForTest(cmpr.corpus.served).Now())
		routed = slices.DeleteFunc(routed, func(item lists.IssueListItemV2ForTest) bool {
			return item.RouteStatus == nil || *item.RouteStatus != status
		})
	}
	var whole []lists.IssueListItemV2ForTest
	if status == "" && cmpr.whole {
		var total int
		whole, total = v2GatheringRead(t, cmpr.corpus.database, paged, append(slices.Clone(arguments), cmpr.corpus.corpus.Issues, 0), true)
		if len(whole) != total {
			t.Fatalf("the gathering text answered %d issues of its total %d at limit %d", len(whole), total, cmpr.corpus.corpus.Issues)
		}
		v2AttachRosterJudgement(whole, cmpr.roster, api.ServerClockForTest(cmpr.corpus.served).Now())
	}
	for offset := 0; ; offset += cmpr.limit {
		target := cmpr.route.Target(cmpr.form, cmpr.limit, offset, 0)
		got := cmpr.Read(t, target)
		var want []lists.IssueListItemV2ForTest
		var total int
		switch {
		case status != "":
			cut := core.PageOfForTest(routed, core.PageQueryForTest{Limit: cmpr.limit, Offset: offset})
			want, total = cut.Items, cut.Total
		case cmpr.whole:
			want, total = whole[min(offset, len(whole)):min(offset+cmpr.limit, len(whole))], len(whole)
		default:
			want, total = v2GatheringRead(t, cmpr.corpus.database, paged, append(slices.Clone(arguments), cmpr.limit, offset), true)
			v2AttachRosterJudgement(want, cmpr.roster, api.ServerClockForTest(cmpr.corpus.served).Now())
		}
		if got.Total == nil || *got.Total != total {
			t.Errorf("%s as %s: total %v, want the gathering text's %d", target, cmpr.reader, got.Total, total)
		}
		cmpr.same(t, target, got.Items, want)
		if len(got.Items) < cmpr.limit {
			return
		}
	}
}

func (cmpr v2GatheringComparison) changedPages(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	horizon, _, err := api.ServerSinceHorizonForTest(cmpr.corpus.served, ctx, lists.ChangedAfterSinceWaitForTest)
	if err != nil {
		t.Fatalf("read the horizon: %v", err)
	}
	paged, examined, examinedArguments := v2GatheringChangedPaged, v2GatheringChangedExamined, []any{}
	if cmpr.route.project != "" {
		paged, examined, examinedArguments = v2GatheringChangedProjectPaged, v2GatheringChangedProjectExamined, []any{cmpr.route.projects()}
	}
	cursor := cmpr.corpus.corpus.ChangedAfter
	for pages := 0; ; pages++ {
		if pages == 100_000 {
			t.Fatalf("%s read %d pages and none answered changed_complete", cmpr.form.name, pages)
		}
		target := cmpr.route.Target(cmpr.form, cmpr.limit, 0, cursor)
		got := cmpr.Read(t, target)
		want := []lists.IssueListItemV2ForTest{}
		through, complete := horizon, true
		if cursor < horizon {
			want, _ = v2GatheringRead(t, cmpr.corpus.database, paged, append(slices.Clone(cmpr.arguments), cursor, horizon, cmpr.limit), false)
			v2AttachRosterJudgement(want, cmpr.roster, api.ServerClockForTest(cmpr.corpus.served).Now())
			if len(want) == cmpr.limit {
				through = *want[len(want)-1].LastEventID
				complete = through >= horizon
			} else {
				var count, largest int64
				if err := cmpr.corpus.database.Pool.QueryRow(ctx, examined, append(examinedArguments, cursor, horizon)...).Scan(&count, &largest); err != nil {
					t.Fatalf("run the examined count: %v", err)
				}
				through, complete = lists.ChangedAfterCursorForTest(count, largest, horizon)
			}
		}
		if got.Total != nil || got.ChangedThrough == nil || *got.ChangedThrough != through || got.ChangedComplete == nil || *got.ChangedComplete != complete {
			t.Errorf("%s as %s: total %v, changed_through %v, changed_complete %v, want null, %d and %v",
				target, cmpr.reader, got.Total, got.ChangedThrough, got.ChangedComplete, through, complete)
			return
		}
		cmpr.same(t, target, got.Items, want)
		if complete {
			return
		}
		cursor = through
	}
}

func v2GatheringArguments(t *testing.T, projects []string, values url.Values, viewer []byte) []any {
	t.Helper()
	picks, err := core.LabelFilter(values["label"])
	if err != nil {
		t.Fatalf("labels %v: %v", values["label"], err)
	}
	priorities, unsetPriority, err := lists.ParsePriorityFilterForTest(values["priority"])
	if err != nil {
		t.Fatalf("priority %v: %v", values["priority"], err)
	}
	advances, noAdvances, anyAdvances, err := lists.ParseAdvancesFilterForTest(values["advances"])
	if err != nil {
		t.Fatalf("advances %v: %v", values["advances"], err)
	}
	moment := func(name string) *time.Time {
		raw := values.Get(name)
		if raw == "" {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t.Fatalf("%s=%s: %v", name, raw, err)
		}
		return store.MicrosecondCeiling(&at)
	}
	return []any{
		projects, lists.ParseStatusFilterForTest(values["status"]), strings.TrimSpace(values.Get("parent")),
		moment("updated_from"), picks.Keys, values.Get("open") == "true" || values.Get("route_status") != "",
		priorities, unsetPriority,
		moment("closed_from"), moment("closed_to"),
		advances, noAdvances, anyAdvances,
		values.Get("moved") == "true", values.Get("own") == "true", picks.From, picks.To,
		moment("updated_to"),
		viewer,
	}
}

func v2GatheringRead(t *testing.T, database *store.Store, text string, arguments []any, paged bool) ([]lists.IssueListItemV2ForTest, int) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), text, arguments...)
	if err != nil {
		t.Fatalf("run the gathering text: %v", err)
	}
	defer rows.Close()
	items := []lists.IssueListItemV2ForTest{}
	total := 0
	for rows.Next() {
		var row lists.IssueListRowV2ForTest
		var inPage bool
		var leading []any
		if paged {
			leading = []any{&total, &inPage}
		}
		targets := append(frozenSummaryTargets(&(*lists.IssueListRowV2IssueSummaryRowForTest(&row)), leading...), &(*lists.IssueListRowV2LastEventIDForTest(&row)))
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scan the gathering text's row: %v", err)
		}
		if paged && !inPage {
			continue
		}
		item, err := lists.IssueListRowV2ResolveForTest(&row, nil)
		if err != nil {
			t.Fatalf("resolve the gathering text's row: %v", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the gathering text's rows: %v", err)
	}
	summaries := make([]*displaymodel.IssueSummary, len(items))
	for i := range items {
		summaries[i] = &items[i].IssueSummary
	}
	if err := fillHistoricalSummaryFields(t.Context(), database, summaries); err != nil {
		t.Fatalf("read the fields added since the gathering text: %v", err)
	}
	fillGatheringEligibility(t, database, items)
	if !paged {
		total = len(items)
	}
	return items, total
}

func fillGatheringEligibility(t *testing.T, database *store.Store, items []lists.IssueListItemV2ForTest) {
	t.Helper()
	places := make(map[string]int, len(items))
	for place, item := range items {
		places[item.Key] = place
	}
	rows, err := database.Pool.Query(t.Context(), `select listed.key,
		array(select l.target_key from issue_links l join issues t on t.key = l.target_key
		      where l.issue_key = listed.key and l.kind = 'blocked_by' and t.status <> 'done' order by l.target_key)
		from unnest($1::text[]) as listed(key)`, slices.Collect(maps.Keys(places)))
	if err != nil {
		t.Fatalf("read the unmet blockers of the gathering text's items: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var unmet []string
		if err := rows.Scan(&key, &unmet); err != nil {
			t.Fatalf("scan the unmet blockers of a gathering item: %v", err)
		}
		items[places[key]].IssueEligibility = model.NewIssueEligibility(unmet)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the unmet blockers of the gathering text's items: %v", err)
	}
}

func v2AttachRosterJudgement(items []lists.IssueListItemV2ForTest, roster core.RouteRosterForTest, now time.Time) {
	for index := range items {
		core.RouteRosterJudgeForTest(roster, &items[index].IssueSummary, now)
	}
}
