package issuelistseed

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchaccess "github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestMain makes Production's seeded template before the tests where
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 lets the scale tests run, as the Job's scale-tests mode sets
// it, so the profile test that reads it does not pay its seed inside a case; CI never sets it, and
// the scale tests skip there (requireScaleTests).
func TestMain(m *testing.M) {
	var eager []storetest.Filled
	if os.Getenv(scaleTestsEnv) == "1" {
		eager = append(eager, productionTemplate)
	}
	os.Exit(storetest.MainEager(m, eager...))
}

const scaleTestsEnv = "DISPATCH_ISSUE_LIST_SCALE_TESTS"

func requireScaleTests(t *testing.T) {
	t.Helper()
	if os.Getenv(scaleTestsEnv) != "1" {
		t.Skip(scaleTestsEnv + " is unset: this test seeds a corpus of production's size and runs in the Job's " +
			"scale-tests mode (packages/envoy/loadtest/job/issue-list-run.sh), which sets it; CI never sets it")
	}
}

var productionSeed struct {
	sync.Mutex
	corpus Corpus
}

var productionTemplate = storetest.Filled{Key: "issuelistseed.production", Fill: func(ctx context.Context, database *store.Store) error {
	corpus, err := Seed(ctx, database.Pool, Production)
	if err != nil {
		return err
	}
	productionSeed.Lock()
	defer productionSeed.Unlock()
	productionSeed.corpus = corpus
	return nil
}}

func seededProduction(t *testing.T) (*store.Store, Corpus) {
	t.Helper()
	database := storetest.OpenFilled(t, productionTemplate)
	productionSeed.Lock()
	defer productionSeed.Unlock()
	return database, productionSeed.corpus
}

func seeded(t *testing.T, profile Profile) (*store.Store, Corpus) {
	t.Helper()
	database := storetest.Open(t)
	started := time.Now()
	corpus, err := Seed(context.Background(), database.Pool, profile)
	if err != nil {
		t.Fatalf("seed %s: %v", profile, err)
	}
	t.Logf("seeded %s in %s: %d issues, %d open, %d events", profile, time.Since(started).Round(time.Millisecond), corpus.Issues, corpus.Open, corpus.Events)
	return database, corpus
}

func number(t *testing.T, database *store.Store, what, query string, args ...any) int {
	t.Helper()
	var got int
	if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&got); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return got
}

func within(t *testing.T, what string, got, low, high int) {
	t.Helper()
	if got < low || got > high {
		t.Errorf("%s is %d‰, want %d‰ to %d‰", what, got, low, high)
	}
}

const descendantsStatement = `
	with recursive below as (
		select c.key, 1 as depth from issues c where c.parent_key = $1
		union all
		select c.key, b.depth + 1 from issues c join below b on c.parent_key = b.key where b.depth < $2
	)
	select count(*), coalesce(max(depth), 0) from below`

const ancestorsStatement = `
	with recursive above as (
		select i.parent_key as key, 1 as depth from issues i where i.key = $1 and i.parent_key is not null
		union all
		select p.parent_key, a.depth + 1 from above a join issues p on p.key = a.key
		where p.parent_key is not null and a.depth < $2
	)
	select count(*), coalesce((select key from above order by depth desc limit 1), $1) from above`

func below(t *testing.T, database *store.Store, key string) (issues, depth int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), descendantsStatement, key, refs.IssueDepthCap+1).Scan(&issues, &depth); err != nil {
		t.Fatalf("walk below %s: %v", key, err)
	}
	return issues, depth
}

func above(t *testing.T, database *store.Store, key string) (issues int, top string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), ancestorsStatement, key, refs.IssueDepthCap+1).Scan(&issues, &top); err != nil {
		t.Fatalf("walk above %s: %v", key, err)
	}
	return issues, top
}

const advancingStatement = `
	with recursive stated as (
		select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id as priority, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
		order by t.from_id, t.to_id, t.seq desc
	), live as (
		select s.key, s.priority from stated s
		join priority_nodes n on n.kind = 'priority' and n.id = s.priority and n.state = 'live'
		where s.asserted
	), spread as (
		select key, priority, 0 as depth from live
		union all
		select c.key, s.priority, s.depth + 1 from spread s join issues c on c.parent_key = s.key where s.depth < $1
	)
	select s.priority, count(distinct s.key), count(distinct s.key) filter (where i.closed_at is null)
	from spread s join issues i on i.key = s.key group by s.priority
	union all
	select '', count(distinct key), 0 from spread`

func lists(t *testing.T, database *store.Store) map[string]PriorityList {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), advancingStatement, refs.IssueDepthCap)
	if err != nil {
		t.Fatalf("read the priorities' lists: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PriorityList, error) {
		var list PriorityList
		return list, row.Scan(&list.ID, &list.Issues, &list.Open)
	})
	if err != nil {
		t.Fatalf("read the priorities' lists: %v", err)
	}
	byID := map[string]PriorityList{}
	for _, list := range read {
		byID[list.ID] = list
	}
	return byID
}

const eventFaultsStatement = `
	select count(*) from issues i
	left join lateral (
		select count(*) as events, max(e.seq) as top, min(e.seq) as bottom, max(e.created_at) as newest,
		       (select f.type from events f where f.issue_key = i.key order by f.seq limit 1) as first,
		       (select l.created_at from events l where l.issue_key = i.key order by l.seq desc limit 1) as last_at
		from events e where e.issue_key = i.key
	) e on true
	where i.project_key = any($1::text[]) and (
		e.events = 0 and (i.last_seq <> 0 or i.last_event_at is not null or i.last_event_at_seq is not null or i.updated_at <> i.created_at)
		or e.events > 0 and (e.first <> 'issue.created' or e.bottom <> 1 or e.top <> e.events
			or i.last_seq <> e.top or i.last_event_at_seq <> e.top or i.last_event_at <> e.last_at or i.updated_at <> e.newest))`

func checkEvents(t *testing.T, database *store.Store, projects []string) int {
	t.Helper()
	if faults := number(t, database, "the issues whose events disagree with their row", eventFaultsStatement, projects); faults != 0 {
		t.Errorf("%d issues hold a last_seq, last_event_at, last_event_at_seq or updated_at other than their events leave, or events that do not start at an issue.created of seq 1", faults)
	}
	return number(t, database, "the issues with no event", `
		select count(*) from issues i where i.project_key = any($1::text[])
		and not exists (select 1 from events e where e.issue_key = i.key)`, projects)
}

