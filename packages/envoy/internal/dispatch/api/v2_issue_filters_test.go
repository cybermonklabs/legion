package api

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseListIssuesV2PageSQL is the plain paged /api/v2 issue-list statement of main at 20f7ea15e309
// (internal/dispatch/api/issue_queries.go, listIssuesV2PageQuery) with the delivery-rank revision
// after last_seq (store.IssueRankRevisionOf("i.key")'s text) added, frozen as the negative control
// for TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead: it has no access.ProjectClause and
// therefore answers private-project issues to a non-member.
//
//go:embed testdata/listing-v2-main-20f7ea15-paged.sql
var baseListIssuesV2PageSQL string

// v2IssueListTestItem decodes one item of /api/v2/issues and /api/v2/projects/{key}/issues,
// asserting that last_event_id is always present (integer or null) beside model.IssueSummary.
type v2IssueListTestItem struct {
	model.IssueSummary
	LastEventID *int64 `json:"last_event_id"`
}

// v2IssueListTestPage decodes a /api/v2 issue list page with a nullable total.
type v2IssueListTestPage struct {
	Items  []v2IssueListTestItem `json:"items"`
	Total  *int                  `json:"total"`
	Limit  int                   `json:"limit"`
	Offset int                   `json:"offset"`
}

// decodeV2IssueListPage decodes resp into v2IssueListTestPage and verifies that every item carries
// the JSON member "last_event_id" explicitly (never omitted).
func decodeV2IssueListPage(t *testing.T, resp *httptest.ResponseRecorder) v2IssueListTestPage {
	t.Helper()
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
		Total json.RawMessage              `json:"total"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw v2 issue page: %v\nbody=%s", err, resp.Body.String())
	}
	for i, item := range raw.Items {
		if _, ok := item["last_event_id"]; !ok {
			t.Fatalf("v2 issue page item[%d] omits last_event_id: %s", i, resp.Body.String())
		}
	}
	return decodeBody[v2IssueListTestPage](t, resp)
}

// storedIssueMeta holds the stored columns of one issue needed to build an independent Go oracle.
type storedIssueMeta struct {
	Key         string
	Project     string
	Parent      *string
	Status      string
	Priority    *int16
	Rank        string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Labels      []string
	Route       *string
	ClosedAt    *time.Time
	LastEventID *int64
}

// loadStoredIssues reads every issue row from the database for the Go oracle.
func loadStoredIssues(t *testing.T, database *store.Store) map[string]storedIssueMeta {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `
		select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank, i.created_at,
		       i.updated_at, i.labels, i.route, i.closed_at,
		       (select max(e.id) from events e where e.issue_key = i.key) as max_event_id
		from issues i
	`)
	if err != nil {
		t.Fatalf("load stored issues: %v", err)
	}
	defer rows.Close()
	out := map[string]storedIssueMeta{}
	for rows.Next() {
		var m storedIssueMeta
		if err := rows.Scan(&m.Key, &m.Project, &m.Parent, &m.Status, &m.Priority, &m.Rank,
			&m.CreatedAt, &m.UpdatedAt, &m.Labels, &m.Route, &m.ClosedAt, &m.LastEventID); err != nil {
			t.Fatalf("scan stored issue: %v", err)
		}
		out[m.Key] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate stored issues: %v", err)
	}
	return out
}

// oracleSubtree computes every descendant of anchor up to refs.IssueDepthCap links in Go from
// stored parent pointers, excluding anchor itself.
func oracleSubtree(issues map[string]storedIssueMeta, anchor string) map[string]bool {
	return oracleReadableSubtree(issues, anchor, func(storedIssueMeta) bool { return true })
}

// oracleReadableSubtree is every issue below anchor, to refs.IssueDepthCap links, that the walk
// down the stored parent pointers reaches through issues sees keeps, excluding anchor itself: none
// where anchor names no issue or one sees rejects, and none at or below the first issue of a path
// that sees rejects.
func oracleReadableSubtree(issues map[string]storedIssueMeta, anchor string, sees func(storedIssueMeta) bool) map[string]bool {
	seen := map[string]bool{}
	if top, ok := issues[anchor]; !ok || !sees(top) {
		return seen
	}
	children := map[string][]string{}
	for k, m := range issues {
		if m.Parent != nil {
			children[*m.Parent] = append(children[*m.Parent], k)
		}
	}
	frontier := []string{anchor}
	for depth := 1; depth <= refs.IssueDepthCap && len(frontier) > 0; depth++ {
		var next []string
		for _, p := range frontier {
			for _, child := range children[p] {
				if child == anchor || seen[child] || !sees(issues[child]) {
					continue
				}
				seen[child] = true
				next = append(next, child)
			}
		}
		frontier = next
	}
	return seen
}

// oracleReadablePriority is the priority the issue key resolves to as a reader whom sees describes
// reads it, and the key of the issue it comes from, computed in Go from the stored rows (J1 of
// dispatch://INFRA-5793/spec#b-j-inherit with the cut rule): its own, from none; else that of the
// nearest issue above it, within refs.IssueDepthCap links, that holds one of its own; and none
// where the climb meets an issue sees rejects at or before that issue.
func oracleReadablePriority(issues map[string]storedIssueMeta, key string, sees func(storedIssueMeta) bool) (*int16, *string) {
	at, ok := issues[key]
	if !ok {
		return nil, nil
	}
	if at.Priority != nil {
		return at.Priority, nil
	}
	for depth := 1; depth <= refs.IssueDepthCap && at.Parent != nil; depth++ {
		parent, ok := issues[*at.Parent]
		if !ok || !sees(parent) {
			return nil, nil
		}
		if parent.Priority != nil {
			return parent.Priority, &parent.Key
		}
		at = parent
	}
	return nil, nil
}

// readerSees is what login may read as its browser reads it: access.Credential.Sees over the
// projects access.Resolve answers for that person, the private project of corpus being the one
// private one.
func readerSees(t *testing.T, database *store.Store, corpus issuelistseed.Corpus, login string) func(storedIssueMeta) bool {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), database.Pool, model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true})
	if err != nil {
		t.Fatalf("resolve %s: %v", login, err)
	}
	credential := access.Credential{PersonSees: viewer.Sees, Person: true, Browser: true}
	return func(m storedIssueMeta) bool { return credential.Sees(m.Project, m.Project == corpus.PrivateProject) }
}

// loadIssueBlockers reads every issue's blocked_by links: for each issue that has any, the keys
// that block it, in the order its listing answers them.
func loadIssueBlockers(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, array_agg(target_key order by target_key)
		from issue_links where kind = 'blocked_by' group by issue_key`)
	if err != nil {
		t.Fatalf("load the blocked_by links: %v", err)
	}
	defer rows.Close()
	blockers := map[string][]string{}
	for rows.Next() {
		var key string
		var targets []string
		if err := rows.Scan(&key, &targets); err != nil {
			t.Fatalf("scan a blocked_by link: %v", err)
		}
		blockers[key] = targets
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the blocked_by links: %v", err)
	}
	return blockers
}

