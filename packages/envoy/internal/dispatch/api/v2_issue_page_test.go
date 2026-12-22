package api

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The /api/v2 issue list's texts as the builder wrote them at 574fc92a (v2IssueListBuiltByKey),
// before the page read its keys, its count and its summaries apart: the plain ones gather, sort and
// count every issue their filters keep in one statement, the unpaged ones answering every such
// issue's summary, and the filtered ones (ancestor=, key=, changed_after=) read their summaries by
// a semi-join to the page. They are frozen here as the builder wrote them, with the delivery-rank
// revision after last_seq (store.IssueRankRevisionOf("i.key")'s text) added to each summary, so
// no later change to the package moves them, and
// TestTheV2PageAnswersWhatTheGatheringTextAnswered holds every page to their answers. Each takes
// $1 to $19 as answerIssueListV2 binds them (v2GatheringArguments), then
// what its own filters bind: the anchor (ancestor), the keys (key), or the cursor and the horizon
// (changed_after); the pinned ones the reader's login after those; and a paged one the limit and
// the offset last, a changed_after one the limit alone. A changed_after read's examined count takes
// the one project of a project read, the cursor and the horizon.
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

// The listener stand-in of these tests lists one session, live, holding one role. The corpora
// route about one issue in 100, to role:implementer or to a session no listener lists, so
// route_status=live keeps the open issues routed to that role and route_status=no_holder every
// other open routed issue.
const (
	v2PageLiveRole    = "implementer"
	v2PageLiveSession = "ses-v2-page"
)

// v2PageLimit is the page the deployed readers read the list by.
const v2PageLimit = 250

// v2PageReaders are the corpora's three people: on AccessTree person-0 owns both projects,
// person-1 is on the private project's access list and person-2, a full member, is not, so only
// person-2 may not read the private project's issues; on Production every one of them reads every
// project.
var v2PageReaders = []string{issuelistseed.Login(0), issuelistseed.Login(1), issuelistseed.Login(2)}

// v2PageRelation is a relation a page item's summary reads by the issue's key (key): its
// blockers, its spec, its open asks, its comments, the move a moved= request reads from its events,
// and, for the issue and each issue above it (chained), its components and its advances relations,
// since an issue inherits both from the issues above it.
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

// v2PageRelationNamed is the summary relation of v2PageRelations named name, and whether there is
// one.
func v2PageRelationNamed(name string) (v2PageRelation, bool) {
	at := slices.IndexFunc(v2PageRelations, func(relation v2PageRelation) bool { return relation.name == name })
	if at < 0 {
		return v2PageRelation{}, false
	}
	return v2PageRelations[at], true
}

// The terms a request's statements may read for the issues it tests rather than for its page:
// v2PageTestedChains walk the parent links of the issues a priority= or advances= request tests,
// down from the issues a priority comes from or up from the issues tested (issues), and, for a
// reader who may not read every project, find its cut roots, the issues it may read whose parent it
// may not, and walk down from them to the issues whose stored value the cut takes away
// (v2_cut_roots, advances_tainted, priority_tainted); v2PageTestedAdvances read the advances
// relations of the issues an advances= request tests (priority_tuples). v2PageItemChains walk up
// those of a page's items, whose components, repository, priority and advances relations they
// resolve.
var (
	v2PageTestedChains = []string{
		"priority_descent", "advances_spread", "advances_above", "filter_chain",
		"v2_cut_roots", "advances_tainted", "priority_tainted",
	}
	v2PageTestedAdvances = []string{"advances_relations", "filter_advances_current"}
	v2PageItemChains     = []string{"subjects_chain", "comp_chain", "repo_chain", "advances_chain", "priority_resolved_chain"}
)

// v2PageForm is one form of the /api/v2 issue list, as c-v2-tenfold's mix reads them
// (loadtest/routes-INFRA-7548-v2-tenfold.txt): no filter, or one filter the list takes.
type v2PageForm struct {
	name   string
	values url.Values
	// pinned is the corpus's pinner's pins (Corpus.PinnedBy), whom alone the form is read as.
	pinned bool
	// chains is priority= and advances=, which test an issue through the issues above it.
	chains bool
	// countedBeside is a form whose page counts its issues beside itself in one statement: one
	// whose filters test only the issue's own columns (open, closed, updated, label), and priority=
	// and advances= once their fills read done. A page past the end still answers the total.
	countedBeside bool
	// filtered is the set of the list's own filters the form names (ref= resolves into the key
	// set), the zero set for a plain form, and across a form GET /api/v2/projects/{key}/issues does
	// not take (ref=).
	filtered v2IssueFilterSet
	across   bool
	// count is the test's own statement of how many issues a plain form keeps among those of the
	// projects $1 names: each filter is written in SQL over the issues' rows and their parent
	// chains, with no text of the server's, as routes-INFRA-7548-v2-tenfold.counts.sql writes them.
	// countArguments are its parameters after $1, and where readable is set, the projects the reader
	// may read follow them: the priority and advances forms walk only through issues of those
	// projects, as a reader's view of a chain ends at the first issue it may not read (J1 with the
	// cut rule, which holds for inherited advances too).
	count          string
	countArguments []any
	readable       bool
}

// routeStatus is the form's route_status, "" for a form without it.
func (f v2PageForm) routeStatus() string { return f.values.Get("route_status") }