func checkCorpusReads(t *testing.T, database *store.Store, corpus Corpus, projects []string) {
	t.Helper()
	if got := number(t, database, "the corpus's keys", `select count(*) from issues where key = any($1::text[])`, corpus.Keys); got != 100 || len(slices.Compact(slices.Sorted(slices.Values(corpus.Keys)))) != 100 {
		t.Errorf("the corpus's %d keys name %d issues, want 100 distinct issues", len(corpus.Keys), got)
	}
	if events := number(t, database, "the issues' events", `select count(*) from events e join issues i on i.key = e.issue_key where i.project_key = any($1::text[])`, projects); events != corpus.Events {
		t.Errorf("the issues hold %d events, the corpus says %d", events, corpus.Events)
	}
	upTo := number(t, database, "the events up to the cursor", `
		select 1000 * count(*) filter (where e.id <= $2) / count(*) from events e join issues i on i.key = e.issue_key
		where i.project_key = any($1::text[])`, projects, corpus.ChangedAfter)
	within(t, "the share of the issues' events up to changed_after", upTo, 895, 905)
	if later := number(t, database, "the issues updated after the corpus's moment", `
		select count(*) from issues where project_key = any($1::text[]) and updated_at >= $2`, projects, corpus.AfterEveryUpdate); later != 0 {
		t.Errorf("%d issues were updated at or after %s", later, corpus.AfterEveryUpdate)
	}
	if pinned := number(t, database, "person-0's pins", `
		select count(*) from user_issue_state s join issues i on i.key = s.issue_key
		where s.login = $1 and s.pinned and i.closed_at is null and i.project_key = any($2::text[])`, corpus.PinnedBy, projects); pinned != corpus.Pinned || pinned == 0 {
		t.Errorf("%s pins %d open issues, the corpus says %d", corpus.PinnedBy, pinned, corpus.Pinned)
	}
}