// loadIssueAdvances reads, for each issue that states any, the live priorities its own newest
// `advances` tuple of each priority asserts, in byte order.
func loadIssueAdvances(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select t.from_id, array_agg(t.to_id order by t.to_id collate "C")
		from (
			select distinct on (from_id, to_id) from_id, to_id, asserted from priority_tuples
			where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority'
			order by from_id, to_id, seq desc
		) t
		join priority_nodes n on n.kind = 'priority' and n.id = t.to_id and n.state = 'live'
		where t.asserted
		group by t.from_id`)
	if err != nil {
		t.Fatalf("load the advances relations: %v", err)
	}
	defer rows.Close()
	stated := map[string][]string{}
	for rows.Next() {
		var key string
		var priorities []string
		if err := rows.Scan(&key, &priorities); err != nil {
			t.Fatalf("scan an advances relation: %v", err)
		}
		stated[key] = priorities
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the advances relations: %v", err)
	}
	return stated
}

// oracleReadableAdvances is what the issue key advances as a reader whom sees describes reads it,
// computed in Go from the stored relations (loadIssueAdvances): own, the priorities it states
// itself, and inherited, those an issue above it states, climbing at most refs.IssueDepthCap
// links and stopping at the first issue sees rejects, so nothing at or above that issue counts.
func oracleReadableAdvances(issues map[string]storedIssueMeta, stated map[string][]string, key string, sees func(storedIssueMeta) bool) (own, inherited map[string]bool) {
	own, inherited = map[string]bool{}, map[string]bool{}
	for _, id := range stated[key] {
		own[id] = true
	}
	at := issues[key]
	for depth := 1; depth <= refs.IssueDepthCap && at.Parent != nil; depth++ {
		parent, ok := issues[*at.Parent]
		if !ok || !sees(parent) {
			break
		}
		for _, id := range stated[parent.Key] {
			inherited[id] = true
		}
		at = parent
	}
	return own, inherited
}

// oracleAdvancesEntries are the `advances` entries of own and inherited as an item lists them: one
// per priority in byte order, an id held both ways marked own.
func oracleAdvancesEntries(own, inherited map[string]bool) []model.IssueAdvance {
	entries := []model.IssueAdvance{}
	for _, id := range slices.Sorted(maps.Keys(own)) {
		entries = append(entries, model.IssueAdvance{ID: id})
	}
	for id := range inherited {
		if !own[id] {
			entries = append(entries, model.IssueAdvance{ID: id, Inherited: true})
		}
	}
	slices.SortFunc(entries, func(a, b model.IssueAdvance) int { return strings.Compare(a.ID, b.ID) })
	return entries
}

// oracleMatchesAdvances is whether filter, one value of advances= (an id, none or any), or an id
// beside own=true where own says so, keeps an issue that advances own and inherited.
func oracleMatchesAdvances(filter string, ownOnly bool, own, inherited map[string]bool) bool {
	switch {
	case ownOnly:
		return own[filter] && !inherited[filter]
	case filter == "none":
		return len(own) == 0 && len(inherited) == 0
	case filter == "any":
		return len(own) > 0 || len(inherited) > 0
	}
	return own[filter] || inherited[filter]
}

// checkReadableFields fails t for each item whose fields that name or count another issue, or take
// a value from one, are not what the stored rows answer to a reader whom sees describes: parent,
// absent where sees rejects the parent, so the item reads as a root; resolved_priority and
// priority_from (oracleReadablePriority); advances (oracleReadableAdvances over stated); progress's
// children, counting only those sees keeps; and blocked_by, with needs its copy, listing only the
// blockers sees keeps.
func checkReadableFields(t *testing.T, label string, items []v2IssueListTestItem, issues map[string]storedIssueMeta, blockers, stated map[string][]string, sees func(storedIssueMeta) bool) {
	t.Helper()
	children := map[string][]storedIssueMeta{}
	for _, m := range issues {
		if m.Parent != nil {
			children[*m.Parent] = append(children[*m.Parent], m)
		}
	}
	text := func(value any) string {
		switch v := value.(type) {
		case *string:
			if v != nil {
				return *v
			}
		case *int:
			if v != nil {
				return strconv.Itoa(*v)
			}
		case *int16:
			if v != nil {
				return strconv.Itoa(int(*v))
			}
		}
		return "null"
	}
	for _, item := range items {
		stored := issues[item.Key]
		var parent *string
		if stored.Parent != nil && sees(issues[*stored.Parent]) {
			parent = stored.Parent
		}
		if text(item.Parent) != text(parent) {
			t.Errorf("%s: %s answers parent %s, want %s", label, item.Key, text(item.Parent), text(parent))
		}
		priority, from := oracleReadablePriority(issues, item.Key, sees)
		if text(item.ResolvedPriority) != text(priority) || text(item.PriorityFrom) != text(from) {
			t.Errorf("%s: %s answers resolved_priority %s from %s, want %s from %s",
				label, item.Key, text(item.ResolvedPriority), text(item.PriorityFrom), text(priority), text(from))
		}
		if want := oracleAdvancesEntries(oracleReadableAdvances(issues, stated, item.Key, sees)); !slices.Equal(item.Advances, want) {
			t.Errorf("%s: %s answers advances %+v, want %+v", label, item.Key, item.Advances, want)
		}
		var want model.ProgressCount
		for _, child := range children[item.Key] {
			if sees(child) {
				want.Total++
				if child.Status == "done" {
					want.Done++
				}
			}
		}
		got := model.ProgressCount{}
		if item.Progress.Children != nil {
			got = *item.Progress.Children
		}
		if got != want || (item.Progress.Children == nil) != (want.Total == 0) {
			t.Errorf("%s: %s answers progress.children %+v, want %+v (null for none)", label, item.Key, item.Progress.Children, want)
		}
		blockedBy := []string{}
		for _, blocker := range blockers[item.Key] {
			if sees(issues[blocker]) {
				blockedBy = append(blockedBy, blocker)
			}
		}
		if !slices.Equal(item.BlockedBy, blockedBy) || !slices.Equal(item.Needs, blockedBy) {
			t.Errorf("%s: %s answers blocked_by %v and needs %v, want %v", label, item.Key, item.BlockedBy, item.Needs, blockedBy)
		}
	}
}

// oracleCompareIssues orders two issues in Dispatch's canonical issueListOrder:
// lifecycle status, rank asc, created_at asc, key asc.
func oracleCompareIssues(a, b storedIssueMeta) int {
	statusRank := func(s string) int {
		if i := slices.Index(model.IssueStatuses, s); i >= 0 {
			return i
		}
		return len(model.IssueStatuses)
	}
	if ra, rb := statusRank(a.Status), statusRank(b.Status); ra != rb {
		return ra - rb
	}
	if a.Rank != b.Rank {
		if a.Rank < b.Rank {
			return -1
		}
		return 1
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Key, b.Key)
}

// oracleCompareRank orders two issues in the one board order (issuelist.SortRank): rank, then
// created_at, then key, the rank and the key in byte order.
func oracleCompareRank(a, b storedIssueMeta) int {
	if c := strings.Compare(a.Rank, b.Rank); c != 0 {
		return c
	}
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}

func oracleHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

// fetchAllV2IssuePages pages through target (which must not set limit/offset) at pageSize and
// verifies every page's total matches, no item is repeated, and returns the joined items and total.
func fetchAllV2IssuePages(
	t *testing.T,
	send func(target string) *httptest.ResponseRecorder,
	baseTarget string,
	pageSize int,
) ([]v2IssueListTestItem, int) {
	t.Helper()
	var all []v2IssueListTestItem
	seen := map[string]bool{}
	wantTotal := -1
	for offset := 0; ; offset += pageSize {
		target := withQuery(baseTarget, fmt.Sprintf("limit=%d&offset=%d", pageSize, offset))
		resp := send(target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		p := decodeV2IssueListPage(t, resp)
		if p.Total == nil {
			t.Fatalf("GET %s: total is null, want integer count", target)
		}
		if wantTotal < 0 {
			wantTotal = *p.Total
		} else if *p.Total != wantTotal {
			t.Fatalf("GET %s: total changed across pages: got %d, want %d", target, *p.Total, wantTotal)
		}
		for _, item := range p.Items {
			if seen[item.Key] {
				t.Fatalf("GET %s: duplicate item %s across pages", target, item.Key)
			}
			seen[item.Key] = true
			all = append(all, item)
		}
		if len(p.Items) < pageSize {
			break
		}
	}
	if len(all) != wantTotal {
		t.Fatalf("GET %s: joined %d items across pages, total=%d", baseTarget, len(all), wantTotal)
	}
	return all, wantTotal
}

// newFakeListenerServer stands up an HTTP test server backed by roster for route_status tests.
func newFakeListenerServer(t *testing.T, roster *fakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.lookups.Add(1)
		if roster.down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.refilling.Load() {
			answerListRefilling(w, "7")
			return
		}
		roster.mu.Lock()
		rows := make([]map[string]any, 0, len(roster.sessions))
		for id, roles := range roster.sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead verifies `ancestor=` on
// both /api/v2 issue-list routes over issuelistseed.AccessTree, as a member of private project PB
// and as a non-member, including paging, depth cap (32nd link kept, 33rd excluded), cross-project
// walk, combined filters, route_status with a live roster, and reparent exclusion. The oracle walks
// down the stored parents in Go only through issues the reader may read (access.Credential.Sees),
// and every item's parent, priority, progress and blockers are held to what the reader may read
// (checkReadableFields).
//
// The hidden middle, g2 of PA under c3 of PB under p of PA: the non-member gets no g2 under
// ancestor=p and gets g2 with no parent from the plain list and from key=g2, while the member gets
// g2 under ancestor=p with parent c3; parent=c3 and ancestor=c3 answer the non-member as a key of
// no issue does and the member c3's children and subtree. No row names or counts c3 to the
// non-member: p's progress, the blocked_by and needs of an issue blocked by c3 alone and of one
// blocked by c3 and two issues of PA, and g2's resolved_priority and priority_from, which it takes
// from c3. priority= of c3's level and priority=none read g2 as each reader reads it, on the plain
// list, with key=g2 and with changed_after below g2's change, and for the member under ancestor=p;
// so do they h1 under g2, under ancestor=g2. The chain q → d4 → e5 → f6, d4 of PB and only q with a
// priority of its own: e5 answers the member q's priority from q, and the non-member no parent and
// no priority, on the plain list, with key=e5, with changed_after and for the member under
// ancestor=q; f6 under ancestor=e5 answers the same to both readers.
//
// The same cut holds for inherited advances, each item's entries held to oracleReadableAdvances: p
// and q state access-01 and d4 states access-03, so g2 and e5 answer the member those entries,
// inherited, and advances= of them answers g2 and e5 to the member, and advances=none to the
// non-member, on the same texts; h1 and f6 answer as g2 and e5 do. g3 of PA under c3 holds a
// priority of its own and states access-02, and h3 under it answers both readers g3's priority and
// access-02, the member access-01 too, and advances=none neither. The restating child under d4
// states access-01, which advances=access-01&own=true answers to the non-member alone.
//
// It runs twice, over two databases: one whose fills of priority_members and issue_resolved read
// not done and one whose fills read done, where the plain list's priority= and advances= send the
// stored texts (plain_stored_counted_keys, and plain_stored_keys and plain_stored_count under
// parent=). Each reads the same oracle, so the two answer the same: the member, who sees both
// projects, reads the stored tables, and the non-member, who sees every project but PB, reads them
// less each row a hidden issue cuts.
//
// Base verdict: fails at the base commit (ancestor is 400 QUERY_KEY_UNKNOWN and no access clause).
// At #6938's head 121f2e14 the hidden-middle rows fail: the non-member gets g2 under ancestor=p
// with parent c3, p's progress counts c3, and g2 answers the priority it inherits from c3; and the
// advances rows fail: the non-member gets g2's and e5's access-01 entries and advances=access-01
// answers them. A build that serves the stored tables to every reader fails the run with the fills
// done: the non-member gets g2 and e5 under advances=access-01 and g2 under priority= of c3's level.
func TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead(t *testing.T) {
	t.Parallel()
	for _, filled := range []bool{false, true} {
		t.Run(fmt.Sprintf("with the fills done %t", filled), func(t *testing.T) {
			t.Parallel()
			ancestorFilterAnswersWhatTheReaderMayRead(t, filled)
		})
	}
}

// ancestorFilterAnswersWhatTheReaderMayRead is TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead
// over a database of its own whose fills read done where filled is set (recordV2ChainFills).
func ancestorFilterAnswersWhatTheReaderMayRead(t *testing.T, filled bool) {
	ctx := t.Context()
	roster := &fakeRoster{}
	handler, database := routeStatusServer(t, roster)

	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	recordV2ChainFills(t, database, filled)

	// Insert a 33rd link directly below ChainEnd (depth 33 below ChainTop) via SQL so the depth
	// cap boundary is actively proven: ChainEnd (depth 32) is answered and the 33rd link is not.
	const link33 = "PA-99933"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ($1, 'PA', 99933, 'Link 33 past depth cap', 'todo', $2, '{"kind":"user","id":"person-0"}', 'z')
	`, link33, corpus.ChainEnd); err != nil {
		t.Fatalf("insert 33rd chain link: %v", err)
	}

	sees := map[string]func(storedIssueMeta) bool{
		corpus.Member:   readerSees(t, database, corpus, corpus.Member),
		corpus.Outsider: readerSees(t, database, corpus, corpus.Outsider),
	}

	// Ensure two open PA descendants under Root that both readers reach carry distinct routes:
	// one live, one no_holder.
	issues := loadStoredIssues(t, database)
	rootSubtree := oracleReadableSubtree(issues, corpus.Root, sees[corpus.Outsider])
	var liveRouteIssue, noHolderRouteIssue string
	var sampleStatus, sampleLabel string
	for _, k := range slices.Sorted(maps.Keys(rootSubtree)) {
		m := issues[k]
		if m.Project == corpus.PublicProject && m.ClosedAt == nil {
			if liveRouteIssue == "" {
				liveRouteIssue = k
			} else if noHolderRouteIssue == "" {
				noHolderRouteIssue = k
			}
			if sampleStatus == "" {
				sampleStatus = m.Status
			}
			if sampleLabel == "" && len(m.Labels) > 0 {
				sampleLabel = m.Labels[0]
			}
		}
	}
	if liveRouteIssue == "" || noHolderRouteIssue == "" {
		t.Fatalf("AccessTree did not provide two open PA descendants under %s that the outsider reaches", corpus.Root)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:v2-test-live' where key = $1`, liveRouteIssue); err != nil {
		t.Fatalf("set live route on %s: %v", liveRouteIssue, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:v2-test-dead' where key = $1`, noHolderRouteIssue); err != nil {
		t.Fatalf("set dead route on %s: %v", noHolderRouteIssue, err)
	}
	roster.set("ses_v2_live_holder", "v2-test-live")

	// Reload oracle after fixture adjustments.
	issues = loadStoredIssues(t, database)
	blockers := loadIssueBlockers(t, database)
	stated := loadIssueAdvances(t, database)

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}

	// checkOracle verifies that joined pages of 50 match the Go oracle in exact membership, order,
	// total, absence of anchor and last_event_id, and that each item's fields that name or count
	// another issue hold only what login may read.
	checkOracle := func(t *testing.T, label, login, baseTarget, anchor string, filterFn func(storedIssueMeta) bool) []v2IssueListTestItem {
		t.Helper()
		sub := oracleReadableSubtree(issues, anchor, sees[login])
		var want []storedIssueMeta
		for k := range sub {
			m := issues[k]
			if filterFn != nil && !filterFn(m) {
				continue
			}
			want = append(want, m)
		}
		slices.SortFunc(want, oracleCompareIssues)

		got, total := fetchAllV2IssuePages(t, asBrowser(login), baseTarget, 50)
		if total != len(want) {
			t.Fatalf("%s (%s): total=%d, want %d", label, login, total, len(want))
		}
		for i, item := range got {
			if item.Key == anchor {
				t.Fatalf("%s (%s): anchor %s appeared in results", label, login, anchor)
			}
			if item.Key != want[i].Key {
				t.Fatalf("%s (%s): item[%d].Key=%s, want %s (got %d items, want %d)", label, login, i, item.Key, want[i].Key, len(got), len(want))
			}
			switch {
			case want[i].LastEventID == nil && item.LastEventID != nil:
				t.Errorf("%s (%s): item %s last_event_id=%d, want null", label, login, item.Key, *item.LastEventID)
			case want[i].LastEventID != nil && (item.LastEventID == nil || *item.LastEventID != *want[i].LastEventID):
				t.Errorf("%s (%s): item %s last_event_id=%v, want %d", label, login, item.Key, item.LastEventID, *want[i].LastEventID)
			}
		}
		checkReadableFields(t, label+" ("+login+")", got, issues, blockers, stated, sees[login])
		return got
	}
	find := func(items []v2IssueListTestItem, key string) (v2IssueListTestItem, bool) {
		at := slices.IndexFunc(items, func(item v2IssueListTestItem) bool { return item.Key == key })
		if at < 0 {
			return v2IssueListTestItem{}, false
		}
		return items[at], true
	}
	// readWhole reads every page of target as login, by changed_after from cursor where cursor is
	// at or above 0 and by offset otherwise, and holds each item's fields to what login may read.
	readWhole := func(t *testing.T, label, login, target string, cursor int64) []v2IssueListTestItem {
		t.Helper()
		var items []v2IssueListTestItem
		if cursor >= 0 {
			items, _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
				return decodeChangedAfterPage(t, asBrowser(login)(target))
			}, withQuery(target, "limit=250"), cursor)
		} else {
			items, _ = fetchAllV2IssuePages(t, asBrowser(login), target, 250)
		}
		checkReadableFields(t, label+" ("+login+")", items, issues, blockers, stated, sees[login])
		return items
	}
	priorityOf := func(key string) string {
		priority := issues[key].Priority
		if priority == nil {
			t.Fatalf("%s holds no priority of its own, which the corpus says it does", key)
		}
		return strconv.Itoa(int(*priority))
	}
	before := func(key string) int64 {
		last := issues[key].LastEventID
		if last == nil {
			t.Fatalf("%s has no event to read changed_after below", key)
		}
		return *last - 1
	}
	// requirePriorityFilters holds priority=level and priority=none on each text to answering key
	// exactly where login reads key's priority as level, and where it reads none.
	type priorityText struct {
		name, target string
		cursor       int64
	}
	requirePriorityFilters := func(t *testing.T, login, key, level string, texts []priorityText) {
		t.Helper()
		priority, _ := oracleReadablePriority(issues, key, sees[login])
		for _, text := range texts {
			for _, filter := range []string{level, "none"} {
				want := priority == nil && filter == "none" || priority != nil && strconv.Itoa(int(*priority)) == filter
				label := text.name + " with priority=" + filter
				_, got := find(readWhole(t, label, login, withQuery(text.target, "priority="+filter), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it reads %s's resolved_priority as %v)", label, login, key, got, want, key, priority)
				}
			}
		}
	}
	// requireAdvancesFilters holds advances= of each of filters (an id, or none), and own=true
	// beside an id where ownOnly says so, on each text to answering key exactly where what login
	// reads key to advance matches it (oracleReadableAdvances, oracleMatchesAdvances).
	requireAdvancesFilters := func(t *testing.T, login, key string, ownOnly bool, filters []string, texts []priorityText) {
		t.Helper()
		own, inherited := oracleReadableAdvances(issues, stated, key, sees[login])
		for _, text := range texts {
			for _, filter := range filters {
				query := "advances=" + filter
				if ownOnly {
					query += "&own=true"
				}
				want := oracleMatchesAdvances(filter, ownOnly, own, inherited)
				label := text.name + " with " + query
				_, got := find(readWhole(t, label, login, withQuery(text.target, query), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it reads %s to advance %v and inherit %v)", label, login, key, got, want, key, own, inherited)
				}
			}
		}
	}
	// requireEntries holds key's advances entries, as login reads them on target, to want, each
	// written id:inherited.
	requireEntries := func(t *testing.T, label, login, target, key string, want ...string) {
		t.Helper()
		item, found := find(readWhole(t, label, login, target, -1), key)
		got := make([]string, len(item.Advances))
		for i, entry := range item.Advances {
			got[i] = entry.ID + ":" + strconv.FormatBool(entry.Inherited)
		}
		if !found || !slices.Equal(got, want) {
			t.Errorf("%s as %s: %s found %v with advances %v, want %v", label, login, key, found, got, want)
		}
	}

	readers := []struct{ name, login string }{
		{"member", corpus.Member},
		{"outsider", corpus.Outsider},
	}
	routes := []struct {
		name, path string
		keep       func(storedIssueMeta) bool
	}{
		{"every project", "/api/v2/issues", nil},
		{"project PA", "/api/v2/projects/" + corpus.PublicProject + "/issues", func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject }},
	}

	for _, reader := range readers {
		member := reader.login == corpus.Member
		t.Run("root/"+reader.name, func(t *testing.T) {
			checkOracle(t, "all-projects root", reader.login, "/api/v2/issues?ancestor="+corpus.Root, corpus.Root, nil)
			checkOracle(t, "project PA root", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
				func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
		})

		t.Run("three-below-root/"+reader.name, func(t *testing.T) {
			checkOracle(t, "all-projects 3-below", reader.login, "/api/v2/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot, nil)
			checkOracle(t, "project PA 3-below", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot,
				func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
		})

		t.Run("leaf/"+reader.name, func(t *testing.T) {
			for _, route := range []string{"/api/v2/issues?ancestor=" + corpus.Leaf, "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.Leaf} {
				got := checkOracle(t, "leaf "+route, reader.login, route, corpus.Leaf, nil)
				if len(got) != 0 {
					t.Fatalf("%s (%s): leaf returned %d items, want 0", route, reader.name, len(got))
				}
			}
		})

		t.Run("missing-key/"+reader.name, func(t *testing.T) {
			for _, route := range []string{"/api/v2/issues?ancestor=NOPE-999", "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=NOPE-999"} {
				got := checkOracle(t, "missing "+route, reader.login, route, "NOPE-999", nil)
				if len(got) != 0 {
					t.Fatalf("%s (%s): missing key returned %d items, want 0", route, reader.name, len(got))
				}
			}
		})

		t.Run("hidden-middle/"+reader.name, func(t *testing.T) {
			for _, route := range routes {
				got := checkOracle(t, route.name+" ancestor of the hidden middle's parent", reader.login,
					route.path+"?ancestor="+corpus.AboveHidden, corpus.AboveHidden, route.keep)
				g2, found := find(got, corpus.VisibleChild)
				switch {
				case member && (!found || g2.Parent == nil || *g2.Parent != corpus.HiddenMiddle):
					t.Errorf("%s ancestor=%s as the member: %s found %v with parent %v, want it under %s", route.name, corpus.AboveHidden, corpus.VisibleChild, found, g2.Parent, corpus.HiddenMiddle)
				case !member && found:
					t.Errorf("%s ancestor=%s as the outsider answered %s, which hangs under the hidden %s", route.name, corpus.AboveHidden, corpus.VisibleChild, corpus.HiddenMiddle)
				}

				for _, target := range []string{route.path, route.path + "?key=" + corpus.VisibleChild} {
					g2, found := find(readWhole(t, target, reader.login, target, -1), corpus.VisibleChild)
					if !found {
						t.Fatalf("%s as %s did not answer %s", target, reader.name, corpus.VisibleChild)
					}
					if !member && g2.Parent != nil {
						t.Errorf("%s as the outsider answered %s with parent %s, which it may not read", target, corpus.VisibleChild, *g2.Parent)
					}
				}

				for _, filter := range []string{"parent", "ancestor"} {
					hidden := asBrowser(reader.login)(route.path + "?" + filter + "=" + corpus.HiddenMiddle)
					missing := asBrowser(reader.login)(route.path + "?" + filter + "=NOPE-999")
					page := decodeV2IssueListPage(t, hidden)
					if !member {
						if page.Total == nil || *page.Total != 0 || len(page.Items) != 0 || hidden.Body.String() != missing.Body.String() {
							t.Errorf("%s %s=%s as the outsider answered %s, want what %s=NOPE-999 answers: %s",
								route.name, filter, corpus.HiddenMiddle, hidden.Body.String(), filter, missing.Body.String())
						}
						continue
					}
					if _, found := find(page.Items, corpus.VisibleChild); !found {
						t.Errorf("%s %s=%s as the member did not answer %s", route.name, filter, corpus.HiddenMiddle, corpus.VisibleChild)
					}
				}
				if member {
					checkOracle(t, route.name+" ancestor of the hidden middle", reader.login, route.path+"?ancestor="+corpus.HiddenMiddle, corpus.HiddenMiddle, route.keep)
				}
			}
		})

		t.Run("no-row-names-or-counts-the-hidden-middle/"+reader.name, func(t *testing.T) {
			for _, route := range routes {
				keys := url.Values{"key": {corpus.AboveHidden, corpus.VisibleChild, corpus.BlockedByHidden, corpus.BlockedThrice}}.Encode()
				items := readWhole(t, route.name+" key= of the rows beside the hidden middle", reader.login, route.path+"?"+keys, -1)
				byKey := map[string]v2IssueListTestItem{}
				for _, item := range items {
					byKey[item.Key] = item
				}
				if len(byKey) != 4 {
					t.Fatalf("%s key=%s as %s answered %d issues, want 4", route.name, keys, reader.name, len(byKey))
				}
				// The member reads one more child of AboveHidden than the outsider: the hidden middle.
				children := 0
				for _, m := range issues {
					if m.Parent != nil && *m.Parent == corpus.AboveHidden && m.Project != corpus.PrivateProject {
						children++
					}
				}
				counted := 0
				if progress := byKey[corpus.AboveHidden].Progress.Children; progress != nil {
					counted = progress.Total
				}
				wantBlocked, wantThrice := []string{}, slices.Sorted(slices.Values([]string{corpus.AboveHidden, corpus.PriorityTop}))
				wantPriority, wantFrom := "null", "null"
				if member {
					children++
					wantBlocked = []string{corpus.HiddenMiddle}
					wantThrice = slices.Sorted(slices.Values([]string{corpus.HiddenMiddle, corpus.AboveHidden, corpus.PriorityTop}))
					wantPriority, wantFrom = priorityOf(corpus.HiddenMiddle), corpus.HiddenMiddle
				}
				if counted != children {
					t.Errorf("%s as %s: %s counts %d children, want %d", route.name, reader.name, corpus.AboveHidden, counted, children)
				}
				for _, blocked := range []struct {
					key  string
					want []string
				}{{corpus.BlockedByHidden, wantBlocked}, {corpus.BlockedThrice, wantThrice}} {
					item := byKey[blocked.key]
					if !slices.Equal(slices.Sorted(slices.Values(item.BlockedBy)), blocked.want) || !slices.Equal(slices.Sorted(slices.Values(item.Needs)), blocked.want) {
						t.Errorf("%s as %s: %s answers blocked_by %v and needs %v, want %v", route.name, reader.name, blocked.key, item.BlockedBy, item.Needs, blocked.want)
					}
				}
				g2 := byKey[corpus.VisibleChild]
				gotPriority, gotFrom := "null", "null"
				if g2.ResolvedPriority != nil {
					gotPriority = strconv.Itoa(*g2.ResolvedPriority)
				}
				if g2.PriorityFrom != nil {
					gotFrom = *g2.PriorityFrom
				}
				if gotPriority != wantPriority || gotFrom != wantFrom {
					t.Errorf("%s as %s: %s answers resolved_priority %s from %s, want %s from %s", route.name, reader.name, corpus.VisibleChild, gotPriority, gotFrom, wantPriority, wantFrom)
				}
			}
		})

		t.Run("priority-through-the-hidden-middle/"+reader.name, func(t *testing.T) {
			level := priorityOf(corpus.HiddenMiddle)
			for _, route := range routes {
				texts := []priorityText{
					{route.name + " plain list", route.path, -1},
					{route.name + " key=" + corpus.VisibleChild, route.path + "?key=" + corpus.VisibleChild, -1},
					{route.name + " changed_after below " + corpus.VisibleChild, route.path, before(corpus.VisibleChild)},
				}
				if member {
					texts = append(texts, priorityText{route.name + " ancestor=" + corpus.AboveHidden, route.path + "?ancestor=" + corpus.AboveHidden, -1})
				}
				requirePriorityFilters(t, reader.login, corpus.VisibleChild, level, texts)
				requirePriorityFilters(t, reader.login, corpus.VisibleGrandchild, level, []priorityText{
					{route.name + " ancestor=" + corpus.VisibleChild, route.path + "?ancestor=" + corpus.VisibleChild, -1},
				})
				h1, found := find(checkOracle(t, route.name+" ancestor of the visible child", reader.login,
					route.path+"?ancestor="+corpus.VisibleChild, corpus.VisibleChild, route.keep), corpus.VisibleGrandchild)
				if !found || (!member && (h1.ResolvedPriority != nil || h1.PriorityFrom != nil)) {
					t.Errorf("%s ancestor=%s as %s: %s found %v, resolved_priority %v from %v", route.name, corpus.VisibleChild, reader.name, corpus.VisibleGrandchild, found, h1.ResolvedPriority, h1.PriorityFrom)
				}
			}
		})

		t.Run("priority-past-the-hidden-link/"+reader.name, func(t *testing.T) {
			level := priorityOf(corpus.PriorityTop)
			for _, route := range routes {
				texts := []priorityText{
					{route.name + " plain list", route.path, -1},
					{route.name + " key=" + corpus.BelowHiddenLink, route.path + "?key=" + corpus.BelowHiddenLink, -1},
					{route.name + " changed_after below " + corpus.BelowHiddenLink, route.path, before(corpus.BelowHiddenLink)},
				}
				if member {
					texts = append(texts, priorityText{route.name + " ancestor=" + corpus.PriorityTop, route.path + "?ancestor=" + corpus.PriorityTop, -1})
				}
				requirePriorityFilters(t, reader.login, corpus.BelowHiddenLink, level, texts)
				requirePriorityFilters(t, reader.login, corpus.UnderBelowHiddenLink, level, []priorityText{
					{route.name + " ancestor=" + corpus.BelowHiddenLink, route.path + "?ancestor=" + corpus.BelowHiddenLink, -1},
				})
				if !member {
					levels := route.path + "?key=" + corpus.BelowHiddenLink + "&priority=0&priority=1&priority=2&priority=3"
					if _, found := find(readWhole(t, route.name+" every level", reader.login, levels, -1), corpus.BelowHiddenLink); found {
						t.Errorf("%s as the outsider answered %s under a priority level, which it reads as none", route.name, corpus.BelowHiddenLink)
					}
				}
				e5, found := find(readWhole(t, route.name+" key="+corpus.BelowHiddenLink, reader.login, route.path+"?key="+corpus.BelowHiddenLink, -1), corpus.BelowHiddenLink)
				wantParent, wantFrom := "", ""
				if member {
					wantParent, wantFrom = corpus.HiddenLink, corpus.PriorityTop
				}
				gotParent, gotFrom := "", ""
				if e5.Parent != nil {
					gotParent = *e5.Parent
				}
				if e5.PriorityFrom != nil {
					gotFrom = *e5.PriorityFrom
				}
				if !found || gotParent != wantParent || gotFrom != wantFrom {
					t.Errorf("%s key=%s as %s: found %v with parent %q, priority_from %q, want parent %q and priority_from %q",
						route.name, corpus.BelowHiddenLink, reader.name, found, gotParent, gotFrom, wantParent, wantFrom)
				}
				checkOracle(t, route.name+" ancestor of the link below the hidden one", reader.login,
					route.path+"?ancestor="+corpus.BelowHiddenLink, corpus.BelowHiddenLink, route.keep)
			}
		})

		// p and q each state access-01, which g2 under the hidden c3 and e5 under the hidden d4,
		// stating none, inherit through PB, and d4 states access-03, which e5 inherits from PB
		// itself: the member reads them inherited, under ancestor=p and ancestor=q too, and the
		// outsider reads no entry of them and advances=none answers g2 and e5. h1 under g2 and f6
		// under e5 answer each reader as g2 and e5 do, under ancestor=g2 and ancestor=e5. The
		// restating child under d4 states access-01 itself: the member reads q's copy above it and
		// the outsider does not, so advances=access-01&own=true answers it to the outsider alone.
		t.Run("advances-through-a-hidden-issue/"+reader.name, func(t *testing.T) {
			for _, route := range routes {
				for _, row := range []struct {
					key, anchor, below string
					entries, filters   []string
				}{
					{corpus.VisibleChild, corpus.AboveHidden, corpus.VisibleGrandchild, []string{"access-01:true"}, []string{"access-01", "none"}},
					{corpus.BelowHiddenLink, corpus.PriorityTop, corpus.UnderBelowHiddenLink, []string{"access-01:true", "access-03:true"}, []string{"access-01", "access-03", "none"}},
				} {
					want := []string{}
					if member {
						want = row.entries
					}
					texts := []priorityText{
						{route.name + " plain list", route.path, -1},
						{route.name + " key=" + row.key, route.path + "?key=" + row.key, -1},
						{route.name + " changed_after below " + row.key, route.path, before(row.key)},
					}
					if member {
						texts = append(texts, priorityText{route.name + " ancestor=" + row.anchor, route.path + "?ancestor=" + row.anchor, -1})
					}
					requireAdvancesFilters(t, reader.login, row.key, false, row.filters, texts)
					requireEntries(t, route.name+" key="+row.key, reader.login, route.path+"?key="+row.key, row.key, want...)
					under := []priorityText{{route.name + " ancestor=" + row.key, route.path + "?ancestor=" + row.key, -1}}
					requireAdvancesFilters(t, reader.login, row.below, false, row.filters, under)
					requireEntries(t, under[0].name, reader.login, under[0].target, row.below, want...)
				}
				texts := []priorityText{
					{route.name + " plain list", route.path, -1},
					{route.name + " key=" + corpus.RestatingChild, route.path + "?key=" + corpus.RestatingChild, -1},
					{route.name + " changed_after below " + corpus.RestatingChild, route.path, before(corpus.RestatingChild)},
				}
				if member {
					texts = append(texts, priorityText{route.name + " ancestor=" + corpus.PriorityTop, route.path + "?ancestor=" + corpus.PriorityTop, -1})
				}
				own, inherited := oracleReadableAdvances(issues, stated, corpus.RestatingChild, sees[reader.login])
				if originates := oracleMatchesAdvances("access-01", true, own, inherited); originates == member {
					t.Fatalf("the oracle reads %s to originate access-01 for the %s: %v, which the corpus does not say", corpus.RestatingChild, reader.name, originates)
				}
				requireAdvancesFilters(t, reader.login, corpus.RestatingChild, true, []string{"access-01"}, texts)
			}
		})

		// g3, of PA under the hidden c3, holds a priority of its own and states access-02; h3 below
		// it holds neither. Both readers read h3's priority from g3 and access-02 inherited from it,
		// the entries and the priority of a readable issue below the first hidden one, and only the
		// member reads access-01, which p states above c3.
		t.Run("stated-below-a-hidden-issue/"+reader.name, func(t *testing.T) {
			want := []string{"access-02:true"}
			if member {
				want = []string{"access-01:true", "access-02:true"}
			}
			level := priorityOf(corpus.StatingChild)
			for _, route := range routes {
				texts := []priorityText{
					{route.name + " plain list", route.path, -1},
					{route.name + " key=" + corpus.BelowStatingChild, route.path + "?key=" + corpus.BelowStatingChild, -1},
					{route.name + " ancestor=" + corpus.StatingChild, route.path + "?ancestor=" + corpus.StatingChild, -1},
				}
				for _, text := range texts {
					requireEntries(t, text.name, reader.login, text.target, corpus.BelowStatingChild, want...)
					h3, _ := find(readWhole(t, text.name, reader.login, text.target, -1), corpus.BelowStatingChild)
					if h3.ResolvedPriority == nil || strconv.Itoa(*h3.ResolvedPriority) != level || h3.PriorityFrom == nil || *h3.PriorityFrom != corpus.StatingChild {
						t.Errorf("%s as %s: %s answers resolved_priority %v from %v, want %s from %s",
							text.name, reader.name, corpus.BelowStatingChild, h3.ResolvedPriority, h3.PriorityFrom, level, corpus.StatingChild)
					}
				}
				requireAdvancesFilters(t, reader.login, corpus.BelowStatingChild, false, []string{"access-01", "access-02", "none"}, texts)
				requirePriorityFilters(t, reader.login, corpus.BelowStatingChild, level, texts)
			}
		})

		t.Run("cross-project-through-PB-on-PA-route/"+reader.name, func(t *testing.T) {
			got := checkOracle(t, "PA route through PB", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
				func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
			if _, found := find(got, corpus.VisibleChild); found != member {
				t.Fatalf("%s: PA route ancestor=%s answered PA child %s under PB parent %s: %v, want %v",
					reader.name, corpus.Root, corpus.VisibleChild, corpus.HiddenMiddle, found, member)
			}
		})

		t.Run("depth-cap-32/"+reader.name, func(t *testing.T) {
			got := checkOracle(t, "chain cap", reader.login, "/api/v2/issues?ancestor="+corpus.ChainTop, corpus.ChainTop, nil)
			if !slices.ContainsFunc(got, func(it v2IssueListTestItem) bool { return it.Key == corpus.ChainEnd }) {
				t.Fatalf("%s: 32nd link %s missing from ancestor=%s", reader.name, corpus.ChainEnd, corpus.ChainTop)
			}
			if slices.ContainsFunc(got, func(it v2IssueListTestItem) bool { return it.Key == link33 }) {
				t.Fatalf("%s: 33rd link %s must not be answered by ancestor=%s", reader.name, link33, corpus.ChainTop)
			}
		})

		t.Run("combined-filters/"+reader.name, func(t *testing.T) {
			checkOracle(t, "status", reader.login,
				"/api/v2/issues?ancestor="+corpus.Root+"&status="+url.QueryEscape(sampleStatus),
				corpus.Root, func(m storedIssueMeta) bool { return m.Status == sampleStatus })
			if sampleLabel != "" {
				checkOracle(t, "label", reader.login,
					"/api/v2/issues?ancestor="+corpus.Root+"&label="+url.QueryEscape(sampleLabel),
					corpus.Root, func(m storedIssueMeta) bool { return oracleHasLabel(m.Labels, sampleLabel) })
			}
			checkOracle(t, "priority=1", reader.login,
				"/api/v2/issues?ancestor="+corpus.Root+"&priority=1",
				corpus.Root, func(m storedIssueMeta) bool {
					p, _ := oracleReadablePriority(issues, m.Key, sees[reader.login])
					return p != nil && *p == 1
				})
			// key= intersection: mix descendants (PA & PB) with a non-descendant (ChainTop) and missing key.
			q := url.Values{
				"ancestor": {corpus.Root},
				"key":      {corpus.VisibleChild, corpus.HiddenMiddle, corpus.ChainTop, "NOPE-999"},
			}
			wantKeys := map[string]bool{corpus.VisibleChild: true, corpus.HiddenMiddle: true}
			checkOracle(t, "ancestor+key", reader.login, "/api/v2/issues?"+q.Encode(), corpus.Root,
				func(m storedIssueMeta) bool { return wantKeys[m.Key] })
		})

		t.Run("route_status/"+reader.name, func(t *testing.T) {
			gotLive, totalLive := fetchAllV2IssuePages(t, asBrowser(reader.login),
				"/api/v2/issues?ancestor="+corpus.Root+"&route_status=live", 50)
			if totalLive != 1 || len(gotLive) != 1 || gotLive[0].Key != liveRouteIssue {
				t.Fatalf("%s: ancestor+route_status=live got %d (total=%d), want [%s]", reader.name, len(gotLive), totalLive, liveRouteIssue)
			}
			gotDead, totalDead := fetchAllV2IssuePages(t, asBrowser(reader.login),
				"/api/v2/issues?ancestor="+corpus.Root+"&route_status=no_holder", 1)
			if !slices.ContainsFunc(gotDead, func(it v2IssueListTestItem) bool { return it.Key == noHolderRouteIssue }) {
				t.Fatalf("%s: ancestor+route_status=no_holder (total=%d) missed %s", reader.name, totalDead, noHolderRouteIssue)
			}
			if slices.ContainsFunc(gotDead, func(it v2IssueListTestItem) bool { return it.Key == liveRouteIssue }) {
				t.Fatalf("%s: ancestor+route_status=no_holder included live issue %s", reader.name, liveRouteIssue)
			}
			checkReadableFields(t, "route_status ("+reader.login+")", slices.Concat(gotLive, gotDead), issues, blockers, stated, sees[reader.login])
		})
	}

	// Negative control (c-filters): reparent a branch out of ThreeBelowRoot and verify it is no
	// longer answered under ThreeBelowRoot.
	t.Run("reparent-moves-branch-out", func(t *testing.T) {
		var movedChild string
		for _, k := range slices.Sorted(maps.Keys(issues)) {
			m := issues[k]
			if m.Parent != nil && *m.Parent == corpus.ThreeBelowRoot && m.Project == corpus.PublicProject && m.ClosedAt == nil {
				movedChild = k
				break
			}
		}
		if movedChild == "" {
			// Create an open child + grandchild under ThreeBelowRoot so the reparent moves a branch.
			cResp := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch to move out", "parent": corpus.ThreeBelowRoot, "force": true}, corpus.Owner)
			if cResp.Code != http.StatusCreated {
				t.Fatalf("create branch child: status=%d body=%s", cResp.Code, cResp.Body.String())
			}
			movedChild = decodeBody[model.Issue](t, cResp).Key
			gResp := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch grandchild", "parent": movedChild, "force": true}, corpus.Owner)
			if gResp.Code != http.StatusCreated {
				t.Fatalf("create branch grandchild: status=%d body=%s", gResp.Code, gResp.Body.String())
			}
			issues = loadStoredIssues(t, database)
		}
		branch := oracleSubtree(issues, movedChild)
		branch[movedChild] = true
		patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+movedChild,
			map[string]any{"parent": nil}, corpus.Owner)
		if patch.Code != http.StatusOK {
			t.Fatalf("reparent %s to root: status=%d body=%s", movedChild, patch.Code, patch.Body.String())
		}
		issues = loadStoredIssues(t, database)
		got := checkOracle(t, "after reparent", corpus.Member, "/api/v2/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot, nil)
		for _, item := range got {
			if branch[item.Key] {
				t.Errorf("moved branch issue %s still answered under %s after reparent", item.Key, corpus.ThreeBelowRoot)
			}
		}
	})
}

// TestTheKeyFilterAnswersExactlyTheReadableIssuesItNames verifies `key=`, repeated, on both
// /api/v2 issue-list routes over issuelistseed.AccessTree: readable subset in list order, deduplication,
// 250-key bound (250 accepted, 251 distinct and 251 duplicate refused 400 INVALID_QUERY naming 250),
// missing/unreadable keys yielding empty list (never whole list), intersection with `ref=`, and paging.
//
// Base verdict: fails at the base commit (key is 400 QUERY_KEY_UNKNOWN and no access clause).
func TestTheKeyFilterAnswersExactlyTheReadableIssuesItNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := newTestServer(t, testServerOptions{})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	issues := loadStoredIssues(t, database)

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}

	buildKeyQuery := func(keys []string, extra ...[2]string) string {
		q := url.Values{}
		for _, k := range keys {
			q.Add("key", k)
		}
		for _, kv := range extra {
			q.Add(kv[0], kv[1])
		}
		return q.Encode()
	}

	// 100 keys from AccessTree (spanning PA and PB) plus one missing key.
	hundredPlusMissing := append(slices.Clone(corpus.Keys), "NOPE-999")
	hasPB := slices.ContainsFunc(corpus.Keys, func(k string) bool { return issues[k].Project == corpus.PrivateProject })
	hasPA := slices.ContainsFunc(corpus.Keys, func(k string) bool { return issues[k].Project == corpus.PublicProject })
	if !hasPA || !hasPB {
		t.Fatalf("corpus.Keys must span both PA and PB (hasPA=%v hasPB=%v)", hasPA, hasPB)
	}

	for _, reader := range []struct {
		name   string
		login  string
		seesPB bool
	}{
		{"member", corpus.Member, true},
		{"outsider", corpus.Outsider, false},
	} {
		t.Run("100-keys-plus-missing/"+reader.name, func(t *testing.T) {
			var want []storedIssueMeta
			for _, k := range corpus.Keys {
				m := issues[k]
				if m.Project == corpus.PrivateProject && !reader.seesPB {
					continue
				}
				want = append(want, m)
			}
			slices.SortFunc(want, oracleCompareIssues)

			got, total := fetchAllV2IssuePages(t, asBrowser(reader.login), "/api/v2/issues?"+buildKeyQuery(hundredPlusMissing), 50)
			if total != len(want) || len(got) != len(want) {
				t.Fatalf("%s: got %d (total=%d), want %d", reader.name, len(got), total, len(want))
			}
			for i, item := range got {
				if item.Key != want[i].Key {
					t.Fatalf("%s: item[%d]=%s, want %s", reader.name, i, item.Key, want[i].Key)
				}
			}

			// Project route intersects with PA.
			var wantPA []storedIssueMeta
			for _, m := range want {
				if m.Project == corpus.PublicProject {
					wantPA = append(wantPA, m)
				}
			}
			gotPA, totalPA := fetchAllV2IssuePages(t, asBrowser(reader.login), "/api/v2/projects/"+corpus.PublicProject+"/issues?"+buildKeyQuery(hundredPlusMissing), 50)
			if totalPA != len(wantPA) || len(gotPA) != len(wantPA) {
				t.Fatalf("%s PA route: got %d (total=%d), want %d", reader.name, len(gotPA), totalPA, len(wantPA))
			}
		})
	}

	t.Run("duplicate-key-returned-once", func(t *testing.T) {
		q := buildKeyQuery([]string{corpus.Root, corpus.Root, corpus.Leaf, corpus.Root})
		resp := asBrowser(corpus.Outsider)("/api/v2/issues?" + q)
		if resp.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
		}
		p := decodeV2IssueListPage(t, resp)
		if p.Total == nil || *p.Total != 2 || len(p.Items) != 2 {
			t.Fatalf("duplicate keys got len=%d total=%v, want 2", len(p.Items), p.Total)
		}
	})

	t.Run("250-accepted-251-refused", func(t *testing.T) {
		// 250 distinct keys accepted.
		keys250 := make([]string, 0, contracts.MaxIssuePageLimit)
		for _, k := range slices.Sorted(maps.Keys(issues)) {
			keys250 = append(keys250, k)
			if len(keys250) == contracts.MaxIssuePageLimit {
				break
			}
		}
		if len(keys250) != contracts.MaxIssuePageLimit {
			t.Fatalf("need %d keys in fixture, got %d", contracts.MaxIssuePageLimit, len(keys250))
		}
		okResp := asBrowser(corpus.Member)("/api/v2/issues?" + buildKeyQuery(keys250))
		if okResp.Code != http.StatusOK {
			t.Fatalf("250 keys: status=%d body=%s, want 200", okResp.Code, okResp.Body.String())
		}
		p := decodeV2IssueListPage(t, okResp)
		if p.Total == nil || *p.Total != contracts.MaxIssuePageLimit {
			t.Fatalf("250 keys: total=%v, want %d", p.Total, contracts.MaxIssuePageLimit)
		}

		// 251 distinct keys refused 400 INVALID_QUERY naming 250.
		keys251 := append(slices.Clone(keys250), "EXTRA-251")
		refusedDistinct := asBrowser(corpus.Member)("/api/v2/issues?" + buildKeyQuery(keys251))
		code, msg := refusalOf(t, refusedDistinct)
		if refusedDistinct.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || !strings.Contains(msg, strconv.Itoa(contracts.MaxIssuePageLimit)) {
			t.Fatalf("251 distinct keys: status=%d code=%s msg=%q, want 400 INVALID_QUERY naming 250", refusedDistinct.Code, code, msg)
		}

		// 1 key repeated 251 times refused 400 INVALID_QUERY naming 250 (counts raw occurrences).
		dup251 := make([]string, contracts.MaxIssuePageLimit+1)
		for i := range dup251 {
			dup251[i] = corpus.Root
		}
		refusedDup := asBrowser(corpus.Member)("/api/v2/issues?" + buildKeyQuery(dup251))
		code, msg = refusalOf(t, refusedDup)
		if refusedDup.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || !strings.Contains(msg, strconv.Itoa(contracts.MaxIssuePageLimit)) {
			t.Fatalf("251 duplicate keys: status=%d code=%s msg=%q, want 400 INVALID_QUERY naming 250", refusedDup.Code, code, msg)
		}
	})

	t.Run("no-match-returns-empty-never-whole-list", func(t *testing.T) {
		for _, target := range []string{
			"/api/v2/issues?key=NOPE-999",
			"/api/v2/issues?key=" + corpus.HiddenMiddle, // unreadable to outsider
			"/api/v2/projects/" + corpus.PublicProject + "/issues?key=NOPE-999",
		} {
			resp := asBrowser(corpus.Outsider)(target)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target, resp.Code, resp.Body.String())
			}
			p := decodeV2IssueListPage(t, resp)
			if p.Total == nil || *p.Total != 0 || len(p.Items) != 0 {
				t.Fatalf("%s: got len=%d total=%v, want empty page total=0", target, len(p.Items), p.Total)
			}
		}
	})

	t.Run("with-ref-intersection", func(t *testing.T) {
		// key={Root, Leaf} & ref=Root -> only Root.
		resp := asBrowser(corpus.Outsider)("/api/v2/issues?" + buildKeyQuery([]string{corpus.Root, corpus.Leaf}, [2]string{"ref", corpus.Root}))
		if resp.Code != http.StatusOK {
			t.Fatalf("key+ref match: status=%d body=%s", resp.Code, resp.Body.String())
		}
		p := decodeV2IssueListPage(t, resp)
		if p.Total == nil || *p.Total != 1 || len(p.Items) != 1 || p.Items[0].Key != corpus.Root {
			t.Fatalf("key+ref match: got %+v, want [%s]", p, corpus.Root)
		}

		// ref that resolves none + keys -> empty page.
		emptyResp := asBrowser(corpus.Outsider)("/api/v2/issues?" + buildKeyQuery([]string{corpus.Root, corpus.Leaf}, [2]string{"ref", "NOPE-999"}))
		if emptyResp.Code != http.StatusOK {
			t.Fatalf("key+ref empty: status=%d body=%s", emptyResp.Code, emptyResp.Body.String())
		}
		ep := decodeV2IssueListPage(t, emptyResp)
		if ep.Total == nil || *ep.Total != 0 || len(ep.Items) != 0 {
			t.Fatalf("key+ref empty: got len=%d total=%v, want empty", len(ep.Items), ep.Total)
		}
	})

	t.Run("second-page", func(t *testing.T) {
		var want []storedIssueMeta
		for _, k := range corpus.Keys {
			if m := issues[k]; m.Project == corpus.PublicProject {
				want = append(want, m)
			}
		}
		slices.SortFunc(want, oracleCompareIssues)
		if len(want) < 25 {
			t.Fatalf("need at least 25 PA keys in corpus.Keys for second page, got %d", len(want))
		}
		resp := asBrowser(corpus.Outsider)("/api/v2/issues?" + buildKeyQuery(corpus.Keys, [2]string{"limit", "10"}, [2]string{"offset", "10"}))
		if resp.Code != http.StatusOK {
			t.Fatalf("second page: status=%d body=%s", resp.Code, resp.Body.String())
		}
		p := decodeV2IssueListPage(t, resp)
		if p.Total == nil || *p.Total != len(want) || len(p.Items) != 10 {
			t.Fatalf("second page: got len=%d total=%v, want 10 of %d", len(p.Items), p.Total, len(want))
		}
		for i, item := range p.Items {
			if item.Key != want[10+i].Key {
				t.Fatalf("second page item[%d]=%s, want %s", i, item.Key, want[10+i].Key)
			}
		}
	})
}