// v2PageForms are the plain forms of corpus, which name none of ancestor=, key=, ref= and
// changed_after=.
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
			name: "label", values: url.Values{"label": {"bug"}}, countedBeside: true,
			count: issues + ` and exists (select 1 from unnest(i.labels) as label where lower(label) = 'bug')`,
		},
		{name: "open", values: url.Values{"open": {"true"}}, countedBeside: true, count: issues + ` and i.closed_at is null`},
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
			name: "updated", values: url.Values{"updated_from": {moment(corpus.UpdatedWindow.From)}, "updated_to": {moment(corpus.UpdatedWindow.To)}}, countedBeside: true,
			count:          issues + ` and i.updated_at >= $2 and i.updated_at < $3`,
			countArguments: []any{corpus.UpdatedWindow.From, corpus.UpdatedWindow.To},
		},
		{
			name: "closed", values: url.Values{"closed_from": {moment(corpus.ClosedWindow.From)}, "closed_to": {moment(corpus.ClosedWindow.To)}}, countedBeside: true,
			count:          issues + ` and i.closed_at >= $2 and i.closed_at < $3`,
			countArguments: []any{corpus.ClosedWindow.From, corpus.ClosedWindow.To},
		},
		{
			name: "priority", values: url.Values{"priority": {"0"}}, chains: true, readable: true, countedBeside: true,
			count: `with recursive climb as (
				select i.key as start, i.parent_key, i.priority, 0 as depth from issues i where i.project_key = any($1::text[])
				union all
				select c.start, p.parent_key, p.priority, c.depth + 1
				from climb c join issues p on p.key = c.parent_key and p.project_key = any($2::text[])
				where c.priority is null and c.depth < ` + depth + `
			)
			select count(distinct start) from climb where priority = 0`,
		},
		{
			name: "advances", values: url.Values{"advances": {priority}}, chains: true, readable: true, countedBeside: true,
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
			name: "advances own", values: url.Values{"advances": {priority}, "own": {"true"}}, chains: true, readable: true, countedBeside: true,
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
	}
}

// v2PageFilteredForms are the forms of corpus that name one of the list's own filters: ancestor=
// the corpus's largest subtree (AccessTree's root), key= its 100 keys, ref= its leaf, which names
// one issue by its key, and changed_after= its cursor.
func v2PageFilteredForms(corpus issuelistseed.Corpus) []v2PageForm {
	return []v2PageForm{
		{name: "ancestor", values: url.Values{"ancestor": {cmp.Or(corpus.LargestSubtree, corpus.Root)}}, filtered: v2IssueFilterSet{Ancestor: true}},
		{name: "key", values: url.Values{"key": corpus.Keys}, filtered: v2IssueFilterSet{Key: true}},
		{name: "ref", values: url.Values{"ref": {corpus.Leaf}}, filtered: v2IssueFilterSet{Key: true}, across: true},
		{
			name: "changed_after", values: url.Values{"changed_after": {strconv.FormatInt(corpus.ChangedAfter, 10)}},
			filtered: v2IssueFilterSet{ChangedAfter: true},
		},
	}
}

// countIn is how many issues of projects f keeps, by f's own statement, as a reader who may read
// the projects readable reads them.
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

// v2PageRoute is one of the list's two routes: GET /api/v2/issues across every project, and
// GET /api/v2/projects/{key}/issues of one project, project.
type v2PageRoute struct {
	path    string
	project string
}

// v2PageRoutes are the two routes over corpus, the project one over its public project
// (AccessTree's, which every reader may read) or else its largest.
func v2PageRoutes(corpus issuelistseed.Corpus) []v2PageRoute {
	project := cmp.Or(corpus.PublicProject, corpus.LargestProject)
	return []v2PageRoute{{path: "/api/v2/issues"}, {path: "/api/v2/projects/" + project + "/issues", project: project}}
}

// target is the request of form's page on r: of limit at offset, or of limit after the cursor
// where the form names changed_after=, which takes no offset.
func (r v2PageRoute) target(form v2PageForm, limit, offset int, cursor int64) string {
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

// projects is the project= the route reads, [] across every project, as listIssuesV2 and
// listProjectIssuesV2 bind it.
func (r v2PageRoute) projects() []string {
	if r.project == "" {
		return []string{}
	}
	return []string{r.project}
}

// v2PageCorpus is a corpus these tests read: profile seeded and analyzed on a server's database,
// whose listener stand-in lists one live session holding v2PageLiveRole.
type v2PageCorpus struct {
	corpus   issuelistseed.Corpus
	database *store.Store
	handler  http.Handler
	served   *server
}

// newV2PageCorpus is a database holding profile (openSeededCorpus) under a server of its own.
// filled writes the fills of priority_members and issue_resolved recorded done before the server's
// first read, so a priority= or advances= page sends the stored texts (plain_stored_counted_keys,
// and plain_stored_count for a page past the end), as on a deployment whose boot fills have
// finished; otherwise both read not done, and the page walks the parent chains.
func newV2PageCorpus(t *testing.T, profile issuelistseed.Profile, filled bool) v2PageCorpus {
	t.Helper()
	roster := &fakeRoster{}
	roster.set(v2PageLiveSession, v2PageLiveRole)
	database, corpus := openSeededCorpus(t, profile)
	handler, _, served := cachedRouteStatusServerOn(t, roster, database)
	recordV2ChainFills(t, database, filled)
	vacuumV2PageCorpus(t, database)
	return v2PageCorpus{corpus: corpus, database: database, handler: handler, served: served}
}

// seededCorpora are the corpora openSeededCorpus seeded, by profile: each is written once per test
// binary, into the template every clone of it copies.
var seededCorpora = struct {
	sync.Mutex
	byProfile map[issuelistseed.Profile]issuelistseed.Corpus
}{byProfile: map[issuelistseed.Profile]issuelistseed.Corpus{}}

// openSeededCorpus is a database of its own holding profile, and the corpus Seed answered for it.
// Production's seed runs for over a minute and seven tests of the package read it, so each profile
// is seeded once per test binary, into a template this tree's runner migrates
// (storetest.OpenFrom), and each test takes a clone of it: a file copy that holds its rows, in
// which what the test writes stays. The template is vacuumed as vacuumV2PageCorpus vacuums, so each
// clone copies its planner statistics and its visibility map with its files.
func openSeededCorpus(t *testing.T, profile issuelistseed.Profile) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	database := storetest.OpenFrom(t, "issuelistseed."+profile.String(), func(databaseURL string) error {
		ctx := t.Context()
		template, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the template of %s: %w", profile, err)
		}
		defer template.Pool.Close()
		if err := template.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate the template of %s: %w", profile, err)
		}
		corpus, err := issuelistseed.Seed(ctx, template.Pool, profile)
		if err != nil {
			return err
		}
		for _, vacuum := range []string{`vacuum (analyze)`, `vacuum issues`} {
			if _, err := template.Pool.Exec(ctx, vacuum); err != nil {
				return fmt.Errorf("%s the template of %s: %w", vacuum, profile, err)
			}
		}
		seededCorpora.Lock()
		defer seededCorpora.Unlock()
		seededCorpora.byProfile[profile] = corpus
		return nil
	})
	seededCorpora.Lock()
	defer seededCorpora.Unlock()
	return database, seededCorpora.byProfile[profile]
}