// Production holds production's shape at production's sizes of 2026-12-03: the 25 projects' counts,
// 5,012 open issues in production's shares of the open statuses, subtrees of 869 and 525 issues, a
// tree 6 levels deep and none deeper, the priorities' lists and 11,106 issues advancing one, and
// each issue's fields in production's shares, every issue's kept event columns as the broker's
// append leaves them. It is a scale test, which CI skips (requireScaleTests);
// TestTheAccessTreeProfileHoldsItsTreeAndItsPrivateProject holds the same writes of a layout's rows
// and events on AccessTree's corpus, and TestTheTenfoldProfileHoldsProductionsShapeAtTenTimes holds
// Production's sizes in the layout itself.
func TestTheProductionProfileHoldsProductionsShape(t *testing.T) {
	t.Parallel()
	requireScaleTests(t)
	database, corpus := seededProduction(t)
	ctx := context.Background()
	projects := corpus.ProjectKeys()

	rows, err := database.Pool.Query(ctx, `
		select p.key, count(i.key), count(i.key) filter (where i.closed_at is null)
		from projects p left join issues i on i.project_key = p.key
		where p.key = any($1::text[]) group by p.key`, projects)
	if err != nil {
		t.Fatalf("count the issues by project: %v", err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectSize])
	if err != nil {
		t.Fatalf("count the issues by project: %v", err)
	}
	byKey := map[string]ProjectSize{}
	for _, p := range counted {
		byKey[p.Key] = p
	}
	open := 0
	for index, size := range productionSizes {
		want := corpus.Projects[index]
		if got := byKey[want.Key]; want.Issues != size || got != want {
			t.Errorf("project %s holds %d issues (%d open), want %d (%d open, as the corpus says)", want.Key, got.Issues, got.Open, size, want.Open)
		}
		open += byKey[want.Key].Open
	}
	if corpus.LargestProject != "P01" || byKey["P01"].Issues != 7558 {
		t.Errorf("the largest project is %s with %d issues, want P01 with 7,558", corpus.LargestProject, byKey[corpus.LargestProject].Issues)
	}
	for _, named := range []struct {
		key  string
		want int
	}{{corpus.ProjectOf2243, 2243}, {corpus.ProjectOf108, 108}, {corpus.ProjectOf12To49, 49}, {corpus.OneIssueProject, 1}} {
		if byKey[named.key].Issues != named.want {
			t.Errorf("the corpus names %q as its project of %d issues; it holds %d", named.key, named.want, byKey[named.key].Issues)
		}
	}
	if open != 5012 || corpus.Open != 5012 || corpus.Issues != 17502 {
		t.Errorf("the corpus holds %d open issues (it says %d of %d), want 5,012 of 17,502", open, corpus.Open, corpus.Issues)
	}
	if faults := number(t, database, "the issues done without a close or closed and not done", `
		select count(*) from issues where project_key = any($1::text[]) and (status = 'done') <> (closed_at is not null)`, projects); faults != 0 {
		t.Errorf("%d issues are done with no closed_at, or closed and not done", faults)
	}
	weights := make([]int, len(openStatusShares))
	for k, share := range openStatusShares {
		weights[k] = share.perMille
	}
	for k, want := range apportion(5012, weights) {
		status := openStatusShares[k].status
		if got := number(t, database, "the issues in "+status, `select count(*) from issues where project_key = any($1::text[]) and status = $2`, projects, status); got != want {
			t.Errorf("%d issues stand in %s, want %d (%d‰ of 5,012)", got, status, want, openStatusShares[k].perMille)
		}
	}
	inProgress := number(t, database, "P01's issues in progress", `select count(*) from issues where project_key = 'P01' and status = 'in_progress'`)
	if inProgress < 100 || inProgress > 700 {
		t.Errorf("P01 holds %d issues in progress, want 100 to 700, so its in-progress listing answers 100 KB to 1 MB", inProgress)
	}

	for _, subtree := range []struct {
		what string
		root string
		want int
	}{{"the 869-issue subtree", corpus.Subtree869, 869}, {"the 525-issue subtree", corpus.Subtree525, 525}} {
		if got, _ := below(t, database, subtree.root); got != subtree.want {
			t.Errorf("%s below %s holds %d issues, want %d", subtree.what, subtree.root, got, subtree.want)
		}
	}
	if _, depth := below(t, database, corpus.DeepTree); depth != 6 {
		t.Errorf("the deep tree's deepest issue is %d levels below %s, want 6", depth, corpus.DeepTree)
	}
	if deepest := number(t, database, "the deepest issue", `
		with recursive walk as (
			select key, 0 as depth from issues where parent_key is null and project_key = any($1::text[])
			union all
			select c.key, w.depth + 1 from walk w join issues c on c.parent_key = w.key where w.depth < $2
		) select max(depth) from walk`, projects, refs.IssueDepthCap+1); deepest != 6 {
		t.Errorf("the deepest issue is %d levels below its root, want 6", deepest)
	}
	if depth, top := above(t, database, corpus.ThreeBelowRoot); depth != 3 || top != corpus.Subtree869 {
		t.Errorf("%s is %d levels below %s, want 3 below %s", corpus.ThreeBelowRoot, depth, top, corpus.Subtree869)
	}
	if children := number(t, database, "the children of the parent of 20", `select count(*) from issues where parent_key = $1`, corpus.ParentOf20); children != 20 {
		t.Errorf("%s has %d children, want 20", corpus.ParentOf20, children)
	}
	if children := number(t, database, "the leaf's children", `select count(*) from issues where parent_key = $1`, corpus.Leaf); children != 0 {
		t.Errorf("the leaf %s has %d children", corpus.Leaf, children)
	}

	read := lists(t, database)
	for k, want := range []PriorityList{{"priority-01", 3865, 1086}, {"priority-02", 2964, 1284}, {"priority-03", 1588, 677}, {"priority-04", 650, 426}} {
		if got := read[want.ID]; got != want || corpus.Priorities[k] != want {
			t.Errorf("priority %d is %+v (the corpus says %+v), want %+v", k+1, got, corpus.Priorities[k], want)
		}
	}
	if len(read) != 13 || len(corpus.Priorities) != 12 {
		t.Errorf("%d priorities advance work (the corpus names %d), want 12", len(read)-1, len(corpus.Priorities))
	}
	if advancing := read[""].Issues; advancing != 11106 {
		t.Errorf("%d issues advance a priority, want 11,106", advancing)
	}
	if open := read[corpus.OpenListPriority].Open; corpus.OpenListPriority != "priority-04" || open < 80 || open > 800 {
		t.Errorf("the open list the corpus names is %s's of %d issues, want priority-04's, of 80 to 800 (100 KB to 1 MB at 1,250 bytes an issue)", corpus.OpenListPriority, open)
	}

	shares := `select 1000 * count(*) filter (where %s) / count(*) from issues i where i.project_key = any($1::text[])`
	for _, share := range []struct {
		what      string
		where     string
		low, high int
	}{
		{"the issues with a parent", `i.parent_key is not null`, 730, 770},
		{"the issues whose parent is in another project", `exists (select 1 from issues p where p.key = i.parent_key and p.project_key <> i.project_key)`, 40, 90},
		{"the issues with labels", `cardinality(i.labels) > 0`, 310, 370},
		{"the issues with a repository of their own", `i.repo is not null`, 510, 570},
		{"the issues with an assignee", `i.assignee is not null`, 950, 1000},
		{"the claimed issues", `i.claimed_by is not null`, 120, 160},
		{"the issues with a route", `i.route is not null`, 5, 15},
		{"the issues with a blocker", `exists (select 1 from issue_links l where l.issue_key = i.key)`, 280, 340},
		{"the issues a session wrote", `i.created_by->>'kind' = 'session' and i.created_by ? 'origin' and i.created_by ? 'act'`, 670, 730},
		{"the issues with an explicit component attachment", `exists (select 1 from issue_components c where c.issue_key = i.key and c.mode = 'explicit')`, 60, 120},
		{"the issues whose title is 100 to 140 characters", `length(i.title) between 100 and 140`, 1000, 1000},
	} {
		within(t, share.what, number(t, database, share.what, fmt.Sprintf(shares, share.where), projects), share.low, share.high)
	}
	within(t, "the labels an issue", number(t, database, "the labels", `select 1000 * sum(cardinality(labels)) / count(*) from issues where project_key = any($1::text[])`, projects), 350, 450)
	within(t, "the blockers an issue", number(t, database, "the blockers", `
		select 1000 * count(l.*) / (select count(*) from issues where project_key = any($1::text[]))
		from issue_links l join issues i on i.key = l.issue_key where i.project_key = any($1::text[])`, projects), 500, 620)
	if faults := number(t, database, "the claims that are no whole session actor", `
		select count(*) from issues where project_key = any($1::text[]) and claimed_by is not null
		and (claimed_by->>'kind' <> 'session' or not claimed_by ? 'act' or claimed_at is null or closed_at is not null)`, projects); faults != 0 {
		t.Errorf("%d claims are not a whole session actor on an open issue", faults)
	}
	if unknown := number(t, database, "the attached components no model holds", `
		select count(*) from issue_component_members m left join components c on c.project_key = m.project_key and c.id = m.component_id
		where c.id is null`); unknown != 0 {
		t.Errorf("%d attached components are in no project's model", unknown)
	}

	if eventless := checkEvents(t, database, projects); eventless != 0 {
		t.Errorf("%d issues have no event, want every issue to have one", eventless)
	}
	if lone := number(t, database, "the issues with only their issue.created", `
		select count(*) from issues i where i.project_key = any($1::text[]) and i.last_seq < 2`, projects); lone != 0 {
		t.Errorf("%d issues have no event after their issue.created", lone)
	}
	checkCorpusReads(t, database, corpus, projects)
}