// TestEachV2IssueFilterReadsOnlyItsOwnRows measures every statement sent by ancestor=, key= and
// changed_after= requests (alone, per project, with priority=/advances=, with ref= and with
// route_status) over AccessTree, Production and the changed_after fixture (changedAfterFixture) on
// both custom and generic plans via EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON). Every scan of `issues`
// and of `issue_last_event` must belong to one of R1's allowed parts (starting set, parent chain,
// or page item's own keyed reads) and stay within its row bound (a statement's reads for its page's
// items at most the items' own rows, their children and their blockers' rows); a changed_after
// statement examines at most 1,000 issues, reading at most 1,000 entries of issue_last_event and
// the rows of those issues alone, and a dense page of 50 at most 51 index entries and 51 issue
// rows. AccessTree is measured with sequential scans off, so the bounds of a root's chain, of the
// chain of an issue three below its root and of a key= of a root with three blockers are measured
// again on Production, under its default planner. Controls prove that the plain list's `parent=`
// arm and a project-scanning text fail the same measurement.
//
// Base verdict: fails at the base commit (filters are 400 QUERY_KEY_UNKNOWN).
func TestEachV2IssueFilterReadsOnlyItsOwnRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("AccessTree", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
		if err != nil {
			t.Fatalf("seed AccessTree: %v", err)
		}
		// Attach a GitHub external link to Leaf for the ref= external-link + key= row.
		const ghRef = "example-org/example-repo#4242"
		if _, err := database.Pool.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind)
			values ($1, 'https://github.com/example-org/example-repo/issues/4242', 'github_issue')
		`, corpus.Leaf); err != nil {
			t.Fatalf("insert external link: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `vacuum (freeze, analyze)`); err != nil {
			t.Fatalf("vacuum freeze analyze AccessTree: %v", err)
		}
		issues := loadStoredIssues(t, database)
		rig := newV2IssueScanRig(t, database, testServerOptions{}, true)

		get := func(target string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, target, nil, corpus.Member)
		}

		// 1. ancestor=Root: starting set <= subtree + 2 (anchor + integer rounding of avg rows across
		// subtree+1 loops in EXPLAIN JSON), chain == 0 (root has no ancestors above it).
		rootSub := len(oracleSubtree(issues, corpus.Root))
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.Root + "&limit=50",
			"/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.Root + "&limit=50",
		} {
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > float64(rootSub+2) {
					t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanStart], rootSub+2, rep.summary())
				}
				if parts[issueScanChain] > 0 {
					t.Errorf("%s (%s): root ancestor chain read %.0f rows, want 0\n%s", target, kind, parts[issueScanChain], rep.summary())
				}
			}
		}

		// 2. ancestor=ThreeBelowRoot: starting set <= subtree + 2, chain <= 3 (its 3 ancestors).
		threeSub := len(oracleSubtree(issues, corpus.ThreeBelowRoot))
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
			"/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
		} {
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > float64(threeSub+2) {
					t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanStart], threeSub+2, rep.summary())
				}
				if parts[issueScanChain] > 3 {
					t.Errorf("%s (%s): 3-below chain read %.0f rows, want <= 3\n%s", target, kind, parts[issueScanChain], rep.summary())
				}
			}
		}

		// 3. ancestor=ThreeBelowRoot with priority=1 and with advances=<priority>: no scan outside
		// subtree and its 3 ancestors.
		for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
			target := "/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&" + extra + "&limit=50"
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > float64(threeSub+2) {
					t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanStart], threeSub+2, rep.summary())
				}
				if parts[issueScanChain] > 3 {
					t.Errorf("%s (%s): chain read %.0f rows, want <= 3\n%s", target, kind, parts[issueScanChain], rep.summary())
				}
			}
		}
		// 4. key= of 100 keys (alone and on project route): start <= 100 rows.
		q100 := url.Values{}
		for _, k := range corpus.Keys {
			q100.Add("key", k)
		}
		q100.Set("limit", "50")
		for _, target := range []string{
			"/api/v2/issues?" + q100.Encode(),
			"/api/v2/projects/" + corpus.PublicProject + "/issues?" + q100.Encode(),
		} {
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > float64(len(corpus.Keys)) {
					t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanStart], len(corpus.Keys), rep.summary())
				}
			}
		}

		// 5. key= of 5 keys with priority=1 and advances=<id>: start <= 5, chain <= 5*(IssueDepthCap+1).
		q5 := url.Values{}
		for _, k := range corpus.Keys[:5] {
			q5.Add("key", k)
		}
		q5.Set("limit", "50")
		for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
			target := "/api/v2/issues?" + q5.Encode() + "&" + extra
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 5 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 5\n%s", target, kind, parts[issueScanStart], rep.summary())
				}
				if chainBound := float64(5 * (refs.IssueDepthCap + 1)); parts[issueScanChain] > chainBound {
					t.Errorf("%s (%s): chain read %.0f rows, want <= %.0f\n%s", target, kind, parts[issueScanChain], chainBound, rep.summary())
				}
			}
		}

		// 6. key=A&ref=B with unrelated A and B: ref= reads B's row (1 row), intersection is empty,
		// no other issue row read. The row's one read is an index-only scan, so the table is vacuumed
		// first: a heap fetch where the visibility map is behind would count B's row twice.
		if _, err := database.Pool.Exec(ctx, `vacuum (analyze) issues`); err != nil {
			t.Fatalf("vacuum issues: %v", err)
		}
		targetUnrelated := "/api/v2/issues?key=" + corpus.Root + "&ref=" + corpus.ChainTop
		respUnrelated, repUnrelated := rig.measureRequest(t, get(targetUnrelated))
		if p := decodeV2IssueListPage(t, respUnrelated); len(p.Items) != 0 {
			t.Fatalf("%s returned %d items, want 0", targetUnrelated, len(p.Items))
		}
		assertNoUnclassified(t, targetUnrelated, repUnrelated)
		for _, kind := range []string{"custom", "generic"} {
			parts := repUnrelated.rowsByPart(kind)
			totalRead := parts[issueScanStart] + parts[issueScanChain] + parts[issueScanPageItem]
			if totalRead > 1 {
				t.Errorf("%s (%s): total issue rows read = %.0f, want <= 1 (B's ref lookup alone)\n%s",
					targetUnrelated, kind, totalRead, repUnrelated.summary())
			}
		}

		// 7. ref= of a GitHub reference beside key=: reads only the linked issue and its chain.
		targetGH := "/api/v2/issues?key=" + corpus.Leaf + "&key=" + corpus.Root + "&ref=" + url.QueryEscape(ghRef)
		respGH, repGH := rig.measureRequest(t, get(targetGH))
		if p := decodeV2IssueListPage(t, respGH); len(p.Items) != 1 || p.Items[0].Key != corpus.Leaf {
			t.Fatalf("%s returned %+v, want [%s]", targetGH, p.Items, corpus.Leaf)
		}
		assertNoUnclassified(t, targetGH, repGH)
		for _, kind := range []string{"custom", "generic"} {
			parts := repGH.rowsByPart(kind)
			if parts[issueScanStart] > 1 {
				t.Errorf("%s (%s): start read %.0f rows, want <= 1\n%s", targetGH, kind, parts[issueScanStart], repGH.summary())
			}
		}

		// 8. key= of BlockedThrice, a root of PA with no child blocked by the hidden middle and two
		// issues of PA, as either reader: of the issues, its own row and its 3 blockers' rows by
		// primary key, each among the page item's own rows, and no other issue row. Its own row is
		// read as the key the read starts from, as its chain's one row (a root has no parent), and
		// as the page's item; the outsider reads the hidden blocker's row too, to leave it out of
		// blocked_by.
		for _, reader := range []string{corpus.Member, corpus.Outsider} {
			target := "/api/v2/issues?key=" + corpus.BlockedThrice
			resp, rep := rig.measureRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, reader))
			if p := decodeV2IssueListPage(t, resp); len(p.Items) != 1 || p.Items[0].Key != corpus.BlockedThrice {
				t.Fatalf("%s as %s returned %+v, want [%s]", target, reader, p.Items, corpus.BlockedThrice)
			}
			assertNoUnclassified(t, target+" as "+reader, rep)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if read := totalIssueRows(rep, kind); read > 6 || parts[issueScanPageItem] > 4 || parts[issueScanChain] > 1 || rep.maxStatementRows(kind, issueScanStart) > 1 {
					t.Errorf("%s as %s (%s): read %v, %.0f issue rows in all, want its own row and its 3 blockers' rows alone\n%s", target, reader, kind, parts, read, rep.summary())
				}
			}
		}

		// Controls:
		// Control A: the plain list with parent=<Leaf> reads every issue (flagged as unclassified).
		_, controlParentRep := rig.measureRequest(t, get("/api/v2/issues?parent="+corpus.Leaf+"&limit=50"))
		if len(controlParentRep.unclassified()) == 0 {
			t.Errorf("control plain list parent=%s produced no unclassified scan; the measurement failed to flag a full-table scan\n%s",
				corpus.Leaf, controlParentRep.summary())
		}

		// Control B: a query that filters project issues by `key in (select key from ancestor_walk)`
		// reads rows outside the subtree and chain, and our scan classifier flags it.
		controlSQL := `
			with recursive walk as (
				select key, 1 as depth from issues where parent_key = $1
				union
				select c.key, w.depth + 1 from issues c join walk w on c.parent_key = w.key where w.depth < 32
			)
			select i.key from issues i where i.project_key = $2 and i.key in (select key from walk)`
		controlRep := analyzeStatementsIssuesScans(t, database, []speedStatement{
			{sql: controlSQL, arguments: []any{corpus.ThreeBelowRoot, corpus.PublicProject}},
		}, true)
		if len(controlRep.unclassified()) == 0 {
			t.Errorf("control project-filtering query produced no unclassified scan; the measurement failed to flag it\n%s",
				controlRep.summary())
		}
	})

	t.Run("Production", func(t *testing.T) {
		t.Parallel()
		database, corpus := openSeededCorpus(t, issuelistseed.Production)
		if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
			t.Fatalf("vacuum analyze Production: %v", err)
		}
		issues := loadStoredIssues(t, database)
		rig := newV2IssueScanRig(t, database, testServerOptions{}, false)

		get := func(target string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, target, nil, "person-0")
		}

		// 869-issue subtree alone, on project route, and with priority=1 / advances=<largest>.
		// Subtree869 is a root, so the plain rows climb nothing above it, as AccessTree's root row
		// holds.
		for _, row := range []struct {
			target string
			chain  int
		}{
			{"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&limit=50", 0},
			{"/api/v2/projects/" + corpus.LargestProject + "/issues?ancestor=" + corpus.Subtree869 + "&limit=50", 0},
			{"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&priority=1&limit=50", refs.IssueDepthCap},
			{"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&advances=" + corpus.Priorities[0].ID + "&limit=50", refs.IssueDepthCap},
		} {
			resp, rep := rig.measureRequest(t, get(row.target))
			assertNoUnclassified(t, row.target, rep)
			requirePageItemsAtMost(t, row.target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 871 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 871 (869 subtree + anchor)\n%s", row.target, kind, parts[issueScanStart], rep.summary())
				}
				if parts[issueScanChain] > float64(row.chain) {
					t.Errorf("%s (%s): chain read %.0f rows, want <= %d\n%s", row.target, kind, parts[issueScanChain], row.chain, rep.summary())
				}
			}
		}

		// ancestor=ThreeBelowRoot alone, on its project's route, and with priority=1 /
		// advances=<largest>: starting set <= subtree + 2, chain <= 3 (its 3 ancestors), as
		// AccessTree's rows 2 and 3 hold. A parent of Production can sit in another project, so the
		// project route names the anchor's own.
		threeSub := len(oracleSubtree(issues, corpus.ThreeBelowRoot))
		if threeSub == 0 {
			t.Fatalf("%s has no issue below it: anchor_chain climbs only where ancestor_all holds an issue, so a chain bound would hold of a read that climbs nothing", corpus.ThreeBelowRoot)
		}
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
			"/api/v2/projects/" + issues[corpus.ThreeBelowRoot].Project + "/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
			"/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&priority=1&limit=50",
			"/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&advances=" + corpus.Priorities[0].ID + "&limit=50",
		} {
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > float64(threeSub+2) {
					t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanStart], threeSub+2, rep.summary())
				}
				if parts[issueScanChain] > 3 {
					t.Errorf("%s (%s): 3-below chain read %.0f rows, want <= 3\n%s", target, kind, parts[issueScanChain], rep.summary())
				}
			}
		}

		// 100 keys over Production (17,502 issues): start <= 100.
		q100 := url.Values{}
		for _, k := range corpus.Keys {
			q100.Add("key", k)
		}
		q100.Set("limit", "50")
		targetKeys := "/api/v2/issues?" + q100.Encode()
		_, repKeys := rig.measureRequest(t, get(targetKeys))
		assertNoUnclassified(t, targetKeys, repKeys)
		for _, kind := range []string{"custom", "generic"} {
			parts := repKeys.rowsByPart(kind)
			if parts[issueScanStart] > float64(len(corpus.Keys)) {
				t.Errorf("%s (%s): start read %.0f rows, want <= %d\n%s", targetKeys, kind, parts[issueScanStart], len(corpus.Keys), repKeys.summary())
			}
		}

		// 5 keys with priority=1 and advances=<largest> over Production.
		q5 := url.Values{}
		for _, k := range corpus.Keys[:5] {
			q5.Add("key", k)
		}
		q5.Set("limit", "50")
		for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
			target := "/api/v2/issues?" + q5.Encode() + "&" + extra
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, decodeV2IssueListPage(t, resp).Items)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 5 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 5\n%s", target, kind, parts[issueScanStart], rep.summary())
				}
			}
		}

		// key= of a root with no child and three blockers, as AccessTree's BlockedThrice: of the
		// issues, its own row, read as the key the read starts from, as its chain's one row and as
		// the page's item, and its 3 blockers' rows by primary key, and no other issue row.
		var blockedThrice string
		if err := database.Pool.QueryRow(ctx, `
			select i.key from issues i
			where i.parent_key is null
			  and not exists (select 1 from issues c where c.parent_key = i.key)
			  and (select count(*) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by') = 3
			order by i.key limit 1`).Scan(&blockedThrice); err != nil {
			t.Fatalf("find a root of Production with no child and three blockers: %v", err)
		}
		target := "/api/v2/issues?key=" + blockedThrice
		resp, rep := rig.measureRequest(t, get(target))
		if p := decodeV2IssueListPage(t, resp); len(p.Items) != 1 || p.Items[0].Key != blockedThrice {
			t.Fatalf("%s returned %+v, want [%s]", target, p.Items, blockedThrice)
		}
		assertNoUnclassified(t, target, rep)
		for _, kind := range []string{"custom", "generic"} {
			parts := rep.rowsByPart(kind)
			if read := totalIssueRows(rep, kind); read > 6 || parts[issueScanPageItem] > 4 || parts[issueScanChain] > 1 || rep.maxStatementRows(kind, issueScanStart) > 1 {
				t.Errorf("%s (%s): read %v, %.0f issue rows in all, want its own row and its 3 blockers' rows alone\n%s", target, kind, parts, read, rep.summary())
			}
		}
	})

	t.Run("ChangedAfter", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
		if err != nil {
			t.Fatalf("seed AccessTree: %v", err)
		}
		fixture := newChangedAfterFixture(t, database, corpus)
		roster := &fakeRoster{}
		roster.set("ses_changed_after_live", changedAfterLiveRole)
		rig := newV2IssueScanRig(t, database, testServerOptions{
			envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held(), settle: pastTheRun,
		}, false)
		rig.handler = underTheSharedWaitCounted(t, "a changed_after read", rig.handler)
		measure := func(target string) (v2ChangedAfterTestPage, issueScanReport) {
			t.Helper()
			resp, rep := rig.measureRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, corpus.Owner))
			return decodeChangedAfterPage(t, resp), rep
		}

		// limit=50 over 1,000 readable changes: at most 51 index entries, through
		// issue_last_event_last_event_id, and with project= through
		// issue_last_event_project_last_event_id, and at most 51 rows of issues beside them.
		cursor := fixture.maxEventID()
		fixture.change(fixture.flat[:changedAfterBound]...)
		for _, row := range []struct{ target, index string }{
			{"/api/v2/issues?limit=50", "issue_last_event_last_event_id"},
			{"/api/v2/issues?project=P02&limit=50", "issue_last_event_project_last_event_id"},
			{"/api/v2/projects/P02/issues?limit=50", "issue_last_event_project_last_event_id"},
		} {
			page, rep := measure(fromCursor(row.target, cursor))
			if len(page.Items) != 50 {
				t.Fatalf("%s answered %d items, want a full page of 50", row.target, len(page.Items))
			}
			requireExaminedAtMost(t, row.target, rep, 51)
			requireIndexEntriesAtMost(t, row.target, rep, row.index, 51)
		}

		// status=retro, a filter no index orders, over 1,500 changes: at most 1,000 examined.
		cursor = fixture.maxEventID()
		fixture.change(fixture.flat...)
		_, rep := measure(fromCursor("/api/v2/issues?status=retro&limit=50", cursor))
		requireExaminedAtMost(t, "status=retro", rep, changedAfterBound)
		requireStartAtMost(t, "status=retro", rep, changedAfterBound)

		// ancestor= of 1,500 changed descendants: at most 1,000 examined; beside them the subtree's
		// rows and the page's own rows alone.
		cursor = fixture.maxEventID()
		fixture.change(fixture.descendants...)
		subtreePage, rep := measure(fromCursor("/api/v2/issues?ancestor="+fixture.anchor+"&limit=50", cursor))
		requireExaminedAtMost(t, "ancestor= of 1,500", rep, changedAfterBound)
		requirePageItemsAtMost(t, "ancestor= of 1,500", database, rep, subtreePage.Items)
		for _, kind := range []string{"custom", "generic"} {
			if start := rep.maxStatementRows(kind, issueScanStart); start > float64(len(fixture.descendants)+2) {
				t.Errorf("ancestor= of 1,500 (%s): a statement read %.0f rows of the subtree, want at most %d and the anchor\n%s", kind, start, len(fixture.descendants), rep.summary())
			}
			if chain := rep.rowsByPart(kind)[issueScanChain]; chain > 0 {
				t.Errorf("ancestor= of 1,500 (%s): read %.0f chain rows of issues, want none past the walk's own (the anchor is a root)\n%s", kind, chain, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "ancestor= of 1,500", rep, float64(len(fixture.descendants)))

		// priority=1 and advances=<id>, each resolved through a parent by 1 of 1,500 changes: at
		// most 1,000 examined, beside them the examined issues' chains alone.
		for _, row := range []struct{ query, match string }{
			{"priority=1", fixture.priorityChild},
			{"advances=" + fixture.advancesPriority, fixture.advancesChild},
		} {
			cursor = fixture.maxEventID()
			fixture.change(append(append(slices.Clone(fixture.flat[:1200]), row.match), fixture.flat[1200:1499]...)...)
			var page v2ChangedAfterTestPage
			page, rep = measure(fromCursor("/api/v2/issues?"+row.query+"&limit=50", cursor))
			requireExaminedAtMost(t, row.query, rep, changedAfterBound)
			requireStartAtMost(t, row.query, rep, changedAfterBound)
			requirePageItemsAtMost(t, row.query, database, rep, page.Items)
		}

		// key= of the one key behind 1,500 other changes: that key's row, its chain and its blockers'
		// rows alone.
		blockers := loadIssueBlockers(t, database)
		cursor = fixture.maxEventID()
		fixture.change(fixture.flat...)
		fixture.change(fixture.priorityChild)
		_, rep = measure(fromCursor("/api/v2/issues?key="+fixture.priorityChild, cursor))
		requireExaminedAtMost(t, "key= behind 1,500", rep, 1)
		for _, kind := range []string{"custom", "generic"} {
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > float64(5+len(blockers[fixture.priorityChild])) {
				t.Errorf("key= behind 1,500 (%s): a statement read %.0f rows of its key, %.0f issue rows in all, want the key's row, its chain and its blockers' rows alone\n%s", kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= behind 1,500", rep, 1)

		// key= of the parent of 99 changed children: those children for progress, its blockers' rows
		// and no other row.
		cursor = fixture.maxEventID()
		fixture.change(fixture.children99...)
		fixture.change(fixture.parentOf99)
		_, rep = measure(fromCursor("/api/v2/issues?key="+fixture.parentOf99, cursor))
		requireExaminedAtMost(t, "key= of the parent of 99", rep, 1)
		for _, kind := range []string{"custom", "generic"} {
			parts := rep.rowsByPart(kind)
			if parts[issueScanPageItem] > float64(1+len(fixture.children99)+len(blockers[fixture.parentOf99])) || rep.maxStatementRows(kind, issueScanStart) > 1 || parts[issueScanChain] > 1 {
				t.Errorf("key= of the parent of 99 (%s): read %v, want the key's row, its 99 children for progress, its blockers' rows and no other issue row\n%s", kind, parts, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= of the parent of 99", rep, 1)

		// route_status=no_holder over a changed parent whose route is live: the roster drops it, so
		// no statement reads its children.
		cursor = fixture.maxEventID()
		fixture.change(fixture.routedParent)
		page, rep := measure(fromCursor("/api/v2/issues?route_status=no_holder", cursor))
		if len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("route_status=no_holder over %s, whose route is live: %v changed_complete=%v, want no item and true", fixture.routedParent, page.keys(), page.ChangedComplete)
		}
		assertNoUnclassified(t, "route_status=no_holder", rep)
		for _, kind := range []string{"custom", "generic"} {
			if items := rep.rowsByPart(kind)[issueScanPageItem]; items > 0 {
				t.Errorf("route_status=no_holder (%s): read %.0f rows for page items, want none: the dropped parent's children are not read\n%s", kind, items, rep.summary())
			}
		}

		// changed_after=0&key=A&ref=B with A and B unrelated: ref='s resolution reads B's row, the
		// read starts from the empty set the two share, and no other issue row is read. The count is
		// each issue scan's rows returned or removed by its filter or index recheck, and leaves heap
		// fetches out: B's lookup is an index-only scan, and where B's page is not all-visible (the
		// rows above changed B many times, and the test server's own work can touch the table) it
		// visits B's own row again in the heap, which reads no other issue. A plan that also read
		// A's row would still count 2.
		page, rep = measure("/api/v2/issues?changed_after=0&key=" + fixture.flat[0] + "&ref=" + fixture.flat[1])
		if len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("changed_after=0&key=%s&ref=%s: %v changed_complete=%v, want no item and true", fixture.flat[0], fixture.flat[1], page.keys(), page.ChangedComplete)
		}
		assertNoUnclassified(t, "changed_after=0&key=A&ref=B", rep)
		for _, kind := range []string{"custom", "generic"} {
			if read := totalIssueRowsWithoutHeapFetches(rep, kind); read > 1 {
				t.Errorf("changed_after=0&key=A&ref=B (%s): read %.0f issue rows, want B's ref lookup alone\n%s", kind, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "changed_after=0&key=A&ref=B", rep, 0)
	})
}

// TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead is the inventory test of the /api/v2
// issue-list access rule: it names every statement text the /api/v2 builder writes (and fails for
// any text not in the table), reads each under every credential kind over AccessTree, verifies
// every page and total against the Go oracle, checks GET /api/v2/projects/PB/issues as a
// non-member answers the 404 of a missing project, and runs the frozen base plain /api/v2 text as
// a negative control showing it leaks PB's issues to the non-member. A key statement of a first page
// with continuation=true (dispatch://INFRA-7641), in each form of the priority and advances terms
// and its routes form, is read through such a first page, the keys its continuation kept are held
// to the oracle, and its text holds the terms its form names and no other.
//
// Base verdict: fails at the base commit (plain /api/v2 text leaks PB to non-member, new filters
// are 400 QUERY_KEY_UNKNOWN, /api/v2/projects/PB/issues answers 200 to non-member, and the builder
// writes no text that keeps a first page's whole list).
func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}

	sent := &storetest.SentStatements{}
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store:    storetest.SentStore(t, database, sent),
		envoyURL: listenerURL,
		clock:    clocktest.Held(),
	})
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0

	// Pick open PA and PB descendants under Root, set live routes on them, and pin them for
	// Member and Outsider so every pinned=true and route_status= row has matches in both PA and PB.
	issues := loadStoredIssues(t, database)
	rootSub := oracleSubtree(issues, corpus.Root)
	var paDesc, pbDesc string
	for _, k := range slices.Sorted(maps.Keys(rootSub)) {
		m := issues[k]
		if m.ClosedAt != nil {
			continue
		}
		if m.Project == corpus.PublicProject && paDesc == "" {
			paDesc = k
		}
		if m.Project == corpus.PrivateProject && pbDesc == "" {
			pbDesc = k
		}
	}
	if paDesc == "" || pbDesc == "" {
		t.Fatalf("AccessTree needs open descendants in both PA and PB under Root (pa=%q pb=%q)", paDesc, pbDesc)
	}
	for _, k := range []string{paDesc, pbDesc} {
		if _, err := database.Pool.Exec(ctx, `update issues set route = 'role:access-live' where key = $1`, k); err != nil {
			t.Fatalf("set route on %s: %v", k, err)
		}
		for _, login := range []string{corpus.Member, corpus.Outsider} {
			if _, err := database.Pool.Exec(ctx, `
				insert into user_issue_state (login, issue_key, pinned)
				values ($1, $2, true)
				on conflict (login, issue_key) do update set pinned = true
			`, login, k); err != nil {
				t.Fatalf("pin %s for %s: %v", k, login, err)
			}
		}
	}
	roster.set("ses_access_live", "access-live")
	// The two routed and pinned issues change after the corpus's cursor, so every changed_after
	// text has rows of both projects to answer.
	changedCursor := corpus.ChangedAfter
	(&changedAfterFixture{t: t, database: database}).change(paDesc, pbDesc)

	// Reload oracle after fixture setup.
	issues = loadStoredIssues(t, database)
	pinsByLogin := map[string]map[string]bool{
		corpus.Member:   {paDesc: true, pbDesc: true},
		corpus.Outsider: {paDesc: true, pbDesc: true},
	}

	// Mint personal tokens for Member and Outsider.
	mintPersonal := func(login string) string {
		t.Helper()
		resp := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": "access-test-" + login}, login)
		if resp.Code != http.StatusCreated {
			t.Fatalf("mint personal token for %s: status=%d body=%s", login, resp.Code, resp.Body.String())
		}
		return decodeBody[struct {
			Token string `json:"token"`
		}](t, resp).Token
	}
	memberPersonal := mintPersonal(corpus.Member)
	outsiderPersonal := mintPersonal(corpus.Outsider)

	// Set up broker tokens:
	// - brokerMemberPB: named-project broker token for Member listing PB (sees PA + PB, no person scope)
	// - brokerMemberNarrowPA: named-project broker token for Member naming PA alone (narrower than Member: sees PA only, no person scope)
	// - brokerOutsiderPB: named-project broker token for Outsider naming PB (Outsider is not on PB's access list: sees PA only, no person scope)
	// - brokerPersonMember: person-scoped broker token for Member (holds person scope, no private project listed: sees PA only)
	caller := newBrokerCaller(t)
	const (
		brokerMemberPB       = "broker-member-sees-pb"
		brokerMemberNarrowPA = "broker-member-narrow-pa"
		brokerOutsiderPB     = "broker-outsider-lists-pb"
		brokerPersonMember   = "broker-person-member"
	)
	sayBrokerNamed := func(token, person string, projects []string) {
		ans := liveNamedToken(caller.jkt)
		ans.Person = person
		ans.Projects = projects
		rig.broker.Says(token, ans)
	}
	sayBrokerNamed(brokerMemberPB, corpus.Member, []string{corpus.PrivateProject})
	sayBrokerNamed(brokerMemberNarrowPA, corpus.Member, []string{corpus.PublicProject})
	sayBrokerNamed(brokerOutsiderPB, corpus.Outsider, []string{corpus.PrivateProject})
	personBrokerAns := personScopedTokenAnswer(caller.jkt)
	personBrokerAns.Person = corpus.Member
	rig.broker.Says(brokerPersonMember, personBrokerAns)

	type accessCred struct {
		name      string
		login     string // person login for pinned=true, "" for no person scope
		hasPerson bool
		seesPB    bool
		send      func(target string) *httptest.ResponseRecorder
	}
	creds := []accessCred{
		{
			name: "member-browser", login: corpus.Member, hasPerson: true, seesPB: true,
			send: func(target string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, corpus.Member)
			},
		},
		{
			name: "member-personal-token", login: corpus.Member, hasPerson: true, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, memberPersonal)
			},
		},
		{
			name: "outsider-personal-token", login: corpus.Outsider, hasPerson: true, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, outsiderPersonal)
			},
		},
		{
			name: "project-scoped-narrower-than-member", login: corpus.Member, hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, target, brokerMemberNarrowPA, nil))
			},
		},
		{
			name: "shared-agent-token", login: "", hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, "agent-token")
			},
		},
		{
			name: "broker-token-for-person-member", login: corpus.Member, hasPerson: true, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, target, brokerPersonMember, nil))
			},
		},
		{
			name: "broker-token-for-member-with-PB", login: corpus.Member, hasPerson: false, seesPB: true,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, target, brokerMemberPB, nil))
			},
		},
		{
			name: "broker-token-for-outsider-listing-PB", login: corpus.Outsider, hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, target, brokerOutsiderPB, nil))
			},
		},
	}
	// Build the inventory table covering every text the /api/v2 builder writes.
	keyPair := url.Values{"key": {paDesc, pbDesc}}.Encode()
	// seesOf is what a credential may read, and underRoot the issues below Root that the walk down
	// the stored parents reaches through issues such a credential may read, for each way of
	// reading the private project: the oracle of the ancestor test.
	seesOf := func(c accessCred) func(storedIssueMeta) bool {
		return func(m storedIssueMeta) bool { return c.seesPB || m.Project != corpus.PrivateProject }
	}
	underRoot := map[bool]map[string]bool{}
	for _, seesPB := range []bool{false, true} {
		underRoot[seesPB] = oracleReadableSubtree(issues, corpus.Root, seesOf(accessCred{seesPB: seesPB}))
	}
	blockers := loadIssueBlockers(t, database)
	stated := loadIssueAdvances(t, database)
	type textRow struct {
		name   string
		target string
		pinned bool
		// changedAfter reads target's changed_after pages from changedCursor, each from the page
		// before's changed_through, and expected is in the order of last_event_id, then key.
		changedAfter bool
		// continued reads target, a first page with continuation=true and limit=1, and the keys
		// its continuation kept (readContinuedList), which are its whole list where rows stay after
		// that page and its page where none do.
		continued bool
		// stored is a text the server sends once the fills of priority_members and issue_resolved
		// read done, which the rows read after every other row, with the fills recorded done.
		stored bool
		// drops is a stored text that tests priority= against priority_drop. A stored row's
		// priority= reads hold the server to its side: priority_drop where drops, else priority_keys.
		drops bool
		// ordered is a text of another order than the status order (v2Order), read by
		// orderCreds alone, a reader who reads PB and one who does not: its arms are its text's
		// in the status order, which every credential reads. A stored one is also read with
		// priority= and advances=, which alone reach a stored text.
		ordered bool
		// refused is read with the listener down, so the roster judges no route: a reader for whom
		// expected holds a routed open issue is answered 503 ENVOY_UNAVAILABLE, and any other an
		// empty page.
		refused bool
		// pastEnd is read at its first page past the end, which holds no issue and still answers the
		// total of expected: a filtered set's count, which only such a page sends.
		pastEnd  bool
		expected func(c accessCred) []storedIssueMeta
	}
	orderCreds := []accessCred{creds[0], creds[2]}
	filterOracle := func(c accessCred, pred func(storedIssueMeta) bool) []storedIssueMeta {
		var out []storedIssueMeta
		for _, m := range issues {
			if m.Project == corpus.PrivateProject && !c.seesPB {
				continue
			}
			if pred(m) {
				out = append(out, m)
			}
		}
		slices.SortFunc(out, oracleCompareIssues)
		return out
	}
	isLiveRoute := func(m storedIssueMeta) bool {
		return m.ClosedAt == nil && m.Route != nil && *m.Route == "role:access-live"
	}
	isPinned := func(c accessCred, m storedIssueMeta) bool {
		return pinsByLogin[c.login][m.Key]
	}

	inventory := []textRow{
		{
			name: "key_paged", target: "/api/v2/issues?" + keyPair,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return m.Key == paDesc || m.Key == pbDesc })
			},
		},
		{
			name: "key_pinned_paged", target: "/api/v2/issues?" + keyPair + "&pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m) })
			},
		},
		{
			name: "key_routes", target: "/api/v2/issues?" + keyPair + "&route_status=live",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return (m.Key == paDesc || m.Key == pbDesc) && isLiveRoute(m) })
			},
		},
		{
			name: "key_pinned_routes", target: "/api/v2/issues?" + keyPair + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_paged", target: "/api/v2/issues?ancestor=" + corpus.Root,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] })
			},
		},
		{
			name: "ancestor_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isPinned(c, m) })
			},
		},
		{
			name: "ancestor_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&route_status=live",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isLiveRoute(m) })
			},
		},
		{
			name: "ancestor_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isPinned(c, m) && isLiveRoute(m) })
			},
		},
		{
			name: "ancestor_key_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && (m.Key == paDesc || m.Key == pbDesc)
				})
			},
		},
		{
			name: "ancestor_key_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m)
				})
			},
		},
		{
			name: "ancestor_key_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&route_status=live",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_key_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
	}
	// A filtered page that holds no issue, such as the first one past the end, reads its total from
	// its set's count (issueFilteredCountV2Query), pinned or not.
	for _, row := range slices.Clone(inventory) {
		if set, paged := strings.CutSuffix(row.name, "_paged"); paged {
			inventory = append(inventory, textRow{name: set + "_count", target: row.target, pinned: row.pinned, pastEnd: true, expected: row.expected})
		}
	}
	// The plain set's texts, each across every project and over the private project alone
	// (project=PB, of which a reader who may not read PB reads nothing): its keys and its count
	// under parent=, a filter the index texts do not take and that does not count beside its page;
	// the keys that count beside their page under open=true; its index keys and count with no
	// filter; its routed routes under route_status=live, which the routes with the listener down stand
	// beside; its pinned keys, count and routes; and the stored keys counted beside their page, which
	// only priority= and advances= send once the fills read done, and the stored keys and count,
	// which such a page sends under parent=, which the rows read below with each filter's oracle.
	isRootChild := func(_ accessCred, m storedIssueMeta) bool { return m.Parent != nil && *m.Parent == corpus.Root }
	for _, scope := range []struct {
		prefix, query string
		keep          func(storedIssueMeta) bool
	}{
		{"plain", "", func(storedIssueMeta) bool { return true }},
		{"plain_project", "project=" + corpus.PrivateProject, func(m storedIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		for _, text := range []struct {
			suffixes []string
			query    string
			pinned   bool
			stored   bool
			keep     func(accessCred, storedIssueMeta) bool
		}{
			{[]string{"_keys", "_count"}, "parent=" + corpus.Root, false, false, isRootChild},
			{[]string{"_counted_keys"}, "open=true", false, false, func(_ accessCred, m storedIssueMeta) bool { return m.ClosedAt == nil }},
			{[]string{"_index_keys", "_index_count"}, "", false, false, func(accessCred, storedIssueMeta) bool { return true }},
			{[]string{"_routed_routes"}, "route_status=live", false, false, func(_ accessCred, m storedIssueMeta) bool { return isLiveRoute(m) }},
			{[]string{"_pinned_keys", "_pinned_count"}, "pinned=true", true, false, isPinned},
			{[]string{"_pinned_routes"}, "pinned=true&route_status=live", true, false, func(c accessCred, m storedIssueMeta) bool {
				return isPinned(c, m) && isLiveRoute(m)
			}},
			{[]string{"_stored_counted_keys"}, "", false, true, func(accessCred, storedIssueMeta) bool { return true }},
			{[]string{"_stored_keys", "_stored_count"}, "parent=" + corpus.Root, false, true, isRootChild},
		} {
			target := "/api/v2/issues"
			for _, query := range []string{scope.query, text.query} {
				if query != "" {
					target = withQuery(target, query)
				}
			}
			for _, suffix := range text.suffixes {
				expected := func(c accessCred) []storedIssueMeta {
					return filterOracle(c, func(m storedIssueMeta) bool { return scope.keep(m) && text.keep(c, m) })
				}
				inventory = append(inventory, textRow{name: scope.prefix + suffix, target: target, pinned: text.pinned, stored: text.stored, expected: expected})
				if suffix == "_routed_routes" {
					inventory = append(inventory, textRow{name: scope.prefix + "_routes", target: target, refused: true, expected: expected})
				}
			}
		}
	}
	isKeyPair := func(m storedIssueMeta) bool { return m.Key == paDesc || m.Key == pbDesc }
	for _, set := range []struct {
		prefix, query string
		keep          func(accessCred, storedIssueMeta) bool
	}{
		{"changed_after", "", func(accessCred, storedIssueMeta) bool { return true }},
		{"changed_after_project", "project=" + corpus.PublicProject, func(_ accessCred, m storedIssueMeta) bool { return m.Project == corpus.PublicProject }},
		{"key_changed_after", keyPair, func(_ accessCred, m storedIssueMeta) bool { return isKeyPair(m) }},
		{"ancestor_changed_after", "ancestor=" + corpus.Root, func(c accessCred, m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] }},
		{"ancestor_key_changed_after", "ancestor=" + corpus.Root + "&" + keyPair, func(c accessCred, m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isKeyPair(m) }},
	} {
		// The examined text runs where a page did not fill, as each row's last page does.
		for _, variant := range []struct {
			suffix, query string
			pinned, live  bool
		}{
			{"_paged", "", false, false},
			{"_pinned_paged", "pinned=true", true, false},
			{"_routes", "route_status=live", false, true},
			{"_pinned_routes", "pinned=true&route_status=live", true, true},
			{"_examined", "", false, false},
		} {
			target := withQuery("/api/v2/issues", "limit=250")
			for _, query := range []string{set.query, variant.query} {
				if query != "" {
					target = withQuery(target, query)
				}
			}
			inventory = append(inventory, textRow{
				name: set.prefix + variant.suffix, target: target, pinned: variant.pinned, changedAfter: true,
				expected: func(c accessCred) []storedIssueMeta {
					return changedOracle(issues, changedCursor, math.MaxInt64, func(m storedIssueMeta) bool {
						return (m.Project != corpus.PrivateProject || c.seesPB) && set.keep(c, m) &&
							(!variant.pinned || isPinned(c, m)) && (!variant.live || isLiveRoute(m))
					})
				},
			})
		}
	}
	// Each stored text is written for each side of the stored rows a priority= read tests
	// (prioritySideDrops), and both answer the same issues.
	for _, row := range slices.Clone(inventory) {
		if row.stored {
			row.name, row.drops = strings.Replace(row.name, "_stored", "_stored_drops", 1), true
			inventory = append(inventory, row)
		}
	}
	// Every text but a count's and a changed_after set's is written in each order (v2Order): its row
	// read with sort= answers that row's issues in that order. A plain unpinned page with
	// route_status is cut in SQL against the roster: in the one board order it reads the routed keys
	// and count, and in the status order, either way, its routed routes. Where the roster cannot
	// judge, it reads the routes in its order, and with a routed open issue in view each reader is
	// refused. A plain unpinned page in the one board order that names no project reads over every
	// project for the member, who sees both projects, and its text over the projects named reads
	// them named, PA and PB.
	bothProjects := url.Values{"project": {corpus.PublicProject, corpus.PrivateProject}}.Encode()
	for _, row := range slices.Clone(inventory) {
		if row.refused || row.changedAfter || strings.HasSuffix(row.name, "_count") || strings.HasSuffix(row.name, "_counted_keys") {
			continue
		}
		for _, o := range []struct {
			order   v2Order
			query   string
			compare func(a, b storedIssueMeta) int
		}{
			{v2OrderStatusReversed, "sort=-status", func(a, b storedIssueMeta) int { return oracleCompareIssues(b, a) }},
			{v2OrderRank, "sort=rank", oracleCompareRank},
			{v2OrderRankReversed, "sort=-rank", func(a, b storedIssueMeta) int { return oracleCompareRank(b, a) }},
		} {
			target := withQuery(row.target, o.query)
			expected := func(c accessCred) []storedIssueMeta {
				ordered := slices.Clone(row.expected(c))
				slices.SortStableFunc(ordered, o.compare)
				return ordered
			}
			scope, plainRoutes := strings.CutSuffix(row.name, "_routed_routes")
			names := []string{row.name + o.order.name()}
			if plainRoutes {
				inventory = append(inventory, textRow{name: scope + "_routes" + o.order.name(), target: target, refused: true, expected: row.expected})
				if o.order.rank() {
					names = []string{scope + "_routed_keys" + o.order.name(), scope + "_routed_count"}
				}
			}
			everyProject := o.order.rank() && !row.pinned && strings.HasPrefix(row.name, "plain_") && !strings.HasPrefix(row.name, "plain_project")
			for _, name := range names {
				ordered := textRow{name: name, target: target, pinned: row.pinned, stored: row.stored, drops: row.drops, ordered: true, expected: expected}
				if everyProject && !strings.HasSuffix(name, "_count") {
					every := ordered
					every.name = "plain_every_project_" + strings.TrimPrefix(name, "plain_")
					inventory = append(inventory, every)
					ordered.target = withQuery(target, bothProjects)
				}
				inventory = append(inventory, ordered)
			}
		}
	}

	// The key statements of a first page with continuation=true (dispatch://INFRA-7641 plan section
	// 4): one for each set of filters other than changed_after, pinned or not, in each form of the
	// filter terms its priority=, advances= and own= filters need, each also in its routes form under
	// route_status=live, and the statement that keeps the keys a route_status read's roster chose.
	// Each row reads a first page of one issue, so every list of two or more keeps the rest, and its
	// kept keys are held to the oracle as each credential reads the chains: priority= of the level
	// the most issues resolve to (oracleResolvedPriority), each issue's priority as the credential
	// reads it (oracleReadablePriority), advances=any of the relations the issues state as the
	// credential reads them (oracleReadableAdvances), and own=true beside it, which a set with
	// ancestor= or key= reads in its advances form. Each key statement's plan reads each filter its
	// form needs and nothing of the others (requireKeyStatementReads).
	levels := map[int16]int{}
	var keptLevel int16
	for key := range issues {
		if resolved := oracleResolvedPriority(issues, key); resolved != nil {
			levels[*resolved]++
			if levels[*resolved] > levels[keptLevel] || levels[*resolved] == levels[keptLevel] && *resolved < keptLevel {
				keptLevel = *resolved
			}
		}
	}
	keptPriority := func(c accessCred, m storedIssueMeta) bool {
		priority, _ := oracleReadablePriority(issues, m.Key, seesOf(c))
		return priority != nil && *priority == keptLevel
	}
	keptAdvances := func(c accessCred, m storedIssueMeta, ownOnly bool) bool {
		own, inherited := oracleReadableAdvances(issues, stated, m.Key, seesOf(c))
		if !ownOnly {
			return len(own) > 0 || len(inherited) > 0
		}
		for priority := range own {
			if !inherited[priority] {
				return true
			}
		}
		return false
	}
	for _, keyRow := range []struct {
		name, target string
		keep         func(storedIssueMeta) bool
	}{
		{"plain_index_continued", "/api/v2/issues?continuation=true&limit=1", func(storedIssueMeta) bool { return true }},
		{"plain_project_index_continued", "/api/v2/issues?project=" + corpus.PrivateProject + "&continuation=true&limit=1", func(m storedIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		inventory = append(inventory, textRow{
			name: keyRow.name, target: keyRow.target, continued: true,
			expected: func(c accessCred) []storedIssueMeta { return filterOracle(c, keyRow.keep) },
		})
	}
	for _, set := range []struct {
		prefix, query string
		keep          func(accessCred, storedIssueMeta) bool
	}{
		{"plain", "", func(accessCred, storedIssueMeta) bool { return true }},
		{"plain_project", "project=" + corpus.PrivateProject, func(_ accessCred, m storedIssueMeta) bool { return m.Project == corpus.PrivateProject }},
		{"key", keyPair, func(_ accessCred, m storedIssueMeta) bool { return isKeyPair(m) }},
		{"ancestor", "ancestor=" + corpus.Root, func(c accessCred, m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] }},
		{"ancestor_key", "ancestor=" + corpus.Root + "&" + keyPair, func(c accessCred, m storedIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isKeyPair(m) }},
	} {
		for _, pinned := range []bool{false, true} {
			for _, form := range []struct{ priority, advances, own bool }{
				{}, {priority: true}, {advances: true}, {advances: true, own: true}, {priority: true, advances: true}, {priority: true, advances: true, own: true},
			} {
				for _, routes := range []bool{false, true} {
					openOnly := strings.HasPrefix(set.prefix, "plain") && !pinned && !form.priority && !form.advances && !routes
					target := withQuery("/api/v2/issues", "continuation=true&limit=1")
					for _, query := range []struct {
						set   bool
						query string
					}{
						{set.query != "", set.query}, {openOnly, "open=true"}, {pinned, "pinned=true"},
						{form.priority, "priority=" + strconv.Itoa(int(keptLevel))}, {form.advances, "advances=any"}, {form.own, "own=true"},
						{routes, "route_status=live"},
					} {
						if query.set {
							target = withQuery(target, query.query)
						}
					}
					inventory = append(inventory, textRow{
						name: keyStatementName(set.prefix, pinned, form.priority, form.advances, form.own, routes), target: target,
						pinned: pinned, continued: true,
						expected: func(c accessCred) []storedIssueMeta {
							return filterOracle(c, func(m storedIssueMeta) bool {
								return set.keep(c, m) && (!openOnly || m.ClosedAt == nil) && (!pinned || isPinned(c, m)) && (!routes || isLiveRoute(m)) &&
									(!form.priority || keptPriority(c, m)) &&
									(!form.advances || keptAdvances(c, m, form.own))
							})
						},
					})
				}
			}
		}
	}
	inventory = append(inventory, textRow{
		name: "route_status_continued", target: "/api/v2/issues?continuation=true&limit=1&route_status=live", continued: true,
		expected: func(c accessCred) []storedIssueMeta { return filterOracle(c, isLiveRoute) },
	})
	// The stored form, read once the fills read done: priority= and advances= of the plain list,
	// unpinned and without route_status, on every project and on one.
	for _, stored := range []struct {
		name, query string
		keep        func(storedIssueMeta) bool
	}{
		{"plain_stored_continued", "", func(storedIssueMeta) bool { return true }},
		{"plain_project_stored_continued", "project=" + corpus.PrivateProject, func(m storedIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		target := withQuery("/api/v2/issues", "continuation=true&limit=1&priority="+strconv.Itoa(int(keptLevel))+"&advances=any")
		if stored.query != "" {
			target = withQuery(target, stored.query)
		}
		row := textRow{
			name: stored.name, target: target, continued: true, stored: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return stored.keep(m) && keptPriority(c, m) && keptAdvances(c, m, false)
				})
			},
		}
		inventory = append(inventory, row)
		// Each side of the stored rows its priority= read tests (prioritySideDrops), as the stored
		// texts above have.
		row.name, row.drops = strings.Replace(row.name, "_stored", "_stored_drops", 1), true
		inventory = append(inventory, row)
	}
	// Each key statement is written in each order too (v2Order): its row read with sort= keeps that
	// row's issues in that order, read by orderCreds. The statement that keeps a route_status read's
	// kept keys keeps them in the order the roster chose, so it has one text.
	for _, row := range slices.Clone(inventory) {
		if !isKeyStatementName(row.name) {
			continue
		}
		for _, o := range []struct {
			order   v2Order
			query   string
			compare func(a, b storedIssueMeta) int
		}{
			{v2OrderStatusReversed, "sort=-status", func(a, b storedIssueMeta) int { return oracleCompareIssues(b, a) }},
			{v2OrderRank, "sort=rank", oracleCompareRank},
			{v2OrderRankReversed, "sort=-rank", func(a, b storedIssueMeta) int { return oracleCompareRank(b, a) }},
		} {
			inventory = append(inventory, textRow{
				name: row.name + o.order.name(), target: withQuery(row.target, o.query), pinned: row.pinned, continued: true, ordered: true, stored: row.stored, drops: row.drops,
				expected: func(c accessCred) []storedIssueMeta {
					ordered := slices.Clone(row.expected(c))
					slices.SortStableFunc(ordered, o.compare)
					return ordered
				},
			})
		}
	}

	builtTexts := builtV2IssueListTexts(rig.served)
	if len(builtTexts) > 0 {
		listed := map[string]bool{}
		for _, row := range inventory {
			listed[row.name] = true
			if _, ok := builtTexts[row.name]; !ok {
				t.Errorf("inventory row %q names no text in the /api/v2 builder", row.name)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(builtTexts)) {
			if !listed[name] {
				t.Errorf("/api/v2 builder writes text %q, which TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead does not list", name)
			}
		}
	}

	// Each text is read with priority= of the hidden middle's level, with priority=none, with the
	// four levels and with every level and none, and with advances=access-01, which p and q state
	// above PB, and advances=none, by a credential that reads PB and by one that does not, the two
	// ways a credential reads a chain through PB, and answers exactly the items whose
	// resolved_priority or advances, as that credential reads them, match. A stored row is read so
	// once the fills read done, its priority= reads on its own side of the stored rows, and also
	// with advances=access-01&own=true: the member, who sees both projects, reads the stored
	// tables, and the outsider, who sees every project but PB, reads them less each row an issue of
	// PB cuts, which answers what the walk answers.
	level := *issues[corpus.HiddenMiddle].Priority
	priorityCreds := map[string]bool{"member-browser": true, "outsider-personal-token": true}
	checkRow := func(row textRow) {
		t.Run(row.name, func(t *testing.T) {
			sawExpectedSQL := false
			wantSQL := builtTexts[row.name]
			if row.continued && isKeyStatementName(row.name) {
				requireKeyStatementReads(t, row.name, readKeyStatementPlan(t, database, wantSQL))
			}
			rowCreds := creds
			if row.ordered || row.refused {
				rowCreds = orderCreds
			}
			for _, cred := range rowCreds {
				t.Run(cred.name, func(t *testing.T) {
					if row.pinned && !cred.hasPerson {
						resp := cred.send(row.target)
						if resp.Code != http.StatusForbidden {
							t.Fatalf("%s as %s: status=%d body=%s, want 403", row.target, cred.name, resp.Code, resp.Body.String())
						}
						return
					}
					if row.pastEnd {
						want := row.expected(cred)
						target := withQuery(row.target, fmt.Sprintf("limit=250&offset=%d", (len(want)/250+1)*250))
						before := len(sent.Statements())
						resp := cred.send(target)
						if resp.Code != http.StatusOK {
							t.Fatalf("%s as %s: status=%d body=%s", target, cred.name, resp.Code, resp.Body.String())
						}
						if page := decodeV2IssueListPage(t, resp); len(page.Items) != 0 || page.Total == nil || *page.Total != len(want) {
							t.Fatalf("%s as %s, the first page past the end of %d issues: %d items, total %v", target, cred.name, len(want), len(page.Items), page.Total)
						}
						for _, st := range sent.Statements()[before:] {
							if wantSQL != "" && st.SQL == wantSQL {
								sawExpectedSQL = true
							}
						}
						return
					}
					read := func(target string) ([]v2IssueListTestItem, int) {
						if row.changedAfter {
							got, _ := readChangedPages(t, func(target string) v2ChangedAfterTestPage {
								return decodeChangedAfterPage(t, cred.send(target))
							}, target, changedCursor)
							return got, -1
						}
						if row.continued {
							return readContinuedList(t, database, cred.send, target)
						}
						return fetchAllV2IssuePages(t, cred.send, target, 250)
					}
					hold := func(target string, got []v2IssueListTestItem, total int, want []storedIssueMeta) {
						if (!row.changedAfter && total != len(want)) || len(got) != len(want) {
							t.Fatalf("%s as %s: got %d (total=%d), want %d", target, cred.name, len(got), total, len(want))
						}
						for i, item := range got {
							if !cred.seesPB && strings.HasPrefix(item.Key, corpus.PrivateProject+"-") {
								t.Fatalf("%s as %s leaked private issue %s", target, cred.name, item.Key)
							}
							if item.Key != want[i].Key {
								t.Fatalf("%s as %s: item[%d]=%s, want %s", target, cred.name, i, item.Key, want[i].Key)
							}
						}
						checkReadableFields(t, target+" as "+cred.name, got, issues, blockers, stated, seesOf(cred))
					}
					before := len(sent.Statements())
					sawText := func() {
						for _, st := range sent.Statements()[before:] {
							if wantSQL != "" && st.SQL == wantSQL {
								sawExpectedSQL = true
								return
							}
						}
					}
					if row.refused {
						roster.down.Store(true)
						resp := cred.send(row.target)
						roster.down.Store(false)
						sawText()
						if len(row.expected(cred)) == 0 {
							if page := decodeBody[issueListPageV2](t, resp); resp.Code != http.StatusOK || len(page.Items) != 0 || page.Total == nil || *page.Total != 0 {
								t.Fatalf("%s as %s with the listener down: status=%d body=%s, want an empty page", row.target, cred.name, resp.Code, resp.Body.String())
							}
						} else if code, _ := refusalOf(t, resp); resp.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
							t.Fatalf("%s as %s with the listener down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", row.target, cred.name, resp.Code, resp.Body.String())
						}
						return
					}
					if row.stored {
						rig.served.prioritySide = prioritySideKeep
						if row.drops {
							rig.served.prioritySide = prioritySideDrop
						}
						defer func() { rig.served.prioritySide = prioritySideOfStatistics }()
					}
					got, total := read(row.target)
					want := row.expected(cred)
					hold(row.target, got, total, want)
					defer sawText()
					if !priorityCreds[cred.name] || (row.ordered && !row.stored) {
						return
					}
					// A key statement's row whose target names priority= or advances= already reads
					// that filter in its own form (keptPriority, keptAdvances): a second value would
					// read the union of the two.
					prioritySets := []struct {
						query  string
						levels []int16
						none   bool
					}{
						{"priority=" + strconv.Itoa(int(level)), []int16{level}, false},
						{"priority=none", nil, true},
						{"priority=0&priority=1&priority=2&priority=3", []int16{0, 1, 2, 3}, false},
						{"priority=0&priority=1&priority=2&priority=3&priority=none", []int16{0, 1, 2, 3}, true},
					}
					if strings.Contains(row.target, "priority=") {
						prioritySets = nil
					}
					for _, set := range prioritySets {
						target := withQuery(row.target, set.query)
						got, total := read(target)
						var kept []storedIssueMeta
						for _, m := range want {
							priority, _ := oracleReadablePriority(issues, m.Key, seesOf(cred))
							if priority == nil && set.none || priority != nil && slices.Contains(set.levels, *priority) {
								kept = append(kept, m)
							}
						}
						hold(target, got, total, kept)
					}
					type advancesRead struct {
						query, filter string
						own           bool
					}
					advances := []advancesRead{{"advances=access-01", "access-01", false}, {"advances=none", "none", false}}
					if row.stored {
						advances = append(advances, advancesRead{"advances=access-01&own=true", "access-01", true})
					}
					if strings.Contains(row.target, "advances=") || strings.Contains(row.target, "own=") {
						advances = nil
					}
					for _, filter := range advances {
						target := withQuery(row.target, filter.query)
						got, total := read(target)
						var kept []storedIssueMeta
						for _, m := range want {
							own, inherited := oracleReadableAdvances(issues, stated, m.Key, seesOf(cred))
							if oracleMatchesAdvances(filter.filter, filter.own, own, inherited) {
								kept = append(kept, m)
							}
						}
						hold(target, got, total, kept)
					}
				})
			}
			if wantSQL != "" && !sawExpectedSQL {
				t.Errorf("inventory row %q (%s) never executed builder text %q", row.name, row.target, row.name)
			}
		})
	}
	for _, row := range inventory {
		if !row.stored {
			checkRow(row)
		}
	}
	// The fills recorded done, and the server's readings of them taken again: its held clock never
	// reads a not-done record a second time on its own (fillRecordRead.done).
	recordV2ChainFills(t, database, true)
	for _, reading := range []*fillRecordRead{&rig.served.priorityMembers, &rig.served.issueResolved} {
		reading.filled.Store(false)
		reading.rereadAt.Store(0)
	}
	for _, row := range inventory {
		if row.stored {
			checkRow(row)
		}
	}
	// The same rows once PB has numbered more issues than every other project together: a reader
	// who may not read PB then reads its cut roots from the parents of the issues it may read
	// (v2ReaderCutsFromSeen) in place of the children of PB's issues, and answers the same.
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = next_number + (select sum(next_number) from projects) where key = $1`, corpus.PrivateProject); err != nil {
		t.Fatalf("number more issues in %s: %v", corpus.PrivateProject, err)
	}
	for _, row := range inventory {
		if row.stored {
			checkRow(row)
		}
	}

	// GET /api/v2/projects/PB/issues as a non-member answers exactly what a missing project answers.
	t.Run("private-project-route-404-matches-missing-project", func(t *testing.T) {
		missing := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/NOPE/issues", nil, corpus.Outsider)
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", nil, corpus.Outsider)
		if missing.Code != http.StatusNotFound || hidden.Code != http.StatusNotFound {
			t.Fatalf("missing=%d (%s) hidden=%d (%s), want both 404", missing.Code, missing.Body.String(), hidden.Code, hidden.Body.String())
		}
		if hidden.Body.String() != missing.Body.String() {
			t.Fatalf("hidden PB body=%s differs from missing project body=%s", hidden.Body.String(), missing.Body.String())
		}
		// Member at browser sees PB's issues.
		memberResp := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", nil, corpus.Member)
		if memberResp.Code != http.StatusOK {
			t.Fatalf("member GET /api/v2/projects/PB/issues: status=%d body=%s", memberResp.Code, memberResp.Body.String())
		}
	})

	// Negative control: the base commit's plain /api/v2 SQL text has no access clause and answers
	// PB's private issues even when run on behalf of an outsider.
	t.Run("control-base-v2-text-leaks-PB", func(t *testing.T) {
		args := []any{
			[]string{}, []string{}, "", (*time.Time)(nil), []string{}, false, []int16{}, false,
			(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, false, false, "", "",
			(*time.Time)(nil), []string(nil), 250, 0,
		}
		rows, err := database.Pool.Query(ctx, baseListIssuesV2PageSQL, args...)
		if err != nil {
			t.Fatalf("run frozen base v2 paged SQL: %v", err)
		}
		defer rows.Close()
		var leaked []string
		for rows.Next() {
			var row issueSummaryRow
			var total int
			var inPage bool
			if err := rows.Scan(row.targets(&total, &inPage)...); err != nil {
				t.Fatalf("scan base v2 row: %v", err)
			}
			if inPage && strings.HasPrefix(row.issue.Key, corpus.PrivateProject+"-") {
				leaked = append(leaked, row.issue.Key)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate base v2 rows: %v", err)
		}
		if len(leaked) == 0 {
			t.Fatalf("control failed: frozen base v2 text returned no %s issues", corpus.PrivateProject)
		}
		t.Logf("control confirmed: frozen base v2 text leaks %d %s issues (e.g. %s)", len(leaked), corpus.PrivateProject, leaked[0])
	})
}

// TestTheV2IssueListServesNoReadAtACut verifies that both /api/v2 issue-list routes, plain, with
// each new filter, with continuation=true and with a live page_token (the one each route's first
// page with continuation=true links, its continuation kept), refuse as_of= with 400
// QUERY_KEY_UNKNOWN naming as_of, and refuse a read-only broker token carrying a cut with 403
// AS_OF_TOKEN_NOT_SERVED, and that neither refusal writes a row in either continuation table.
//
// Base verdict: fails at the base commit (ancestor=, key= and changed_after= are themselves unknown
// query keys, so a request carrying ancestor=&as_of= can refuse ancestor before as_of, and a cut
// token on ancestor=, key= or changed_after= is refused 400 for the filter, not 403 for its cut;
// and a first page with continuation=true links no page_token).
func TestTheV2IssueListServesNoReadAtACut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	corpus, err := issuelistseed.Seed(ctx, rig.database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	clock := databaseClock(t, rig.database)
	cut := asof.CutAt(clock.Add(-time.Hour))
	const cutToken = "v2-issue-list-cut-token"
	sayCutToken(t, rig, caller, cutToken, cut)
	asOfValue := cut.Time().Format(time.RFC3339)

	routes := []struct {
		pattern string
		path    string
	}{
		{"GET /api/v2/issues", "/api/v2/issues"},
		{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"},
	}
	// A live page_token of each route: the one its first page with continuation=true links, as the
	// owner reads it, which keeps the continuation it names.
	tokens := map[string]string{}
	for _, route := range routes {
		first := dispatchRequest(t, rig.handler, http.MethodGet, route.path+"?continuation=true&limit=1", nil, corpus.Owner)
		if first.Code != http.StatusOK {
			t.Fatalf("the first page of %s with continuation=true: status=%d body=%s", route.path, first.Code, first.Body.String())
		}
		_, token := nextLinkOf(t, first)
		tokens[route.path] = token.Encode()
	}
	type cutRow struct{ name, query string }
	filters := []cutRow{
		{"plain", ""},
		{"ancestor", "ancestor=" + corpus.Root},
		{"key", "key=" + corpus.Root},
		{"ancestor+key", "ancestor=" + corpus.Root + "&key=" + corpus.VisibleChild},
		{"changed_after", "changed_after=0"},
		{"changed_after+key", "changed_after=0&key=" + corpus.Root},
		{"changed_after+ancestor", "ancestor=" + corpus.Root + "&changed_after=0"},
	}

	for _, route := range routes {
		rows := append(slices.Clone(filters),
			cutRow{"continuation", "continuation=true&limit=1"},
			cutRow{"page_token", "page_token=" + tokens[route.path]})
		for _, f := range rows {
			t.Run(route.pattern+"/"+f.name, func(t *testing.T) {
				before := continuationTablesDigest(t, rig.database)
				// 1. as_of= is 400 QUERY_KEY_UNKNOWN naming as_of (and never naming ancestor or key).
				q := "as_of=" + url.QueryEscape(asOfValue)
				if f.query != "" {
					q = f.query + "&" + q
				}
				resp := dispatchRequest(t, rig.handler, http.MethodGet, route.path+"?"+q, nil, corpus.Owner)
				var body queryKeyUnknownBody
				if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode as_of refusal: %v body=%s", err, resp.Body.String())
				}
				if resp.Code != http.StatusBadRequest || body.Code != apicode.QueryKeyUnknown.Name() || body.Key != "as_of" {
					t.Fatalf("GET %s?%s: status=%d code=%s key=%q body=%s, want 400 QUERY_KEY_UNKNOWN key=as_of",
						route.path, q, resp.Code, body.Code, body.Key, resp.Body.String())
				}

				// 2. Read-only token carrying a cut is 403 AS_OF_TOKEN_NOT_SERVED.
				target := route.path
				if f.query != "" {
					target += "?" + f.query
				}
				cutResp := rig.serve(caller.presenting(t, http.MethodGet, target, cutToken, nil))
				if diff := cutTokenRefusalDifference(cutResp, cut, route.pattern); diff != "" {
					t.Fatalf("cut token GET %s: %s", target, diff)
				}

				// 3. Neither refusal keeps a continuation or touches the one the live token names.
				if after := continuationTablesDigest(t, rig.database); after != before {
					t.Fatalf("the refusals on %s changed the continuation tables from %s to %s", target, before, after)
				}
			})
		}
	}
}

// v2ChangedAfterTestPage decodes one changed_after page of the /api/v2 issue list: its items, a
// total that is null, and the two cursor members beside items.
type v2ChangedAfterTestPage struct {
	Items           []v2IssueListTestItem `json:"items"`
	Total           *int                  `json:"total"`
	Limit           int                   `json:"limit"`
	Offset          int                   `json:"offset"`
	ChangedThrough  int64                 `json:"changed_through"`
	ChangedComplete bool                  `json:"changed_complete"`
}

// keys are the page's item keys in its order.
func (p v2ChangedAfterTestPage) keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

// compareChanged orders two items of a changed_after page: by last_event_id, then by key.
func compareChanged(a, b v2IssueListTestItem) int {
	if c := cmp.Compare(*a.LastEventID, *b.LastEventID); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}

// decodeChangedAfterPage decodes resp as a changed_after page and fails unless it answered 200
// with changed_through and changed_complete, a total that is null, and items each carrying its
// last_event_id, in the order of last_event_id, then key.
func decodeChangedAfterPage(t *testing.T, resp *httptest.ResponseRecorder) v2ChangedAfterTestPage {
	t.Helper()
	if resp.Code != http.StatusOK {
		t.Fatalf("changed_after page: status=%d body=%s", resp.Code, resp.Body.String())
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode changed_after page: %v body=%s", err, resp.Body.String())
	}
	for _, member := range []string{"changed_through", "changed_complete", "total"} {
		if _, ok := members[member]; !ok {
			t.Fatalf("changed_after page omits %s: %s", member, resp.Body.String())
		}
	}
	if string(members["total"]) != "null" {
		t.Fatalf("changed_after page total=%s, want null: %s", members["total"], resp.Body.String())
	}
	decodeV2IssueListPage(t, resp)
	page := decodeBody[v2ChangedAfterTestPage](t, resp)
	for i, item := range page.Items {
		if item.LastEventID == nil {
			t.Fatalf("changed_after item %s has last_event_id null: %s", item.Key, resp.Body.String())
		}
		if i > 0 && compareChanged(page.Items[i-1], item) >= 0 {
			t.Fatalf("changed_after item %s (%d) follows %s (%d): not in the order of last_event_id, then key",
				item.Key, *item.LastEventID, page.Items[i-1].Key, *page.Items[i-1].LastEventID)
		}
	}
	return page
}

// withQuery is target with query added to its query string.
func withQuery(target, query string) string {
	if strings.Contains(target, "?") {
		return target + "&" + query
	}
	return target + "?" + query
}

// fromCursor is target read with changed_after=cursor.
func fromCursor(target string, cursor int64) string {
	return withQuery(target, "changed_after="+strconv.FormatInt(cursor, 10))
}

// maxChangedPages bounds how many pages readChangedPages reads before it fails.
const maxChangedPages = 60

// readChangedPages reads target's changed_after pages from cursor, each from the changed_through of
// the page before, until one answers changed_complete, and answers every item joined and every
// page. It fails on an item answered twice, on an item at or below the cursor its page was read
// from, on a page that did not move a cursor it left incomplete, and past maxChangedPages pages.
func readChangedPages(t *testing.T, read func(target string) v2ChangedAfterTestPage, target string, cursor int64) ([]v2IssueListTestItem, []v2ChangedAfterTestPage) {
	t.Helper()
	var items []v2IssueListTestItem
	var pages []v2ChangedAfterTestPage
	seen := map[string]bool{}
	for len(pages) < maxChangedPages {
		page := read(fromCursor(target, cursor))
		pages = append(pages, page)
		for _, item := range page.Items {
			if *item.LastEventID <= cursor {
				t.Fatalf("%s from changed_after=%d answered %s at last_event_id %d, not after the cursor", target, cursor, item.Key, *item.LastEventID)
			}
			if seen[item.Key] {
				t.Fatalf("%s answered %s twice across its pages", target, item.Key)
			}
			seen[item.Key] = true
			items = append(items, item)
		}
		if page.ChangedComplete {
			return items, pages
		}
		if page.ChangedThrough <= cursor {
			t.Fatalf("%s from changed_after=%d answered changed_through %d and changed_complete false: the cursor did not move", target, cursor, page.ChangedThrough)
		}
		cursor = page.ChangedThrough
	}
	t.Fatalf("%s read %d changed_after pages and none answered changed_complete", target, len(pages))
	return nil, nil
}

// changedOracle is every issue of issues whose newest event (max(events.id), read from the log
// apart from issue_last_event) is above cursor and not above horizon, and that keep accepts
// (every one where keep is nil), in the order of that id, then key.
func changedOracle(issues map[string]storedIssueMeta, cursor, horizon int64, keep func(storedIssueMeta) bool) []storedIssueMeta {
	var want []storedIssueMeta
	for _, m := range issues {
		if m.LastEventID == nil || *m.LastEventID <= cursor || *m.LastEventID > horizon {
			continue
		}
		if keep != nil && !keep(m) {
			continue
		}
		want = append(want, m)
	}
	slices.SortFunc(want, func(a, b storedIssueMeta) int {
		if c := cmp.Compare(*a.LastEventID, *b.LastEventID); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return want
}

// requireChangedItems fails unless got holds exactly want's issues, in want's order, each with the
// oracle's last_event_id.
func requireChangedItems(t *testing.T, label string, got []v2IssueListTestItem, want []storedIssueMeta) {
	t.Helper()
	if len(got) != len(want) {
		gotKeys := make([]string, len(got))
		for i, item := range got {
			gotKeys[i] = item.Key
		}
		wantKeys := make([]string, len(want))
		for i, m := range want {
			wantKeys[i] = m.Key
		}
		t.Fatalf("%s: answered %d issues, want %d\ngot  %v\nwant %v", label, len(got), len(want), gotKeys, wantKeys)
	}
	for i, item := range got {
		if item.Key != want[i].Key || *item.LastEventID != *want[i].LastEventID {
			t.Fatalf("%s: item[%d] = %s at %d, want %s at %d", label, i, item.Key, *item.LastEventID, want[i].Key, *want[i].LastEventID)
		}
	}
}

// underTheSharedWaitCounted is underTheSharedWait (references_test.go) keeping the request's
// countedRead mark, so a read measured through v2IssueScanRig.measureRequest of a server on a held
// clock waits for the horizon under the shared wait and has its statements traced still.
func underTheSharedWaitCounted(t *testing.T, what string, handler http.Handler) http.Handler {
	ctx := testwait.Context(t)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestContext := ctx
		if mark := r.Context().Value(countedRead{}); mark != nil {
			requestContext = context.WithValue(ctx, countedRead{}, mark)
		}
		handler.ServeHTTP(w, r.WithContext(requestContext))
		if ctx.Err() != nil {
			t.Errorf("%s: the read still waited for the horizon at the shared wait's give-up (%v)", what, ctx.Err())
		}
	})
}

// assertNoUnclassified fails unless every scan of issues and of issue_last_event in rep belongs to
// one of R1's parts.
func assertNoUnclassified(t *testing.T, label string, rep issueScanReport) {
	t.Helper()
	if bad := rep.unclassified(); len(bad) > 0 {
		t.Errorf("%s has %d unclassified scans of issues or issue_last_event:\n%s\noutlines:\n%s", label, len(bad), rep.summary(), strings.Join(rep.Outlines, "\n"))
	}
}

// requireExaminedAtMost fails unless every statement of rep that examined through changed_candidates
// examined at most bound issues, under both plans, and rep holds no scan of issues outside R1's
// parts (assertNoUnclassified).
func requireExaminedAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	assertNoUnclassified(t, label, rep)
	examined, ok := rep.maxExamined()
	if !ok {
		t.Errorf("%s: no statement examined issues through changed_candidates\n%s", label, strings.Join(rep.Outlines, "\n"))
		return
	}
	if examined > bound {
		t.Errorf("%s: a statement examined %.0f issues, want at most %.0f\n%s", label, examined, bound, strings.Join(rep.Outlines, "\n"))
	}
}