// recordV2ChainFills writes the fills of priority_members and issue_resolved recorded done, or
// not, as a server reads them before it reads priority= or advances= from priority_members and
// issue_resolved (priorityMembersFilled, issueResolvedFilled). A server keeps a done reading for
// its life and reads a not-done one again no sooner than a second later on its own clock, so the
// record is written before the server's first read.
func recordV2ChainFills(t *testing.T, database *store.Store, done bool) {
	t.Helper()
	for _, fill := range []string{"priority_members_fill", "issue_resolved_fill"} {
		if _, err := database.Pool.Exec(t.Context(), `update `+fill+` set done = $1`, done); err != nil {
			t.Fatalf("write %s done = %t: %v", fill, done, err)
		}
	}
}

// vacuumV2PageCorpus vacuums and analyzes the corpus's database once its server has started, and
// logs how many of the pages of issues the visibility map holds all-visible after it: the planner
// prices an index-only scan of the list order indexes by that share, so it reads a page past
// thousands of issues and the count through them on a table a vacuum has seen whole, as
// autovacuum keeps production's, and prices a sequential scan and a sort below them on one whose
// pages no vacuum has marked. It vacuums issues twice: every row the seed wrote carries the seed's
// own transaction as its xmin and as its xmax, a lock that transaction took on the row, and on
// Production's corpus the first vacuum marked none of issues' 2,456 pages all-visible and a second
// one 2,454 of them.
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

// v2PageReadableProjects are the projects reader may read, by the test's own statement of the
// access rule over the corpora's rows: the projects reader owns, those whose access list names
// reader, and every public project where reader is a full member.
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

// readV2Page reads target as reader, holding it to 200 OK.
func readV2Page(t *testing.T, handler http.Handler, reader, target string) v2IssueListTestPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, reader, response.Code, response.Body.String())
	}
	return decodeV2IssueListPage(t, response)
}

// v2NodeRows is the rows a scan node of an analyzed plan read, those it answered and those its
// filter and its index's recheck removed, over all its loops, and how many of them EXPLAIN's
// rounding may have added: it gives each count as its average over the loops, the rows to two
// places and the removed rows whole, so a total read back from them is up to half the last place
// over each loop off.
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

// v2StatementPlan is one plan of a statement a request sent, run with EXPLAIN (ANALYZE, BUFFERS):
// its kind, custom or generic, its nodes, the term (CTE) each node is in, "" for none, and its
// outline for a log.
type v2StatementPlan struct {
	kind    string
	nodes   []explaintest.Node
	terms   []string
	outline string
}

// readV2StatementPlans runs statement on database under the plan made for its arguments and under
// the generic plan, each after the `set local` statements of settings (none: the planner's default
// settings), as the scan helper does (analyzeStatementsIssuesScans), and answers both.
func readV2StatementPlans(t *testing.T, database *store.Store, statement speedStatement, settings ...string) []v2StatementPlan {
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
	plans := []v2StatementPlan{read("custom", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, settings, statement.arguments...))}
	if len(statement.arguments) == 0 {
		return plans
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to explain on: %v", err)
	}
	defer connection.Release()
	parameters, literals := sqlParamsAndLiterals(t, statement.arguments)
	return append(plans, read("generic", explaintest.AnalyzedGenericPlan(t, ctx, connection, "v2_page_generic", statement.sql, parameters, literals, settings...)))
}

// v2TextNames names each text the /api/v2 builder writes by its inventory name
// (server.V2IssueListTexts), keyed by the text.
func v2TextNames() map[string]string {
	names := map[string]string{}
	for name, text := range builtV2IssueListTexts(&server{}) {
		names[text] = name
	}
	return names
}