// ProductionAt(n) holds Production's shape at n issues. Its scaling is checked on its layout at
// 35,004 issues, twice production's 17,502, with no database: each of the 25 projects holds its
// production size scaled from 17,502 to 35,004, within one, the sizes summing to 35,004 as the
// corpus says; and the open issues, the four largest priorities' lists and the issues that
// advance a priority are production's scaled the same way, within one. Its seed is checked at
// 3,940 issues, the fewest whose priority-01 list holds the 869-issue subtree and its root
// (3,940 × 3,865 / 17,502 = 870): the database holds each project's issues and open issues, the
// open issues, each priority's list and the issues that advance one as the corpus says; the
// 869-issue subtree and the tree 6 levels deep stand as they do at production's size; and every
// issue's kept event columns are as the broker's append leaves them. That seed fills its derived
// tables in batches, as Scale's does, because an issue at a time through their triggers it takes
// most of the target's minute on a busy runner. Seed refuses
// ProductionAt(0) and an n whose largest project would hold more issues than rank keeps in their
// numbers' order.
//
// The scaling is checked on the layout because no seed smaller than 35,004 can show it. The
// layout rounds each of the 12 lists down, so at every n from 3,940 to 35,003 but 17,502 and
// 17,503, the issues that advance a priority fall 1 to 11 short of production's 11,106 scaled. At
// 17,502 and 17,503 each scaled count is production's own, which an unscaled corpus holds too.
// And the two projects of one issue scale to 2, which tells them from their production size and
// from an empty project, only from 35,004.
func TestTheProductionAtProfileScalesEveryProjectOfProduction(t *testing.T) {
	t.Parallel()
	const scaledTo, seedAt = 35004, 3940
	scaled := func(size int) int { return size * scaledTo / productionIssues }
	near := func(got, size int) bool { return got >= scaled(size) && got <= scaled(size)+1 }

	laid := productionAtLayout(scaledTo)
	laid.count()
	if len(laid.corpus.Projects) != len(productionSizes) {
		t.Fatalf("ProductionAt(35004)'s corpus names %d projects, want production's %d", len(laid.corpus.Projects), len(productionSizes))
	}
	held := make([]ProjectSize, len(laid.projects))
	for index, p := range laid.projects {
		held[index].Key = p.key
	}
	for _, node := range laid.issues {
		held[node.project].Issues++
		if node.open {
			held[node.project].Open++
		}
	}
	total, open := 0, 0
	for index, size := range productionSizes {
		got, want := held[index], laid.corpus.Projects[index]
		if want.Key != fmt.Sprintf("P%02d", index+1) || got != want || !near(got.Issues, size) {
			t.Errorf("ProductionAt(35004) lays out %d issues (%d open) in %s (the corpus says %+v), want production's %d scaled to %d issues, within one", got.Issues, got.Open, got.Key, want, size, scaled(size))
		}
		total += got.Issues
		open += got.Open
	}
	if total != scaledTo || laid.corpus.Issues != scaledTo {
		t.Errorf("ProductionAt(35004) lays out %d issues (the corpus says %d), want 35,004", total, laid.corpus.Issues)
	}
	if open != laid.corpus.Open || !near(open, productionOpen) {
		t.Errorf("ProductionAt(35004) lays out %d open issues (the corpus says %d), want production's 5,012 scaled to %d, within one", open, laid.corpus.Open, scaled(productionOpen))
	}
	advancing := 0
	for _, list := range laid.corpus.Priorities {
		advancing += list.Issues
	}
	for k, production := range []PriorityList{{"priority-01", 3865, 1086}, {"priority-02", 2964, 1284}, {"priority-03", 1588, 677}, {"priority-04", 650, 426}} {
		if got := laid.corpus.Priorities[k]; got.ID != production.ID || !near(got.Issues, production.Issues) || !near(got.Open, production.Open) {
			t.Errorf("ProductionAt(35004)'s list %d is %+v, want %s: production's %d (%d open) scaled to %d (%d), within one",
				k+1, got, production.ID, production.Issues, production.Open, scaled(production.Issues), scaled(production.Open))
		}
	}
	if !near(advancing, 11106) {
		t.Errorf("%d issues of ProductionAt(35004) advance a priority, want production's 11,106 scaled to %d, within one", advancing, scaled(11106))
	}

	ctx := context.Background()
	database := storetest.Open(t)
	inBatches := productionAtLayout(seedAt)
	inBatches.derivedInBatches = true
	started := time.Now()
	corpus, err := seed(ctx, database.Pool, ProductionAt(seedAt), inBatches)
	if err != nil {
		t.Fatalf("seed %s: %v", ProductionAt(seedAt), err)
	}
	t.Logf("seeded %s in %s", ProductionAt(seedAt), time.Since(started).Round(time.Millisecond))
	projects := corpus.ProjectKeys()
	if corpus.Profile != "production-at(3940)" || corpus.LargestProject != "P01" {
		t.Errorf("the corpus names its profile %q and its largest project %s, want production-at(3940) and P01", corpus.Profile, corpus.LargestProject)
	}
	rows, err := database.Pool.Query(ctx, `
		select p.key, count(i.key), count(i.key) filter (where i.closed_at is null)
		from projects p left join issues i on i.project_key = p.key
		where p.key = any($1::text[]) group by p.key`, projects)
	if err != nil {
		t.Fatalf("count the issues by project: %v", err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectSize])
	if err != nil {
		t.Fatalf("count the issues by project: %v", err)
	}
	byKey := map[string]ProjectSize{}
	for _, p := range counted {
		byKey[p.Key] = p
	}
	if len(corpus.Projects) != len(productionSizes) {
		t.Fatalf("the corpus names %d projects, want production's %d", len(corpus.Projects), len(productionSizes))
	}
	total, open = 0, 0
	for index, want := range corpus.Projects {
		got := byKey[want.Key]
		if want.Key != fmt.Sprintf("P%02d", index+1) || got != want {
			t.Errorf("project %s holds %d issues (%d open), want %+v, as the corpus says", want.Key, got.Issues, got.Open, want)
		}
		total += got.Issues
		open += got.Open
	}
	if total != seedAt || corpus.Issues != seedAt {
		t.Errorf("the projects hold %d issues (the corpus says %d), want %d", total, corpus.Issues, seedAt)
	}
	if open != corpus.Open {
		t.Errorf("the projects hold %d open issues, the corpus says %d", open, corpus.Open)
	}

	read := lists(t, database)
	advancing = 0
	for _, want := range corpus.Priorities {
		if got := read[want.ID]; got != want {
			t.Errorf("priority %s holds %d issues (%d open), the corpus says %+v", want.ID, got.Issues, got.Open, want)
		}
		advancing += want.Issues
	}
	if got := read[""].Issues; got != advancing {
		t.Errorf("%d issues advance a priority, the corpus's lists hold %d", got, advancing)
	}
	if got, _ := below(t, database, corpus.Subtree869); got != 869 {
		t.Errorf("the 869-issue subtree below %s holds %d issues", corpus.Subtree869, got)
	}
	if _, depth := below(t, database, corpus.DeepTree); depth != 6 {
		t.Errorf("the deep tree's deepest issue is %d levels below %s, want 6", depth, corpus.DeepTree)
	}
	if eventless := checkEvents(t, database, projects); eventless != 0 {
		t.Errorf("%d issues have no event, want every issue to have one", eventless)
	}
	checkCorpusReads(t, database, corpus, projects)

	if _, err := Seed(ctx, database.Pool, ProductionAt(0)); err == nil || !strings.Contains(err.Error(), "no profile") {
		t.Errorf("Seed of ProductionAt(0), a corpus of no issue, ended with %v, want its refusal as no profile", err)
	}
	tooLarge := (maxRankedNumber+1)*productionIssues/productionSizes[0] + 2
	if _, err := Seed(ctx, database.Pool, ProductionAt(tooLarge)); err == nil || !strings.Contains(err.Error(), "the most whose ranks keep their numbers' order") {
		t.Errorf("Seed of ProductionAt(%d) ended with %v, want its refusal of a largest project whose ranks would not keep their numbers' order", tooLarge, err)
	}
}