// requireIndexEntriesAtMost fails unless, under each plan, rep's statements walk the starting set
// through index of issue_last_event alone and read at most bound of its entries, and read at most
// bound rows of issues beside them, the walked issues' own by issues_pkey.
func requireIndexEntriesAtMost(t *testing.T, label string, rep issueScanReport, index string, bound float64) {
	t.Helper()
	for kind, scans := range map[string][]issueScanRecord{"custom": rep.Custom, "generic": rep.Generic} {
		entries, rows, through := 0.0, 0.0, 0
		for _, s := range scans {
			if s.Part != issueScanStart {
				continue
			}
			switch {
			case s.Relation == lastEventTable && s.Node.Index == index:
				entries += s.RowsRead
				through++
			case s.Relation == issuesTable && s.Node.Index == "issues_pkey":
				rows += s.RowsRead
			default:
				t.Errorf("%s (%s): the starting set is scanned through %s's %q, want %s and the walked issues' issues_pkey\n%s", label, kind, s.Relation, s.Node.Index, index, rep.summary())
			}
		}
		if through == 0 {
			t.Errorf("%s (%s): no scan of %s\n%s", label, kind, index, rep.summary())
		}
		if entries > bound {
			t.Errorf("%s (%s): read %.0f entries of %s, want at most %.0f\n%s", label, kind, entries, index, bound, rep.summary())
		}
		if rows > bound {
			t.Errorf("%s (%s): read %.0f rows of issues for the walked entries, want at most %.0f\n%s", label, kind, rows, bound, rep.summary())
		}
	}
}