// The page of every project and the page of the largest project, at the first page and at a page
// past offset 5,000, each read on Production's corpus, analyzed, as person-0, who may read every
// issue: the page reads its keys in one statement and counts them in another, and each statement
// is run again under the plan made for its arguments and under the generic plan. The keys read
// scans issues_list_order, or issues_project_list_order for one project, reads at most the offset
// and the limit of its entries, and reads no row of any other relation or index; the count reads
// issues by an index-only scan, so it reads no row of the table, and reads no summary or component
// relation.
//
// At the base, the page sends one statement, which gathers, sorts and counts every issue the
// filters keep and reads the page's summaries beside them: it sends no keys read, and this test
// fails naming the statement it sent and its scans of issues.
func TestTheV2PageReadsItsKeysThroughTheListOrderIndex(t *testing.T) {
	t.Parallel()
	database, corpus := openSeededCorpus(t, issuelistseed.Production)
	rig := newV2IssueScanRig(t, database, testServerOptions{}, false)
	vacuumV2PageCorpus(t, database)
	names := v2TextNames()
	project := "/api/v2/projects/" + corpus.LargestProject + "/issues"
	for _, page := range []struct {
		name, path, index string
		offset            int
	}{
		{"the first page of every project", "/api/v2/issues", "issues_list_order", 0},
		{"the page of every project at offset 5,000", "/api/v2/issues", "issues_list_order", 5000},
		{"the first page of " + corpus.LargestProject, project, "issues_project_list_order", 0},
		{"the page of " + corpus.LargestProject + " at offset 5,000", project, "issues_project_list_order", 5000},
	} {
		target := fmt.Sprintf("%s?limit=%d&offset=%d", page.path, v2PageLimit, page.offset)
		response, report := rig.measureRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, issuelistseed.Login(0)))
		if items := len(decodeV2IssueListPage(t, response).Items); items != v2PageLimit {
			t.Fatalf("%s (%s) answered %d issues, want a whole page of %d", page.name, target, items, v2PageLimit)
		}
		var keys, counts []speedStatement
		var sent []string
		for _, statement := range report.Statements {
			name := cmp.Or(names[statement.sql], "a text the /api/v2 builder does not write")
			sent = append(sent, name)
			switch {
			case strings.HasSuffix(name, "_keys"):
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
		bound := float64(page.offset + v2PageLimit)
		for _, plan := range readV2StatementPlans(t, database, keys[0]) {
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
				t.Errorf("%s: the keys read under the %s plan reads %.0f entries of %s, want at least one and at most %.0f, its offset and its limit",
					page.name, plan.kind, entries, page.index, bound)
			}
		}
		for _, plan := range readV2StatementPlans(t, database, counts[0]) {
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

// A route_status page in the status order, either way, on both routes, read as person-0 on
// Production's corpus with the listener stand-in's roster, for a state it lists issues in and for
// one it does not: it reads the keys and the routes of its candidates in one statement (a _routes
// text), and that statement answers only the issues the roster keeps in that state, as many as the
// page's total, so the read sorts and sends no open issue the roster drops.
//
// At the base, that statement answers every open issue the other filters keep, routed or not, and
// the server judges their routes in Go: it answers about a hundred times the page's total.
func TestARouteStatusPageReadsOnlyTheIssuesItsRosterKeeps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, corpus := openSeededCorpus(t, issuelistseed.Production)
	roster := &fakeRoster{}
	roster.set(v2PageLiveSession, v2PageLiveRole)
	rig := newV2IssueScanRig(t, database, testServerOptions{envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held()}, false)
	vacuumV2PageCorpus(t, database)
	names := v2TextNames()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.LargestProject + "/issues"} {
		for _, sort := range []string{"status", "-status"} {
			for _, status := range []string{model.RouteLive, model.RouteNoHolder, model.RouteHolderUnresponsive} {
				target := fmt.Sprintf("%s?route_status=%s&sort=%s&limit=%d", path, status, sort, v2PageLimit)
				response, report := rig.measureRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, issuelistseed.Login(0)))
				page := decodeV2IssueListPage(t, response)
				if page.Total == nil {
					t.Fatalf("%s answered no total", target)
				}
				var routes []speedStatement
				var sent []string
				for _, statement := range report.Statements {
					name := cmp.Or(names[statement.sql], "a text the /api/v2 builder does not write")
					sent = append(sent, name)
					if strings.HasSuffix(name, "_routes") || strings.HasSuffix(name, "_routes_status_desc") {
						routes = append(routes, statement)
					}
				}
				if len(routes) != 1 {
					t.Errorf("%s sent %v, want one read of its candidates' keys and routes (a _routes text)", target, sent)
					continue
				}
				rows, err := database.Pool.Query(ctx, routes[0].sql, routes[0].arguments...)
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
// the corpora hold) through every page of its answer at limit 250: each page's total is the count
// of the issues the form keeps that the reader may read, which the test counts by a statement of
// its own (v2PageForm.count over v2PageReadableProjects), priority= by the resolved priority as
// that reader reads it, whose climb ends at the first issue of a project it may not read. A form
// that counts beside its page (open, closed, updated, label, and priority= and advances= once their
// fills read done) is read once more at a page past the end, which holds no issue and still answers
// the total. AccessTree is read twice, once with the fills of priority_members and issue_resolved
// recorded not done and once recorded done, and must answer the same each time: person-0 and
// person-1 see both its projects and read priority= and advances= from the stored tables once the
// fills are done, and person-2, who may not read PB, reads them through the cut chain either way.
func TestEveryV2FormsTotalIsTheCountOfItsReadableIssues(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		profile issuelistseed.Profile
		filled  bool
	}{
		{issuelistseed.AccessTree, false},
		{issuelistseed.AccessTree, true},
		{issuelistseed.Production, false},
	} {
		t.Run(fmt.Sprintf("%s with the fills done %t", run.profile, run.filled), func(t *testing.T) {
			t.Parallel()
			c := newV2PageCorpus(t, run.profile, run.filled)
			for _, reader := range v2PageReaders {
				readable := v2PageReadableProjects(t, c.database, reader)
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
						want := form.countIn(t, c.database, scope, readable)
						holdTotal := func(target string, page v2IssueListTestPage) bool {
							if page.Total == nil || *page.Total != want {
								got := "null"
								if page.Total != nil {
									got = strconv.Itoa(*page.Total)
								}
								t.Errorf("%s as %s: total %s, want %d, the issues of %v the %s form keeps", target, reader, got, want, scope, form.name)
								return false
							}
							return true
						}
						for offset := 0; ; offset += v2PageLimit {
							target := route.target(form, v2PageLimit, offset, 0)
							page := readV2Page(t, c.handler, reader, target)
							if !holdTotal(target, page) || len(page.Items) < v2PageLimit {
								break
							}
						}
						if form.countedBeside {
							target := route.target(form, v2PageLimit, (want/v2PageLimit+1)*v2PageLimit, 0)
							page := readV2Page(t, c.handler, reader, target)
							if holdTotal(target, page) && len(page.Items) != 0 {
								t.Errorf("%s as %s, a page past the end of %d issues, answered %d", target, reader, want, len(page.Items))
							}
						}
					}
				}
			}
		})
	}
}