// AccessTree holds its tree of 903 issues 6 levels deep under one root, part of it in the private
// project, a visible issue under a hidden one, the two chains through the private project with
// the priorities its corpus names, the stating child under the hidden middle with its own priority
// and the issue below it, each `advances` relation its corpus names, a chain of refs.IssueDepthCap
// links and no deeper, the two roots blocked across into the private project, a leaf and an issue
// with no event, and its private project's access as the access package stores it. SmallAccessTree
// holds the same over 403 issues, and TinyAccessTree over 93 issues 4 levels deep.
func TestTheAccessTreeProfileHoldsItsTreeAndItsPrivateProject(t *testing.T) {
	t.Parallel()
	for _, tree := range []struct {
		profile                Profile
		issues, depth, private int
	}{{AccessTree, accessTreeIssues, 6, 100}, {SmallAccessTree, smallAccessTreeIssues, 6, 40}, {TinyAccessTree, tinyAccessTreeIssues, 4, 20}} {
		t.Run(tree.profile.String(), func(t *testing.T) {
			t.Parallel()
			holdsItsAccessTree(t, tree.profile, tree.issues, tree.depth, tree.private)
		})
	}
}

func holdsItsAccessTree(t *testing.T, profile Profile, issues, levels, private int) {
	t.Helper()
	database, corpus := seeded(t, profile)
	projects := corpus.ProjectKeys()
	if got, depth := below(t, database, corpus.Root); got != issues+3 || depth != levels {
		t.Errorf("%s has %d issues below it, the deepest %d levels down, want %d and %d", corpus.Root, got, depth, issues+3, levels)
	}
	if inPrivate := number(t, database, "the tree's issues in the private project", `select count(*) from issues where project_key = $1`, corpus.PrivateProject); inPrivate < private || inPrivate >= issues {
		t.Errorf("%d of the tree's issues are in %s, want a part of it", inPrivate, corpus.PrivateProject)
	}
	var visibility, owner string
	if err := database.Pool.QueryRow(context.Background(), `select visibility, owner from projects where key = $1`, corpus.PrivateProject).Scan(&visibility, &owner); err != nil {
		t.Fatalf("read %s: %v", corpus.PrivateProject, err)
	}
	if visibility != "private" || owner != corpus.Owner {
		t.Errorf("%s is %s and owned by %s, want private and owned by %s", corpus.PrivateProject, visibility, owner, corpus.Owner)
	}
	if public := number(t, database, "the public project", `select count(*) from projects where key = $1 and visibility = 'public'`, corpus.PublicProject); public != 1 {
		t.Errorf("%s is not public", corpus.PublicProject)
	}
	for _, person := range []struct {
		login  string
		listed int
	}{{corpus.Member, 1}, {corpus.Outsider, 0}} {
		if got := number(t, database, "the access list", `select count(*) from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`, corpus.PrivateProject, person.login); got != person.listed {
			t.Errorf("%s's access list names %s %d times, want %d", corpus.PrivateProject, person.login, got, person.listed)
		}
		if full := number(t, database, "the person's row", `select count(*) from people where email = $1 and member_kind = 'full'`, person.login); full != 1 {
			t.Errorf("%s is no full member who has signed in", person.login)
		}
	}
	if recorded := number(t, database, "the private project's access changes", `
		select count(*) from events e join project_access_changes c on c.event_id = e.id
		where e.project_key = $1 and e.type = 'project.access_changed' and c.visibility = 'private'`, corpus.PrivateProject); recorded != 2 {
		t.Errorf("%s has %d recorded access changes, want its visibility's and its member's", corpus.PrivateProject, recorded)
	}
	if hidden := number(t, database, "the hidden middle", `
		select count(*) from issues m join issues p on p.key = m.parent_key join issues c on c.parent_key = m.key
		where m.key = $1 and c.key = $2 and m.project_key = $3 and p.project_key = $4 and c.project_key = $4`,
		corpus.HiddenMiddle, corpus.VisibleChild, corpus.PrivateProject, corpus.PublicProject); hidden != 1 {
		t.Errorf("%s is not an issue of %s between a parent and a child %s of %s", corpus.HiddenMiddle, corpus.PrivateProject, corpus.VisibleChild, corpus.PublicProject)
	}
	for _, link := range []struct {
		key, parent, project string
		priority             *int16
	}{
		{corpus.HiddenMiddle, corpus.AboveHidden, corpus.PrivateProject, new(accessHiddenMiddlePriority)},
		{corpus.VisibleChild, corpus.HiddenMiddle, corpus.PublicProject, nil},
		{corpus.VisibleGrandchild, corpus.VisibleChild, corpus.PublicProject, nil},
		{corpus.HiddenLink, corpus.PriorityTop, corpus.PrivateProject, nil},
		{corpus.BelowHiddenLink, corpus.HiddenLink, corpus.PublicProject, nil},
		{corpus.UnderBelowHiddenLink, corpus.BelowHiddenLink, corpus.PublicProject, nil},
		{corpus.StatingChild, corpus.HiddenMiddle, corpus.PublicProject, new(accessStatingChildPriority)},
		{corpus.BelowStatingChild, corpus.StatingChild, corpus.PublicProject, nil},
		{corpus.RestatingChild, corpus.HiddenLink, corpus.PublicProject, nil},
	} {
		var parent, project string
		var priority *int16
		if err := database.Pool.QueryRow(context.Background(), `select parent_key, project_key, priority from issues where key = $1`, link.key).Scan(&parent, &project, &priority); err != nil {
			t.Fatalf("read %s: %v", link.key, err)
		}
		if parent != link.parent || project != link.project || (priority == nil) != (link.priority == nil) || (priority != nil && *priority != *link.priority) {
			t.Errorf("%s is under %s in %s with priority %v, want under %s in %s with %v", link.key, parent, project, priority, link.parent, link.project, link.priority)
		}
	}
	if top := number(t, database, "the priority top's own priority", `select count(*) from issues where key = $1 and project_key = $2 and priority = $3`,
		corpus.PriorityTop, corpus.PublicProject, accessPriorityTopPriority); top != 1 {
		t.Errorf("%s is not an issue of %s with priority %d of its own", corpus.PriorityTop, corpus.PublicProject, accessPriorityTopPriority)
	}
	for _, stated := range []struct {
		key      string
		priority []string
	}{
		{corpus.Root, nil},
		{corpus.AboveHidden, []string{"access-01"}},
		{corpus.PriorityTop, []string{"access-01"}},
		{corpus.HiddenMiddle, nil},
		{corpus.HiddenLink, []string{"access-03"}},
		{corpus.VisibleChild, nil},
		{corpus.BelowHiddenLink, nil},
		{corpus.StatingChild, []string{"access-02"}},
		{corpus.BelowStatingChild, nil},
		{corpus.RestatingChild, []string{"access-01"}},
	} {
		var priorities []string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(to_id order by to_id), '{}') from priority_tuples
			where from_kind = 'issue' and from_id = $1 and kind = 'advances' and asserted`, stated.key).Scan(&priorities); err != nil {
			t.Fatalf("read the advances relations of %s: %v", stated.key, err)
		}
		if !slices.Equal(priorities, stated.priority) {
			t.Errorf("%s states advances %v, want %v", stated.key, priorities, stated.priority)
		}
	}
	for _, blocked := range []struct {
		key      string
		blockers []string
	}{
		{corpus.BlockedByHidden, []string{corpus.HiddenMiddle}},
		{corpus.BlockedThrice, []string{corpus.HiddenMiddle, corpus.AboveHidden, corpus.PriorityTop}},
	} {
		var blockers []string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(l.target_key order by l.target_key), '{}') from issue_links l where l.issue_key = $1 and l.kind = 'blocked_by'`,
			blocked.key).Scan(&blockers); err != nil {
			t.Fatalf("read the blockers of %s: %v", blocked.key, err)
		}
		want := slices.Sorted(slices.Values(blocked.blockers))
		if !slices.Equal(blockers, want) {
			t.Errorf("%s is blocked by %v, want %v", blocked.key, blockers, want)
		}
		if root := number(t, database, "the blocked root", `
			select count(*) from issues i where i.key = $1 and i.project_key = $2 and i.parent_key is null
			  and not exists (select 1 from issues c where c.parent_key = i.key)`, blocked.key, corpus.PublicProject); root != 1 {
			t.Errorf("%s is not a root of %s with no child", blocked.key, corpus.PublicProject)
		}
	}
	if depth, top := above(t, database, corpus.ThreeBelowRoot); depth != 3 || top != corpus.Root {
		t.Errorf("%s is %d levels below %s, want 3 below %s", corpus.ThreeBelowRoot, depth, top, corpus.Root)
	}
	if children := number(t, database, "the children 3 levels down", `select count(*) from issues where parent_key = $1`, corpus.ThreeBelowRoot); children == 0 {
		t.Errorf("%s has no child", corpus.ThreeBelowRoot)
	}
	if depth, top := above(t, database, corpus.ChainEnd); depth != refs.IssueDepthCap || top != corpus.ChainTop {
		t.Errorf("%s is %d links below %s, want %d below %s", corpus.ChainEnd, depth, top, refs.IssueDepthCap, corpus.ChainTop)
	}
	if got, _ := below(t, database, corpus.ChainTop); got != refs.IssueDepthCap {
		t.Errorf("the chain below %s holds %d issues, want %d, none past its last link", corpus.ChainTop, got, refs.IssueDepthCap)
	}
	for _, leaf := range []string{corpus.Leaf, corpus.Eventless} {
		if children := number(t, database, "the leaf's children", `select count(*) from issues where parent_key = $1`, leaf); children != 0 {
			t.Errorf("the leaf %s has %d children", leaf, children)
		}
	}
	if eventless := checkEvents(t, database, projects); eventless != 1 {
		t.Errorf("%d issues have no event, want one", eventless)
	}
	if public := number(t, database, "the eventless issue in the public project", `select count(*) from issues where key = $1 and project_key = $2`, corpus.Eventless, corpus.PublicProject); public != 1 {
		t.Errorf("%s is not an issue of %s, so not every reader can see that it has no event", corpus.Eventless, corpus.PublicProject)
	}
	if events := number(t, database, "the eventless issue's events", `select count(*) from events where issue_key = $1`, corpus.Eventless); events != 0 {
		t.Errorf("%s has %d events, want none", corpus.Eventless, events)
	}
	read := lists(t, database)
	for _, p := range corpus.Priorities {
		if read[p.ID] != p {
			t.Errorf("priority %s is %+v, the corpus says %+v", p.ID, read[p.ID], p)
		}
	}
	checkCorpusReads(t, database, corpus, projects)
}