// requireLastEventStartAtMost fails unless, under each plan, no statement of rep read more than
// bound entries of issue_last_event for its starting set: a changed_after read's walk in its
// order, or the rows of the set it starts from, read by key.
func requireLastEventStartAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	for _, kind := range []string{"custom", "generic"} {
		if read := rep.maxStatementRowsOf(kind, lastEventTable, issueScanStart); read > bound {
			t.Errorf("%s (%s): a statement read %.0f entries of issue_last_event, want at most %.0f\n%s", label, kind, read, bound, rep.summary())
		}
	}
}

// requireStartAtMost fails unless, under each plan, no statement of rep read more than bound rows
// of issues, or more than bound entries of issue_last_event (requireLastEventStartAtMost), for its
// starting set: a changed_after read's walk.
func requireStartAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	for _, kind := range []string{"custom", "generic"} {
		if start := rep.maxStatementRows(kind, issueScanStart); start > bound {
			t.Errorf("%s (%s): a statement read %.0f rows of issues for its walk, want at most %.0f\n%s", label, kind, start, bound, rep.summary())
		}
	}
	requireLastEventStartAtMost(t, label, rep, bound)
}

// requirePageItemsAtMost fails unless, under each plan, each statement of rep read at most as many
// rows of issues for its page's items (issueScanPageItem) as items hold: each item's own row, its
// direct children, which progress counts, and its blockers' rows, which blocked_by reads by key.
// Both counts take the rows the reader may not read, which the statements read and then drop.
func requirePageItemsAtMost(t *testing.T, label string, database *store.Store, rep issueScanReport, items []v2IssueListTestItem) {
	t.Helper()
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.Key
	}
	var children, blockers float64
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from issues where parent_key = any($1::text[])),
		       (select count(*) from issue_links where issue_key = any($1::text[]) and kind = 'blocked_by')`,
		keys).Scan(&children, &blockers); err != nil {
		t.Fatalf("%s: count the children and the blockers of its page's items: %v", label, err)
	}
	bound := float64(len(keys)) + children + blockers
	for kind, scans := range map[string][]issueScanRecord{"custom": rep.Custom, "generic": rep.Generic} {
		read, rounding := map[int]float64{}, map[int]float64{}
		for _, s := range scans {
			if s.Relation == issuesTable && s.Part == issueScanPageItem {
				_, r := v2NodeRows(s.Node)
				read[s.Statement] += s.RowsRead
				rounding[s.Statement] += r
			}
		}
		for statement, rows := range read {
			if rows-rounding[statement] > bound {
				t.Errorf("%s (%s stmt#%d): read %.0f rows of issues for its page's items, want at most %.0f: the %d items' own rows, their %.0f children and their %.0f blockers' rows\n%s",
					label, kind, statement, rows, bound, len(keys), children, blockers, rep.summary())
			}
		}
	}
}

// totalIssueRows sums every scan of issues under planKind, whatever part it fits.
func totalIssueRows(rep issueScanReport, planKind string) float64 {
	return totalRowsOf(rep, planKind, issuesTable)
}

// totalRowsOf sums every scan of relation under planKind, whatever part it fits.
func totalRowsOf(rep issueScanReport, planKind, relation string) float64 {
	total := 0.0
	for _, rows := range rep.rowsByPartOf(planKind, relation) {
		total += rows
	}
	return total
}

// totalIssueRowsWithoutHeapFetches sums, over every scan of issues under planKind, the rows each
// scan read (collectIssueScans) less its heap fetches: totalIssueRows less the heap fetches of
// index-only scans, which visit again a row the scan already counts.
func totalIssueRowsWithoutHeapFetches(rep issueScanReport, planKind string) float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	total := 0.0
	for _, s := range scans {
		if s.Relation == issuesTable {
			total += s.RowsRead - s.Node.HeapFetches
		}
	}
	return total
}

// builtV2IssueListTexts reads every text the /api/v2 builder writes, by its inventory name, from
// served (server.V2IssueListTexts), through reflection, so the test compiles at the base too,
// where the builder does not exist and the map is empty.
func builtV2IssueListTexts(served any) map[string]string {
	if method := reflect.ValueOf(served).MethodByName("V2IssueListTexts"); method.IsValid() {
		return method.Call(nil)[0].Interface().(map[string]string)
	}
	return map[string]string{}
}

// changedStatement is the one statement of rep whose text is texts' text named name.
func changedStatement(t *testing.T, rep issueScanReport, texts map[string]string, name string) speedStatement {
	t.Helper()
	text, ok := texts[name]
	if !ok {
		t.Fatalf("the /api/v2 builder writes no text %q", name)
	}
	for _, statement := range rep.Statements {
		if statement.sql == text {
			return statement
		}
	}
	t.Fatalf("the request sent no %s statement", name)
	return speedStatement{}
}

// changedAfterBound is the most issues one changed_after read examines: the spec's 1,000 (spec
// v11's rule), which the tests hold the server to as the spec states it.
const changedAfterBound = 1000

// changedAfterLiveRole is the role the changed_after tests route issues to, which their fake
// listener's roster holds, so those routes are live.
const changedAfterLiveRole = "changed-after-live"

// changedAfterFixture is what the changed_after tests write beside AccessTree, by SQL as the seed
// writes its rows (issuelistseed), and each row's changes after a cursor of its own (change). None
// of its issues has an event until a row changes it.
type changedAfterFixture struct {
	t        *testing.T
	database *store.Store
	// flat are 1,500 open issues of P02 with no parent, priority, route or relation, the changes
	// another issue's change hides behind; retro, the 1,201st, stands in retro and the rest in todo.
	flat  []string
	retro string
	// anchor is the root of P03's tree: 30 children with 49 children each, the 1,500 descendants.
	anchor      string
	descendants []string
	// priorityChild, of P04, has no priority of its own and sits under priorityParent, of priority 1.
	priorityParent, priorityChild string
	// advancesChild is the AccessTree issue that inherits advancesPriority from its parent, the
	// tree root's first child, which states it.
	advancesChild, advancesPriority string
	// parentOf99, of P05, has 99 children.
	parentOf99 string
	children99 []string
	// referenced is the P06 issue ghRef, a GitHub reference, links.
	referenced, ghRef string
	// live is a P06 issue routed to changedAfterLiveRole, and routedParent another, with five
	// children of its own.
	live, routedParent string
	// hidden are 1,500 issues of the private project.
	hidden []string
}

// fixtureIssue is one issue changedAfterFixture writes.
type fixtureIssue struct {
	key, project, status string
	number               int
	parent, route        *string
	priority             *int16
}

// newChangedAfterFixture writes the fixture's projects and issues over a database AccessTree is
// seeded on, and analyzes it.
func newChangedAfterFixture(t *testing.T, database *store.Store, corpus issuelistseed.Corpus) *changedAfterFixture {
	t.Helper()
	ctx := t.Context()
	f := &changedAfterFixture{t: t, database: database, ghRef: "example-org/example-repo#4243"}
	var rows []fixtureIssue
	add := func(project string, number int, status, parent, route string, priority *int16) string {
		row := fixtureIssue{key: fmt.Sprintf("%s-%d", project, number), project: project, status: status, number: number, priority: priority}
		if parent != "" {
			row.parent = &parent
		}
		if route != "" {
			row.route = &route
		}
		rows = append(rows, row)
		return row.key
	}
	for n := 1; n <= 1500; n++ {
		status := "todo"
		if n == 1201 {
			status = "retro"
		}
		f.flat = append(f.flat, add("P02", n, status, "", "", nil))
	}
	f.retro = f.flat[1200]
	f.anchor = add("P03", 1, "todo", "", "", nil)
	number := 1
	for range 30 {
		number++
		child := add("P03", number, "todo", f.anchor, "", nil)
		f.descendants = append(f.descendants, child)
		for range 49 {
			number++
			f.descendants = append(f.descendants, add("P03", number, "todo", child, "", nil))
		}
	}
	one := int16(1)
	f.priorityParent = add("P04", 1, "todo", "", "", &one)
	f.priorityChild = add("P04", 2, "todo", f.priorityParent, "", nil)
	f.parentOf99 = add("P05", 1, "todo", "", "", nil)
	for n := 2; n <= 100; n++ {
		f.children99 = append(f.children99, add("P05", n, "todo", f.parentOf99, "", nil))
	}
	route := "role:" + changedAfterLiveRole
	f.referenced = add("P06", 1, "todo", "", "", nil)
	f.live = add("P06", 2, "todo", "", route, nil)
	f.routedParent = add("P06", 3, "todo", "", route, nil)
	for n := 4; n <= 8; n++ {
		add("P06", n, "todo", f.routedParent, "", nil)
	}
	for n := 100001; n <= 101500; n++ {
		f.hidden = append(f.hidden, add(corpus.PrivateProject, n, "todo", "", "", nil))
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, next_number)
		select key, 'Changed-after fixture ' || key, 'person-0', 2000 from unnest($1::text[]) as p(key)
	`, []string{"P02", "P03", "P04", "P05", "P06"}); err != nil {
		t.Fatalf("write the fixture's projects: %v", err)
	}
	keys, projects, statuses := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	numbers := make([]int32, len(rows))
	parents, routes := make([]*string, len(rows)), make([]*string, len(rows))
	priorities := make([]*int16, len(rows))
	for i, row := range rows {
		keys[i], projects[i], statuses[i], numbers[i] = row.key, row.project, row.status, int32(row.number)
		parents[i], routes[i], priorities[i] = row.parent, row.route, row.priority
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, route, priority, created_by, rank)
		select u.key, u.project, u.number, 'Changed-after fixture issue ' || u.key, u.status, u.parent, u.route, u.priority,
		       '{"kind":"user","id":"person-0"}'::jsonb, lpad(u.number::text, 8, '0')
		from unnest($1::text[], $2::text[], $3::int[], $4::text[], $5::text[], $6::text[], $7::smallint[])
		     as u(key, project, number, status, parent, route, priority)
	`, keys, projects, numbers, statuses, parents, routes, priorities); err != nil {
		t.Fatalf("write the fixture's issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/example-org/example-repo/issues/4243', 'github_issue')
	`, f.referenced); err != nil {
		t.Fatalf("link %s to %s: %v", f.referenced, f.ghRef, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select c.key from issues c
		where c.parent_key = (select key from issues where parent_key = $1 order by number limit 1)
		  and c.project_key = $2
		order by c.number limit 1
	`, corpus.Root, corpus.PublicProject).Scan(&f.advancesChild); err != nil {
		t.Fatalf("read the child of the first child of %s: %v", corpus.Root, err)
	}
	f.advancesPriority = "access-01"
	if !slices.ContainsFunc(corpus.Priorities, func(p issuelistseed.PriorityList) bool { return p.ID == f.advancesPriority }) {
		t.Fatalf("AccessTree holds no priority %s: %+v", f.advancesPriority, corpus.Priorities)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	return f
}

// maxEventID is the newest event id of the fixture's database.
func (f *changedAfterFixture) maxEventID() int64 {
	f.t.Helper()
	var id int64
	if err := f.database.Pool.QueryRow(f.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		f.t.Fatalf("read the newest event id: %v", err)
	}
	return id
}

// change appends one event to each of keys, in that order, in one statement of a transaction that
// takes its transaction id first, as events.Broker.Append's does (the horizon's writer invariant,
// TestOnlyTheBrokerInsertsEvents), so the events' ids rise in keys' order; each issue's last_seq
// moves with its event's seq. It answers each event's id by its issue.
func (f *changedAfterFixture) change(keys ...string) map[string]int64 {
	f.t.Helper()
	ctx := f.t.Context()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		f.t.Fatalf("begin the changes: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		f.t.Fatalf("take the changes' transaction id: %v", err)
	}
	rows, err := tx.Query(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select k.key, i.last_seq + 1, 'issue.updated', '{"kind":"user","id":"person-0"}'::jsonb, '{}'::jsonb, false
		from unnest($1::text[]) with ordinality as k(key, ord)
		join issues i on i.key = k.key
		order by k.ord
		returning issue_key, id
	`, keys)
	if err != nil {
		f.t.Fatalf("append the changes: %v", err)
	}
	ids := make(map[string]int64, len(keys))
	for rows.Next() {
		var key string
		var id int64
		if err := rows.Scan(&key, &id); err != nil {
			f.t.Fatalf("scan a change: %v", err)
		}
		ids[key] = id
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("append the changes: %v", err)
	}
	if len(ids) != len(keys) {
		f.t.Fatalf("appended %d changes for %d keys", len(ids), len(keys))
	}
	if _, err := tx.Exec(ctx, `update issues set last_seq = last_seq + 1 where key = any($1::text[])`, keys); err != nil {
		f.t.Fatalf("move the changed issues' last_seq: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		f.t.Fatalf("commit the changes: %v", err)
	}
	for i := 1; i < len(keys); i++ {
		if ids[keys[i]] <= ids[keys[i-1]] {
			f.t.Fatalf("change of %s drew id %d after %s's %d: the ids do not rise in the order of the keys", keys[i], ids[keys[i]], keys[i-1], ids[keys[i-1]])
		}
	}
	return ids
}

// changeOutOfOrder appends one event on first through broker in a transaction it holds open (the
// lower id, low), then one on second in a transaction it commits (high), so the higher id commits
// first; end commits the first transaction where commit says so and rolls it back otherwise.
func changeOutOfOrder(t *testing.T, database *store.Store, broker *events.Broker, first, second string) (low, high int64, end func(commit bool)) {
	t.Helper()
	ctx := t.Context()
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lower id's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	appendOn := func(tx pgx.Tx, key string) int64 {
		t.Helper()
		event, err := broker.Append(ctx, tx, model.Event{
			IssueKey: new(key), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "person-0"}, Payload: map[string]any{},
		})
		if err != nil {
			t.Fatalf("append on %s: %v", key, err)
		}
		return event.ID
	}
	low = appendOn(open, first)
	committed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the higher id's transaction: %v", err)
	}
	defer func() { _ = committed.Rollback(context.Background()) }()
	high = appendOn(committed, second)
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the higher id: %v", err)
	}
	if high <= low {
		t.Fatalf("event ids %d (open) and %d (committed) are not out of commit order, so the row proves nothing", low, high)
	}
	return low, high, func(commit bool) {
		t.Helper()
		if !commit {
			if err := open.Rollback(ctx); err != nil {
				t.Fatalf("roll back the lower id: %v", err)
			}
			return
		}
		if err := open.Commit(ctx); err != nil {
			t.Fatalf("commit the lower id: %v", err)
		}
	}
}