// One page of each form of c-v2-tenfold's mix, the filtered ones (ancestor=, key=, ref=,
// changed_after=) among them, on both routes (ref= across every project alone, as only that route
// takes it), on Production's corpus as person-0, who may read every project; and one page of the
// changed_after=, priority=, advances= and advances= own= forms on both routes on AccessTree's
// corpus, with the fills of priority_members and issue_resolved recorded not done and recorded
// done, as each of three readers who may read PA and not PB, the private project, whose chains the
// walks cut at PB and whose cut roots the stored texts read (v2ReaderCuts): a personal token of
// person-1, which names no project and so reads no private one, though person-1 is on PB's access
// list; person-2, a full member whom PB's access list does not name; and person-11
// (issuelistseed.LargestProjectReader), a restricted member on PA's access list alone. With the
// fills done, the first page of priority= and advances= reads the cut roots (v2_cut_roots), and
// every statement that reads them binds a reader who takes the arm that reads them from the
// children of PB's issues, which number fewer than PA's (v2ReaderCutsFromHidden); AccessTree is
// read with the fills done once more after PB's next_number is raised past every project's
// together, where each such statement binds a reader who takes the arm that reads them from the
// parents of the issues it may read (v2ReaderCutsFromSeen), as Tenfold's walk reader does. The run
// with the fills not done holds no arm, as only the stored texts, which a server sends once the
// fills read done, read the cut roots. Each statement a page sent is run again under the plan made
// for its arguments and under the generic plan, on AccessTree's corpus with sequential scans off,
// as its relations are small enough that the planner reads them whole however a statement is
// written: no statement reads a row of a relation of an item's summary (v2PageRelations), its
// components and its advances relations among them, but the page's items' own and, for the chained
// ones, those of the issues above them, nor more children than the page's items have, nor more of
// its items' own rows than the page holds where it reads for them, nor more blockers' rows than its
// items have, nor more issues up their parent chains than those chains hold; and the walks up the
// parent chains of the issues a request tests, and down from a cut reader's cut roots, and the
// advances relations of those issues, read a row only under priority= and advances=, whose answer
// an issue above decides. Each bound is what the corpus holds for the page (v2PageScope). Each form
// is read once more at its first page past the end, which holds no issue (for changed_after=, after
// the corpus's newest event), where none of its statements reads an item's summary, components,
// children or chain.
//
// At the base, every form's statement reads issue_links, issue_components, issue_component_members
// and priority_tuples whole on production's corpus, and route_status reads every match's summary.
// At 917a2f790a, a page past the end of ancestor=, key= or ref= reads the summary, chain and
// components of a filtered issue it then drops, which carried the total of the page.
func TestNoV2PageStatementReadsAnIssueOutsideItsPage(t *testing.T) {
	t.Parallel()
	t.Run("production as its pinner, who may read every project", func(t *testing.T) {
		t.Parallel()
		run := newV2PageStatementRun(t, issuelistseed.Production, false, nil)
		run.hold(t, slices.Concat(v2PageForms(run.corpus), v2PageFilteredForms(run.corpus)), v2PageBrowser(run.corpus.PinnedBy))
	})
	for _, tree := range []struct {
		name   string
		filled bool
		// numbered raises PB's next_number past the sum of every project's, so a reader who may
		// not read PB may read fewer numbered issues than it may not.
		numbered bool
		cutRoots string
	}{
		{"access-tree with the fills done false", false, false, ""},
		{"access-tree with the fills done true", true, false, v2ReaderCutsFromHidden},
		{"access-tree with the fills done true and PB numbered past every project", true, true, v2ReaderCutsFromSeen},
	} {
		t.Run(tree.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			run := newV2PageStatementRun(t, issuelistseed.AccessTree, true, func(database *store.Store, corpus issuelistseed.Corpus) {
				recordV2ChainFills(t, database, tree.filled)
				if err := issuelistseed.WriteLargestProjectReader(ctx, database.Pool, corpus); err != nil {
					t.Fatalf("write %s on %s: %v", issuelistseed.LargestProjectReader, corpus.LargestProject, err)
				}
				if tree.numbered {
					if _, err := database.Pool.Exec(ctx, `update projects set next_number = next_number + (select sum(next_number) from projects) where key = $1`, corpus.PrivateProject); err != nil {
						t.Fatalf("number more issues in %s: %v", corpus.PrivateProject, err)
					}
				}
			})
			run.cutRoots = tree.cutRoots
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
			if total := decodeV2IssueListPage(t, counted).Total; total == nil || *total != public {
				t.Fatalf("a personal token of %s counts %v issues across every project, want the %d of %s alone", c.Member, total, public, c.PublicProject)
			}
			var forms []v2PageForm
			for _, form := range slices.Concat(v2PageForms(c), v2PageFilteredForms(c)) {
				if form.chains || form.filtered.ChangedAfter {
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
				t.Run(reader.name, func(t *testing.T) { run.hold(t, forms, reader.request) })
			}
		})
	}
}