// TestTheLargestProjectsReaderSeesThatProjectAlone: the walk reader, LargestProjectReader, which
// Tenfold's layout names (Corpus.LargestProjectReader) and Production's does not, is written as a
// restricted member on the access list of the corpus's largest project alone, with no event of the
// change, so a request in its identity header sees that project and no other
// (access.VisibleProjectsSQL, which access.Resolve runs), and the profile's other people and access
// rows are as it writes them without the reader. Over AccessTree's layout given the reader, whose
// largest project is the public PA, beside PB, private, whose list names the tree's member alone.
func TestTheLargestProjectsReaderSeesThatProjectAlone(t *testing.T) {
	t.Parallel()
	if got := productionLayout().corpus.LargestProjectReader; got != "" {
		t.Fatalf("Production's layout names the largest project's reader %q, want none", got)
	}
	l := accessTreeLayout(AccessTree, accessTreeIssues)
	l.corpus.LargestProjectReader = LargestProjectReader
	database := storetest.Open(t)
	ctx := context.Background()
	corpus, err := seed(ctx, database.Pool, AccessTree, l)
	if err != nil {
		t.Fatal(err)
	}
	if corpus.LargestProjectReader != LargestProjectReader || corpus.LargestProject != "PA" {
		t.Fatalf("the corpus names the reader %q of %s, want %s of PA", corpus.LargestProjectReader, corpus.LargestProject, LargestProjectReader)
	}
	var sees []string
	var restricted, private, listed bool
	if err := database.Pool.QueryRow(ctx, dispatchaccess.VisibleProjectsSQL, LargestProjectReader, false, false, []string(nil), false, nil).Scan(&sees, &restricted, &private, &listed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sees, []string{corpus.LargestProject}) {
		t.Errorf("%s sees %v, want %s alone", LargestProjectReader, sees, corpus.LargestProject)
	}
	if got := number(t, database, "the reader's row", `select count(*) from people where email = $1 and member_kind = 'restricted'`, LargestProjectReader); got != 1 {
		t.Errorf("%s is no restricted member", LargestProjectReader)
	}
	if got := number(t, database, "the people", `select count(*) from people`); got != people+1 {
		t.Errorf("the corpus holds %d people, want its %d and the reader", got, people)
	}
	if got := number(t, database, "the access lists", `select count(*) from project_access where not (principal_kind = 'person' and principal = $1)`, LargestProjectReader); got != 1 {
		t.Errorf("the access lists hold %d rows beside the reader's, want the private project's member alone", got)
	}
	if got := number(t, database, "the reader's access changes", `select count(*) from project_access_changes where principal = $1`, LargestProjectReader); got != 0 {
		t.Errorf("the reader's listing recorded %d access changes, want none", got)
	}
}