// cutChangedAfterRead sends the changed_after read target to handler, whose server runs on fake,
// and answers it once the read has waited out changedAfterSinceWait on fake: once the read has
// armed its wait for the horizon (sinceHorizon), due changedAfterSinceWait past fake's present, the
// test moves fake to that deadline, and the read answers at the horizon it then finds
// (Horizon.Safe). A read that answers before the move did not wait for the horizon, and one that
// arms no wait due then waits longer than its bound (a read under referencesSinceWait arms one due
// a second past fake's present), so a writer's slow commit would add that much to the read; either
// fails the test.
func cutChangedAfterRead(t *testing.T, fake *clocktest.Fake, handler http.Handler, target, what string) v2ChangedAfterTestPage {
	t.Helper()
	due := fake.Now().Add(changedAfterSinceWait)
	answered := startRead(t, handler, target)
	answeredEarly := func() {
		select {
		case early := <-answered:
			t.Fatalf("%s answered (status=%d body=%s) before the server's clock reached the end of its wait for the horizon, %s: it did not wait for the horizon",
				what, early.Code, early.Body.String(), due)
		default:
		}
	}
	testwait.Until(t, fmt.Sprintf("%s to arm its wait for the horizon on the server's clock, due at %s", what, due), func() ([]time.Time, bool) {
		answeredEarly()
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, due.Equal)
	})
	answeredEarly()
	fake.Set(due)
	return decodeChangedAfterPage(t, testwait.Receive(t, what+", once the server's clock reached the end of its wait for the horizon", answered))
}