// v2PageStatementRun is a server of TestNoV2PageStatementReadsAnIssueOutsideItsPage over a corpus,
// whose rig records each statement a request sends, with the corpus's issues and its newest event,
// the settings each statement's plans are made under (readV2StatementPlans), and cutRoots, the
// server's gate of the arm of v2_cut_roots that each statement reading it takes for the run's
// readers (v2ReaderCutsFromHidden or v2ReaderCutsFromSeen), "" for a run that holds no arm.
type v2PageStatementRun struct {
	rig         *v2IssueScanRig
	database    *store.Store
	corpus      issuelistseed.Corpus
	issues      map[string]storedIssueMeta
	newestEvent int64
	settings    []string
	cutRoots    string
}

// newV2PageStatementRun is a run over a database holding profile (openSeededCorpus), whose
// listener stand-in lists one live session holding v2PageLiveRole. write, where not nil, writes
// what the run reads on that database before the server's first read and the vacuum
// (vacuumV2PageCorpus). disableSeqScan plans each statement with sequential scans off, for a corpus
// whose relations are small enough that the planner reads them whole however a statement is
// written (explaintest.AnalyzedPlan).
func newV2PageStatementRun(t *testing.T, profile issuelistseed.Profile, disableSeqScan bool, write func(*store.Store, issuelistseed.Corpus)) v2PageStatementRun {
	t.Helper()
	database, corpus := openSeededCorpus(t, profile)
	roster := &fakeRoster{}
	roster.set(v2PageLiveSession, v2PageLiveRole)
	rig := newV2IssueScanRig(t, database, testServerOptions{envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held()}, disableSeqScan)
	if write != nil {
		write(database, corpus)
	}
	vacuumV2PageCorpus(t, database)
	run := v2PageStatementRun{rig: rig, database: database, corpus: corpus, issues: loadStoredIssues(t, database)}
	if disableSeqScan {
		run.settings = []string{"set local enable_seqscan = off"}
	}
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(last_event_id), 0) from issue_last_event`).Scan(&run.newestEvent); err != nil {
		t.Fatalf("read the corpus's newest event: %v", err)
	}
	return run
}

// v2PageRequest is the request of target as one reader sends it.
type v2PageRequest func(t *testing.T, target string) *http.Request

// v2PageBrowser is login's request, in its identity header.
func v2PageBrowser(login string) v2PageRequest {
	return func(t *testing.T, target string) *http.Request {
		return newDispatchRequest(t, http.MethodGet, target, nil, login)
	}
}

// v2PageToken is the request of a personal token minted on handler for login, which names no
// project, sent with the token as agentRequest sends it.
func v2PageToken(t *testing.T, handler http.Handler, login string) v2PageRequest {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "v2-page-" + login}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint a personal token for %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	token := decodeBody[struct {
		Token string `json:"token"`
	}](t, response).Token
	return func(t *testing.T, target string) *http.Request {
		request := newDispatchRequest(t, http.MethodGet, target, nil, "")
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
}

// hold reads, as request builds each, the first page of each of forms on each route of the run's
// corpus (ref= across every project alone) and holds every plan of every statement it sent to the
// page's scope (v2PageScope.hold); then its first page past the end, after the corpus's newest
// event for changed_after= and past the first page's total for any other form, which must hold no
// issue, and every plan of every statement that page sent to the scope of no issue. Where the run
// holds an arm of v2_cut_roots, the first page of priority= and advances= reads the cut roots, and
// each statement of either page that reads them takes that arm (holdCutRoots).
func (run v2PageStatementRun) hold(t *testing.T, forms []v2PageForm, request v2PageRequest) {
	t.Helper()
	for _, route := range v2PageRoutes(run.corpus) {
		for _, form := range forms {
			if form.across && route.project != "" {
				continue
			}
			target := route.target(form, v2PageLimit, 0, run.corpus.ChangedAfter)
			response, report := run.rig.measureRequest(t, request(t, target))
			first := decodeV2IssueListPage(t, response)
			var page []string
			for _, item := range first.Items {
				page = append(page, item.Key)
			}
			t.Logf("%s: %d issues, %d statements", target, len(page), len(report.Statements))
			scope := newV2PageScope(t, run.database, run.issues, page)
			cut := false
			for _, statement := range report.Statements {
				cut = run.holdCutRoots(t, target, statement) || cut
				for _, plan := range readV2StatementPlans(t, run.database, statement, run.settings...) {
					scope.hold(t, target, form, plan)
				}
			}
			if run.cutRoots != "" && form.chains && !cut {
				t.Errorf("%s sent no statement that reads its reader's cut roots (v2_cut_roots)", target)
			}
			past := route.target(form, v2PageLimit, 0, run.newestEvent)
			if !form.filtered.ChangedAfter {
				past = route.target(form, v2PageLimit, (*first.Total/v2PageLimit+1)*v2PageLimit, 0)
			}
			response, report = run.rig.measureRequestThatMayReadNothing(t, request(t, past))
			if items := decodeV2IssueListPage(t, response).Items; len(items) != 0 {
				t.Errorf("%s, a page past the end, answered %d issues", past, len(items))
				continue
			}
			none := newV2PageScope(t, run.database, run.issues, nil)
			for _, statement := range report.Statements {
				run.holdCutRoots(t, past, statement)
				for _, plan := range readV2StatementPlans(t, run.database, statement, run.settings...) {
					none.hold(t, past, form, plan)
				}
			}
		}
	}
}

// holdCutRoots answers whether statement reads its reader's cut roots (v2_cut_roots), as each
// stored text does, and where it does fails t unless the visibility argument it binds ($19) passes
// the run's cutRoots: the server's own gate of that arm, which reads no column of the statement's
// rows, so the arm it passes is the one the statement runs.
func (run v2PageStatementRun) holdCutRoots(t *testing.T, target string, statement speedStatement) bool {
	t.Helper()
	if !strings.Contains(statement.sql, "v2_cut_roots as (") {
		return false
	}
	if run.cutRoots == "" {
		return true
	}
	if len(statement.arguments) < 19 {
		t.Fatalf("%s: a statement that reads v2_cut_roots binds %d arguments, want the reader's visibility at $19", target, len(statement.arguments))
	}
	var takes bool
	if err := run.database.Pool.QueryRow(t.Context(), `select `+strings.ReplaceAll(run.cutRoots, "$19", "$1"), statement.arguments[18]).Scan(&takes); err != nil {
		t.Fatalf("%s: read the arm of v2_cut_roots its statement takes: %v", target, err)
	}
	if !takes {
		t.Errorf("%s: a statement that reads v2_cut_roots binds a reader (%s) who does not take the run's arm of it", target, statement.arguments[18])
	}
	return true
}

// v2PageScope is what a page's statements may read: of each relation of v2PageRelations the rows
// it holds for each of the page's items, and for a chained one for each row of the items' walks
// up their parent chains (the item and each issue above it, as many times as the walks reach it);
// the page's items' children and the issues that block them; and the rows of those walks.
type v2PageScope struct {
	page      []string
	relations map[string]float64
	children  float64
	blockers  float64
	chains    float64
}

func newV2PageScope(t *testing.T, database *store.Store, issues map[string]storedIssueMeta, page []string) v2PageScope {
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

// hold fails t for each read of plan, one of a statement target sent for form, past the scope. A
// node that reads for the page's items (their summaries, components, children, blockers and
// chains) looks up one key a loop, a loop that finds no row included, so a node of more loops than
// the keys it may look up (the page's items, their blocked_by links, or for a chained one the rows
// of their walks) looks up a key outside the page; and a statement that reads for the page's items
// answers at most a row for each and reads at most each one's own row.
func (s v2PageScope) hold(t *testing.T, target string, form v2PageForm, plan v2StatementPlan) {
	t.Helper()
	type tally struct{ read, rounding float64 }
	relations, chains := map[string]tally{}, map[string]tally{}
	var children, tested, items, blockers tally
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
		case term == "" && (node.Alias == "blocker" || strings.HasPrefix(node.Alias, "blocker_")):
			add(&blockers)
			lookups(node, s.blockers)
		// A pinned plain page's keys read probes each of the reader's pins here, more than a project's
		// page holds, and reads for no item, so this tally is held to the page only where the statement
		// reads for its items.
		case term == "" && (node.Alias == "i" || strings.HasPrefix(node.Alias, "i_")):
			add(&items)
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
// (TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead and those beside it).
func TestTheV2PageAnswersWhatTheGatheringTextAnswered(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		profile issuelistseed.Profile
		limit   int
		readers []string
	}{
		{issuelistseed.Production, v2PageLimit, []string{issuelistseed.Login(0)}},
		{issuelistseed.AccessTree, 7, []string{issuelistseed.Login(0)}},
	} {
		t.Run(fmt.Sprintf("%s at limit %d", run.profile, run.limit), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newV2PageCorpus(t, run.profile, false)
			roster := c.served.routeRosterOrUnknown(ctx)
			if !roster.answered {
				t.Fatalf("the listener stand-in's roster reads unanswered (%s)", roster.reason)
			}
			for _, reader := range run.readers {
				viewer, err := access.Resolve(ctx, c.database.Pool, model.Actor{Kind: "user", ID: reader, Credential: personCredential, Proven: true})
				if err != nil {
					t.Fatalf("resolve %s: %v", reader, err)
				}
				for _, route := range v2PageRoutes(c.corpus) {
					for _, form := range slices.Concat(v2PageForms(c.corpus), v2PageFilteredForms(c.corpus)) {
						if form.pinned && reader != c.corpus.PinnedBy || form.across && route.project != "" {
							continue
						}
						compare := v2GatheringComparison{
							corpus: c, roster: roster, reader: reader, route: route, form: form, limit: run.limit,
							arguments: v2GatheringArguments(t, route.projects(), form.values, access.VisibilityArgument(viewer)),
						}
						if form.filtered.ChangedAfter {
							compare.changedPages(t)
						} else {
							compare.pages(t)
						}
					}
				}
			}
		})
	}
}

// v2GatheringComparison is one form of TestTheV2PageAnswersWhatTheGatheringTextAnswered, read on
// one route as one reader: the server's pages beside the frozen texts' answers, whose $1 to $19
// are arguments.
type v2GatheringComparison struct {
	corpus    v2PageCorpus
	roster    routeRoster
	reader    string
	route     v2PageRoute
	form      v2PageForm
	limit     int
	arguments []any
}

// read reads target as the reader, holding it to 200 OK, and answers its page.
func (cmpr v2GatheringComparison) read(t *testing.T, target string) issueListPageV2 {
	t.Helper()
	response := dispatchRequest(t, cmpr.corpus.handler, http.MethodGet, target, nil, cmpr.reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", target, cmpr.reader, response.Code, response.Body.String())
	}
	return decodeBody[issueListPageV2](t, response)
}

// same fails t where got's items, in their order and with their fields, are not want's.
func (cmpr v2GatheringComparison) same(t *testing.T, target string, got, want []issueListItemV2) {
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

// pages compares every page of a form read by offset: a paged frozen text's page and total, or
// under route_status the unpaged text's answer that the roster keeps, cut to the page.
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
		arguments = append(arguments, dedupeTrimmedKeys(cmpr.form.values["key"]))
	case cmpr.form.pinned:
		paged, unpaged = v2GatheringPinnedPaged, v2GatheringPinnedUnpaged
		arguments = append(arguments, cmpr.reader)
	}
	status := cmpr.form.routeStatus()
	var routed []issueListItemV2
	if status != "" {
		routed, _ = v2GatheringRead(t, cmpr.corpus.database, unpaged, arguments, false)
		v2AttachReach(routed, cmpr.roster)
		routed = slices.DeleteFunc(routed, func(item issueListItemV2) bool {
			return item.RouteStatus == nil || *item.RouteStatus != status
		})
	}
	for offset := 0; ; offset += cmpr.limit {
		target := cmpr.route.target(cmpr.form, cmpr.limit, offset, 0)
		got := cmpr.read(t, target)
		var want []issueListItemV2
		var total int
		if status != "" {
			cut := pageOf(routed, pageQuery{Limit: cmpr.limit, Offset: offset})
			want, total = cut.Items, cut.Total
		} else {
			want, total = v2GatheringRead(t, cmpr.corpus.database, paged, append(slices.Clone(arguments), cmpr.limit, offset), true)
			v2AttachReach(want, cmpr.roster)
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

// changedPages compares every page of a changed_after form, read from the corpus's cursor through
// each page's changed_through until one is complete, with what the frozen page text and, where its
// page does not fill, the frozen examined count answer at the server's horizon.
func (cmpr v2GatheringComparison) changedPages(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	horizon, err := cmpr.corpus.served.sinceHorizon(ctx, changedAfterSinceWait)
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
		target := cmpr.route.target(cmpr.form, cmpr.limit, 0, cursor)
		got := cmpr.read(t, target)
		want := []issueListItemV2{}
		through, complete := horizon, true
		if cursor < horizon {
			want, _ = v2GatheringRead(t, cmpr.corpus.database, paged, append(slices.Clone(cmpr.arguments), cursor, horizon, cmpr.limit), false)
			v2AttachReach(want, cmpr.roster)
			if len(want) == cmpr.limit {
				through = *want[len(want)-1].LastEventID
				complete = through >= horizon
			} else {
				var count, largest int64
				if err := cmpr.corpus.database.Pool.QueryRow(ctx, examined, append(examinedArguments, cursor, horizon)...).Scan(&count, &largest); err != nil {
					t.Fatalf("run the examined count: %v", err)
				}
				through, complete = changedAfterCursor(count, largest, horizon)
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

// v2GatheringArguments are $1 to $19 of a /api/v2 text for a request of projects with the query
// values, as answerIssueListV2 binds them: the filters, through the parsers the handler reads them
// with, then the reader's visibility, viewer.
func v2GatheringArguments(t *testing.T, projects []string, values url.Values, viewer []byte) []any {
	t.Helper()
	labels, err := normalizeLabels(values["label"], labelFilterLimit)
	if err != nil {
		t.Fatalf("labels %v: %v", values["label"], err)
	}
	for index, label := range labels {
		labels[index] = labelKey(label)
	}
	labelsFrom, labelsTo := labelFoldMap(labels)
	priorities, unsetPriority, err := parsePriorityFilter(values["priority"])
	if err != nil {
		t.Fatalf("priority %v: %v", values["priority"], err)
	}
	advances, noAdvances, anyAdvances, err := parseAdvancesFilter(values["advances"])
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
		projects, parseStatusFilter(values["status"]), strings.TrimSpace(values.Get("parent")),
		moment("updated_from"), labels, values.Get("open") == "true" || values.Get("route_status") != "",
		priorities, unsetPriority,
		moment("closed_from"), moment("closed_to"),
		advances, noAdvances, anyAdvances,
		values.Get("moved") == "true", values.Get("own") == "true", labelsFrom, labelsTo,
		moment("updated_to"),
		viewer,
	}
}

// v2GatheringRead runs a frozen text and answers its issues: a paged text's page and the total its
// rows carry, any other's every row and their number.
func v2GatheringRead(t *testing.T, database *store.Store, text string, arguments []any, paged bool) ([]issueListItemV2, int) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), text, arguments...)
	if err != nil {
		t.Fatalf("run the gathering text: %v", err)
	}
	defer rows.Close()
	items := []issueListItemV2{}
	total := 0
	for rows.Next() {
		var row issueListRowV2
		var inPage bool
		targets := row.targets()
		if paged {
			targets = row.targets(&total, &inPage)
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scan the gathering text's row: %v", err)
		}
		if paged && !inPage {
			continue
		}
		item, err := row.resolve(nil)
		if err != nil {
			t.Fatalf("resolve the gathering text's row: %v", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the gathering text's rows: %v", err)
	}
	if !paged {
		total = len(items)
	}
	return items, total
}

// v2AttachReach gives each item its route's reach by roster, as the server's answer carries it.
func v2AttachReach(items []issueListItemV2, roster routeRoster) {
	for index := range items {
		items[index].IssueRouteReach = roster.reach(items[index].Route)
	}
}