// Scale(7558) holds one project of 7,558 issues, its issues' events as the broker's append keeps
// them. Scale(75580) is written by the same body, and the api package's stream tests read both. This
// test is a scale test, which the Job's scale-tests mode runs (requireScaleTests);
// TestTheAccessTreeProfileHoldsItsTreeAndItsPrivateProject holds the same writes on AccessTree's
// corpus.
func TestTheScaleProfileHoldsOneProjectOfItsSize(t *testing.T) {
	t.Parallel()
	requireScaleTests(t)
	database, corpus := seeded(t, Scale(7558))
	projects := corpus.ProjectKeys()
	if len(projects) != 1 || corpus.LargestProject != projects[0] {
		t.Fatalf("Scale(7558) names projects %v, want one", projects)
	}
	if got := number(t, database, "the project's issues", `select count(*) from issues where project_key = $1`, projects[0]); got != 7558 || corpus.Issues != 7558 {
		t.Errorf("%s holds %d issues (the corpus says %d), want 7,558", projects[0], got, corpus.Issues)
	}
	if open := number(t, database, "the project's open issues", `select count(*) from issues where project_key = $1 and closed_at is null`, projects[0]); open != corpus.Open {
		t.Errorf("%s holds %d open issues, the corpus says %d", projects[0], open, corpus.Open)
	}
	if eventless := checkEvents(t, database, projects); eventless != 0 {
		t.Errorf("%d issues have no event", eventless)
	}
	checkCorpusReads(t, database, corpus, projects)
	if _, err := Seed(context.Background(), database.Pool, Scale(0)); err == nil {
		t.Error("Seed wrote Scale(0), a project of no issue")
	}
	if _, err := Seed(context.Background(), database.Pool, Scale(maxRankedNumber+1)); err == nil {
		t.Errorf("Seed wrote Scale(%d), whose ranks would not keep their numbers' order", maxRankedNumber+1)
	}
}

// Scale's seed fills issue_resolved, priority_members and session_titles with their triggers off
// (layout.fillDerived). It leaves the three tables with the rows the triggers write, every trigger
// in the state it had, and every other table with as many rows.
func TestAScaleSeedInBatchesLeavesWhatItsTriggersWrite(t *testing.T) {
	t.Parallel()
	const issues = 2*derivedBatch + derivedBatch/2
	seedInBatchesLeavesWhatItsTriggersWrite(t, Scale(issues), issues)
}

// AccessTree's seed fills the same three tables the same way, for trees that cross from a public
// project into a private one, where Scale's hold one project.
func TestAnAccessTreeSeedInBatchesLeavesWhatItsTriggersWrite(t *testing.T) {
	t.Parallel()
	seedInBatchesLeavesWhatItsTriggersWrite(t, AccessTree, 939)
}

// Production's seed fills the same three tables the same way. Sized is its shape at a size that
// takes three batches, with 25 projects and parents in other projects.
func TestASizedSeedInBatchesLeavesWhatItsTriggersWrite(t *testing.T) {
	t.Parallel()
	const issues = 2*derivedBatch + derivedBatch/2
	seedInBatchesLeavesWhatItsTriggersWrite(t, Sized(issues), issues)
}

func seedInBatchesLeavesWhatItsTriggersWrite(t *testing.T, profile Profile, issues int) {
	t.Helper()
	type written struct {
		resolved, members, titles, triggers, counts []string
	}
	write := func(t *testing.T, inBatches bool) written {
		t.Helper()
		l, err := layoutOf(profile)
		if err != nil {
			t.Fatal(err)
		}
		if !l.derivedInBatches {
			t.Fatalf("the layout of %s does not fill its derived tables in batches", profile)
		}
		l.derivedInBatches = inBatches
		database := storetest.Open(t)
		started := time.Now()
		if _, err := seed(t.Context(), database.Pool, profile, l); err != nil {
			t.Fatal(err)
		}
		if l.derivedInBatches != inBatches {
			t.Fatalf("the seed of %s filled its derived tables in batches %t, want %t", profile, l.derivedInBatches, inBatches)
		}
		t.Logf("seeded %s, in batches %t, in %s", profile, inBatches, time.Since(started).Round(time.Millisecond))
		lines := func(query string) []string {
			rows, err := database.Pool.Query(t.Context(), query)
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			read, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return read
		}
		counts := lines(`select format('select %L || '' '' || count(*) from public.%I', c.relname, c.relname)
			from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') order by c.relname`)
		return written{
			resolved: lines(`select to_jsonb(r)::text from issue_resolved r order by issue_key`),
			members:  lines(`select to_jsonb(m)::text from priority_members m order by priority_id, issue_key`),
			titles:   lines(`select to_jsonb(s)::text from session_titles s order by session_id`),
			triggers: lines(`select format('%s %s %s', tgrelid::regclass, tgname, tgenabled) from pg_trigger where not tgisinternal order by 1`),
			counts:   lines(strings.Join(counts, " union all ") + " order by 1"),
		}
	}
	var batched, triggered written
	t.Run("seeds", func(t *testing.T) {
		t.Run("in batches", func(t *testing.T) {
			t.Parallel()
			batched = write(t, true)
		})
		t.Run("through the triggers", func(t *testing.T) {
			t.Parallel()
			triggered = write(t, false)
		})
	})
	if t.Failed() {
		return
	}
	if len(triggered.resolved) != issues || len(triggered.members) == 0 || len(triggered.titles) == 0 {
		t.Fatalf("the triggers wrote %d rows of issue_resolved, %d of priority_members and %d of session_titles, want %d, some and some",
			len(triggered.resolved), len(triggered.members), len(triggered.titles), issues)
	}
	for _, trigger := range derivedTriggers {
		if want := trigger.table + " " + trigger.name + " O"; !slices.Contains(triggered.triggers, want) {
			t.Errorf("the schema has no trigger %q, which a seed in batches turns off", want)
		}
	}
	for _, kept := range []struct {
		what      string
		got, want []string
	}{
		{"the rows of issue_resolved", batched.resolved, triggered.resolved},
		{"the rows of priority_members", batched.members, triggered.members},
		{"the rows of session_titles", batched.titles, triggered.titles},
		{"the triggers' states", batched.triggers, triggered.triggers},
		{"the tables' row counts", batched.counts, triggered.counts},
	} {
		if !slices.Equal(kept.got, kept.want) {
			t.Errorf("%s differ: %d lines in batches, %d through the triggers, first in batches alone %q, first through the triggers alone %q",
				kept.what, len(kept.got), len(kept.want), firstMissing(kept.got, kept.want), firstMissing(kept.want, kept.got))
		}
	}
}