// TestTheChangedAfterFilterAnswersEachIssueChangedAfterTheCursor holds changed_after= on both
// /api/v2 issue-list routes to the cursor's contract (spec v8 to v11) over AccessTree and the
// changed_after fixture (changedAfterFixture), one row after another, each with its own cursor:
// the exact set and order, total null and last_event_id on each item, a read from changed_through,
// an issue changed twice, changed_after=0, pages that fill and reads that examine every issue up to
// the horizon, the sparse status=retro read over 1,500 changes, 1,500 changes of the private
// project, none of which a reader who may not read it examines or names in changed_through,
// ancestor=, inherited priority= and advances=, key= and ref= behind 1,500 changes, a dense page, a
// parent of 99 children, a cursor above the horizon, route_status=live past the first 1,000, the
// offset and the cursor's refusals, child.added, a task-progress reconciliation, and the horizon
// held by a lower event id open while a higher one commits, then committed or rolled back. Reads
// whose rows the rule bounds are replayed under EXPLAIN (v2IssueScanRig). The negative controls: a
// text with no limit of 1,000 examines all 1,500 changes of the sparse row, the project-wide
// priority terms read every issue of the project, and a scan of every issue's changes in order for
// key= reads the 1,500 other changes; the count names each.
//
// Base verdict: fails at the base commit (changed_after is 400 QUERY_KEY_UNKNOWN, and no item
// carries last_event_id). At #6938's head 121f2e14 and at be0567fb the private project's row
// fails: the outsider's examined 1,000 are private changes and its changed_through names one.
func TestTheChangedAfterFilterAnswersEachIssueChangedAfterTheCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	fixture := newChangedAfterFixture(t, database, corpus)
	roster.set("ses_changed_after_live", changedAfterLiveRole)

	sent := &storetest.SentStatements{}
	trace := &speedTrace{}
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SentStore(t, database, sent), tracer: trace,
		envoyURL: listenerURL, clock: clocktest.Held(), settle: pastTheRun,
	})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	rig := &v2IssueScanRig{database: database, handler: underTheSharedWaitCounted(t, "a changed_after read", handler), sent: sent, trace: trace}
	owner, outsider, member := corpus.Owner, corpus.Outsider, corpus.Member

	read := func(t *testing.T, login, target string) v2ChangedAfterTestPage {
		t.Helper()
		resp := httptest.NewRecorder()
		rig.handler.ServeHTTP(resp, newDispatchRequest(t, http.MethodGet, target, nil, login))
		return decodeChangedAfterPage(t, resp)
	}
	readAs := func(t *testing.T, login string) func(string) v2ChangedAfterTestPage {
		return func(target string) v2ChangedAfterTestPage { return read(t, login, target) }
	}
	measured := func(t *testing.T, login, target string) (v2ChangedAfterTestPage, issueScanReport) {
		t.Helper()
		resp, rep := rig.measureRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, login))
		return decodeChangedAfterPage(t, resp), rep
	}
	visibleTo := func(login string) func(storedIssueMeta) bool {
		return func(m storedIssueMeta) bool { return login != outsider || m.Project != corpus.PrivateProject }
	}

	t.Run("the exact set and order, pages that fill and reads that examine every issue up to the horizon", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		var pa []string
		for _, key := range corpus.Keys {
			if issues[key].Project == corpus.PublicProject && len(pa) < 10 {
				pa = append(pa, key)
			}
		}
		cursor := fixture.maxEventID()
		// The P02 issues change in the reverse of their keys' order, the PA ones between them.
		var order []string
		for i := 29; i >= 0; i-- {
			order = append(order, fixture.flat[i])
			if i%3 == 0 {
				order = append(order, pa[i/3])
			}
		}
		fixture.change(order...)
		twice := []string{fixture.flat[25], fixture.flat[3], pa[2], fixture.flat[17]}
		second := fixture.change(twice...)
		horizon := fixture.maxEventID()
		issues = loadStoredIssues(t, database)
		all := changedOracle(issues, cursor, horizon, nil)
		if len(all) != 40 {
			t.Fatalf("the row changed %d issues, want 40", len(all))
		}

		page := read(t, owner, fromCursor("/api/v2/issues?limit=250", cursor))
		requireChangedItems(t, "one page of 250", page.Items, all)
		if !page.ChangedComplete || page.ChangedThrough != horizon {
			t.Fatalf("one page of 250: changed_through=%d changed_complete=%v, want the horizon %d and true", page.ChangedThrough, page.ChangedComplete, horizon)
		}
		for _, key := range twice {
			for _, item := range page.Items {
				if item.Key == key && *item.LastEventID != second[key] {
					t.Fatalf("%s, changed twice, answered at %d, want its newest change %d", key, *item.LastEventID, second[key])
				}
			}
		}

		items, pages := readChangedPages(t, readAs(t, owner), "/api/v2/issues?limit=10", cursor)
		requireChangedItems(t, "pages of 10", items, all)
		if len(pages) != 4 {
			t.Fatalf("pages of 10 read %d pages, want 4", len(pages))
		}
		for i, p := range pages {
			last := *p.Items[len(p.Items)-1].LastEventID
			switch {
			case len(p.Items) != 10:
				t.Fatalf("page %d holds %d items, want 10", i, len(p.Items))
			case i < 3 && (p.ChangedComplete || p.ChangedThrough != last):
				t.Fatalf("page %d filled with more changes after it: changed_through=%d changed_complete=%v, want its last item's %d and false", i, p.ChangedThrough, p.ChangedComplete, last)
			case i == 3 && (!p.ChangedComplete || p.ChangedThrough != horizon || last != horizon):
				t.Fatalf("the last page filled at the horizon %d: changed_through=%d changed_complete=%v last item %d, want the horizon and true", horizon, p.ChangedThrough, p.ChangedComplete, last)
			}
		}
		unfilled := read(t, owner, fromCursor("/api/v2/issues?limit=41", cursor))
		if len(unfilled.Items) != 40 || !unfilled.ChangedComplete || unfilled.ChangedThrough != horizon {
			t.Fatalf("limit=41 over 40 changes: %d items, changed_through=%d changed_complete=%v, want 40, the horizon %d and true",
				len(unfilled.Items), unfilled.ChangedThrough, unfilled.ChangedComplete, horizon)
		}
		afterFirst := read(t, owner, fromCursor("/api/v2/issues?limit=250", pages[0].ChangedThrough))
		requireChangedItems(t, "a read from the first page's changed_through", afterFirst.Items, all[10:])

		inP02 := changedOracle(issues, cursor, horizon, func(m storedIssueMeta) bool { return m.Project == "P02" })
		for _, target := range []string{"/api/v2/issues?project=P02&limit=250", "/api/v2/projects/P02/issues?limit=250"} {
			page := read(t, owner, fromCursor(target, cursor))
			requireChangedItems(t, target, page.Items, inP02)
			if !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s: changed_through=%d changed_complete=%v, want the horizon %d and true", target, page.ChangedThrough, page.ChangedComplete, horizon)
			}
		}
		projectItems, _ := readChangedPages(t, readAs(t, owner), "/api/v2/projects/P02/issues?limit=7", cursor)
		requireChangedItems(t, "the project route in pages of 7", projectItems, inP02)
	})

	t.Run("changed_after=0 answers every issue with an event and not the one with none", func(t *testing.T) {
		horizon := fixture.maxEventID()
		issues := loadStoredIssues(t, database)
		if issues[corpus.Eventless].LastEventID != nil {
			t.Fatalf("%s has an event, so the row proves nothing", corpus.Eventless)
		}
		for _, login := range []string{owner, outsider} {
			items, _ := readChangedPages(t, readAs(t, login), "/api/v2/issues?limit=250", 0)
			requireChangedItems(t, "changed_after=0 as "+login, items, changedOracle(issues, 0, horizon, visibleTo(login)))
		}
		eventless := decodeV2IssueListPage(t, func() *httptest.ResponseRecorder {
			resp := httptest.NewRecorder()
			rig.handler.ServeHTTP(resp, newDispatchRequest(t, http.MethodGet, "/api/v2/issues?key="+corpus.Eventless, nil, owner))
			return resp
		}())
		if len(eventless.Items) != 1 || eventless.Items[0].LastEventID != nil {
			t.Fatalf("%s with no event: %+v, want one item with last_event_id null", corpus.Eventless, eventless.Items)
		}
	})

	t.Run("the sparse status=retro read over 1,500 changed issues", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat...)
		horizon := fixture.maxEventID()
		const target = "/api/v2/issues?status=retro&limit=50"
		first, rep := measured(t, owner, fromCursor(target, cursor))
		requireExaminedAtMost(t, "the first read", rep, changedAfterBound)
		if len(first.Items) != 0 || first.ChangedComplete || first.ChangedThrough != ids[fixture.flat[changedAfterBound-1]] {
			t.Fatalf("the first read: %v changed_through=%d changed_complete=%v, want no item, the 1,000th change %d and false",
				first.keys(), first.ChangedThrough, first.ChangedComplete, ids[fixture.flat[changedAfterBound-1]])
		}
		next, nextRep := measured(t, owner, fromCursor(target, first.ChangedThrough))
		requireExaminedAtMost(t, "the read from its changed_through", nextRep, changedAfterBound)
		if !slices.Equal(next.keys(), []string{fixture.retro}) || !next.ChangedComplete || next.ChangedThrough != horizon {
			t.Fatalf("the read from changed_through: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				next.keys(), next.ChangedThrough, next.ChangedComplete, fixture.retro, horizon)
		}

		// The control: the page statement with no limit of 1,000 (its walk's bound raised past every
		// change) goes on until its page fills.
		statement := changedStatement(t, rep, builtV2IssueListTexts(served), "changed_after_paged")
		bound := fmt.Sprintf("w.examined < %d", changedAfterBound)
		unbounded := strings.Replace(statement.sql, bound, "w.examined < 1000000000", 1)
		if unbounded == statement.sql {
			t.Fatalf("the page statement holds no %q to take out", bound)
		}
		control := analyzeStatementsIssuesScans(t, database, []speedStatement{{sql: unbounded, arguments: statement.arguments}}, false)
		if examined, _ := control.maxExamined(); examined < float64(len(fixture.flat)) {
			t.Errorf("control: the text with no limit of 1,000 examined %.0f issues, want all %d, so the count cannot tell it", examined, len(fixture.flat))
		} else {
			t.Logf("control: the text with no limit of 1,000 examined %.0f issues, which the count of %d flags", examined, changedAfterBound)
		}
	})

	// The outsider's reads examine no change of the private project: 3 changes of P02, then one of
	// each of the 1,500 private issues, then one more of P02. Each of its reads answers what it
	// answers where the private project holds no change (pagesWithoutPrivate, from the public
	// changes alone): no changed_through names a private event, and the 1,000 a read examines are
	// the reader's own. project=PB beside P02 reads P02 alone, and project=PB alone answers as a
	// project with no change and sends no statement that reads issues or issue_last_event. The
	// member reads the private changes.
	t.Run("the outsider's reads examine no change of the private project", func(t *testing.T) {
		cursor := fixture.maxEventID()
		public := slices.Clone(fixture.flat[:4])
		ids := fixture.change(public[:3]...)
		maps.Copy(ids, fixture.change(fixture.hidden...))
		maps.Copy(ids, fixture.change(public[3]))
		horizon := fixture.maxEventID()
		private := map[int64]bool{}
		for _, key := range fixture.hidden {
			private[ids[key]] = true
		}
		// pagesWithoutPrivate are the pages of limit from cursor where keys are every change after
		// it: a page that fills ends at its last item, complete only at the horizon, and the last
		// page, which does not, ends at the horizon, complete.
		type changedPage struct {
			keys     []string
			through  int64
			complete bool
		}
		pagesWithoutPrivate := func(keys []string, limit int) []changedPage {
			var pages []changedPage
			for start := 0; ; start += limit {
				page := keys[start:min(start+limit, len(keys))]
				if len(page) < limit {
					return append(pages, changedPage{slices.Clone(page), horizon, true})
				}
				last := ids[page[len(page)-1]]
				pages = append(pages, changedPage{slices.Clone(page), last, last == horizon})
				if last == horizon {
					return pages
				}
			}
		}
		for _, row := range []struct {
			query     string
			keys      []string
			scansNone bool
		}{
			{"", public, false},
			{"&project=P02&project=" + corpus.PrivateProject, public, false},
			{"&project=" + corpus.PrivateProject, nil, true},
		} {
			for _, limit := range []int{2, 50} {
				target := "/api/v2/issues?limit=" + strconv.Itoa(limit) + row.query
				want := pagesWithoutPrivate(row.keys, limit)
				from := cursor
				for index, page := range want {
					var got v2ChangedAfterTestPage
					if row.scansNone {
						response, rep := rig.measureRequestThatMayReadNothing(t, newDispatchRequest(t, http.MethodGet, fromCursor(target, from), nil, outsider))
						if len(rep.Statements) != 0 {
							t.Errorf("%s from %d as the outsider: sent %d statements that read issues or issue_last_event, want none, as it names no project the outsider may see\n%s",
								target, from, len(rep.Statements), rep.summary())
						}
						got = decodeChangedAfterPage(t, response)
					} else {
						got = read(t, outsider, fromCursor(target, from))
					}
					if private[got.ChangedThrough] {
						t.Errorf("%s from %d as the outsider: changed_through %d names a private event", target, from, got.ChangedThrough)
					}
					if !slices.Equal(got.keys(), page.keys) || got.ChangedThrough != page.through || got.ChangedComplete != page.complete {
						t.Fatalf("%s page %d from %d as the outsider: %v changed_through=%d changed_complete=%v, want %v, %d and %v, as with no private change",
							target, index, from, got.keys(), got.ChangedThrough, got.ChangedComplete, page.keys, page.through, page.complete)
					}
					from = got.ChangedThrough
				}
			}
		}
		members := read(t, member, fromCursor("/api/v2/issues?limit=50", cursor))
		if want := append(slices.Clone(public[:3]), fixture.hidden[:47]...); !slices.Equal(members.keys(), want) || members.ChangedComplete {
			t.Fatalf("the member's first read: %v changed_complete=%v, want %v and false", members.keys(), members.ChangedComplete, want)
		}
	})

	t.Run("ancestor= of 1,500 changed descendants", func(t *testing.T) {
		cursor := fixture.maxEventID()
		reversed := slices.Clone(fixture.descendants)
		slices.Reverse(reversed)
		fixture.change(reversed...)
		horizon := fixture.maxEventID()
		subtree := map[string]bool{}
		for _, key := range fixture.descendants {
			subtree[key] = true
		}
		want := changedOracle(loadStoredIssues(t, database), cursor, horizon, func(m storedIssueMeta) bool { return subtree[m.Key] })
		var items []v2IssueListTestItem
		from := cursor
		for pages := 0; ; pages++ {
			if pages == maxChangedPages {
				t.Fatalf("ancestor= read %d pages and none answered changed_complete", pages)
			}
			page, rep := measured(t, owner, fromCursor("/api/v2/issues?ancestor="+fixture.anchor+"&limit=250", from))
			label := fmt.Sprintf("ancestor= page %d", pages)
			requireExaminedAtMost(t, label, rep, changedAfterBound)
			requirePageItemsAtMost(t, label, database, rep, page.Items)
			for _, kind := range []string{"custom", "generic"} {
				if start := rep.maxStatementRows(kind, issueScanStart); start > float64(len(fixture.descendants)+2) {
					t.Errorf("%s (%s): a statement read %.0f rows of its starting set, want at most the subtree's %d and the anchor\n%s",
						label, kind, start, len(fixture.descendants), rep.summary())
				}
			}
			requireLastEventStartAtMost(t, label, rep, float64(len(fixture.descendants)))
			items = append(items, page.Items...)
			if page.ChangedComplete {
				if page.ChangedThrough != horizon {
					t.Fatalf("%s: complete at changed_through %d, want the horizon %d", label, page.ChangedThrough, horizon)
				}
				break
			}
			from = page.ChangedThrough
		}
		requireChangedItems(t, "ancestor= joined", items, want)
	})

	t.Run("priority=1 and advances= inherited by 1 of 1,500 changed issues", func(t *testing.T) {
		for _, row := range []struct{ name, query, match string }{
			{"priority=1", "priority=1", fixture.priorityChild},
			{"advances=" + fixture.advancesPriority, "advances=" + fixture.advancesPriority, fixture.advancesChild},
		} {
			cursor := fixture.maxEventID()
			order := append(slices.Clone(fixture.flat[:1200]), row.match)
			fixture.change(append(order, fixture.flat[1200:1499]...)...)
			horizon := fixture.maxEventID()
			var keys []string
			from := cursor
			for pages := 0; ; pages++ {
				if pages == maxChangedPages {
					t.Fatalf("%s read %d pages and none answered changed_complete", row.name, pages)
				}
				page, rep := measured(t, owner, fromCursor("/api/v2/issues?"+row.query+"&limit=50", from))
				label := fmt.Sprintf("%s page %d", row.name, pages)
				requireExaminedAtMost(t, label, rep, changedAfterBound)
				requireStartAtMost(t, label, rep, changedAfterBound)
				requirePageItemsAtMost(t, label, database, rep, page.Items)
				keys = append(keys, page.keys()...)
				if page.ChangedComplete {
					if page.ChangedThrough != horizon {
						t.Fatalf("%s: complete at changed_through %d, want the horizon %d", label, page.ChangedThrough, horizon)
					}
					break
				}
				from = page.ChangedThrough
			}
			if !slices.Equal(keys, []string{row.match}) {
				t.Fatalf("%s answered %v, want [%s], which inherits the match", row.name, keys, row.match)
			}
		}

		// The control: the plain page's keys read (plain_keys) tests priority= by
		// priority_descent, whose seeds read every issue, so every issue of P02 too.
		arguments := []any{
			[]string{"P02"}, []string{}, "", (*time.Time)(nil), []string{}, false, []int16{1}, false,
			(*time.Time)(nil), (*time.Time)(nil), []string{}, false, false, false, false, "", "",
			(*time.Time)(nil), access.VisibilityArgument(model.Viewer{All: true, Open: true}), 50, 0,
		}
		control := analyzeStatementsIssuesScans(t, database, []speedStatement{{sql: v2IssueListBuiltByKey[v2IssueListTextKey{}], arguments: arguments}}, false)
		if read := totalIssueRows(control, "custom"); read < float64(len(fixture.flat)) || len(control.unclassified()) == 0 {
			t.Errorf("control: the project-wide priority terms read %.0f issue rows with %d scans outside the rule, want every issue of P02 (%d) and a flagged scan\n%s",
				read, len(control.unclassified()), len(fixture.flat), control.summary())
		} else {
			t.Logf("control: the project-wide priority terms read %.0f issue rows, which the count flags", read)
		}
	})

	t.Run("key= of one issue behind 1,500 other changes", func(t *testing.T) {
		cursor := fixture.maxEventID()
		fixture.change(fixture.flat...)
		fixture.change(fixture.priorityChild)
		horizon := fixture.maxEventID()
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?key="+fixture.priorityChild, cursor))
		if !slices.Equal(page.keys(), []string{fixture.priorityChild}) || !page.ChangedComplete || page.ChangedThrough != horizon {
			t.Fatalf("key=%s: %v changed_through=%d changed_complete=%v, want the key, the horizon %d and true",
				fixture.priorityChild, page.keys(), page.ChangedThrough, page.ChangedComplete, horizon)
		}
		requireExaminedAtMost(t, "key= behind 1,500", rep, 1)
		blockers := loadIssueBlockers(t, database)
		for _, kind := range []string{"custom", "generic"} {
			// The key's row in each statement, its chain of itself and its parent, the item's own row
			// and its blockers' rows.
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > float64(5+len(blockers[fixture.priorityChild])) {
				t.Errorf("key= behind 1,500 (%s): a statement read %.0f rows of its key, %.0f issue rows in all, want the key's row, its chain and its blockers' rows alone\n%s",
					kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= behind 1,500", rep, 1)

		// The control: a read that scans every issue's changes in order for the key.
		control := analyzeStatementsIssuesScans(t, database, []speedStatement{{sql: `
			with changed_candidates as materialized (
				select l.key, l.last_event_id from issue_last_event l
				where l.last_event_id > $1 and l.last_event_id <= $2 and (l.key || '') = any($3::text[])
				order by l.last_event_id, l.key
				limit 1000
			)
			select key from changed_candidates`, arguments: []any{cursor, horizon, []string{fixture.priorityChild}}}}, false)
		if read := totalRowsOf(control, "custom", lastEventTable); read < float64(len(fixture.flat)) {
			t.Errorf("control: the scan of every issue's changes read %.0f entries of issue_last_event, want the %d other changes, so the count cannot tell it\n%s", read, len(fixture.flat), control.summary())
		} else {
			t.Logf("control: the scan of every issue's changes read %.0f entries of issue_last_event, which the count flags", read)
		}
	})

	t.Run("ref= alone behind 1,500 unrelated changes", func(t *testing.T) {
		cursor := fixture.maxEventID()
		fixture.change(fixture.flat...)
		fixture.change(fixture.referenced)
		horizon := fixture.maxEventID()
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?ref="+url.QueryEscape(fixture.ghRef), cursor))
		if !slices.Equal(page.keys(), []string{fixture.referenced}) || !page.ChangedComplete || page.ChangedThrough != horizon {
			t.Fatalf("ref=%s: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				fixture.ghRef, page.keys(), page.ChangedThrough, page.ChangedComplete, fixture.referenced, horizon)
		}
		requireExaminedAtMost(t, "ref= behind 1,500", rep, 1)
		for _, kind := range []string{"custom", "generic"} {
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > 5 {
				t.Errorf("ref= behind 1,500 (%s): a statement read %.0f rows of its set, %.0f issue rows in all, want the referenced issue's rows alone\n%s",
					kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "ref= behind 1,500", rep, 1)
	})

	t.Run("a dense page of 1,000 readable changes reads at most 51 index entries", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat[:changedAfterBound]...)
		for _, row := range []struct{ target, index string }{
			{"/api/v2/issues?limit=50", "issue_last_event_last_event_id"},
			{"/api/v2/projects/P02/issues?limit=50", "issue_last_event_project_last_event_id"},
			{"/api/v2/issues?project=P02&limit=50", "issue_last_event_project_last_event_id"},
		} {
			page, rep := measured(t, owner, fromCursor(row.target, cursor))
			if !slices.Equal(page.keys(), fixture.flat[:50]) || page.ChangedComplete || page.ChangedThrough != ids[fixture.flat[49]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want the first 50 changes, the 50th's %d and false",
					row.target, page.keys(), page.ChangedThrough, page.ChangedComplete, ids[fixture.flat[49]])
			}
			requireExaminedAtMost(t, row.target, rep, 51)
			requireIndexEntriesAtMost(t, row.target, rep, row.index, 51)
		}
	})

	t.Run("key= of a parent of 99 changed children", func(t *testing.T) {
		cursor := fixture.maxEventID()
		fixture.change(fixture.children99...)
		fixture.change(fixture.parentOf99)
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?key="+fixture.parentOf99, cursor))
		if !slices.Equal(page.keys(), []string{fixture.parentOf99}) {
			t.Fatalf("key=%s answered %v, want the parent alone", fixture.parentOf99, page.keys())
		}
		if children := page.Items[0].Progress.Children; children == nil || children.Total != len(fixture.children99) {
			t.Fatalf("key=%s progress children = %+v, want %d", fixture.parentOf99, children, len(fixture.children99))
		}
		requireExaminedAtMost(t, "key= of the parent of 99", rep, 1)
		blockers := loadIssueBlockers(t, database)
		for _, kind := range []string{"custom", "generic"} {
			parts := rep.rowsByPart(kind)
			if parts[issueScanPageItem] > float64(1+len(fixture.children99)+len(blockers[fixture.parentOf99])) || rep.maxStatementRows(kind, issueScanStart) > 1 || parts[issueScanChain] > 1 {
				t.Errorf("key= of the parent of 99 (%s): read %v, want the key's row, its 99 children for progress, its blockers' rows and no other issue row\n%s", kind, parts, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= of the parent of 99", rep, 1)
	})

	t.Run("a cursor above the horizon", func(t *testing.T) {
		horizon := fixture.maxEventID()
		for _, target := range []string{"/api/v2/issues", "/api/v2/projects/P02/issues", "/api/v2/issues?key=" + fixture.flat[0], "/api/v2/issues?ancestor=" + fixture.anchor} {
			page := read(t, owner, fromCursor(target, horizon+50))
			if len(page.Items) != 0 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s from changed_after=%d with the horizon at %d: %v changed_through=%d changed_complete=%v, want no item, the horizon and true",
					target, horizon+50, horizon, page.keys(), page.ChangedThrough, page.ChangedComplete)
			}
		}
	})

	t.Run("route_status=live whose one match comes after the first 1,000 changes", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat[:changedAfterBound]...)
		fixture.change(fixture.live)
		horizon := fixture.maxEventID()
		first, rep := measured(t, owner, fromCursor("/api/v2/issues?route_status=live", cursor))
		if len(first.Items) != 0 || first.Total != nil || first.ChangedComplete || first.ChangedThrough != ids[fixture.flat[changedAfterBound-1]] {
			t.Fatalf("route_status=live first read: %v total=%v changed_through=%d changed_complete=%v, want no item, a null total, the 1,000th change %d and false",
				first.keys(), first.Total, first.ChangedThrough, first.ChangedComplete, ids[fixture.flat[changedAfterBound-1]])
		}
		requireExaminedAtMost(t, "route_status=live", rep, changedAfterBound)
		requireStartAtMost(t, "route_status=live", rep, changedAfterBound)
		next := read(t, owner, fromCursor("/api/v2/issues?route_status=live", first.ChangedThrough))
		if !slices.Equal(next.keys(), []string{fixture.live}) || !next.ChangedComplete || next.ChangedThrough != horizon {
			t.Fatalf("route_status=live from changed_through: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				next.keys(), next.ChangedThrough, next.ChangedComplete, fixture.live, horizon)
		}
		if status := next.Items[0].RouteStatus; status == nil || *status != model.RouteLive {
			t.Fatalf("%s route_status = %v, want live", fixture.live, status)
		}
	})

	t.Run("the offset and the cursor's refusals", func(t *testing.T) {
		cursor := fixture.maxEventID()
		fixture.change(fixture.flat[:20]...)
		plain := read(t, owner, fromCursor("/api/v2/issues?limit=10", cursor))
		zero := read(t, owner, fromCursor("/api/v2/issues?limit=10&offset=0", cursor))
		if !slices.Equal(plain.keys(), zero.keys()) || plain.ChangedThrough != zero.ChangedThrough || plain.ChangedComplete != zero.ChangedComplete {
			t.Fatalf("offset=0 answered %v through %d, want what no offset answers, %v through %d", zero.keys(), zero.ChangedThrough, plain.keys(), plain.ChangedThrough)
		}
		for _, query := range []string{"changed_after=0&offset=1", "changed_after=-1", "changed_after=x"} {
			for _, route := range []string{"/api/v2/issues", "/api/v2/projects/P02/issues"} {
				resp := httptest.NewRecorder()
				rig.handler.ServeHTTP(resp, newDispatchRequest(t, http.MethodGet, route+"?"+query, nil, owner))
				if code, msg := refusalOf(t, resp); resp.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
					t.Fatalf("%s?%s: status=%d code=%s msg=%q, want 400 INVALID_QUERY", route, query, resp.Code, code, msg)
				}
			}
		}
	})

	t.Run("a child.added on the parent moves the parent", func(t *testing.T) {
		parent := fixture.flat[5]
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "P02", "title": "A child the parent's log names once it is attached", "force": true}, owner)
		if created.Code != http.StatusCreated {
			t.Fatalf("create the child: status=%d body=%s", created.Code, created.Body.String())
		}
		child := decodeBody[model.Issue](t, created)
		cursor := fixture.maxEventID()
		attached := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": parent}, owner)
		if attached.Code != http.StatusOK {
			t.Fatalf("attach %s under %s: status=%d body=%s", child.Key, parent, attached.Code, attached.Body.String())
		}
		var childAdded int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events where issue_key = $1 and type = 'child.added'`, parent).Scan(&childAdded); err != nil {
			t.Fatalf("read %s's child.added: %v", parent, err)
		}
		if childAdded <= cursor {
			t.Fatalf("attaching %s appended no child.added on %s after %d", child.Key, parent, cursor)
		}
		horizon := fixture.maxEventID()
		issues := loadStoredIssues(t, database)
		page := read(t, owner, fromCursor("/api/v2/issues?limit=250", cursor))
		requireChangedItems(t, "the read after the attach", page.Items, changedOracle(issues, cursor, horizon, nil))
		moved := false
		for _, item := range page.Items {
			if item.Key == parent {
				moved = *item.LastEventID >= childAdded
			}
		}
		if !moved || !slices.Contains(page.keys(), child.Key) {
			t.Fatalf("after %s's child.added (%d) the read answered %v, want the parent at or past it and the child %s", parent, childAdded, page.keys(), child.Key)
		}
	})

	t.Run("a task-progress reconciliation that writes no event moves nothing", func(t *testing.T) {
		target := fixture.flat[7]
		cursor := fixture.maxEventID()
		var before *int64
		if err := database.Pool.QueryRow(ctx, `select (select l.last_event_id from issue_last_event l where l.key = $1)`, target).Scan(&before); err != nil {
			t.Fatalf("read %s's last_event_id: %v", target, err)
		}
		if _, err := database.Pool.Exec(ctx, `update issues set tasks_done = null, tasks_total = null, tasks_version = null where key = $1`, target); err != nil {
			t.Fatalf("clear %s's task count: %v", target, err)
		}
		reconcileTaskProgress(t, deps.Docs.(*docs.Service))
		var after *int64
		var version *int32
		if err := database.Pool.QueryRow(ctx, `
			select (select l.last_event_id from issue_last_event l where l.key = i.key), i.tasks_version
			from issues i where i.key = $1
		`, target).Scan(&after, &version); err != nil {
			t.Fatalf("read %s after the reconciliation: %v", target, err)
		}
		if version == nil {
			t.Fatalf("the reconciliation left %s uncounted, so the row proves nothing", target)
		}
		if (before == nil) != (after == nil) || (before != nil && *before != *after) {
			t.Fatalf("the reconciliation moved %s's last_event_id from %v to %v", target, before, after)
		}
		page := read(t, owner, fromCursor("/api/v2/issues", cursor))
		if len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("after the reconciliation changed_after=%d answered %v changed_complete=%v, want no item and true", cursor, page.keys(), page.ChangedComplete)
		}
	})

	t.Run("the horizon held by a lower event id open while a higher one commits", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		heldHandler, heldDatabase, heldDeps := newTestServer(t, testServerOptions{clock: fake, settle: pastTheRun})
		heldFixture := &changedAfterFixture{t: t, database: heldDatabase}
		if _, err := heldDatabase.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ('P01', 'Horizon rows', 'alice', 10)`); err != nil {
			t.Fatalf("write the horizon rows' project: %v", err)
		}
		if _, err := heldDatabase.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'P01-' || n, 'P01', n, 'Horizon row issue ' || n, 'todo', '{"kind":"user","id":"alice"}'::jsonb, lpad(n::text, 8, '0')
			from generate_series(1, 4) as n
		`); err != nil {
			t.Fatalf("write the horizon rows' issues: %v", err)
		}
		heldFixture.change("P01-1", "P01-2", "P01-3", "P01-4")
		whole := func(target, what string) v2ChangedAfterTestPage {
			return decodeChangedAfterPage(t, dispatchRequest(t, underTheSharedWait(t, what, heldHandler), http.MethodGet, target, nil, "alice"))
		}
		for _, row := range []struct {
			name          string
			commit        bool
			first, second string
		}{
			{"committed", true, "P01-1", "P01-2"},
			{"rolled back", false, "P01-3", "P01-4"},
		} {
			cursor := heldFixture.maxEventID()
			// A whole read first proves the horizon past every event before the row's two, so the
			// read cut while the lower id is open answers a cursor at or past the row's own.
			if proven := whole(fromCursor("/api/v2/issues?limit=250", 0), row.name+": the read that proves the horizon past the rows' issues"); proven.ChangedThrough != cursor {
				t.Fatalf("%s: the horizon stands at %d before the row, want the newest event %d", row.name, proven.ChangedThrough, cursor)
			}
			low, high, end := changeOutOfOrder(t, heldDatabase, heldDeps.Events, row.first, row.second)
			what := fmt.Sprintf("%s: the read while event %d is open", row.name, low)
			held := cutChangedAfterRead(t, fake, heldHandler, fromCursor("/api/v2/issues", cursor), what)
			if len(held.Items) != 0 || held.ChangedThrough >= low || held.ChangedThrough < cursor || !held.ChangedComplete {
				t.Fatalf("%s answered %v changed_through=%d changed_complete=%v, want no item, not even %s at the committed %d, a cursor from %d below the open %d, and true",
					what, held.keys(), held.ChangedThrough, held.ChangedComplete, row.second, high, cursor, low)
			}
			end(row.commit)
			after := whole(fromCursor("/api/v2/issues", held.ChangedThrough), row.name+": the read once the lower id ended")
			want := []string{row.first, row.second}
			if !row.commit {
				want = []string{row.second}
			}
			if !slices.Equal(after.keys(), want) || !after.ChangedComplete {
				t.Fatalf("%s: the read from %d answered %v changed_complete=%v, want %v and true: no issue lost", row.name, held.ChangedThrough, after.keys(), after.ChangedComplete, want)
			}
		}
	})
}

// v2ChildWalks are the walks of the plain /api/v2 issue list that step from issues down to their
// children: the priority filter's descent (refs.IssueInheritingDescentSeen), the advances filter's
// spread, and the stored texts' walks from the issues a reader may not read (advances_tainted,
// priority_tainted).
var v2ChildWalks = []string{"priority_descent", "advances_spread", "advances_tainted", "priority_tainted"}

// TestEveryV2WalkReadsEachChildByItsParent holds the recursive arm of each walk of v2ChildWalks
// to reading each walked issue's children through issues_parent_key, the one read whose cost
// follows the walk rather than the table. It plans every statement of priority=, advances= and
// advances=&own=true on GET /api/v2/issues over AccessTree, as the member, who sees both projects,
// and as the outsider, who sees every project but PB, with the fills of priority_members and
// issue_resolved recorded not done (the walking texts) and done (the stored texts), under
// enable_nestloop = off. Postgres then prices every other join first, so a child lookup it can
// flatten into a join with the walk's work table reads issues whole, as it chose to on its own at
// ten times production's issues, where it hashed all 164,710 of them on each level of the walk;
// a lookup it cannot flatten is a nested loop whatever the setting, and keeps the key.
//
// Control: a walk that joins issues to its work table (join issues c on c.parent_key = t.key)
// reads issues by a sequential scan here, and the test fails naming the walk.
func TestEveryV2WalkReadsEachChildByItsParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze AccessTree: %v", err)
	}
	planned := map[string]bool{}
	for _, done := range []bool{false, true} {
		recordV2ChainFills(t, database, done)
		rig := newV2IssueScanRig(t, database, testServerOptions{}, false)
		for _, reader := range []string{corpus.Member, corpus.Outsider} {
			for _, query := range []string{"priority=2", "advances=" + corpus.Priorities[0].ID, "advances=" + corpus.Priorities[0].ID + "&own=true"} {
				target := "/api/v2/issues?limit=50&" + query
				rig.trace.take()
				request := newDispatchRequest(t, http.MethodGet, target, nil, reader)
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), countedRead{}, true)))
				if answer.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", target, reader, answer.Code, answer.Body.String())
				}
				statements, _ := rig.trace.take()
				for _, statement := range statements {
					if !strings.HasPrefix(strings.TrimSpace(statement.sql), "with recursive") {
						continue
					}
					plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, []string{"set local enable_nestloop = off"}, statement.arguments...)
					for _, walk := range unkeyedChildReads(t, plan, planned) {
						t.Errorf("%s as %s (fills done %t): %s\n%s", target, reader, done, walk, explaintest.Outline(t, plan))
					}
				}
			}
		}
	}
	for _, walk := range v2ChildWalks {
		if !planned[walk] {
			t.Errorf("no statement planned the walk %s, so the test proves nothing of it", walk)
		}
	}
}

// unkeyedChildReads answers, for each walk of v2ChildWalks that plan holds, each read of issues
// in the walk's recursive arm (the second child of its Recursive Union) that is not keyed by
// issues_parent_key, and marks each walk it found in planned.
func unkeyedChildReads(t *testing.T, plan json.RawMessage, planned map[string]bool) []string {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	var unkeyed []string
	for at, node := range nodes {
		walk := strings.TrimPrefix(node.SubplanName, "CTE ")
		if node.Type != "Recursive Union" || !slices.Contains(v2ChildWalks, walk) {
			continue
		}
		if len(children[at]) != 2 {
			t.Fatalf("the Recursive Union of %s has %d children, want its two terms", walk, len(children[at]))
		}
		planned[walk] = true
		for _, inner := range explaintest.Subtree(nodes, children[at][1]) {
			read := nodes[inner]
			if read.Relation != issuesTable {
				continue
			}
			index := read.Index
			if read.Type == "Bitmap Heap Scan" {
				for _, bitmap := range children[inner] {
					index = nodes[bitmap].Index
				}
			}
			if index != "issues_parent_key" {
				unkeyed = append(unkeyed, fmt.Sprintf("the walk %s reads issues by %s", walk, read))
			}
		}
	}
	return unkeyed
}

// TestAUnionThatKeepsEveryIssueAnswersAsNoFilter holds the two unions that keep every issue their
// reader may read (answerIssueListV2), over AccessTree with one issue that resolves no priority,
// for a reader who sees both projects (Member) and one who may not read the private one
// (Outsider), on both routes: the lists of each value of the union, read alone, hold each issue of
// the list with no filter exactly once and no other issue, so advances=none&advances=any and
// priority= of every level with none keep them all; the union read without continuation=true, which
// tests each issue against the union's terms, answers the list with no filter, the same keys in the
// same order and the same total; and the union with continuation=true, whose key statement reads it
// as no filter, answers through every page of its continuation the keys and total of the same union
// read without continuation=true. advances=none&advances=any&own=true, which keeps of the issues
// that advance a priority only those whose own row names it, is no such union: it answers fewer
// issues than the list with no filter, and with continuation=true the same keys and total as
// without. It runs over a database whose fills of priority_members and issue_resolved read done, so
// the lists of each value read the stored membership, and over one whose fills do not, so they walk
// the parent chain. Its control reads priority= of every level without none, which keeps fewer
// issues, so the partition and the comparison can fail.
//
// Base verdict: passes at the base commit, which tests each issue against each union's filter on
// both paths; the base verdict of the continued union's index form is
// TestAPlainContinuedFirstPagePinsItsKeyStatementAlone's.
func TestAUnionThatKeepsEveryIssueAnswersAsNoFilter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	listenerURL := newFakeListenerServer(t, &fakeRoster{})
	const limit = 100
	for _, filled := range []bool{false, true} {
		database := storetest.Open(t)
		corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
		if err != nil {
			t.Fatalf("seed AccessTree: %v", err)
		}
		// AccessTree resolves a priority for every issue: a parentless issue of the public project
		// with none of its own resolves none, so priority=none keeps an issue on both routes.
		if tag, err := database.Pool.Exec(ctx, `update issues set priority = null
			where key = (select key from issues where parent_key is null and project_key = $1 order by key limit 1)`, corpus.PublicProject); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("clear the priority of a parentless issue of %s: %v (%d rows)", corpus.PublicProject, err, tag.RowsAffected())
		}
		recordV2ChainFills(t, database, filled)
		rig := newContinuationRig(t, database, listenerURL)
		t.Run(fmt.Sprintf("fills done %t", filled), func(t *testing.T) {
			requireUnionsAnswerAsNoFilter(t, rig, corpus, limit)
		})
	}
}

// requireUnionsAnswerAsNoFilter is TestAUnionThatKeepsEveryIssueAnswersAsNoFilter's check over one
// rig, reading each list in pages of limit.
func requireUnionsAnswerAsNoFilter(t *testing.T, rig *continuationRig, corpus issuelistseed.Corpus, limit int) {
	t.Helper()
	read := func(t *testing.T, reader, target string) ([]string, int) {
		t.Helper()
		items, total := fetchAllV2IssuePages(t, func(target string) *httptest.ResponseRecorder { return rig.serve(t, reader, target) }, target, limit)
		return v2ItemKeys(items), total
	}
	readContinued := func(t *testing.T, reader, target string) ([]string, int) {
		t.Helper()
		var keys []string
		total := -1
		next := withQuery(target, "continuation=true&limit="+strconv.Itoa(limit))
		for next != "" {
			resp := rig.serve(t, reader, next)
			if resp.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", next, resp.Code, resp.Body.String())
			}
			page := decodeV2IssueListPage(t, resp)
			if page.Total == nil || (total >= 0 && *page.Total != total) {
				t.Fatalf("GET %s: total %v, want %d on every page", next, page.Total, total)
			}
			total = *page.Total
			keys = append(keys, pageKeys(page)...)
			next = ""
			if hasNextLink(resp) {
				next, _ = nextTargetOf(t, resp)
			}
		}
		return keys, total
	}
	unions := []struct {
		name   string
		values []string
	}{
		{"advances", []string{"advances=none", "advances=any"}},
		{"priority", []string{"priority=0", "priority=1", "priority=2", "priority=3", "priority=none"}},
	}
	for _, reader := range []string{corpus.Member, corpus.Outsider} {
		for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"} {
			t.Run(reader+" on "+path, func(t *testing.T) {
				every, total := read(t, reader, path)
				for _, union := range unions {
					held := map[string]int{}
					for _, value := range union.values {
						keys, _ := read(t, reader, withQuery(path, value))
						for _, key := range keys {
							held[key]++
						}
					}
					for _, key := range every {
						if held[key] != 1 {
							t.Errorf("%s: %s is in %d of the lists %v, want exactly one", union.name, key, held[key], union.values)
						}
						delete(held, key)
					}
					if len(held) > 0 {
						t.Errorf("%s: the lists %v hold %d issues the list with no filter does not: %v", union.name, union.values, len(held), slices.Sorted(maps.Keys(held)))
					}
					query := strings.Join(union.values, "&")
					plain, got := read(t, reader, withQuery(path, query))
					if got != total || !slices.Equal(plain, every) {
						t.Errorf("%s answers %d keys of total %d, want the %d of the list with no filter, in its order", query, len(plain), got, total)
					}
					if keys, continued := readContinued(t, reader, withQuery(path, query)); continued != got || !slices.Equal(keys, plain) {
						t.Errorf("%s with continuation=true answers %d keys of total %d through its pages, want the %d keys of total %d it answers without continuation=true, in their order", query, len(keys), continued, len(plain), got)
					}
				}
				own := "advances=none&advances=any&own=true"
				plain, got := read(t, reader, withQuery(path, own))
				if got == 0 || got >= total {
					t.Errorf("%s answers %d of the list's %d issues, want some and fewer: it keeps only the issues whose own row names a priority", own, got, total)
				}
				if keys, continued := readContinued(t, reader, withQuery(path, own)); continued != got || !slices.Equal(keys, plain) {
					t.Errorf("%s with continuation=true answers %d keys of total %d through its pages, want the %d keys of total %d it answers without continuation=true, in their order", own, len(keys), continued, len(plain), got)
				}
				levels := "priority=0&priority=1&priority=2&priority=3"
				if _, got := read(t, reader, withQuery(path, levels)); got >= total {
					t.Errorf("control: %s answers %d of the list's %d issues, want fewer, so the partition and the comparison can fail", levels, got, total)
				}
			})
		}
	}
}

// TestOnlyAReadOfThePlainListAsksWhichMembershipItReads holds the reads that decide whether a read
// of the plain list takes priority= and advances= from the stored membership (plainListStored):
// whether each fill reads done (priorityMembersFilled, issueResolvedFilled) and the planner's
// statistics of issue_resolved's priorities (prioritySideDrops). On a held clock each reads once on
// a server and then answers what it read, so each read below runs on a server of its own.
// A read with changed_after=, ancestor= or key=, and a first page of such a set with
// continuation=true, reads its own filter terms whatever the fills say, so none of them sends those
// statements, over AccessTree with both fills done and priority= and advances= named; the same
// filters over the plain list send them. The statements the checks send are those each check sends
// when it runs alone on a server of its own over the same database.
//
// Control: answerIssueListV2 that asks plainListStored before it tells the reads apart sends the
// checks' statements on each of those reads, and the test fails naming each.
func TestOnlyAReadOfThePlainListAsksWhichMembershipItReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	listenerURL := newFakeListenerServer(t, &fakeRoster{})
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	recordV2ChainFills(t, database, true)

	checked := newContinuationRig(t, database, listenerURL)
	counted := context.WithValue(ctx, countedRead{}, true)
	checks := map[string]bool{}
	for _, check := range []struct {
		name string
		run  func() bool
	}{
		{"priorityMembersFilled", func() bool { return checked.served.priorityMembersFilled(counted) }},
		{"issueResolvedFilled", func() bool { return checked.served.issueResolvedFilled(counted) }},
		{"prioritySideDrops", func() bool { checked.served.prioritySideDrops(counted, []int16{2}, false); return true }},
	} {
		checked.trace.take()
		if !check.run() {
			t.Fatalf("%s answers false over fills recorded done", check.name)
		}
		statements, _ := checked.trace.take()
		if len(statements) == 0 {
			t.Fatalf("%s sent no statement on a server that had not run it", check.name)
		}
		for _, statement := range statements {
			checks[statement.sent] = true
		}
	}

	sentChecks := func(target string) []string {
		t.Helper()
		answer := newContinuationRig(t, database, listenerURL).get(t, corpus.Member, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
		}
		var sent []string
		for _, statement := range answer.statements {
			if checks[statement.sent] {
				sent = append(sent, abbreviatedStatement(statement.sent))
			}
		}
		return sent
	}
	filters := "/api/v2/issues?priority=2&advances=" + corpus.Priorities[0].ID
	for _, target := range []string{
		filters + "&changed_after=0",
		filters + "&ancestor=" + corpus.Root,
		filters + "&key=" + corpus.Root,
		filters + "&ancestor=" + corpus.Root + "&continuation=true",
	} {
		if sent := sentChecks(target); len(sent) > 0 {
			t.Errorf("GET %s sent the stored membership's checks, want none of them:\n  %s", target, strings.Join(sent, "\n  "))
		}
	}
	if sent := sentChecks(filters); len(sent) == 0 {
		t.Errorf("GET %s sent none of the stored membership's checks, so the reads above could not have shown them", filters)
	}
}