func firstMissing(lines, from []string) string {
	held := make(map[string]bool, len(from))
	for _, line := range from {
		held[line] = true
	}
	for _, line := range lines {
		if !held[line] {
			return line
		}
	}
	return ""
}

// The seed leaves no task progress for Dispatch's boot to write. The boot's reconciliation
// (docs.Service.RunTaskProgressReconciliation) counts again and writes every issue its drift
// predicate (docs.TaskProgressDrift) takes, and after Seed of AccessTree that predicate takes none
// of the corpus's issues, as on a deployment that has booted once. With the three columns left
// null, or with no stamp of issue_task_progress_rules beside them, every issue drifted, and every
// boot of a fresh copy of the corpus wrote every issue again.
func TestTheSeedLeavesNoTaskProgressForTheBootToWrite(t *testing.T) {
	t.Parallel()
	database, corpus := seeded(t, AccessTree)
	if issues := number(t, database, "the corpus's issues", `select count(*) from issues`); issues == 0 || issues != corpus.Issues {
		t.Fatalf("the database holds %d issues, the corpus says %d, so the count below decides nothing", issues, corpus.Issues)
	}
	if drifted := number(t, database, "the issues whose task progress drifts", `select count(*) from issues i where `+docs.TaskProgressDrift); drifted != 0 {
		t.Errorf("%d of the corpus's %d issues hold task progress the boot's reconciliation writes again, want none", drifted, corpus.Issues)
	}
}

// The load harness seeds with the head's seed beside a server built at the base, whose schema can
// predate issue_task_progress_rules (20261209152803), as c-v2-tenfold's control at aefc0ed5 does.
// There the seed writes no stamp, and the issues land as on the schema that holds the table. Such a
// schema has none of what reads the table either: task_progress_owe (20261222175306) and its
// deferred triggers on artifact_versions and issues (20261222175307, 20261222175308), which the
// test drops with it, as those migrations' down files do, since an insert of an issue runs the
// trigger at commit.
func TestTheSeedWritesNoStampWhereTheSchemaHasNoStampTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		drop trigger task_progress_owe_issues on issues;
		drop trigger task_progress_owe_versions on artifact_versions;
		drop function task_progress_owe();
		drop table issue_task_progress_rules`); err != nil {
		t.Fatalf("drop the stamp table and what reads it: %v", err)
	}
	corpus, err := Seed(context.Background(), database.Pool, AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree on a schema without issue_task_progress_rules: %v", err)
	}
	if issues := number(t, database, "the corpus's issues", `select count(*) from issues`); issues == 0 || issues != corpus.Issues {
		t.Errorf("the database holds %d issues, the corpus says %d", issues, corpus.Issues)
	}
}

// The same harness seeds beside a server whose schema can predate the triggers of a controller's
// feeds (20261231044551). A seed in batches turns off the triggers that such a schema has.
func TestASeedInBatchesLandsOnASchemaWithoutTheFeedTriggers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		drop trigger events_controller_feed on events;
		drop trigger events_controller_feed_lock on events`); err != nil {
		t.Fatalf("drop the triggers of the feeds: %v", err)
	}
	corpus, err := Seed(t.Context(), database.Pool, AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree on a schema without the triggers of the feeds: %v", err)
	}
	if resolved := number(t, database, "the resolved issues", `select count(*) from issue_resolved`); resolved == 0 || resolved != corpus.Issues {
		t.Errorf("%d issues are resolved, the corpus says %d", resolved, corpus.Issues)
	}
}

// A schema from before issue_resolved_recompute (20261205103100) has no function that fills
// issue_resolved. A seed fills none of the three derived tables in batches there and leaves every
// trigger on, so those that the schema has write priority_members and session_titles.
func TestASeedInBatchesKeepsTheTriggersOnWithoutIssueResolvedRecompute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		drop function issues_issue_resolved() cascade;
		drop function issue_components_issue_resolved() cascade;
		drop function issue_resolved_recompute(text[], boolean)`); err != nil {
		t.Fatalf("drop issue_resolved_recompute and the triggers that call it: %v", err)
	}
	corpus, err := Seed(t.Context(), database.Pool, Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120) on a schema without issue_resolved_recompute: %v", err)
	}
	if issues := number(t, database, "the corpus's issues", `select count(*) from issues`); issues == 0 || issues != corpus.Issues {
		t.Errorf("the database holds %d issues, the corpus says %d", issues, corpus.Issues)
	}
	for _, table := range []string{"priority_members", "session_titles"} {
		if number(t, database, table, `select count(*) from `+table) == 0 {
			t.Errorf("no trigger wrote a row of %s", table)
		}
	}
	if off := number(t, database, "the triggers off", `select count(*) from pg_trigger where not tgisinternal and tgenabled = 'D'`); off != 0 {
		t.Errorf("the seed left %d triggers off", off)
	}
}

func TestEveryQuestionOfTheBoardFollowsTheGraph(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	facts.DropHandWrittenRows(t, database.Pool)
	corpus, err := Seed(t.Context(), database.Pool, Scale(1200))
	if err != nil {
		t.Fatalf("seed Scale(1200): %v", err)
	}
	started := time.Now()
	if corpus, err = WriteBoard(t.Context(), database.Pool, corpus); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote the board's %d asks and %d read marks in %s", corpus.OpenAsks, corpus.ReadMarks, time.Since(started).Round(time.Millisecond))
	storetest.RequireItemsFollowTheGraph(t, database)
	if left := number(t, database, "the schemas by_hand", `select count(*) from pg_namespace where nspname = 'by_hand'`); left != 0 {
		t.Error("the board left the facts of hand-written rows in a database that had none")
	}
	if asked := number(t, database, "the board's asks", `select count(*) from asks where state = 'open' and issue_key is not null`); asked == 0 || asked != corpus.OpenAsks {
		t.Errorf("the database holds %d asks, the corpus says %d, so the comparison says nothing of them", asked, corpus.OpenAsks)
	}
}
