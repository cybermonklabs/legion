//go:build testhooks

package issuelists_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oracleSubtree(issues map[string]apitest.StoredIssueMeta, anchor string) map[string]bool {
	return oracleReadableSubtree(issues, anchor, func(apitest.StoredIssueMeta) bool { return true })
}

func oracleReadableSubtree(issues map[string]apitest.StoredIssueMeta, anchor string, sees func(apitest.StoredIssueMeta) bool) map[string]bool {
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

func readerSees(t *testing.T, database *store.Store, login string) func(apitest.StoredIssueMeta) bool {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), database.Pool, model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true})
	if err != nil {
		t.Fatalf("resolve %s: %v", login, err)
	}
	return func(m apitest.StoredIssueMeta) bool {
		return slices.Contains(viewer.Sees, m.Project)
	}
}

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

func checkReadableFields(t *testing.T, label string, items []apitest.V2IssueListTestItem, issues map[string]apitest.StoredIssueMeta, blockers, stated map[string][]string, sees func(apitest.StoredIssueMeta) bool) {
	t.Helper()
	children := map[string][]apitest.StoredIssueMeta{}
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
		priority, from := apitest.OracleReadablePriority(issues, item.Key, sees)
		if text(item.ResolvedPriority) != text(priority) || text(item.PriorityFrom) != text(from) {
			t.Errorf("%s: %s answers resolved_priority %s from %s, want %s from %s",
				label, item.Key, text(item.ResolvedPriority), text(item.PriorityFrom), text(priority), text(from))
		}
		if want := oracleAdvancesEntries(apitest.OracleReadableAdvances(issues, stated, item.Key, sees)); !slices.Equal(item.Advances, want) {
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

func oracleCompareIssues(a, b apitest.StoredIssueMeta) int {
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

func oracleCompareRank(a, b apitest.StoredIssueMeta) int {
	if c := strings.Compare(a.Rank, b.Rank); c != 0 {
		return c
	}
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}

func oracleCompareCreated(a, b apitest.StoredIssueMeta) int {
	return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.Key, b.Key))
}

func oracleCompareClosed(a, b apitest.StoredIssueMeta) int {
	if a.ClosedAt == nil || b.ClosedAt == nil {
		return cmp.Or(openLast(a, b), strings.Compare(a.Key, b.Key))
	}
	return cmp.Or(a.ClosedAt.Compare(*b.ClosedAt), strings.Compare(a.Key, b.Key))
}

func openLast(a, b apitest.StoredIssueMeta) int {
	switch {
	case (a.ClosedAt == nil) == (b.ClosedAt == nil):
		return 0
	case a.ClosedAt == nil:
		return 1
	}
	return -1
}

type oracleOrder struct {
	order   lists.V2OrderForTest
	sort    string
	compare func(a, b apitest.StoredIssueMeta) int
}

var oracleReorders = []oracleOrder{
	{lists.V2OrderStatusReversedForTest, "-status", func(a, b apitest.StoredIssueMeta) int { return oracleCompareIssues(b, a) }},
	{lists.V2OrderRankForTest, "rank", oracleCompareRank},
	{lists.V2OrderRankReversedForTest, "-rank", func(a, b apitest.StoredIssueMeta) int { return oracleCompareRank(b, a) }},
	{lists.V2OrderCreatedForTest, "created", oracleCompareCreated},
	{lists.V2OrderCreatedReversedForTest, "-created", func(a, b apitest.StoredIssueMeta) int { return oracleCompareCreated(b, a) }},
	{lists.V2OrderClosedForTest, "closed_at", oracleCompareClosed},
	{lists.V2OrderClosedReversedForTest, "-closed_at", func(a, b apitest.StoredIssueMeta) int { return cmp.Or(openLast(a, b), oracleCompareClosed(b, a)) }},
}

func oracleHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

func newFakeListenerServer(t *testing.T, roster *apitest.FakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.Lookups.Add(1)
		if roster.Down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.Refilling.Load() {
			testserver.AnswerListRefilling(w, "7")
			return
		}
		roster.Mu.Lock()
		rows := make([]map[string]any, 0, len(roster.Sessions))
		for id, roles := range roster.Sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.Mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// TestTheAncestorFilterAnswersAMemberEveryIssueItMayReadBelowTheAnchor verifies `ancestor=` on
// both /api/v2 issue-list routes over issuelistseed.AccessTree, as a member of private project PB,
// and TestTheAncestorFilterAnswersANonMemberEveryIssueItMayReadBelowTheAnchor as a non-member,
// including paging, depth cap (32nd link kept, 33rd excluded), cross-project walk, combined
// filters, route_status with a live roster, and, as the member, reparent exclusion. The oracle walks
// down the stored parents in Go only through issues the reader may read (readerSees),
// and every item's parent, progress and blockers are held to what the reader may read, and its
// priority to what its whole parent chain resolves (checkReadableFields).
//
// The hidden middle, g2 of PA under c3 of PB under p of PA: the non-member gets no g2 under
// ancestor=p and gets g2 with no parent from the plain list and from key=g2, while the member gets
// g2 under ancestor=p with parent c3; parent=c3 and ancestor=c3 answer the non-member as a key of
// no issue does and the member c3's children and subtree. No row names or counts c3 to the
// non-member: p's progress, the blocked_by and needs of an issue blocked by c3 alone and of one
// blocked by c3 and two issues of PA, and g2's priority_from. g2, which holds no priority of its
// own, answers both readers c3's priority as resolved_priority, with priority_from c3 to the member
// and null to the non-member, and priority= of c3's level answers it and priority=none does not, on
// the plain list, with key=g2 and with changed_after below g2's change, and for the member under
// ancestor=p; h1 under g2 answers the same under ancestor=g2. The chain q → d4 → e5 → f6, d4 of PB
// and only q with a priority of its own: e5 answers both readers q's priority from q, the member
// with parent d4 and the non-member with no parent, and priority= of q's level answers it and
// priority=none does not, on the plain list, with key=e5, with changed_after and for the member
// under ancestor=q; f6 under ancestor=e5 answers the same to both readers.
//
// A chain cut holds for inherited advances, each item's entries held to oracleReadableAdvances: p
// and q state access-01 and d4 states access-03, so g2 and e5 answer the member those entries,
// inherited, and advances= of them answers g2 and e5 to the member, and advances=none to the
// non-member, on the same texts; h1 and f6 answer as g2 and e5 do. g3 of PA under c3 holds a
// priority of its own and states access-02, and h3 under it answers both readers g3's priority and
// access-02, the member access-01 too, and advances=none neither. The restating child under d4
// states access-01, which advances=access-01&own=true answers to the non-member alone.
//
// The plain list's priority= and advances= send the
// stored texts (plain_stored_counted_keys, and plain_stored_keys and plain_stored_count under
// parent=): both readers read priority=
// from the stored tables, the member advances= too, and the non-member, who sees every project but
// PB, reads advances= from them less each entry a hidden issue cuts.
//
// A build that ends a row's priority at the first issue its reader may not read answers the
// non-member g2, h1, e5 and f6 no resolved_priority and fails; a build that names c3 as g2's or h1's
// priority_from to the non-member fails; a build that gives the non-member g2 under ancestor=p, c3
// in p's progress, or g2's and e5's access-01 entries fails; and a build that serves the stored
// advances rows to every reader fails where the non-member gets g2 and
// e5 under advances=access-01. Each reader's rows are a test of their own, so that neither holds
// Bazel's 60 s case cap, and issue_list_ancestors_test, which runs both, makes the corpus before
// the first of them starts.
func TestTheAncestorFilterAnswersAMemberEveryIssueItMayReadBelowTheAnchor(t *testing.T) {
	t.Parallel()
	ancestorFilterAnswersWhatTheReaderMayRead(t, true)
}

// TestTheAncestorFilterAnswersANonMemberEveryIssueItMayReadBelowTheAnchor is
// TestTheAncestorFilterAnswersAMemberEveryIssueItMayReadBelowTheAnchor as the non-member.
func TestTheAncestorFilterAnswersANonMemberEveryIssueItMayReadBelowTheAnchor(t *testing.T) {
	t.Parallel()
	ancestorFilterAnswersWhatTheReaderMayRead(t, false)
}

func ancestorFilterAnswersWhatTheReaderMayRead(t *testing.T, member bool) {
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	database, corpus := openSeededCorpus(t, issuelistseed.AccessTree)
	handler, _, served := testserver.CachedRouteStatusServerOn(t, roster, database)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0

	const link33 = "PA-99933"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ($1, 'PA', 99933, 'Link 33 past depth cap', 'todo', $2, '{"kind":"user","id":"person-0"}', 'z')
	`, link33, corpus.ChainEnd); err != nil {
		t.Fatalf("insert 33rd chain link: %v", err)
	}

	sees := map[string]func(apitest.StoredIssueMeta) bool{
		corpus.Member:   readerSees(t, database, corpus.Member),
		corpus.Outsider: readerSees(t, database, corpus.Outsider),
	}

	issues := apitest.LoadStoredIssues(t, database)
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
	roster.Set("ses_v2_live_holder", "v2-test-live")
	apitest.SeedSession(t, database, "ses_v2_live_holder", corpus.PublicProject)

	issues = apitest.LoadStoredIssues(t, database)
	blockers := loadIssueBlockers(t, database)
	stated := apitest.LoadIssueAdvances(t, database)

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}

	checkOracle := func(t *testing.T, label, login, baseTarget, anchor string, filterFn func(apitest.StoredIssueMeta) bool) []apitest.V2IssueListTestItem {
		t.Helper()
		sub := oracleReadableSubtree(issues, anchor, sees[login])
		var want []apitest.StoredIssueMeta
		for k := range sub {
			m := issues[k]
			if filterFn != nil && !filterFn(m) {
				continue
			}
			want = append(want, m)
		}
		slices.SortFunc(want, oracleCompareIssues)

		got, total := apitest.FetchAllV2IssuePages(t, asBrowser(login), baseTarget, 50)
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
	find := func(items []apitest.V2IssueListTestItem, key string) (apitest.V2IssueListTestItem, bool) {
		at := slices.IndexFunc(items, func(item apitest.V2IssueListTestItem) bool { return item.Key == key })
		if at < 0 {
			return apitest.V2IssueListTestItem{}, false
		}
		return items[at], true
	}
	type wholeRead struct {
		login, target string
		cursor        int64
	}
	wholes := struct {
		sync.Mutex
		held map[wholeRead][]apitest.V2IssueListTestItem
	}{held: map[wholeRead][]apitest.V2IssueListTestItem{}}
	readWhole := func(t *testing.T, label, login, target string, cursor int64) []apitest.V2IssueListTestItem {
		t.Helper()
		wholes.Lock()
		items, sent := wholes.held[wholeRead{login, target, cursor}]
		wholes.Unlock()
		if sent {
			return items
		}
		if cursor >= 0 {
			items, _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
				return decodeChangedAfterPage(t, asBrowser(login)(target))
			}, apitest.WithQuery(target, "limit=250"), cursor)
		} else {
			items, _ = apitest.FetchAllV2IssuePages(t, asBrowser(login), target, 250)
		}
		checkReadableFields(t, label+" ("+login+")", items, issues, blockers, stated, sees[login])
		wholes.Lock()
		wholes.held[wholeRead{login, target, cursor}] = items
		wholes.Unlock()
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
	type priorityText struct {
		name, target string
		cursor       int64
	}
	requirePriorityFilters := func(t *testing.T, login, key, level string, texts []priorityText) {
		t.Helper()
		if priority, _ := apitest.OracleReadablePriority(issues, key, sees[login]); apitest.CutChainLevel(priority) != level {
			t.Fatalf("the oracle reads %s's resolved_priority as %s to %s, want %s", key, apitest.CutChainLevel(priority), login, level)
		}
		for _, text := range texts {
			for _, filter := range []string{level, "none"} {
				want := filter == level
				label := text.name + " with priority=" + filter
				_, got := find(readWhole(t, label, login, apitest.WithQuery(text.target, "priority="+filter), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it resolves %s to priority %s)", label, login, key, got, want, key, level)
				}
			}
		}
	}
	requireResolved := func(t *testing.T, label, key string, item apitest.V2IssueListTestItem, found bool, level, from string) {
		t.Helper()
		got := "none"
		if item.ResolvedPriority != nil {
			got = strconv.Itoa(*item.ResolvedPriority)
		}
		if !found || got != level || core.DerefForTest(item.PriorityFrom) != from {
			t.Errorf("%s: %s found %v with resolved_priority %s from %q, want %s from %q", label, key, found, got, core.DerefForTest(item.PriorityFrom), level, from)
		}
	}
	requireAdvancesFilters := func(t *testing.T, login, key string, ownOnly bool, filters []string, texts []priorityText) {
		t.Helper()
		own, inherited := apitest.OracleReadableAdvances(issues, stated, key, sees[login])
		for _, text := range texts {
			for _, filter := range filters {
				query := "advances=" + filter
				if ownOnly {
					query += "&own=true"
				}
				want := apitest.OracleMatchesAdvances(filter, ownOnly, own, inherited)
				label := text.name + " with " + query
				_, got := find(readWhole(t, label, login, apitest.WithQuery(text.target, query), text.cursor), key)
				if got != want {
					t.Errorf("%s as %s answered %s: %v, want %v (it reads %s to advance %v and inherit %v)", label, login, key, got, want, key, own, inherited)
				}
			}
		}
	}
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

	reader := struct{ name, login string }{"outsider", corpus.Outsider}
	if member {
		reader.name, reader.login = "member", corpus.Member
	}
	routes := []struct {
		name, path string
		keep       func(apitest.StoredIssueMeta) bool
	}{
		{"every project", "/api/v2/issues", nil},
		{"project PA", "/api/v2/projects/" + corpus.PublicProject + "/issues", func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject }},
	}

	run, wait := apitest.SideBySide(t)
	for _, route := range routes {
		run("advances-through-a-hidden-issue/"+route.name+"/"+reader.name, func(t *testing.T) {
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
			own, inherited := apitest.OracleReadableAdvances(issues, stated, corpus.RestatingChild, sees[reader.login])
			if originates := apitest.OracleMatchesAdvances("access-01", true, own, inherited); originates == member {
				t.Fatalf("the oracle reads %s to originate access-01 for the %s: %v, which the corpus does not say", corpus.RestatingChild, reader.name, originates)
			}
			requireAdvancesFilters(t, reader.login, corpus.RestatingChild, true, []string{"access-01"}, texts)
		})
	}

	run("root/"+reader.name, func(t *testing.T) {
		checkOracle(t, "all-projects root", reader.login, "/api/v2/issues?ancestor="+corpus.Root, corpus.Root, nil)
		got := checkOracle(t, "project PA root", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
			func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject })
		if _, found := find(got, corpus.VisibleChild); found != member {
			t.Errorf("%s: PA route ancestor=%s answered PA child %s under PB parent %s: %v, want %v",
				reader.name, corpus.Root, corpus.VisibleChild, corpus.HiddenMiddle, found, member)
		}
	})

	run("three-below-root/"+reader.name, func(t *testing.T) {
		checkOracle(t, "all-projects 3-below", reader.login, "/api/v2/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot, nil)
		checkOracle(t, "project PA 3-below", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.ThreeBelowRoot, corpus.ThreeBelowRoot,
			func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject })
	})

	run("leaf/"+reader.name, func(t *testing.T) {
		for _, route := range []string{"/api/v2/issues?ancestor=" + corpus.Leaf, "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.Leaf} {
			got := checkOracle(t, "leaf "+route, reader.login, route, corpus.Leaf, nil)
			if len(got) != 0 {
				t.Fatalf("%s (%s): leaf returned %d items, want 0", route, reader.name, len(got))
			}
		}
	})

	run("missing-key/"+reader.name, func(t *testing.T) {
		for _, route := range []string{"/api/v2/issues?ancestor=NOPE-999", "/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=NOPE-999"} {
			got := checkOracle(t, "missing "+route, reader.login, route, "NOPE-999", nil)
			if len(got) != 0 {
				t.Fatalf("%s (%s): missing key returned %d items, want 0", route, reader.name, len(got))
			}
		}
	})

	run("hidden-middle/"+reader.name, func(t *testing.T) {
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
				page := apitest.DecodeV2IssueListPage(t, hidden)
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

	run("no-row-names-or-counts-the-hidden-middle/"+reader.name, func(t *testing.T) {
		for _, route := range routes {
			keys := url.Values{"key": {corpus.AboveHidden, corpus.VisibleChild, corpus.BlockedByHidden, corpus.BlockedThrice}}.Encode()
			items := readWhole(t, route.name+" key= of the rows beside the hidden middle", reader.login, route.path+"?"+keys, -1)
			byKey := map[string]apitest.V2IssueListTestItem{}
			for _, item := range items {
				byKey[item.Key] = item
			}
			if len(byKey) != 4 {
				t.Fatalf("%s key=%s as %s answered %d issues, want 4", route.name, keys, reader.name, len(byKey))
			}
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
			wantPriority, wantFrom := priorityOf(corpus.HiddenMiddle), "null"
			if member {
				children++
				wantBlocked = []string{corpus.HiddenMiddle}
				wantThrice = slices.Sorted(slices.Values([]string{corpus.HiddenMiddle, corpus.AboveHidden, corpus.PriorityTop}))
				wantFrom = corpus.HiddenMiddle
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

	run("priority-through-the-hidden-middle/"+reader.name, func(t *testing.T) {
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
			wantFrom := ""
			if member {
				wantFrom = corpus.HiddenMiddle
			}
			requireResolved(t, route.name+" ancestor="+corpus.VisibleChild+" as "+reader.name, corpus.VisibleGrandchild, h1, found, level, wantFrom)
		}
	})

	run("priority-past-the-hidden-link/"+reader.name, func(t *testing.T) {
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
			e5, found := find(readWhole(t, route.name+" key="+corpus.BelowHiddenLink, reader.login, route.path+"?key="+corpus.BelowHiddenLink, -1), corpus.BelowHiddenLink)
			wantParent := ""
			if member {
				wantParent = corpus.HiddenLink
			}
			if gotParent := core.DerefForTest(e5.Parent); gotParent != wantParent {
				t.Errorf("%s key=%s as %s: found %v with parent %q, want parent %q",
					route.name, corpus.BelowHiddenLink, reader.name, found, gotParent, wantParent)
			}
			requireResolved(t, route.name+" key="+corpus.BelowHiddenLink+" as "+reader.name, corpus.BelowHiddenLink, e5, found, level, corpus.PriorityTop)
			f6, found := find(checkOracle(t, route.name+" ancestor of the link below the hidden one", reader.login,
				route.path+"?ancestor="+corpus.BelowHiddenLink, corpus.BelowHiddenLink, route.keep), corpus.UnderBelowHiddenLink)
			requireResolved(t, route.name+" ancestor="+corpus.BelowHiddenLink+" as "+reader.name, corpus.UnderBelowHiddenLink, f6, found, level, corpus.PriorityTop)
		}
	})

	run("stated-below-a-hidden-issue/"+reader.name, func(t *testing.T) {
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

	run("depth-cap-32/"+reader.name, func(t *testing.T) {
		got := checkOracle(t, "chain cap", reader.login, "/api/v2/issues?ancestor="+corpus.ChainTop, corpus.ChainTop, nil)
		if !slices.ContainsFunc(got, func(it apitest.V2IssueListTestItem) bool { return it.Key == corpus.ChainEnd }) {
			t.Fatalf("%s: 32nd link %s missing from ancestor=%s", reader.name, corpus.ChainEnd, corpus.ChainTop)
		}
		if slices.ContainsFunc(got, func(it apitest.V2IssueListTestItem) bool { return it.Key == link33 }) {
			t.Fatalf("%s: 33rd link %s must not be answered by ancestor=%s", reader.name, link33, corpus.ChainTop)
		}
	})

	run("combined-filters/"+reader.name, func(t *testing.T) {
		checkOracle(t, "status", reader.login,
			"/api/v2/issues?ancestor="+corpus.Root+"&status="+url.QueryEscape(sampleStatus),
			corpus.Root, func(m apitest.StoredIssueMeta) bool { return m.Status == sampleStatus })
		if sampleLabel != "" {
			checkOracle(t, "label", reader.login,
				"/api/v2/issues?ancestor="+corpus.Root+"&label="+url.QueryEscape(sampleLabel),
				corpus.Root, func(m apitest.StoredIssueMeta) bool { return oracleHasLabel(m.Labels, sampleLabel) })
		}
		checkOracle(t, "priority=1", reader.login,
			"/api/v2/issues?ancestor="+corpus.Root+"&priority=1",
			corpus.Root, func(m apitest.StoredIssueMeta) bool {
				p, _ := apitest.OracleReadablePriority(issues, m.Key, sees[reader.login])
				return p != nil && *p == 1
			})
		q := url.Values{
			"ancestor": {corpus.Root},
			"key":      {corpus.VisibleChild, corpus.HiddenMiddle, corpus.ChainTop, "NOPE-999"},
		}
		wantKeys := map[string]bool{corpus.VisibleChild: true, corpus.HiddenMiddle: true}
		checkOracle(t, "ancestor+key", reader.login, "/api/v2/issues?"+q.Encode(), corpus.Root,
			func(m apitest.StoredIssueMeta) bool { return wantKeys[m.Key] })
	})

	run("route_status/"+reader.name, func(t *testing.T) {
		gotLive, totalLive := apitest.FetchAllV2IssuePages(t, asBrowser(reader.login),
			"/api/v2/issues?ancestor="+corpus.Root+"&route_status=live", 50)
		if totalLive != 1 || len(gotLive) != 1 || gotLive[0].Key != liveRouteIssue {
			t.Fatalf("%s: ancestor+route_status=live got %d (total=%d), want [%s]", reader.name, len(gotLive), totalLive, liveRouteIssue)
		}
		gotDead, totalDead := apitest.FetchAllV2IssuePages(t, asBrowser(reader.login),
			"/api/v2/issues?ancestor="+corpus.Root+"&route_status=no_holder", 1)
		if !slices.ContainsFunc(gotDead, func(it apitest.V2IssueListTestItem) bool { return it.Key == noHolderRouteIssue }) {
			t.Fatalf("%s: ancestor+route_status=no_holder (total=%d) missed %s", reader.name, totalDead, noHolderRouteIssue)
		}
		if slices.ContainsFunc(gotDead, func(it apitest.V2IssueListTestItem) bool { return it.Key == liveRouteIssue }) {
			t.Fatalf("%s: ancestor+route_status=no_holder included live issue %s", reader.name, liveRouteIssue)
		}
		checkReadableFields(t, "route_status ("+reader.login+")", slices.Concat(gotLive, gotDead), issues, blockers, stated, sees[reader.login])
	})
	wait()

	if !member {
		return
	}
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
			cResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch to move out", "parent": corpus.ThreeBelowRoot, "force": true}, corpus.Owner)
			if cResp.Code != http.StatusCreated {
				t.Fatalf("create branch child: status=%d body=%s", cResp.Code, cResp.Body.String())
			}
			movedChild = apitest.DecodeBody[model.Issue](t, cResp).Key
			gResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues",
				map[string]any{"project": corpus.PublicProject, "title": "Branch grandchild", "parent": movedChild, "force": true}, corpus.Owner)
			if gResp.Code != http.StatusCreated {
				t.Fatalf("create branch grandchild: status=%d body=%s", gResp.Code, gResp.Body.String())
			}
			issues = apitest.LoadStoredIssues(t, database)
		}
		branch := oracleSubtree(issues, movedChild)
		branch[movedChild] = true
		patch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+movedChild,
			map[string]any{"parent": nil}, corpus.Owner)
		if patch.Code != http.StatusOK {
			t.Fatalf("reparent %s to root: status=%d body=%s", movedChild, patch.Code, patch.Body.String())
		}
		issues = apitest.LoadStoredIssues(t, database)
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
func TestTheKeyFilterAnswersExactlyTheReadableIssuesItNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	issues := apitest.LoadStoredIssues(t, database)

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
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
			var want []apitest.StoredIssueMeta
			for _, k := range corpus.Keys {
				m := issues[k]
				if m.Project == corpus.PrivateProject && !reader.seesPB {
					continue
				}
				want = append(want, m)
			}
			slices.SortFunc(want, oracleCompareIssues)

			got, total := apitest.FetchAllV2IssuePages(t, asBrowser(reader.login), "/api/v2/issues?"+buildKeyQuery(hundredPlusMissing), 50)
			if total != len(want) || len(got) != len(want) {
				t.Fatalf("%s: got %d (total=%d), want %d", reader.name, len(got), total, len(want))
			}
			for i, item := range got {
				if item.Key != want[i].Key {
					t.Fatalf("%s: item[%d]=%s, want %s", reader.name, i, item.Key, want[i].Key)
				}
			}

			var wantPA []apitest.StoredIssueMeta
			for _, m := range want {
				if m.Project == corpus.PublicProject {
					wantPA = append(wantPA, m)
				}
			}
			gotPA, totalPA := apitest.FetchAllV2IssuePages(t, asBrowser(reader.login), "/api/v2/projects/"+corpus.PublicProject+"/issues?"+buildKeyQuery(hundredPlusMissing), 50)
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
		p := apitest.DecodeV2IssueListPage(t, resp)
		if p.Total == nil || *p.Total != 2 || len(p.Items) != 2 {
			t.Fatalf("duplicate keys got len=%d total=%v, want 2", len(p.Items), p.Total)
		}
	})

	t.Run("250-accepted-251-refused", func(t *testing.T) {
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
		p := apitest.DecodeV2IssueListPage(t, okResp)
		if p.Total == nil || *p.Total != contracts.MaxIssuePageLimit {
			t.Fatalf("250 keys: total=%v, want %d", p.Total, contracts.MaxIssuePageLimit)
		}

		keys251 := append(slices.Clone(keys250), "EXTRA-251")
		refusedDistinct := asBrowser(corpus.Member)("/api/v2/issues?" + buildKeyQuery(keys251))
		code, msg := testserver.RefusalOf(t, refusedDistinct)
		if refusedDistinct.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || !strings.Contains(msg, strconv.Itoa(contracts.MaxIssuePageLimit)) {
			t.Fatalf("251 distinct keys: status=%d code=%s msg=%q, want 400 INVALID_QUERY naming 250", refusedDistinct.Code, code, msg)
		}

		dup251 := make([]string, contracts.MaxIssuePageLimit+1)
		for i := range dup251 {
			dup251[i] = corpus.Root
		}
		refusedDup := asBrowser(corpus.Member)("/api/v2/issues?" + buildKeyQuery(dup251))
		code, msg = testserver.RefusalOf(t, refusedDup)
		if refusedDup.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || !strings.Contains(msg, strconv.Itoa(contracts.MaxIssuePageLimit)) {
			t.Fatalf("251 duplicate keys: status=%d code=%s msg=%q, want 400 INVALID_QUERY naming 250", refusedDup.Code, code, msg)
		}
	})

	t.Run("no-match-returns-empty-never-whole-list", func(t *testing.T) {
		for _, target := range []string{
			"/api/v2/issues?key=NOPE-999",
			"/api/v2/issues?key=" + corpus.HiddenMiddle,
			"/api/v2/projects/" + corpus.PublicProject + "/issues?key=NOPE-999",
		} {
			resp := asBrowser(corpus.Outsider)(target)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target, resp.Code, resp.Body.String())
			}
			p := apitest.DecodeV2IssueListPage(t, resp)
			if p.Total == nil || *p.Total != 0 || len(p.Items) != 0 {
				t.Fatalf("%s: got len=%d total=%v, want empty page total=0", target, len(p.Items), p.Total)
			}
		}
	})

	t.Run("with-ref-intersection", func(t *testing.T) {
		resp := asBrowser(corpus.Outsider)("/api/v2/issues?" + buildKeyQuery([]string{corpus.Root, corpus.Leaf}, [2]string{"ref", corpus.Root}))
		if resp.Code != http.StatusOK {
			t.Fatalf("key+ref match: status=%d body=%s", resp.Code, resp.Body.String())
		}
		p := apitest.DecodeV2IssueListPage(t, resp)
		if p.Total == nil || *p.Total != 1 || len(p.Items) != 1 || p.Items[0].Key != corpus.Root {
			t.Fatalf("key+ref match: got %+v, want [%s]", p, corpus.Root)
		}

		emptyResp := asBrowser(corpus.Outsider)("/api/v2/issues?" + buildKeyQuery([]string{corpus.Root, corpus.Leaf}, [2]string{"ref", "NOPE-999"}))
		if emptyResp.Code != http.StatusOK {
			t.Fatalf("key+ref empty: status=%d body=%s", emptyResp.Code, emptyResp.Body.String())
		}
		ep := apitest.DecodeV2IssueListPage(t, emptyResp)
		if ep.Total == nil || *ep.Total != 0 || len(ep.Items) != 0 {
			t.Fatalf("key+ref empty: got len=%d total=%v, want empty", len(ep.Items), ep.Total)
		}
	})

	t.Run("second-page", func(t *testing.T) {
		var want []apitest.StoredIssueMeta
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
		p := apitest.DecodeV2IssueListPage(t, resp)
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

var plainAccessTree issuelistseed.Corpus

func openPlainAccessTree(t *testing.T) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "issuelistseed." + issuelistseed.AccessTree.String() + ".plain",
		Fill: func(ctx context.Context, template *store.Store) (err error) {
			plainAccessTree, err = issuelistseed.Seed(ctx, template.Pool, issuelistseed.AccessTree)
			return err
		},
	})
	return database, plainAccessTree
}

// TestEachV2IssueFilterReadsOnlyItsOwnRows measures every statement sent by ancestor=, key= and
// changed_after= requests (alone, per project, with priority=/advances=, with ref= and with
// route_status) over AccessTree and the changed_after fixture (changedAfterFixture) on both custom
// and generic plans via EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON). Every scan of `issues` and of
// `issue_last_event` must belong to one of R1's allowed parts (starting set, parent chain, or page
// item's own keyed reads) and stay within its row bound (a statement's reads for its page's items at
// most the items' own rows, their children and their blockers' rows); a changed_after statement
// examines at most 1,000 issues, reading at most 1,000 entries of issue_last_event and the rows of
// those issues alone, and a dense page of 50 at most 51 index entries and 51 issue rows. AccessTree
// is measured with sequential scans off, so the bounds of a root's chain, of the chain of an issue
// three below its root and of a key= of a root with three blockers are measured again on Production,
// under its default planner, by TestEachV2IssueFilterReadsOnlyItsOwnRowsOnProduction: a scale test,
// which issue_list_scale_test and the Job's scale-tests mode run with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set
// (requireIssueListScaleTests). AccessTree's subtest holds the same chains and key= to the same
// bounds. The plain list's `parent=` arm fails the same measurement.
func TestEachV2IssueFilterReadsOnlyItsOwnRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("AccessTree", func(t *testing.T) {
		t.Parallel()
		database, corpus := openPlainAccessTree(t)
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
		issues := apitest.LoadStoredIssues(t, database)
		rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{}, true)

		get := func(target string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, corpus.Member)
		}

		rootSub := len(oracleSubtree(issues, corpus.Root))
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.Root + "&limit=50",
			"/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.Root + "&limit=50",
		} {
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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

		threeSub := len(oracleSubtree(issues, corpus.ThreeBelowRoot))
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
			"/api/v2/projects/" + corpus.PublicProject + "/issues?ancestor=" + corpus.ThreeBelowRoot + "&limit=50",
		} {
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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

		for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
			target := "/api/v2/issues?ancestor=" + corpus.ThreeBelowRoot + "&" + extra + "&limit=50"
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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

		q5 := url.Values{}
		for _, k := range corpus.Keys[:5] {
			q5.Add("key", k)
		}
		q5.Set("limit", "50")
		for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
			target := "/api/v2/issues?" + q5.Encode() + "&" + extra
			resp, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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

		if _, err := database.Pool.Exec(ctx, `vacuum (analyze) issues`); err != nil {
			t.Fatalf("vacuum issues: %v", err)
		}
		targetUnrelated := "/api/v2/issues?key=" + corpus.Root + "&ref=" + corpus.ChainTop
		respUnrelated, repUnrelated := rig.measureRequest(t, get(targetUnrelated))
		if p := apitest.DecodeV2IssueListPage(t, respUnrelated); len(p.Items) != 0 {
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

		targetGH := "/api/v2/issues?key=" + corpus.Leaf + "&key=" + corpus.Root + "&ref=" + url.QueryEscape(ghRef)
		respGH, repGH := rig.measureRequest(t, get(targetGH))
		if p := apitest.DecodeV2IssueListPage(t, respGH); len(p.Items) != 1 || p.Items[0].Key != corpus.Leaf {
			t.Fatalf("%s returned %+v, want [%s]", targetGH, p.Items, corpus.Leaf)
		}
		assertNoUnclassified(t, targetGH, repGH)
		for _, kind := range []string{"custom", "generic"} {
			parts := repGH.rowsByPart(kind)
			if parts[issueScanStart] > 1 {
				t.Errorf("%s (%s): start read %.0f rows, want <= 1\n%s", targetGH, kind, parts[issueScanStart], repGH.summary())
			}
		}

		for _, reader := range []string{corpus.Member, corpus.Outsider} {
			target := "/api/v2/issues?key=" + corpus.BlockedThrice
			resp, rep := rig.measureRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader))
			if p := apitest.DecodeV2IssueListPage(t, resp); len(p.Items) != 1 || p.Items[0].Key != corpus.BlockedThrice {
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

		_, controlParentRep := rig.measureRequest(t, get("/api/v2/issues?parent="+corpus.Leaf+"&limit=50"))
		if len(controlParentRep.unclassified()) == 0 {
			t.Errorf("control plain list parent=%s produced no unclassified scan; the measurement failed to flag a full-table scan\n%s",
				corpus.Leaf, controlParentRep.summary())
		}
	})

	t.Run("ChangedAfter", func(t *testing.T) {
		t.Parallel()
		database, corpus := openPlainAccessTree(t)
		fixture := newChangedAfterFixture(t, database, corpus)
		roster := &apitest.FakeRoster{}
		roster.Set("ses_changed_after_live", changedAfterLiveRole)
		apitest.SeedSession(t, database, "ses_changed_after_live", corpus.PublicProject)
		rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{
			EnvoyURL: newFakeListenerServer(t, roster), Clock: clocktest.Held(), Settle: apitest.PastTheRun,
		}, false)
		rig.handler = apitest.UnderTheSharedWait(t, "a changed_after read", rig.handler)
		measure := func(target string) (v2ChangedAfterTestPage, issueScanReport) {
			t.Helper()
			resp, rep := rig.measureRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, corpus.Owner))
			return decodeChangedAfterPage(t, resp), rep
		}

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

		cursor = fixture.maxEventID()
		fixture.change(fixture.flat...)
		_, rep := measure(fromCursor("/api/v2/issues?status=retro&limit=50", cursor))
		requireExaminedAtMost(t, "status=retro", rep, changedAfterBound)
		requireStartAtMost(t, "status=retro", rep, changedAfterBound)

		cursor = fixture.maxEventID()
		fixture.change(fixture.descendants...)
		subtreePage, rep := measure(fromCursor("/api/v2/issues?ancestor="+fixture.anchor+"&limit=50", cursor))
		requireExaminedAtMost(t, "ancestor= of 1,080", rep, changedAfterBound)
		requirePageItemsAtMost(t, "ancestor= of 1,080", database, rep, subtreePage.Items)
		for _, kind := range []string{"custom", "generic"} {
			if start := rep.maxStatementRows(kind, issueScanStart); start > float64(len(fixture.descendants)+2) {
				t.Errorf("ancestor= of 1,080 (%s): a statement read %.0f rows of the subtree, want at most %d and the anchor\n%s", kind, start, len(fixture.descendants), rep.summary())
			}
			if chain := rep.rowsByPart(kind)[issueScanChain]; chain > 0 {
				t.Errorf("ancestor= of 1,080 (%s): read %.0f chain rows of issues, want none past the walk's own (the anchor is a root)\n%s", kind, chain, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "ancestor= of 1,080", rep, float64(len(fixture.descendants)))

		for _, row := range []struct{ query, match string }{
			{"priority=1", fixture.priorityChild},
			{"advances=" + fixture.advancesPriority, fixture.advancesChild},
		} {
			cursor = fixture.maxEventID()
			fixture.change(slices.Insert(slices.Clone(fixture.flat), changedAfterBound, row.match)...)
			var page v2ChangedAfterTestPage
			page, rep = measure(fromCursor("/api/v2/issues?"+row.query+"&limit=50", cursor))
			requireExaminedAtMost(t, row.query, rep, changedAfterBound)
			requireStartAtMost(t, row.query, rep, changedAfterBound)
			requirePageItemsAtMost(t, row.query, database, rep, page.Items)
		}

		blockers := loadIssueBlockers(t, database)
		cursor = fixture.maxEventID()
		fixture.change(fixture.flat...)
		fixture.change(fixture.priorityChild)
		_, rep = measure(fromCursor("/api/v2/issues?key="+fixture.priorityChild, cursor))
		requireExaminedAtMost(t, "key= behind 1,050", rep, 1)
		for _, kind := range []string{"custom", "generic"} {
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > float64(5+len(blockers[fixture.priorityChild])) {
				t.Errorf("key= behind 1,050 (%s): a statement read %.0f rows of its key, %.0f issue rows in all, want the key's row, its chain and its blockers' rows alone\n%s", kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= behind 1,050", rep, 1)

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

		cursor = fixture.maxEventID()
		fixture.change(fixture.routedParent)
		page, rep := measure(fromCursor("/api/v2/issues?route_status=no_holder", cursor))
		if len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("route_status=no_holder over %s, whose route is live: %v changed_complete=%v, want no item and true", fixture.routedParent, page.Keys(), page.ChangedComplete)
		}
		assertNoUnclassified(t, "route_status=no_holder", rep)
		for _, kind := range []string{"custom", "generic"} {
			if items := rep.rowsByPart(kind)[issueScanPageItem]; items > 0 {
				t.Errorf("route_status=no_holder (%s): read %.0f rows for page items, want none: the dropped parent's children are not read\n%s", kind, items, rep.summary())
			}
		}

		page, rep = measure("/api/v2/issues?changed_after=0&key=" + fixture.flat[0] + "&ref=" + fixture.flat[1])
		if len(page.Items) != 0 || !page.ChangedComplete {
			t.Fatalf("changed_after=0&key=%s&ref=%s: %v changed_complete=%v, want no item and true", fixture.flat[0], fixture.flat[1], page.Keys(), page.ChangedComplete)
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

// TestEachV2IssueFilterReadsOnlyItsOwnRowsOnProduction is TestEachV2IssueFilterReadsOnlyItsOwnRows's
// measure of Production's corpus under its default planner: the chains of the 869-issue subtree's
// root and of an issue three below its root, key= of up to 100 issues and of 5 with priority= and
// advances=, and key= of a root with three blockers, each within the same bounds.
func TestEachV2IssueFilterReadsOnlyItsOwnRowsOnProduction(t *testing.T) {
	t.Parallel()
	requireIssueListScaleTests(t)
	ctx := t.Context()
	database, corpus := openSeededCorpus(t, issuelistseed.Production)
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum analyze Production: %v", err)
	}
	issues := apitest.LoadStoredIssues(t, database)
	rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{}, false)

	get := func(target string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "person-0")
	}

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
		requirePageItemsAtMost(t, row.target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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
		requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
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

	q5 := url.Values{}
	for _, k := range corpus.Keys[:5] {
		q5.Add("key", k)
	}
	q5.Set("limit", "50")
	for _, extra := range []string{"priority=1", "advances=" + corpus.Priorities[0].ID} {
		target := "/api/v2/issues?" + q5.Encode() + "&" + extra
		resp, rep := rig.measureRequest(t, get(target))
		assertNoUnclassified(t, target, rep)
		requirePageItemsAtMost(t, target, database, rep, apitest.DecodeV2IssueListPage(t, resp).Items)
		for _, kind := range []string{"custom", "generic"} {
			parts := rep.rowsByPart(kind)
			if parts[issueScanStart] > 5 {
				t.Errorf("%s (%s): start read %.0f rows, want <= 5\n%s", target, kind, parts[issueScanStart], rep.summary())
			}
		}
	}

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
	if p := apitest.DecodeV2IssueListPage(t, resp); len(p.Items) != 1 || p.Items[0].Key != blockedThrice {
		t.Fatalf("%s returned %+v, want [%s]", target, p.Items, blockedThrice)
	}
	assertNoUnclassified(t, target, rep)
	for _, kind := range []string{"custom", "generic"} {
		parts := rep.rowsByPart(kind)
		if read := totalIssueRows(rep, kind); read > 6 || parts[issueScanPageItem] > 4 || parts[issueScanChain] > 1 || rep.maxStatementRows(kind, issueScanStart) > 1 {
			t.Errorf("%s (%s): read %v, %.0f issue rows in all, want its own row and its 3 blockers' rows alone\n%s", target, kind, parts, read, rep.summary())
		}
	}
}

// TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead is the inventory test of the /api/v2
// issue-list access rule: it names every statement text the /api/v2 builder writes (and fails for
// any text not in the table), reads each over TinyAccessTree as a person who sees the private
// project PB, as one who does not, or as both, verifies every page and total against the Go oracle,
// and checks GET /api/v2/projects/PB/issues as a non-member answers the 404 of a missing project.
// Each row says who reads it (rowReader). The second person may see nothing of a list of PB alone,
// so both read it, in every order. Every other row that both read is in the default order: a list
// that names neither the priority or the advances filter nor both projects, one that reads the
// stored priority and membership, whose text has a branch for a reader of every project, and one
// with own=true. A filter's rule of what a reader may see and a list's order are separate parts of
// a text, so any other row has one reader, who is the second person where that one's request sends
// the text. Only the texts plain_every_project_... are read as the first person alone, since a list
// that names no project sends them for a reader of two projects or more. A text gets the projects
// its reader sees as an argument, whatever credential named the reader, so four rows alone are read
// under every credential kind (everyCred): the plain list, key=, ancestor= and a pinned list, which
// a credential that names no person may not read. A key statement of a first page with
// continuation=true, in each form of the priority and advances terms and its routes form, is read
// through such a first page, and the keys its continuation kept are held to the oracle. The later
// pages read those keys whatever statement kept them, so the plain lists and the one of the live
// routes alone are read to their end.
//
// The priority and advances filters have rules of their own for what a reader may see. Many texts
// hold the lines of one rule, and one of them is read with the filters that reach it
// (filterStatements), by the person who does not see PB, and with own=true by both. The others, such
// as key_pinned_paged and ancestor_key_paged, are read without a filter. A line of a builder text
// that binds a filter's parameter and stands in no text so read fails the test.
//
// The targets, each in one state of the server, are dealt to the parts by their load, the heaviest
// first, each to the part with the least so far, and each part reads a corpus of its own. The rows
// of a target in one state judge one answer to it, each by its own text among the statements that
// answer sent. This one also holds the table to the builder and runs the 404.
func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 0)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart2(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 1)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart3(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 2)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart4(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 3)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart5(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 4)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart6(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 5)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart7(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 6)
}

func TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayReadPart8(t *testing.T) {
	t.Parallel()
	everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t, 7)
}

const (
	v2InventoryParts = 8
	v2InventoryPage  = 100
	// v2InventoryAncestorPage is the page of the ancestor= lists in another order than the default.
	// Their text orders twice, once to pick the page and once to sort it, so a list of one page hides
	// a wrong order of the first.
	v2InventoryAncestorPage = 40
)

// rowReader is who reads an inventory row: both persons, or the one who does not see the private
// project (cutReader) or the one who does (fullReader) alone.
type rowReader int

const (
	bothReaders rowReader = iota
	cutReader
	fullReader
)

var (
	// filterParameters is each parameter of the priority and advances filters as the builder texts
	// bind it, and viewerParameter the reader's. A parameter added before one of them moves its
	// number, so the test fails for one that no text binds.
	filterParameters = []string{"$7::smallint", "$8::boolean", "$11::text[]", "$12::boolean", "$13::boolean", "$15::boolean"}
	viewerParameter  = "$19::jsonb"
	otherParameter   = regexp.MustCompile(`\$(?:[1-69]|10|14|1[6-8]|[2-9]\d)\b`)
)

// filterLinesOf is each line of a builder text that binds a parameter of the priority or advances
// filter or the reader, or nil for a text that binds none of the two filters'. A line that only
// gives a parameter its type is no filter, and the other parameters' numbers, which differ from
// text to text, are left out.
func filterLinesOf(text string) []string {
	var lines []string
	filters := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		filter := slices.ContainsFunc(filterParameters, func(parameter string) bool { return strings.Contains(line, parameter) })
		if strings.HasSuffix(line, "or true)") || !filter && !strings.Contains(line, viewerParameter) {
			continue
		}
		filters = filters || filter
		lines = append(lines, otherParameter.ReplaceAllString(line, "$$"))
	}
	if !filters {
		return nil
	}
	return lines
}

// keptList is the items of a first page with continuation=true, and the keys and the total of the
// list it keeps, or of the page alone where it holds the whole list. It fails for a page that is not
// the start of the kept keys.
func keptList(t *testing.T, database *store.Store, send func(target string) *httptest.ResponseRecorder, first string) ([]apitest.V2IssueListTestItem, []string, int) {
	t.Helper()
	resp := send(first)
	if resp.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", first, resp.Code, resp.Body.String())
	}
	page := apitest.DecodeV2IssueListPage(t, resp)
	if page.Total == nil {
		t.Fatalf("%s answered total null: %s", first, resp.Body.String())
	}
	shown := pageKeys(page)
	if !hasNextLink(resp) {
		return page.Items, shown, *page.Total
	}
	_, token := apitest.NextLinkOf(t, resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	if len(shown) == 0 || len(shown) > len(kept) || !slices.Equal(shown, kept[:len(shown)]) {
		t.Fatalf("%s answered %v, want the start of the keys its continuation kept: %v", first, shown, kept)
	}
	return page.Items, kept, *page.Total
}

func everyV2IssueListAnswersOnlyTheIssuesItsReaderMayRead(t *testing.T, part int) {
	ctx := t.Context()

	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database, corpus := openSeededCorpus(t, issuelistseed.TinyAccessTree)

	sent := &storetest.SentStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store:    storetest.SentStore(t, database, sent),
		EnvoyURL: listenerURL,
		Clock:    clocktest.Held(),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(rig.Served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(rig.Served))) = 0, 0

	issues := apitest.LoadStoredIssues(t, database)
	// named is the issues that key= names, both persons pin and a live route holds: two open ones that
	// the outsider reaches under Root and both filters keep, one that states access-01, two that stand
	// under an issue the outsider does not see, the second stating access-01 itself, so a filter that
	// climbs past the hidden one shows on these lists too, and two of PB, one of them open and kept
	// by both filters.
	stated := apitest.LoadIssueAdvances(t, database)
	levels := []int16{*issues[corpus.StatingChild].Priority, *issues[corpus.HiddenMiddle].Priority}
	public := func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject }
	inTree, reached := slices.Sorted(maps.Keys(oracleSubtree(issues, corpus.Root))), oracleReadableSubtree(issues, corpus.Root, public)
	named := []string{corpus.AboveHidden, corpus.VisibleChild, corpus.RestatingChild}
	name := func(count int, keep func(apitest.StoredIssueMeta) bool) {
		t.Helper()
		for _, key := range inTree {
			if count > 0 && !slices.Contains(named, key) && keep(issues[key]) {
				named, count = append(named, key), count-1
			}
		}
		if count > 0 {
			t.Fatalf("TinyAccessTree lacks %d issues to name beside %v", count, named)
		}
	}
	filtersKeep := func(m apitest.StoredIssueMeta, sees func(apitest.StoredIssueMeta) bool) bool {
		_, inherited := apitest.OracleReadableAdvances(issues, stated, m.Key, sees)
		priority, _ := apitest.OracleReadablePriority(issues, m.Key, sees)
		return len(inherited) > 0 && (priority == nil || slices.Contains(levels, *priority))
	}
	name(2, func(m apitest.StoredIssueMeta) bool {
		return m.ClosedAt == nil && reached[m.Key] && filtersKeep(m, public)
	})
	name(1, func(m apitest.StoredIssueMeta) bool {
		return m.ClosedAt == nil && !public(m) && filtersKeep(m, func(apitest.StoredIssueMeta) bool { return true })
	})
	name(1, func(m apitest.StoredIssueMeta) bool { return !public(m) })
	isNamed := func(m apitest.StoredIssueMeta) bool { return slices.Contains(named, m.Key) }
	for _, k := range named {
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
	roster.Set("ses_access_live", "access-live")
	apitest.SeedSession(t, database, "ses_access_live", corpus.PublicProject)
	changedCursor := corpus.ChangedAfter
	(&changedAfterFixture{t: t, database: database}).change(named...)
	planned := map[string]bool{}
	for index, key := range slices.Sorted(maps.Keys(issues)) {
		if key != named[0] && (index%2 == 0 || slices.Contains(named, key)) {
			planned[key] = true
		}
	}
	seedPlansOf(t, database, slices.Collect(maps.Keys(planned)))

	issues = apitest.LoadStoredIssues(t, database)

	mintPersonal := func(login string) string {
		t.Helper()
		resp := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "access-test-" + login}, login)
		if resp.Code != http.StatusCreated {
			t.Fatalf("mint personal token for %s: status=%d body=%s", login, resp.Code, resp.Body.String())
		}
		return apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, resp).Token
	}
	memberPersonal := mintPersonal(corpus.Member)
	outsiderPersonal := mintPersonal(corpus.Outsider)

	caller := testserver.NewBrokerCaller(t)
	const (
		brokerMemberPB       = "broker-member-sees-pb"
		brokerMemberNarrowPA = "broker-member-narrow-pa"
		brokerOutsiderPB     = "broker-outsider-lists-pb"
		brokerPersonMember   = "broker-person-member"
	)
	sayBrokerNamed := func(token, person string, projects []string) {
		ans := apitest.LiveNamedToken(caller.Jkt)
		ans.Person = person
		ans.Projects = projects
		rig.Broker.Says(token, ans)
	}
	sayBrokerNamed(brokerMemberPB, corpus.Member, []string{corpus.PrivateProject})
	sayBrokerNamed(brokerMemberNarrowPA, corpus.Member, []string{corpus.PublicProject})
	sayBrokerNamed(brokerOutsiderPB, corpus.Outsider, []string{corpus.PrivateProject})
	personBrokerAns := apitest.PersonScopedTokenAnswer(caller.Jkt)
	personBrokerAns.Person = corpus.Member
	rig.Broker.Says(brokerPersonMember, personBrokerAns)

	// sight marks the two whose answers judge every row: one sees PB, one does not.
	type accessCred struct {
		name      string
		login     string
		hasPerson bool
		seesPB    bool
		sight     bool
		send      func(target string) *httptest.ResponseRecorder
	}
	creds := []accessCred{
		{
			name: "member-browser", login: corpus.Member, hasPerson: true, seesPB: true, sight: true,
			send: func(target string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, corpus.Member)
			},
		},
		{
			name: "member-personal-token", login: corpus.Member, hasPerson: true, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, memberPersonal)
			},
		},
		{
			name: "outsider-personal-token", login: corpus.Outsider, hasPerson: true, seesPB: false, sight: true,
			send: func(target string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, outsiderPersonal)
			},
		},
		{
			name: "project-scoped-narrower-than-member", login: corpus.Member, hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, target, brokerMemberNarrowPA, nil))
			},
		},
		{
			name: "shared-agent-token", login: "", hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, "agent-token")
			},
		},
		{
			name: "broker-token-for-person-member", login: corpus.Member, hasPerson: true, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, target, brokerPersonMember, nil))
			},
		},
		{
			name: "broker-token-for-member-with-PB", login: corpus.Member, hasPerson: false, seesPB: true,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, target, brokerMemberPB, nil))
			},
		},
		{
			name: "broker-token-for-outsider-listing-PB", login: corpus.Outsider, hasPerson: false, seesPB: false,
			send: func(target string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, target, brokerOutsiderPB, nil))
			},
		},
	}
	namedKeys := url.Values{"key": named}.Encode()
	seesOf := func(c accessCred) func(apitest.StoredIssueMeta) bool {
		return func(m apitest.StoredIssueMeta) bool { return c.seesPB || m.Project != corpus.PrivateProject }
	}
	underRoot := map[bool]map[string]bool{}
	for _, seesPB := range []bool{false, true} {
		underRoot[seesPB] = oracleReadableSubtree(issues, corpus.Root, seesOf(accessCred{seesPB: seesPB}))
	}
	blockers := loadIssueBlockers(t, database)
	type textRow struct {
		name         string
		target       string
		pinned       bool
		changedAfter bool
		continued    bool
		stored       bool
		drops        bool
		keysAlone    bool
		refused      bool
		pastEnd      bool
		everyCred    bool
		reader       rowReader
		// page is the page size of a list that must have a second page, or 0 for a list of any length
		// in pages of v2InventoryPage.
		page     int
		expected func(c accessCred) []apitest.StoredIssueMeta
	}
	filterOracle := func(c accessCred, pred func(apitest.StoredIssueMeta) bool) []apitest.StoredIssueMeta {
		var out []apitest.StoredIssueMeta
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
	isLiveRoute := func(m apitest.StoredIssueMeta) bool {
		return m.ClosedAt == nil && m.Route != nil && *m.Route == "role:access-live"
	}
	isPinned := func(c accessCred, m apitest.StoredIssueMeta) bool {
		return (c.login == corpus.Member || c.login == corpus.Outsider) && isNamed(m)
	}
	isPlanned := func(m apitest.StoredIssueMeta) bool { return planned[m.Key] }

	inventory := []textRow{
		{
			name: "key_paged", target: "/api/v2/issues?" + namedKeys, everyCred: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, isNamed)
			},
		},
		{
			name: "key_pinned_paged", target: "/api/v2/issues?" + namedKeys + "&pinned=true", pinned: true, everyCred: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return isNamed(m) && isPinned(c, m) })
			},
		},
		{
			name: "key_routes", target: "/api/v2/issues?" + namedKeys + "&route_status=live",
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return isNamed(m) && isLiveRoute(m) })
			},
		},
		{
			name: "key_pinned_routes", target: "/api/v2/issues?" + namedKeys + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return isNamed(m) && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_paged", target: "/api/v2/issues?ancestor=" + corpus.Root, everyCred: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] })
			},
		},
		{
			name: "ancestor_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true", pinned: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isPinned(c, m) })
			},
		},
		{
			name: "ancestor_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&route_status=live",
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isLiveRoute(m) })
			},
		},
		{
			name: "ancestor_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_key_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + namedKeys,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && isNamed(m)
				})
			},
		},
		{
			name: "ancestor_key_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + namedKeys + "&pinned=true", pinned: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && isNamed(m) && isPinned(c, m)
				})
			},
		},
		{
			name: "ancestor_key_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + namedKeys + "&route_status=live",
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && isNamed(m) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_key_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + namedKeys + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
					return underRoot[c.seesPB][m.Key] && isNamed(m) && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
	}
	inventory = append(inventory,
		textRow{
			name: "planned_paged", target: "/api/v2/issues?planned_or_rated=true", everyCred: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta { return filterOracle(c, isPlanned) },
		},
		textRow{
			name: "planned_routes", target: "/api/v2/issues?planned_or_rated=true&route_status=live",
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return isPlanned(m) && isLiveRoute(m) })
			},
		},
	)
	for _, row := range slices.Clone(inventory) {
		if set, paged := strings.CutSuffix(row.name, "_paged"); paged {
			inventory = append(inventory, textRow{name: set + "_count", target: row.target, pinned: row.pinned, pastEnd: true, expected: row.expected})
		}
	}
	priorityFilter := fmt.Sprintf("priority=%d&priority=%d&priority=none", levels[0], levels[1])
	keepsPriority := func(c accessCred, m apitest.StoredIssueMeta) bool {
		priority, _ := apitest.OracleReadablePriority(issues, m.Key, seesOf(c))
		return priority == nil || slices.Contains(levels, *priority)
	}
	keepsAdvances := func(c accessCred, m apitest.StoredIssueMeta, ownOnly bool) bool {
		own, inherited := apitest.OracleReadableAdvances(issues, stated, m.Key, seesOf(c))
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
	// A plain list reads the stored priority and membership only where it names a filter.
	storedFilters := priorityFilter + "&advances=any"
	isStored := func(c accessCred, m apitest.StoredIssueMeta) bool {
		return keepsPriority(c, m) && keepsAdvances(c, m, false)
	}
	// AboveHidden's children lie in both projects, so a text that lost its access clause shows a
	// reader who does not see PB one child too many.
	isChild := func(_ accessCred, m apitest.StoredIssueMeta) bool {
		return m.Parent != nil && *m.Parent == corpus.AboveHidden
	}
	for _, scope := range []struct {
		prefix, query string
		keep          func(apitest.StoredIssueMeta) bool
	}{
		{"plain", "", func(apitest.StoredIssueMeta) bool { return true }},
		{"plain_project", "project=" + corpus.PrivateProject, func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		for _, text := range []struct {
			suffixes []string
			query    string
			pinned   bool
			stored   bool
			keep     func(accessCred, apitest.StoredIssueMeta) bool
		}{
			{[]string{"_keys", "_count"}, "parent=" + corpus.AboveHidden, false, false, isChild},
			{[]string{"_counted_keys"}, "open=true", false, false, func(_ accessCred, m apitest.StoredIssueMeta) bool { return m.ClosedAt == nil }},
			{[]string{"_index_keys", "_index_count"}, "", false, false, func(accessCred, apitest.StoredIssueMeta) bool { return true }},
			{[]string{"_index_board_counted_keys"}, "roots=true", false, false, func(c accessCred, m apitest.StoredIssueMeta) bool {
				return m.Parent == nil || issues[*m.Parent].Project == corpus.PrivateProject && !c.seesPB
			}},
			{[]string{"_index_board_counted_keys"}, "q=-1", false, false, func(_ accessCred, m apitest.StoredIssueMeta) bool {
				return strings.Contains(strings.ToLower(m.Key), "-1") || strings.Contains(strings.ToLower(m.Title), "-1")
			}},
			{[]string{"_index_board_keys", "_index_board_count"}, "claim=unclaimed", false, false, func(_ accessCred, m apitest.StoredIssueMeta) bool { return !m.Claimed }},
			{[]string{"_routed_routes"}, "route_status=live", false, false, func(_ accessCred, m apitest.StoredIssueMeta) bool { return isLiveRoute(m) }},
			{[]string{"_pinned_keys", "_pinned_count"}, "pinned=true", true, false, isPinned},
			{[]string{"_pinned_routes"}, "pinned=true&route_status=live", true, false, func(c accessCred, m apitest.StoredIssueMeta) bool {
				return isPinned(c, m) && isLiveRoute(m)
			}},
			{[]string{"_stored_counted_keys"}, storedFilters, false, true, isStored},
			{[]string{"_stored_keys", "_stored_count"}, "parent=" + corpus.AboveHidden + "&" + storedFilters, false, true, func(c accessCred, m apitest.StoredIssueMeta) bool {
				return isChild(c, m) && isStored(c, m)
			}},
		} {
			target := "/api/v2/issues"
			for _, query := range []string{scope.query, text.query} {
				if query != "" {
					target = apitest.WithQuery(target, query)
				}
			}
			for _, suffix := range text.suffixes {
				expected := func(c accessCred) []apitest.StoredIssueMeta {
					return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return scope.keep(m) && text.keep(c, m) })
				}
				row := textRow{name: scope.prefix + suffix, target: target, pinned: text.pinned, stored: text.stored, expected: expected}
				if row.name == "plain_index_keys" {
					row.everyCred, row.page = true, v2InventoryPage
				}
				inventory = append(inventory, row)
				if suffix == "_routed_routes" {
					inventory = append(inventory, textRow{name: scope.prefix + "_routes", target: target, refused: true, expected: expected})
				}
			}
		}
	}
	for _, set := range []struct {
		prefix, query string
		keep          func(accessCred, apitest.StoredIssueMeta) bool
	}{
		{"changed_after", "", func(accessCred, apitest.StoredIssueMeta) bool { return true }},
		{"changed_after_project", "project=" + corpus.PublicProject, func(_ accessCred, m apitest.StoredIssueMeta) bool { return m.Project == corpus.PublicProject }},
		{"key_changed_after", namedKeys, func(_ accessCred, m apitest.StoredIssueMeta) bool { return isNamed(m) }},
		{"ancestor_changed_after", "ancestor=" + corpus.Root, func(c accessCred, m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] }},
		{"ancestor_key_changed_after", "ancestor=" + corpus.Root + "&" + namedKeys, func(c accessCred, m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isNamed(m) }},
	} {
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
			target := apitest.WithQuery("/api/v2/issues", "limit="+strconv.Itoa(v2InventoryPage))
			for _, query := range []string{set.query, variant.query} {
				if query != "" {
					target = apitest.WithQuery(target, query)
				}
			}
			inventory = append(inventory, textRow{
				name: set.prefix + variant.suffix, target: target, pinned: variant.pinned, changedAfter: true,
				expected: func(c accessCred) []apitest.StoredIssueMeta {
					return changedOracle(issues, changedCursor, math.MaxInt64, func(m apitest.StoredIssueMeta) bool {
						return (m.Project != corpus.PrivateProject || c.seesPB) && set.keep(c, m) &&
							(!variant.pinned || isPinned(c, m)) && (!variant.live || isLiveRoute(m))
					})
				},
			})
		}
	}
	for _, row := range slices.Clone(inventory) {
		if row.stored {
			row.name, row.drops = strings.Replace(row.name, "_stored", "_stored_drops", 1), true
			inventory = append(inventory, row)
		}
	}
	bothProjects := url.Values{"project": {corpus.PublicProject, corpus.PrivateProject}}.Encode()
	for _, row := range slices.Clone(inventory) {
		if row.refused || row.changedAfter || strings.HasSuffix(row.name, "_count") || strings.HasSuffix(row.name, "_counted_keys") {
			continue
		}
		board := strings.Contains(row.name, "_index_board_")
		for _, o := range oracleReorders {
			if board && lists.V2OrderOfColumnsForTest(o.order) {
				continue
			}
			target := apitest.WithQuery(row.target, "sort="+o.sort)
			expected := func(c accessCred) []apitest.StoredIssueMeta {
				ordered := slices.Clone(row.expected(c))
				slices.SortStableFunc(ordered, o.compare)
				return ordered
			}
			reader := cutReader
			switch {
			case strings.HasPrefix(row.name, "plain_project_"):
				reader = bothReaders
			case strings.HasPrefix(row.name, "plain_"):
				reader = fullReader
			}
			page := row.page
			if row.name == "ancestor_paged" {
				page = v2InventoryAncestorPage
			}
			scope, plainRoutes := strings.CutSuffix(row.name, "_routed_routes")
			names := []string{row.name + lists.V2OrderNameForTest(o.order)}
			if plainRoutes {
				inventory = append(inventory, textRow{name: scope + "_routes" + lists.V2OrderNameForTest(o.order), target: target, refused: true, reader: reader, expected: row.expected})
				if lists.V2OrderOfColumnsForTest(o.order) {
					names = []string{scope + "_routed_keys" + lists.V2OrderNameForTest(o.order), scope + "_routed_count"}
				}
			}
			everyProject := lists.V2OrderOfColumnsForTest(o.order) && !row.pinned && strings.HasPrefix(row.name, "plain_") && !strings.HasPrefix(row.name, "plain_project")
			for _, name := range names {
				ordered := textRow{name: name, target: target, pinned: row.pinned, stored: row.stored, drops: row.drops, reader: reader, page: page, expected: expected}
				if everyProject && !strings.HasSuffix(name, "_count") {
					every := ordered
					every.name = "plain_every_project_" + strings.TrimPrefix(name, "plain_")
					inventory = append(inventory, every)
					ordered.target, ordered.reader = apitest.WithQuery(target, bothProjects), cutReader
				}
				inventory = append(inventory, ordered)
			}
		}
	}

	// A list that names no project is narrowed to the one project its reader sees, so of the requests
	// above only the member's send a plain text, and a text that lost its access clause would show
	// the member nothing it may not read. With both projects named, the outsider's send it.
	//
	// These plain texts can still lose their access clause unseen:
	//   - plain_index_board_counted_keys and plain_project_index_board_counted_keys: each private
	//     issue hangs under a public one, so roots=true keeps none, and q= itself looks only in the
	//     projects its reader sees;
	//   - plain_routes, in each order: the roster is down, so both readers get the same refusal;
	//   - plain_every_project_*: of the two readers, only the one who sees every project gets them.
	for _, row := range slices.Clone(inventory) {
		if !strings.HasPrefix(row.name, "plain_") || strings.HasPrefix(row.name, "plain_every_project_") || strings.Contains(row.target, "project=") {
			continue
		}
		both := row
		both.target, both.everyCred, both.reader = apitest.WithQuery(row.target, bothProjects), false, cutReader
		inventory = append(inventory, both)
	}
	for _, keyRow := range []struct {
		name, target string
		keep         func(apitest.StoredIssueMeta) bool
	}{
		{"plain_index_continued", "/api/v2/issues?continuation=true&limit=1", func(apitest.StoredIssueMeta) bool { return true }},
		{"plain_project_index_continued", "/api/v2/issues?project=" + corpus.PrivateProject + "&continuation=true&limit=1", func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		inventory = append(inventory, textRow{
			name: keyRow.name, target: keyRow.target, continued: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta { return filterOracle(c, keyRow.keep) },
		})
	}
	for _, set := range []struct {
		prefix, query string
		keep          func(accessCred, apitest.StoredIssueMeta) bool
	}{
		{"plain", "", func(accessCred, apitest.StoredIssueMeta) bool { return true }},
		{"plain_project", "project=" + corpus.PrivateProject, func(_ accessCred, m apitest.StoredIssueMeta) bool { return m.Project == corpus.PrivateProject }},
		{"key", namedKeys, func(_ accessCred, m apitest.StoredIssueMeta) bool { return isNamed(m) }},
		{"ancestor", "ancestor=" + corpus.Root, func(c accessCred, m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] }},
		{"ancestor_key", "ancestor=" + corpus.Root + "&" + namedKeys, func(c accessCred, m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] && isNamed(m) }},
	} {
		for _, pinned := range []bool{false, true} {
			for _, form := range []struct{ priority, advances, own bool }{
				{}, {priority: true}, {advances: true}, {advances: true, own: true}, {priority: true, advances: true}, {priority: true, advances: true, own: true},
			} {
				plain := strings.HasPrefix(set.prefix, "plain")
				if plain && (form.priority || form.advances) {
					continue
				}
				for _, routes := range []bool{false, true} {
					openOnly := plain && !pinned && !routes
					target := apitest.WithQuery("/api/v2/issues", "continuation=true&limit=1")
					for _, query := range []struct {
						set   bool
						query string
					}{
						{set.query != "", set.query}, {openOnly, "open=true"}, {pinned, "pinned=true"},
						{form.priority, priorityFilter}, {form.advances, "advances=any"}, {form.own, "own=true"},
						{routes, "route_status=live"},
					} {
						if query.set {
							target = apitest.WithQuery(target, query.query)
						}
					}
					row := textRow{
						name: keyStatementName(set.prefix, pinned, form.priority, form.advances, routes), target: target,
						pinned: pinned, keysAlone: true,
						expected: func(c accessCred) []apitest.StoredIssueMeta {
							return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
								return set.keep(c, m) && (!openOnly || m.ClosedAt == nil) && (!pinned || isPinned(c, m)) && (!routes || isLiveRoute(m)) &&
									(!form.priority || keepsPriority(c, m)) &&
									(!form.advances || keepsAdvances(c, m, form.own))
							})
						},
					}
					if (form.priority || form.advances) && !form.own {
						row.reader = cutReader
					}
					inventory = append(inventory, row)
				}
			}
		}
	}
	for _, routes := range []bool{false, true} {
		target := "/api/v2/issues?planned_or_rated=true&continuation=true&limit=1"
		if routes {
			target = apitest.WithQuery(target, "route_status=live")
		}
		inventory = append(inventory, textRow{
			name: keyStatementName("planned", false, true, true, routes), target: target, keysAlone: true,
			expected: func(c accessCred) []apitest.StoredIssueMeta {
				return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return isPlanned(m) && (!routes || isLiveRoute(m)) })
			},
		})
	}
	inventory = append(inventory, textRow{
		name: "route_status_continued", target: "/api/v2/issues?continuation=true&limit=1&route_status=live", continued: true,
		expected: func(c accessCred) []apitest.StoredIssueMeta { return filterOracle(c, isLiveRoute) },
	})
	for _, stored := range []struct {
		prefix, query string
		keep          func(apitest.StoredIssueMeta) bool
	}{
		{"plain", "", func(apitest.StoredIssueMeta) bool { return true }},
		{"plain_project", "project=" + corpus.PrivateProject, func(m apitest.StoredIssueMeta) bool { return m.Project == corpus.PrivateProject }},
	} {
		target := apitest.WithQuery("/api/v2/issues", "continuation=true&limit=1&"+storedFilters)
		if stored.query != "" {
			target = apitest.WithQuery(target, stored.query)
		}
		for _, set := range []struct{ pinned, routes bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
			setTarget := target
			if set.pinned {
				setTarget = apitest.WithQuery(setTarget, "pinned=true")
			}
			if set.routes {
				setTarget = apitest.WithQuery(setTarget, "route_status=live")
			}
			for _, drops := range []bool{false, true} {
				inventory = append(inventory, textRow{
					name: storedKeyStatementName(stored.prefix, set.pinned, drops, set.routes), target: setTarget,
					pinned: set.pinned, keysAlone: true, stored: true, drops: drops,
					expected: func(c accessCred) []apitest.StoredIssueMeta {
						return filterOracle(c, func(m apitest.StoredIssueMeta) bool {
							return stored.keep(m) && (!set.pinned || isPinned(c, m)) && (!set.routes || isLiveRoute(m)) && isStored(c, m)
						})
					},
				})
			}
		}
	}
	for _, row := range slices.Clone(inventory) {
		if !isKeyStatementName(row.name) {
			continue
		}
		reader := cutReader
		if strings.HasPrefix(row.name, "plain_project_") {
			reader = bothReaders
		}
		for _, o := range oracleReorders {
			inventory = append(inventory, textRow{
				name: row.name + lists.V2OrderNameForTest(o.order), target: apitest.WithQuery(row.target, "sort="+o.sort), pinned: row.pinned, keysAlone: true, stored: row.stored, drops: row.drops, reader: reader,
				expected: func(c accessCred) []apitest.StoredIssueMeta {
					ordered := slices.Clone(row.expected(c))
					slices.SortStableFunc(ordered, o.compare)
					return ordered
				},
			})
		}
	}

	for _, beside := range []struct {
		query  string
		pinned bool
		keep   func(accessCred, apitest.StoredIssueMeta) bool
	}{
		{namedKeys, false, func(_ accessCred, m apitest.StoredIssueMeta) bool { return isNamed(m) }},
		{"ancestor=" + corpus.Root, false, func(c accessCred, m apitest.StoredIssueMeta) bool { return underRoot[c.seesPB][m.Key] }},
		{"ancestor=" + corpus.PublicProject + "-999999", false, func(accessCred, apitest.StoredIssueMeta) bool { return false }},
		{"pinned=true", true, isPinned},
		{"ancestor=" + corpus.Root + "&pinned=true&" + namedKeys, true, func(c accessCred, m apitest.StoredIssueMeta) bool {
			return underRoot[c.seesPB][m.Key] && isPinned(c, m)
		}},
		{"project=" + corpus.PrivateProject + "&" + storedFilters, false, func(c accessCred, m apitest.StoredIssueMeta) bool {
			return m.Project == corpus.PrivateProject && isStored(c, m)
		}},
		{storedFilters + "&own=true&open=true", false, func(c accessCred, m apitest.StoredIssueMeta) bool {
			return m.ClosedAt == nil && keepsPriority(c, m) && keepsAdvances(c, m, true)
		}},
	} {
		target := "/api/v2/issues?planned_or_rated=true&" + beside.query
		expected := func(c accessCred) []apitest.StoredIssueMeta {
			return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return isPlanned(m) && beside.keep(c, m) })
		}
		inventory = append(inventory,
			textRow{name: "planned_paged", target: target, pinned: beside.pinned, expected: expected},
			textRow{
				name: keyStatementName("planned", false, true, true, false), target: apitest.WithQuery(target, "continuation=true&limit=1"),
				pinned: beside.pinned, keysAlone: true, expected: expected,
			})
	}

	// filterStatements is one statement for each form of the priority and advances rules that no row
	// above reads with the filter, over the list of a row that names neither.
	// The person who does not see PB reads it once for each rule: two priorities and none, one
	// priority that an issue advances itself or by an issue above it, any, none, and own=true. The
	// stored membership has a branch for a reader of every project, so both persons read that one,
	// and the rows above read it and the stored priority with advances=any. Both read own=true of
	// every statement, since an issue that states what it also inherits tells the two apart only for
	// who sees the issue above it. A text of the routes holds the same lines as its list, so one read
	// of ancestor_routes shows that the text filters at all: each issue that the person gets there
	// without the filter advances a priority.
	filters := map[string]func(accessCred, apitest.StoredIssueMeta) bool{
		priorityFilter: keepsPriority,
		"advances=access-01": func(c accessCred, m apitest.StoredIssueMeta) bool {
			own, inherited := apitest.OracleReadableAdvances(issues, stated, m.Key, seesOf(c))
			return apitest.OracleMatchesAdvances("access-01", false, own, inherited)
		},
		"advances=any":          func(c accessCred, m apitest.StoredIssueMeta) bool { return keepsAdvances(c, m, false) },
		"advances=none":         func(c accessCred, m apitest.StoredIssueMeta) bool { return !keepsAdvances(c, m, false) },
		"advances=any&own=true": func(c accessCred, m apitest.StoredIssueMeta) bool { return keepsAdvances(c, m, true) },
	}
	walked := []string{priorityFilter, "advances=access-01", "advances=any", "advances=none", "advances=any&own=true"}
	membership := []string{"advances=none", "advances=any&own=true"}
	over := func(name string) textRow {
		return inventory[slices.IndexFunc(inventory, func(row textRow) bool { return row.name == name })]
	}
	// AboveHidden's children have one priority and advance only what they inherit, so own=true and
	// advances=none keep none of them. Root's children differ in both.
	rootsChildren := textRow{name: "plain_keys", target: "/api/v2/issues?parent=" + corpus.Root, expected: func(c accessCred) []apitest.StoredIssueMeta {
		return filterOracle(c, func(m apitest.StoredIssueMeta) bool { return m.Parent != nil && *m.Parent == corpus.Root })
	}}
	filterStatements := []struct {
		text    string
		over    textRow
		queries []string
		reader  rowReader
	}{
		{"plain_pinned_keys", over("plain_pinned_keys"), walked, cutReader},
		{"plain_routed_routes", over("plain_routed_routes"), walked, cutReader},
		{"plain_stored_counted_keys", over("plain_index_keys"), membership, bothReaders},
		{"plain_stored_keys", rootsChildren, membership, bothReaders},
		{"plain_stored_continued", over("plain_index_continued"), membership, bothReaders},
		{"key_paged", over("key_paged"), walked, cutReader},
		{"ancestor_paged", over("ancestor_paged"), walked, cutReader},
		{"changed_after_paged", over("changed_after_paged"), walked, cutReader},
		{"ancestor_changed_after_paged", over("ancestor_changed_after_paged"), walked, cutReader},
		{"ancestor_routes", over("ancestor_routes"), []string{"advances=none"}, cutReader},
	}
	for _, statement := range filterStatements {
		base := statement.over
		if strings.HasPrefix(base.name, "plain_") {
			base.target = apitest.WithQuery(base.target, bothProjects)
		}
		for _, query := range statement.queries {
			row := base
			row.name, row.target, row.reader = statement.text, apitest.WithQuery(base.target, query), statement.reader
			row.stored, row.everyCred, row.page = strings.Contains(statement.text, "_stored_"), false, 0
			row.keysAlone, row.continued = base.continued, false
			if strings.HasSuffix(query, "own=true") {
				row.reader = bothReaders
			}
			row.expected = func(c accessCred) []apitest.StoredIssueMeta {
				return slices.DeleteFunc(base.expected(c), func(m apitest.StoredIssueMeta) bool { return !filters[query](c, m) })
			}
			inventory = append(inventory, row)
		}
	}

	reads := func(row textRow, cred accessCred) bool {
		switch {
		case row.everyCred:
			return true
		case row.reader == cutReader:
			return cred.sight && !cred.seesPB
		case row.reader == fullReader:
			return cred.sight && cred.seesPB
		}
		return cred.sight
	}

	builtTexts := apitest.BuiltV2IssueListTexts(rig.Served)
	if part == 0 && len(builtTexts) > 0 {
		listed, answered, filtered := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, row := range inventory {
			listed[row.name] = true
			answered[row.name] = answered[row.name] || slices.ContainsFunc(creds, func(cred accessCred) bool { return reads(row, cred) && len(row.expected(cred)) > 0 })
			if row.reader != fullReader && !strings.HasPrefix(row.name, "plain_project_") && (strings.Contains(row.target, "priority=") || strings.Contains(row.target, "advances=")) {
				for _, line := range filterLinesOf(builtTexts[row.name]) {
					filtered[line] = true
				}
			}
			if _, ok := builtTexts[row.name]; !ok {
				t.Errorf("inventory row %q names no text in the /api/v2 builder", row.name)
			}
		}
		for _, parameter := range append(slices.Clone(filterParameters), viewerParameter) {
			bound := false
			for _, text := range builtTexts {
				bound = bound || strings.Contains(text, parameter)
			}
			if !bound {
				t.Errorf("no builder text binds %s: correct filterParameters, viewerParameter and otherParameter to the numbers the texts bind", parameter)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(listed)) {
			if !answered[name] {
				t.Errorf("no read of text %q is due an issue, so the text may answer nothing", name)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(builtTexts)) {
			if !listed[name] && !strings.HasSuffix(name, "_behind") {
				t.Errorf("/api/v2 builder writes text %q, which TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead does not list", name)
			}
			for _, line := range filterLinesOf(builtTexts[name]) {
				if !filtered[line] {
					filtered[line] = true
					t.Errorf("text %q filters by %q, a line of no text that the person who does not see %s reads with a filter: add the statement to filterStatements", name, line, corpus.PrivateProject)
				}
			}
		}
	}

	type sweepRead struct{ cred, target string }
	type sweepAnswer struct {
		keys  []string
		total int
	}
	answers := struct {
		sync.Mutex
		held  map[sweepRead]sweepAnswer
		since int
	}{}
	pastEnd := func(length int) string {
		return fmt.Sprintf("limit=%d&offset=%d", v2InventoryPage, (length/v2InventoryPage+1)*v2InventoryPage)
	}
	checkRow := func(row textRow) {
		t.Run(row.name, func(t *testing.T) {
			wantSQL := builtTexts[row.name]
			if row.stored {
				(*api.ServerPrioritySideForTest(rig.Served)) = core.PrioritySideKeepForTest
				if row.drops {
					(*api.ServerPrioritySideForTest(rig.Served)) = core.PrioritySideDropForTest
				}
			}
			roster.Down.Store(row.refused)
			defer func() {
				(*api.ServerPrioritySideForTest(rig.Served)) = core.PrioritySideOfStatisticsForTest
				roster.Down.Store(false)
				if wantSQL != "" && !slices.ContainsFunc(sent.Statements()[answers.since:], func(st storetest.SentStatement) bool { return st.SQL == wantSQL }) {
					t.Errorf("inventory row %q (%s) never executed builder text %q", row.name, row.target, row.name)
				}
			}()
			run, wait := apitest.SideBySide(t)
			defer wait()
			for _, cred := range creds {
				if !reads(row, cred) {
					continue
				}
				run(cred.name, func(t *testing.T) {
					if row.pinned && !cred.hasPerson {
						resp := cred.send(row.target)
						if resp.Code != http.StatusForbidden {
							t.Fatalf("%s as %s: status=%d body=%s, want 403", row.target, cred.name, resp.Code, resp.Body.String())
						}
						return
					}
					if row.pastEnd {
						want := row.expected(cred)
						target := apitest.WithQuery(row.target, pastEnd(len(want)))
						resp := cred.send(target)
						if resp.Code != http.StatusOK {
							t.Fatalf("%s as %s: status=%d body=%s", target, cred.name, resp.Code, resp.Body.String())
						}
						if page := apitest.DecodeV2IssueListPage(t, resp); len(page.Items) != 0 || page.Total == nil || *page.Total != len(want) {
							t.Fatalf("%s as %s, the first page past the end of %d issues: %d items, total %v", target, cred.name, len(want), len(page.Items), page.Total)
						}
						return
					}
					if row.refused {
						resp := cred.send(row.target)
						if len(row.expected(cred)) == 0 {
							if page := apitest.DecodeBody[lists.IssueListPageV2ForTest](t, resp); resp.Code != http.StatusOK || len(page.Items) != 0 || page.Total == nil || *page.Total != 0 {
								t.Fatalf("%s as %s with the listener down: status=%d body=%s, want an empty page", row.target, cred.name, resp.Code, resp.Body.String())
							}
						} else if code, _ := testserver.RefusalOf(t, resp); resp.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
							t.Fatalf("%s as %s with the listener down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", row.target, cred.name, resp.Code, resp.Body.String())
						}
						return
					}
					at := sweepRead{cred.name, row.target}
					answers.Lock()
					answer, shared := answers.held[at]
					answers.Unlock()
					if !shared {
						var items []apitest.V2IssueListTestItem
						switch {
						case row.changedAfter:
							items, _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
								return decodeChangedAfterPage(t, cred.send(target))
							}, row.target, changedCursor)
							answer.total = len(items)
						case row.keysAlone:
							items, answer.keys, answer.total = keptList(t, database, cred.send, row.target)
						case row.continued:
							items, answer.total = readContinuedList(t, database, cred.send, row.target)
						default:
							items, answer.total = apitest.FetchAllV2IssuePages(t, cred.send, row.target, cmp.Or(row.page, v2InventoryPage))
						}
						checkReadableFields(t, row.target+" as "+cred.name, items, issues, blockers, stated, seesOf(cred))
						if !row.keysAlone {
							answer.keys = v2ItemKeys(items)
						}
						answers.Lock()
						answers.held[at] = answer
						answers.Unlock()
					}
					if strings.HasSuffix(row.name, "_count") {
						past := apitest.WithQuery(row.target, pastEnd(len(answer.keys)))
						if page := apitest.DecodeV2IssueListPage(t, cred.send(past)); len(page.Items) != 0 || page.Total == nil || *page.Total != answer.total {
							t.Fatalf("%s as %s, the first page past the end of %d issues: %d items, total %v", past, cred.name, answer.total, len(page.Items), page.Total)
						}
					}
					want := row.expected(cred)
					if row.page > 0 && len(want) <= row.page {
						t.Fatalf("%s as %s lists %d issues, which one page of %d holds, want a second page", row.target, cred.name, len(want), row.page)
					}
					if answer.total != len(want) || len(answer.keys) != len(want) {
						t.Fatalf("%s as %s: got %d (total=%d), want %d", row.target, cred.name, len(answer.keys), answer.total, len(want))
					}
					for i, key := range answer.keys {
						if !cred.seesPB && strings.HasPrefix(key, corpus.PrivateProject+"-") {
							t.Fatalf("%s as %s leaked private issue %s", row.target, cred.name, key)
						}
						if key != want[i].Key {
							t.Fatalf("%s as %s: item[%d]=%s, want %s", row.target, cred.name, i, key, want[i].Key)
						}
					}
				})
			}
		})
	}
	type rowState struct {
		target                        string
		stored, drops, down, pastEnds bool
	}
	var states []rowState
	rowsOf := map[rowState][]textRow{}
	for _, row := range inventory {
		state := rowState{row.target, row.stored, row.drops, row.refused, row.pastEnd}
		if rowsOf[state] == nil {
			states = append(states, state)
		}
		rowsOf[state] = append(rowsOf[state], row)
	}
	// load weighs a state by the requests its rows send, three times over where nothing narrows the
	// list: two pages of a hundred issues take about three times as long as a page of a few.
	load := func(state rowState) int {
		row, requests := rowsOf[state][0], 1
		switch {
		case row.everyCred:
			requests = len(creds)
		case row.reader == bothReaders:
			requests = 2
		}
		narrowed := row.changedAfter || row.keysAlone || row.pastEnd || strings.Count(row.target, "project=") == 1 ||
			slices.ContainsFunc([]string{"key=", "parent=", "pinned=", "priority=", "advances=", "route_status="}, func(query string) bool { return strings.Contains(row.target, query) })
		if narrowed {
			return requests
		}
		return 3 * requests
	}
	slices.SortStableFunc(states, func(a, b rowState) int { return load(b) - load(a) })
	var loads [v2InventoryParts]int
	for _, state := range states {
		least := slices.Index(loads[:], slices.Min(loads[:]))
		loads[least] += load(state)
		if least != part {
			continue
		}
		answers.held, answers.since = map[sweepRead]sweepAnswer{}, len(sent.Statements())
		for _, row := range rowsOf[state] {
			checkRow(row)
		}
	}
	if part != 0 {
		return
	}

	t.Run("private-project-route-404-matches-missing-project", func(t *testing.T) {
		missing := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/projects/NOPE/issues", nil, corpus.Outsider)
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", nil, corpus.Outsider)
		if missing.Code != http.StatusNotFound || hidden.Code != http.StatusNotFound {
			t.Fatalf("missing=%d (%s) hidden=%d (%s), want both 404", missing.Code, missing.Body.String(), hidden.Code, hidden.Body.String())
		}
		if hidden.Body.String() != missing.Body.String() {
			t.Fatalf("hidden PB body=%s differs from missing project body=%s", hidden.Body.String(), missing.Body.String())
		}
		memberResp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/projects/"+corpus.PrivateProject+"/issues", nil, corpus.Member)
		if memberResp.Code != http.StatusOK {
			t.Fatalf("member GET /api/v2/projects/PB/issues: status=%d body=%s", memberResp.Code, memberResp.Body.String())
		}
	})
}

// TestAV2ProjectReadOfAMissingProjectAnswersProjectNotFound holds GET /api/v2/projects/{key}/issues
// to 404 PROJECT_NOT_FOUND for a project that does not exist, plain and with changed_after=0, read
// by a person in a deployment with no private project. The sight gate passes such a reader on
// without a read of the project, so listProjectIssuesV2's own check of the reader's projects is
// what answers it; the reader's own project answers 200.
func TestAV2ProjectReadOfAMissingProjectAnswersProjectNotFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, next_number) values ('P01', 'One public project', 'alice', 10)`); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Clock: clocktest.Held(), Settle: apitest.PastTheRun})
	for _, read := range []struct {
		target string
		status int
		code   string
	}{
		{"/api/v2/projects/NOPE/issues", http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"/api/v2/projects/NOPE/issues?changed_after=0", http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"/api/v2/projects/P01/issues", http.StatusOK, ""},
	} {
		response := httptest.NewRecorder()
		apitest.UnderTheSharedWait(t, "GET "+read.target, handler).ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, read.target, nil, "alice"))
		if response.Code != read.status || apitest.ResponseCode(t, response) != read.code {
			t.Errorf("GET %s as alice answered %d %s, want %d %s", read.target, response.Code, response.Body.String(), read.status, read.code)
		}
	}
}

// TestTheV2IssueListAtACutServesNoFormOfThePresentAlone verifies that both /api/v2 issue-list
// routes answer as_of=, and a read-only broker token carrying a cut, as of the cut, plain and by key,
// that they refuse both 400 AS_OF_NOT_SERVED naming each form that reads the present alone, and that
// no such read writes a continuation.
func TestTheV2IssueListAtACutServesNoFormOfThePresentAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	caller := testserver.NewBrokerCaller(t)
	corpus, err := issuelistseed.Seed(ctx, rig.Database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	clock := apitest.DatabaseClock(t, rig.Database)
	cut := asof.CutAt(clock.Add(-time.Hour))
	const cutToken = "v2-issue-list-cut-token"
	testserver.SayCutToken(t, rig, caller, cutToken, cut)

	routes := []struct {
		pattern string
		path    string
	}{
		{"GET /api/v2/issues", "/api/v2/issues"},
		{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"},
	}
	tokens := map[string]string{}
	for _, route := range routes {
		first := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, route.path+"?continuation=true&limit=1", nil, corpus.Owner)
		if first.Code != http.StatusOK {
			t.Fatalf("the first page of %s with continuation=true: status=%d body=%s", route.path, first.Code, first.Body.String())
		}
		_, token := apitest.NextLinkOf(t, first)
		tokens[route.path] = token.Encode()
	}
	type cutRow struct{ name, query, refused string }
	filters := []cutRow{
		{"plain", "", ""},
		{"ancestor", "ancestor=" + corpus.Root, "ancestor"},
		{"key", "key=" + corpus.Root, ""},
		{"ancestor+key", "ancestor=" + corpus.Root + "&key=" + corpus.VisibleChild, "ancestor"},
		{"changed_after", "changed_after=0", "changed_after"},
		{"changed_after+key", "changed_after=0&key=" + corpus.Root, "changed_after"},
		{"changed_after+ancestor", "ancestor=" + corpus.Root + "&changed_after=0", "changed_after"},
		{"delivery_rank", "sort=delivery_rank", "sort=delivery_rank"},
	}

	for _, route := range routes {
		rows := append(slices.Clone(filters),
			cutRow{"continuation", "continuation=true&limit=1", "continuation"},
			cutRow{"page_token", "page_token=" + tokens[route.path], "page_token"})
		for _, f := range rows {
			t.Run(route.pattern+"/"+f.name, func(t *testing.T) {
				before := continuationTablesDigest(t, rig.Database)
				target := route.path
				if f.query != "" {
					target += "?" + f.query
				}
				for sent, answer := range map[string]*httptest.ResponseRecorder{
					"as_of":       apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, corpus.Owner),
					"a cut token": rig.Serve(caller.Presenting(t, http.MethodGet, target, cutToken, nil)),
				} {
					if f.refused == "" {
						if answer.Code != http.StatusOK || answer.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
							t.Errorf("GET %s with %s: status=%d %s=%q body=%s, want 200 as of %s", target, sent, answer.Code,
								contracts.DispatchAsOfHeader, answer.Header().Get(contracts.DispatchAsOfHeader), answer.Body.String(), cut)
						}
						continue
					}
					if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != contracts.DispatchAsOfNotServed || !strings.Contains(answer.Body.String(), `"`+f.refused+`: `) {
						t.Errorf("GET %s with %s: status=%d body=%s, want 400 %s naming %s", target, sent, answer.Code, answer.Body.String(), contracts.DispatchAsOfNotServed, f.refused)
					}
				}

				if after := continuationTablesDigest(t, rig.Database); after != before {
					t.Fatalf("the reads at a cut of %s changed the continuation tables from %s to %s", target, before, after)
				}
			})
		}
	}
}

type v2ChangedAfterTestPage struct {
	Items           []apitest.V2IssueListTestItem `json:"items"`
	Total           *int                          `json:"total"`
	Limit           int                           `json:"limit"`
	Offset          int                           `json:"offset"`
	ChangedThrough  int64                         `json:"changed_through"`
	ChangedComplete bool                          `json:"changed_complete"`
	Next            *string                       `json:"next"`
}

func (p v2ChangedAfterTestPage) Keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

func compareChanged(a, b apitest.V2IssueListTestItem) int {
	if c := cmp.Compare(*a.LastEventID, *b.LastEventID); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}

func decodeChangedAfterPage(t *testing.T, resp *httptest.ResponseRecorder) v2ChangedAfterTestPage {
	t.Helper()
	if resp.Code != http.StatusOK {
		t.Fatalf("changed_after page: status=%d body=%s", resp.Code, resp.Body.String())
	}
	for _, member := range []string{`"changed_through":`, `"changed_complete":`, `"total":null`} {
		if !bytes.Contains(resp.Body.Bytes(), []byte(member)) {
			t.Fatalf("changed_after page omits %s: %s", member, resp.Body.String())
		}
	}
	page := apitest.DecodeBody[v2ChangedAfterTestPage](t, resp)
	apitest.RequireStatedEventIDs(t, resp, len(page.Items))
	apitest.RequireNextOfLink(t, resp, page.Next)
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

func fromCursor(target string, cursor int64) string {
	return apitest.WithQuery(target, "changed_after="+strconv.FormatInt(cursor, 10))
}

const maxChangedPages = 60

func readChangedPages(t *testing.T, read func(target string) v2ChangedAfterTestPage, target string, cursor int64) ([]apitest.V2IssueListTestItem, []v2ChangedAfterTestPage) {
	t.Helper()
	var items []apitest.V2IssueListTestItem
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

func changedOracle(issues map[string]apitest.StoredIssueMeta, cursor, horizon int64, keep func(apitest.StoredIssueMeta) bool) []apitest.StoredIssueMeta {
	var want []apitest.StoredIssueMeta
	for _, m := range issues {
		if m.LastEventID == nil || *m.LastEventID <= cursor || *m.LastEventID > horizon {
			continue
		}
		if keep != nil && !keep(m) {
			continue
		}
		want = append(want, m)
	}
	slices.SortFunc(want, func(a, b apitest.StoredIssueMeta) int {
		if c := cmp.Compare(*a.LastEventID, *b.LastEventID); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return want
}

func requireChangedItems(t *testing.T, label string, got []apitest.V2IssueListTestItem, want []apitest.StoredIssueMeta) {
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

func assertNoUnclassified(t *testing.T, label string, rep issueScanReport) {
	t.Helper()
	if bad := rep.unclassified(); len(bad) > 0 {
		t.Errorf("%s has %d unclassified scans of issues or issue_last_event:\n%s\noutlines:\n%s", label, len(bad), rep.summary(), strings.Join(rep.Outlines, "\n"))
	}
}

func requireExaminedAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	assertNoUnclassified(t, label, rep)
	requireExaminedCountAtMost(t, label, rep, bound)
}

func requireExaminedCountAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	examined, ok := rep.maxExamined()
	if !ok {
		t.Errorf("%s: no statement examined issues through changed_candidates\n%s", label, strings.Join(rep.Outlines, "\n"))
		return
	}
	if examined > bound {
		t.Errorf("%s: a statement examined %.0f issues, want at most %.0f\n%s", label, examined, bound, strings.Join(rep.Outlines, "\n"))
	}
}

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

func requireLastEventStartAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	for _, kind := range []string{"custom", "generic"} {
		if read := rep.maxStatementRowsOf(kind, lastEventTable, issueScanStart); read > bound {
			t.Errorf("%s (%s): a statement read %.0f entries of issue_last_event, want at most %.0f\n%s", label, kind, read, bound, rep.summary())
		}
	}
}

func requireStartAtMost(t *testing.T, label string, rep issueScanReport, bound float64) {
	t.Helper()
	for _, kind := range []string{"custom", "generic"} {
		if start := rep.maxStatementRows(kind, issueScanStart); start > bound {
			t.Errorf("%s (%s): a statement read %.0f rows of issues for its walk, want at most %.0f\n%s", label, kind, start, bound, rep.summary())
		}
	}
	requireLastEventStartAtMost(t, label, rep, bound)
}

func requirePageItemsAtMost(t *testing.T, label string, database *store.Store, rep issueScanReport, items []apitest.V2IssueListTestItem) {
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

func totalIssueRows(rep issueScanReport, planKind string) float64 {
	return totalRowsOf(rep, planKind, issuesTable)
}

func totalRowsOf(rep issueScanReport, planKind, relation string) float64 {
	total := 0.0
	for _, rows := range rep.rowsByPartOf(planKind, relation) {
		total += rows
	}
	return total
}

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

const (
	changedAfterBound = 1000
	changedAfterFlat  = changedAfterBound + 50
)

const changedAfterLiveRole = "changed-after-live"

type changedAfterFixture struct {
	t                               *testing.T
	database                        *store.Store
	flat                            []string
	retro                           string
	anchor                          string
	descendants                     []string
	priorityParent, priorityChild   string
	advancesChild, advancesPriority string
	parentOf99                      string
	children99                      []string
	referenced, ghRef               string
	live, routedParent              string
	unattached                      string
	hidden                          []string
}

type fixtureIssue struct {
	key, project, status string
	number               int
	parent, route        *string
	priority             *int16
}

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
	f.anchor = add("P02", 3000, "todo", "", "", nil)
	for n := 3001; n <= 3030; n++ {
		f.descendants = append(f.descendants, add("P02", n, "todo", f.anchor, "", nil))
	}
	for n := range changedAfterFlat {
		status := "todo"
		if n == 1040 {
			status = "retro"
		}
		f.flat = append(f.flat, add("P02", n+1, status, f.descendants[n%30], "", nil))
	}
	f.retro = f.flat[1040]
	f.descendants = append(f.descendants, f.flat...)
	f.unattached = add("P02", 3031, "todo", "", "", nil)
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
	for n := 100001; n <= 100060; n++ {
		f.hidden = append(f.hidden, add(corpus.PrivateProject, n, "todo", "", "", nil))
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, next_number)
		select key, 'Changed-after fixture ' || key, 'person-0', 2000 from unnest($1::text[]) as p(key)
	`, []string{"P02", "P04", "P05", "P06"}); err != nil {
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
	if err := writeChangedAfterIssues(ctx, database, keys, `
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
		t.Fatalf("%s holds no priority %s: %+v", corpus.Profile, f.advancesPriority, corpus.Priorities)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	return f
}

// writeChangedAfterIssues runs insert, which writes the issues keys names, with four triggers of
// issues off, and writes what they would. issue_resolved and priority_members come from the
// functions their triggers call, as issuelistseed's Scale fills them, and the embeddings rows from
// one statement, whose own trigger writes each issue's search coverage. The other triggers of
// issues run as they do for any insert.
func writeChangedAfterIssues(ctx context.Context, database *store.Store, keys []string, insert string, arguments ...any) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	extraTriggers := []string{"issues_embeddings_enqueue", "search_coverage_issues_rows"}
	if err := issuestest.WithIssueFixtureTriggers(ctx, tx, extraTriggers, func(exec func(string, ...any)) {
		exec(insert, arguments...)
		exec(apitest.IssueEmbeddingsInsert(`$1::text[]`), keys)
	}, func(exec func(string, ...any)) {
		for batch := range slices.Chunk(keys, 500) {
			exec(`select public.issue_resolved_recompute($1::text[], false)`, batch)
			exec(`select public.priority_members_recompute($1::text[], null, false)`, batch)
		}
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (f *changedAfterFixture) maxEventID() int64 {
	f.t.Helper()
	var id int64
	if err := f.database.Pool.QueryRow(f.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		f.t.Fatalf("read the newest event id: %v", err)
	}
	return id
}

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
			IssueKey: new(key), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "person-0"}, Payload: model.IssueEventPayload{},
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

func cutChangedAfterRead(t *testing.T, fake *clocktest.Fake, handler http.Handler, target, what string) v2ChangedAfterTestPage {
	t.Helper()
	due := fake.Now().Add(lists.ChangedAfterSinceWaitForTest)
	answered := apitest.StartRead(t, handler, target)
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
// /api/v2 issue-list routes to the cursor's contract (spec v8 to v11) over SmallAccessTree and the
// changed_after fixture (changedAfterFixture), one row after another: changed_after=0; the exact set
// and order, total null and last_event_id on each item, a read from changed_through, an issue changed
// twice, pages that fill and reads that examine every issue up to the horizon; 60 changes of the
// private project, none of which a reader who may not read it examines, or names in changed_through or
// in an item's last_event_id; the offset and the cursor's refusals; child.added; a task-progress
// reconciliation; and the horizon held by a lower event id open while a higher one commits, then
// committed or rolled back. The reads
// over more than 1,000 changes start at one cursor, behind it 1,050 flat issues, the first 1,000 in
// the reverse of their order, and then the issues of each other kind, so that the read from the
// 1,000th change examines a page of 50 flat issues before the two that inherit a match: a dense page,
// the sparse status=retro read, ancestor=, inherited priority= and advances=, key= and ref=, key= of a
// parent of 99 changed children, route_status=live, and a cursor above the horizon. Reads
// whose rows the rule bounds are replayed under EXPLAIN (v2IssueScanRig). The reads of a
// reader without the private project may look the blockers up through issues_project_and_key: on a
// board this small it costs PostgreSQL as much as issues_pkey, so it may plan either. The negative
// control: a
// scan of every issue's changes in order for key= reads the 1,050 other changes, and the count names
// it.
func TestTheChangedAfterFilterAnswersEachIssueChangedAfterTheCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.SmallAccessTree)
	if err != nil {
		t.Fatalf("seed SmallAccessTree: %v", err)
	}
	fixture := newChangedAfterFixture(t, database, corpus)
	roster.Set("ses_changed_after_live", changedAfterLiveRole)
	apitest.SeedSession(t, database, "ses_changed_after_live", corpus.PublicProject)

	sent := &storetest.SentStatements{}
	trace := &testserver.SpeedTrace{}
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: storetest.SentStore(t, database, sent), Tracer: trace,
		EnvoyURL: listenerURL, Clock: clocktest.Held(), Settle: apitest.PastTheRun,
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	rig := &v2IssueScanRig{database: database, handler: apitest.UnderTheSharedWait(t, "a changed_after read", handler), sent: sent, trace: trace}
	owner, outsider, member := corpus.Owner, corpus.Outsider, corpus.Member

	read := func(t *testing.T, login, target string) v2ChangedAfterTestPage {
		t.Helper()
		resp := httptest.NewRecorder()
		rig.handler.ServeHTTP(resp, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login))
		return decodeChangedAfterPage(t, resp)
	}
	readAs := func(t *testing.T, login string) func(string) v2ChangedAfterTestPage {
		return func(target string) v2ChangedAfterTestPage { return read(t, login, target) }
	}
	measured := func(t *testing.T, login, target string) (v2ChangedAfterTestPage, issueScanReport) {
		t.Helper()
		resp, rep := rig.measureRequest(t, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login))
		return decodeChangedAfterPage(t, resp), rep
	}
	visibleTo := func(login string) func(apitest.StoredIssueMeta) bool {
		return func(m apitest.StoredIssueMeta) bool { return login != outsider || m.Project != corpus.PrivateProject }
	}

	stored := apitest.LoadStoredIssues(t, database)
	t.Run("changed_after=0 answers every issue with an event and not the one with none", func(t *testing.T) {
		horizon := fixture.maxEventID()
		if stored[corpus.Eventless].LastEventID != nil {
			t.Fatalf("%s has an event, so the row proves nothing", corpus.Eventless)
		}
		for _, login := range []string{owner, outsider} {
			items, _ := readChangedPages(t, readAs(t, login), "/api/v2/issues?limit=250", 0)
			requireChangedItems(t, "changed_after=0 as "+login, items, changedOracle(stored, 0, horizon, visibleTo(login)))
		}
		eventless := apitest.DecodeV2IssueListPage(t, func() *httptest.ResponseRecorder {
			resp := httptest.NewRecorder()
			rig.handler.ServeHTTP(resp, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues?key="+corpus.Eventless, nil, owner))
			return resp
		}())
		if len(eventless.Items) != 1 || eventless.Items[0].LastEventID != nil {
			t.Fatalf("%s with no event: %+v, want one item with last_event_id null", corpus.Eventless, eventless.Items)
		}
	})

	t.Run("the exact set and order, pages that fill and reads that examine every issue up to the horizon", func(t *testing.T) {
		var pa []string
		for _, key := range corpus.Keys {
			if stored[key].Project == corpus.PublicProject && len(pa) < 10 {
				pa = append(pa, key)
			}
		}
		cursor := fixture.maxEventID()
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
		issues := apitest.LoadStoredIssues(t, database)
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

		inP02 := changedOracle(issues, cursor, horizon, func(m apitest.StoredIssueMeta) bool { return m.Project == "P02" })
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
						response, rep := rig.measureRequestThatMayReadNothing(t, apitest.NewDispatchRequest(t, http.MethodGet, fromCursor(target, from), nil, outsider))
						if len(rep.Statements) != 0 {
							t.Errorf("%s from %d as the outsider: sent %d statements that read issues or issue_last_event, want none, as it names no project the outsider may see\n%s",
								target, from, len(rep.Statements), rep.summary())
						}
						got = decodeChangedAfterPage(t, response)
					} else if limit > len(row.keys) {
						var rep issueScanReport
						got, rep = measured(t, outsider, fromCursor(target, from))
						label := target + " as the outsider"
						for _, scan := range rep.unclassified() {
							if scan.CTE != "page_targets" || scan.Index != "issues_project_and_key" || scan.IndexCond == "" {
								t.Errorf("%s has an unclassified scan of issues or issue_last_event: %s", label, scan)
							}
						}
						requireExaminedCountAtMost(t, label, rep, float64(len(row.keys)))
					} else {
						got = read(t, outsider, fromCursor(target, from))
					}
					if private[got.ChangedThrough] {
						t.Errorf("%s from %d as the outsider: changed_through %d names a private event", target, from, got.ChangedThrough)
					}
					if !slices.Equal(got.Keys(), page.keys) || got.ChangedThrough != page.through || got.ChangedComplete != page.complete {
						t.Fatalf("%s page %d from %d as the outsider: %v changed_through=%d changed_complete=%v, want %v, %d and %v, as with no private change",
							target, index, from, got.Keys(), got.ChangedThrough, got.ChangedComplete, page.keys, page.through, page.complete)
					}
					for _, item := range got.Items {
						if *item.LastEventID != ids[item.Key] {
							t.Errorf("%s from %d as the outsider: %s has last_event_id %d, want its own last change %d", target, from, item.Key, *item.LastEventID, ids[item.Key])
						}
					}
					from = got.ChangedThrough
				}
			}
		}
		members := read(t, member, fromCursor("/api/v2/issues?limit=50", cursor))
		if want := append(slices.Clone(public[:3]), fixture.hidden[:47]...); !slices.Equal(members.Keys(), want) || members.ChangedComplete {
			t.Fatalf("the member's first read: %v changed_complete=%v, want %v and false", members.Keys(), members.ChangedComplete, want)
		}
	})

	cursor := fixture.maxEventID()
	order := slices.Clone(fixture.flat)
	slices.Reverse(order[:changedAfterBound])
	order = slices.Concat(order, []string{fixture.priorityChild, fixture.advancesChild, fixture.referenced, fixture.live},
		fixture.children99, []string{fixture.parentOf99})
	ids := fixture.change(order...)
	horizon, lastExamined := fixture.maxEventID(), ids[order[changedAfterBound-1]]

	t.Run("a dense page of 1,000 readable changes reads at most 51 index entries", func(t *testing.T) {
		for _, row := range []struct{ target, index string }{
			{"/api/v2/issues?limit=50", "issue_last_event_last_event_id"},
			{"/api/v2/projects/P02/issues?limit=50", "issue_last_event_project_last_event_id"},
		} {
			page, rep := measured(t, owner, fromCursor(row.target, cursor))
			if !slices.Equal(page.Keys(), order[:50]) || page.ChangedComplete || page.ChangedThrough != ids[order[49]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want the first 50 changes, the 50th's %d and false",
					row.target, page.Keys(), page.ChangedThrough, page.ChangedComplete, ids[order[49]])
			}
			requireExaminedAtMost(t, row.target, rep, 51)
			requireIndexEntriesAtMost(t, row.target, rep, row.index, 51)
		}
	})

	t.Run("the sparse status=retro read over 1,050 changed issues", func(t *testing.T) {
		const target = "/api/v2/issues?status=retro&limit=50"
		first, rep := measured(t, owner, fromCursor(target, cursor))
		requireExaminedAtMost(t, "the first read", rep, changedAfterBound)
		if len(first.Items) != 0 || first.ChangedComplete || first.ChangedThrough != lastExamined {
			t.Fatalf("the first read: %v changed_through=%d changed_complete=%v, want no item, the 1,000th change %d and false",
				first.Keys(), first.ChangedThrough, first.ChangedComplete, lastExamined)
		}
		next := read(t, owner, fromCursor(target, first.ChangedThrough))
		if !slices.Equal(next.Keys(), []string{fixture.retro}) || !next.ChangedComplete || next.ChangedThrough != horizon {
			t.Fatalf("the read from changed_through: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				next.Keys(), next.ChangedThrough, next.ChangedComplete, fixture.retro, horizon)
		}
	})

	t.Run("ancestor= of 1,050 changed descendants", func(t *testing.T) {
		subtree := map[string]bool{}
		for _, key := range fixture.descendants {
			subtree[key] = true
		}
		want := changedOracle(apitest.LoadStoredIssues(t, database), cursor, horizon, func(m apitest.StoredIssueMeta) bool { return subtree[m.Key] })
		target := "/api/v2/issues?ancestor=" + fixture.anchor + "&limit=250"
		first, rep := measured(t, owner, fromCursor(target, cursor))
		requireExaminedAtMost(t, "ancestor=", rep, changedAfterBound)
		requirePageItemsAtMost(t, "ancestor=", database, rep, first.Items)
		for _, kind := range []string{"custom", "generic"} {
			if start := rep.maxStatementRows(kind, issueScanStart); start > float64(len(fixture.descendants)+2) {
				t.Errorf("ancestor= (%s): a statement read %.0f rows of its starting set, want at most the subtree's %d and the anchor\n%s",
					kind, start, len(fixture.descendants), rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "ancestor=", rep, float64(len(fixture.descendants)))
		for _, page := range []struct {
			name     string
			got      v2ChangedAfterTestPage
			from, to int
		}{
			{"the first page", first, 0, 250},
			{"the page after it", read(t, owner, fromCursor(target, first.ChangedThrough)), 250, 500},
			{"the page after the 1,000th change", read(t, owner, fromCursor(target, lastExamined)), changedAfterBound, len(want)},
		} {
			requireChangedItems(t, "ancestor=, "+page.name, page.got.Items, want[page.from:page.to])
			through, complete := *want[page.to-1].LastEventID, page.to == len(want)
			if complete {
				through = horizon
			}
			if page.got.ChangedThrough != through || page.got.ChangedComplete != complete {
				t.Fatalf("ancestor=, %s: changed_through=%d changed_complete=%v, want %d and %v", page.name, page.got.ChangedThrough, page.got.ChangedComplete, through, complete)
			}
		}
	})

	t.Run("priority=1 and advances= inherited by one of more than 1,000 changed issues", func(t *testing.T) {
		for _, row := range []struct{ name, query, match string }{
			{"priority=1", "priority=1", fixture.priorityChild},
			{"advances=" + fixture.advancesPriority, "advances=" + fixture.advancesPriority, fixture.advancesChild},
		} {
			target := "/api/v2/issues?" + row.query + "&limit=50"
			first, rep := measured(t, owner, fromCursor(target, cursor))
			requireExaminedAtMost(t, row.name, rep, changedAfterBound)
			requireStartAtMost(t, row.name, rep, changedAfterBound)
			next := read(t, owner, fromCursor(target, first.ChangedThrough))
			if len(first.Items) != 0 || first.ChangedComplete || first.ChangedThrough != lastExamined {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want no item, the 1,000th change %d and false",
					row.name, first.Keys(), first.ChangedThrough, first.ChangedComplete, lastExamined)
			}
			if !slices.Equal(next.Keys(), []string{row.match}) || !next.ChangedComplete || next.ChangedThrough != horizon {
				t.Fatalf("%s from changed_through: %v changed_through=%d changed_complete=%v, want [%s], which inherits the match, the horizon %d and true",
					row.name, next.Keys(), next.ChangedThrough, next.ChangedComplete, row.match, horizon)
			}
		}
	})

	t.Run("key= of one issue behind 1,050 other changes", func(t *testing.T) {
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?key="+fixture.priorityChild, cursor))
		if !slices.Equal(page.Keys(), []string{fixture.priorityChild}) || !page.ChangedComplete || page.ChangedThrough != horizon {
			t.Fatalf("key=%s: %v changed_through=%d changed_complete=%v, want the key, the horizon %d and true",
				fixture.priorityChild, page.Keys(), page.ChangedThrough, page.ChangedComplete, horizon)
		}
		requireExaminedAtMost(t, "key= behind 1,050", rep, 1)
		blockers := loadIssueBlockers(t, database)
		for _, kind := range []string{"custom", "generic"} {
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > float64(5+len(blockers[fixture.priorityChild])) {
				t.Errorf("key= behind 1,050 (%s): a statement read %.0f rows of its key, %.0f issue rows in all, want the key's row, its chain and its blockers' rows alone\n%s",
					kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "key= behind 1,050", rep, 1)

		control := analyzeStatementsIssuesScans(t, database, []apitest.SpeedStatement{{Sql: `
			with changed_candidates as materialized (
				select l.key, l.last_event_id from issue_last_event l
				where l.last_event_id > $1 and l.last_event_id <= $2 and (l.key || '') = any($3::text[])
				order by l.last_event_id, l.key
				limit 1000
			)
			select key from changed_candidates`, Arguments: []any{cursor, horizon, []string{fixture.priorityChild}}}}, false)
		if read := totalRowsOf(control, "custom", lastEventTable); read < float64(len(fixture.flat)) {
			t.Errorf("control: the scan of every issue's changes read %.0f entries of issue_last_event, want the %d other changes, so the count cannot tell it\n%s", read, len(fixture.flat), control.summary())
		} else {
			t.Logf("control: the scan of every issue's changes read %.0f entries of issue_last_event, which the count flags", read)
		}
	})

	t.Run("ref= alone behind 1,050 unrelated changes", func(t *testing.T) {
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?ref="+url.QueryEscape(fixture.ghRef), cursor))
		if !slices.Equal(page.Keys(), []string{fixture.referenced}) || !page.ChangedComplete || page.ChangedThrough != horizon {
			t.Fatalf("ref=%s: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				fixture.ghRef, page.Keys(), page.ChangedThrough, page.ChangedComplete, fixture.referenced, horizon)
		}
		requireExaminedAtMost(t, "ref= behind 1,050", rep, 1)
		for _, kind := range []string{"custom", "generic"} {
			if start, read := rep.maxStatementRows(kind, issueScanStart), totalIssueRows(rep, kind); start > 1 || read > 5 {
				t.Errorf("ref= behind 1,050 (%s): a statement read %.0f rows of its set, %.0f issue rows in all, want the referenced issue's rows alone\n%s",
					kind, start, read, rep.summary())
			}
		}
		requireLastEventStartAtMost(t, "ref= behind 1,050", rep, 1)
	})

	t.Run("key= of a parent of 99 changed children", func(t *testing.T) {
		page, rep := measured(t, owner, fromCursor("/api/v2/issues?key="+fixture.parentOf99, cursor))
		if !slices.Equal(page.Keys(), []string{fixture.parentOf99}) {
			t.Fatalf("key=%s answered %v, want the parent alone", fixture.parentOf99, page.Keys())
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

	t.Run("route_status=live whose one match comes after the first 1,000 changes", func(t *testing.T) {
		first, rep := measured(t, owner, fromCursor("/api/v2/issues?route_status=live", cursor))
		if len(first.Items) != 0 || first.Total != nil || first.ChangedComplete || first.ChangedThrough != lastExamined {
			t.Fatalf("route_status=live first read: %v total=%v changed_through=%d changed_complete=%v, want no item, a null total, the 1,000th change %d and false",
				first.Keys(), first.Total, first.ChangedThrough, first.ChangedComplete, lastExamined)
		}
		requireExaminedAtMost(t, "route_status=live", rep, changedAfterBound)
		requireStartAtMost(t, "route_status=live", rep, changedAfterBound)
		next := read(t, owner, fromCursor("/api/v2/issues?route_status=live", first.ChangedThrough))
		if !slices.Equal(next.Keys(), []string{fixture.live}) || !next.ChangedComplete || next.ChangedThrough != horizon {
			t.Fatalf("route_status=live from changed_through: %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
				next.Keys(), next.ChangedThrough, next.ChangedComplete, fixture.live, horizon)
		}
		if status := next.Items[0].RouteStatus; status == nil || *status != model.RouteLive {
			t.Fatalf("%s route_status = %v, want live", fixture.live, status)
		}
	})

	t.Run("a cursor above the horizon", func(t *testing.T) {
		for _, target := range []string{"/api/v2/issues", "/api/v2/projects/P02/issues", "/api/v2/issues?key=" + fixture.flat[0], "/api/v2/issues?ancestor=" + fixture.anchor} {
			page := read(t, owner, fromCursor(target, horizon+50))
			if len(page.Items) != 0 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s from changed_after=%d with the horizon at %d: %v changed_through=%d changed_complete=%v, want no item, the horizon and true",
					target, horizon+50, horizon, page.Keys(), page.ChangedThrough, page.ChangedComplete)
			}
		}
	})

	t.Run("the offset and the cursor's refusals", func(t *testing.T) {
		cursor := fixture.maxEventID()
		fixture.change(fixture.flat[:20]...)
		plain := read(t, owner, fromCursor("/api/v2/issues?limit=10", cursor))
		zero := read(t, owner, fromCursor("/api/v2/issues?limit=10&offset=0", cursor))
		if !slices.Equal(plain.Keys(), zero.Keys()) || plain.ChangedThrough != zero.ChangedThrough || plain.ChangedComplete != zero.ChangedComplete {
			t.Fatalf("offset=0 answered %v through %d, want what no offset answers, %v through %d", zero.Keys(), zero.ChangedThrough, plain.Keys(), plain.ChangedThrough)
		}
		for _, query := range []string{"changed_after=0&offset=1", "changed_after=-1", "changed_after=x"} {
			for _, route := range []string{"/api/v2/issues", "/api/v2/projects/P02/issues"} {
				resp := httptest.NewRecorder()
				rig.handler.ServeHTTP(resp, apitest.NewDispatchRequest(t, http.MethodGet, route+"?"+query, nil, owner))
				if code, msg := testserver.RefusalOf(t, resp); resp.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
					t.Fatalf("%s?%s: status=%d code=%s msg=%q, want 400 INVALID_QUERY", route, query, resp.Code, code, msg)
				}
			}
		}
	})

	t.Run("a child.added on the parent moves the parent", func(t *testing.T) {
		parent := fixture.flat[5]
		cursor := fixture.maxEventID()
		attached := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.unattached, map[string]any{"parent": parent}, owner)
		if attached.Code != http.StatusOK {
			t.Fatalf("attach %s under %s: status=%d body=%s", fixture.unattached, parent, attached.Code, attached.Body.String())
		}
		var childAdded int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events where issue_key = $1 and type = 'child.added'`, parent).Scan(&childAdded); err != nil {
			t.Fatalf("read %s's child.added: %v", parent, err)
		}
		if childAdded <= cursor {
			t.Fatalf("attaching %s appended no child.added on %s after %d", fixture.unattached, parent, cursor)
		}
		horizon := fixture.maxEventID()
		issues := apitest.LoadStoredIssues(t, database)
		page := read(t, owner, fromCursor("/api/v2/issues?limit=250", cursor))
		requireChangedItems(t, "the read after the attach", page.Items, changedOracle(issues, cursor, horizon, nil))
		moved := false
		for _, item := range page.Items {
			if item.Key == parent {
				moved = *item.LastEventID >= childAdded
			}
		}
		if !moved || !slices.Contains(page.Keys(), fixture.unattached) {
			t.Fatalf("after %s's child.added (%d) the read answered %v, want the parent at or past it and the child %s", parent, childAdded, page.Keys(), fixture.unattached)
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
		issuestest.ReconcileTaskProgress(t, deps.Docs.(*docs.Service))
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
			t.Fatalf("after the reconciliation changed_after=%d answered %v changed_complete=%v, want no item and true", cursor, page.Keys(), page.ChangedComplete)
		}
	})

	t.Run("the horizon held by a lower event id open while a higher one commits", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		heldHandler, heldDatabase, heldDeps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, Settle: apitest.PastTheRun})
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
			return decodeChangedAfterPage(t, apitest.DispatchRequest(t, apitest.UnderTheSharedWait(t, what, heldHandler), http.MethodGet, target, nil, "alice"))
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
			if proven := whole(fromCursor("/api/v2/issues?limit=250", 0), row.name+": the read that proves the horizon past the rows' issues"); proven.ChangedThrough != cursor {
				t.Fatalf("%s: the horizon stands at %d before the row, want the newest event %d", row.name, proven.ChangedThrough, cursor)
			}
			low, high, end := changeOutOfOrder(t, heldDatabase, heldDeps.Events, row.first, row.second)
			what := fmt.Sprintf("%s: the read while event %d is open", row.name, low)
			held := cutChangedAfterRead(t, fake, heldHandler, fromCursor("/api/v2/issues", cursor), what)
			if len(held.Items) != 0 || held.ChangedThrough >= low || held.ChangedThrough < cursor || !held.ChangedComplete {
				t.Fatalf("%s answered %v changed_through=%d changed_complete=%v, want no item, not even %s at the committed %d, a cursor from %d below the open %d, and true",
					what, held.Keys(), held.ChangedThrough, held.ChangedComplete, row.second, high, cursor, low)
			}
			end(row.commit)
			after := whole(fromCursor("/api/v2/issues", held.ChangedThrough), row.name+": the read once the lower id ended")
			want := []string{row.first, row.second}
			if !row.commit {
				want = []string{row.second}
			}
			if !slices.Equal(after.Keys(), want) || !after.ChangedComplete {
				t.Fatalf("%s: the read from %d answered %v changed_complete=%v, want %v and true: no issue lost", row.name, held.ChangedThrough, after.Keys(), after.ChangedComplete, want)
			}
		}
	})
}

var v2ChildWalks = []string{"priority_descent", "advances_spread", "advances_tainted"}

// TestEveryV2WalkReadsEachChildByItsParent holds the recursive arm of each walk of v2ChildWalks
// to reading each walked issue's children through issues_parent_key, the one read whose cost
// follows the walk rather than the table. It plans every statement of priority=, advances= and
// advances=&own=true on GET /api/v2/issues over AccessTree, as the member, who sees both projects,
// and as the outsider, who sees every project but PB, with pinned=true (the walking texts) and
// without it (the stored texts), under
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
	rig := newV2IssueScanRig(t, database, testserver.TestServerOptions{}, false)
	for _, pinned := range []string{"&pinned=true", ""} {
		for _, reader := range []string{corpus.Member, corpus.Outsider} {
			for _, query := range []string{"priority=2", "advances=" + corpus.Priorities[0].ID, "advances=" + corpus.Priorities[0].ID + "&own=true"} {
				target := "/api/v2/issues?limit=50&" + query + pinned
				rig.trace.Take()
				request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader)
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
				if answer.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", target, reader, answer.Code, answer.Body.String())
				}
				statements, _ := rig.trace.Take()
				for _, statement := range statements {
					if !strings.HasPrefix(strings.TrimSpace(statement.Sql), "with recursive") {
						continue
					}
					plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.Sql, []string{"set local enable_nestloop = off"}, statement.Arguments...)
					for _, walk := range unkeyedChildReads(t, plan, planned) {
						t.Errorf("%s as %s: %s\n%s", target, reader, walk, explaintest.Outline(t, plan))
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

// TestEveryV2IssueListReadAnswersTheComponentsReasonTree holds every /api/v2 issue-list read - the
// plain page, changed_after, key and ancestor, each with and without a route_status the roster
// judges, on GET /api/v2/issues and on the project's route - to the display tree every listing
// carries: under `Dispatch-Trees: 1` an issue whose components touch none answers
// components_reason_tree, the tree its own read (GET /api/v1/issues/{key}) answers for that reason,
// and without the header it answers none. A read that writes its page around writeIssueListPageV2
// answers no tree and fails here.
func TestEveryV2IssueListReadAnswersTheComponentsReasonTree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, next_number) values ('P01', 'Reason rows', 'alice', 10)`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, route)
			values ('P01-1', 'P01', 1, 'The anchor', 'todo', '{"kind":"user","id":"alice"}', '00000001', null, null),
			       ('P01-2', 'P01', 2, 'Below the anchor', 'todo', '{"kind":"user","id":"alice"}', '00000002', 'P01-1', 'role:` + changedAfterLiveRole + `')`,
		`insert into issue_components (issue_key, mode, reason)
			values ('P01-2', 'none', 'It touches no **component**: it changes a read alone.')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the rows: %v", err)
		}
	}
	(&changedAfterFixture{t: t, database: database}).change("P01-1", "P01-2")
	roster := &apitest.FakeRoster{}
	roster.Set("ses_reason_tree_live", changedAfterLiveRole)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: database, EnvoyURL: newFakeListenerServer(t, roster), Clock: clocktest.Held(), Settle: apitest.PastTheRun,
	})
	read := func(target string, trees bool) []byte {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		response := httptest.NewRecorder()
		apitest.UnderTheSharedWait(t, "GET "+target, handler).ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s (trees %t): status=%d body=%s", target, trees, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	type reasonTree struct {
		Key  string `json:"key"`
		Tree any    `json:"components_reason_tree"`
	}
	var own reasonTree
	if err := json.Unmarshal(read("/api/v1/issues/P01-2", true), &own); err != nil || own.Tree == nil {
		t.Fatalf("UNKNOWN: P01-2's own read answered no components_reason_tree (%v), so no listing is held to it", err)
	}
	var targets []string
	for _, target := range []string{
		"/api/v2/issues?limit=50",
		"/api/v2/projects/P01/issues?limit=50",
		"/api/v2/issues?changed_after=0",
		"/api/v2/projects/P01/issues?changed_after=0",
		"/api/v2/issues?key=P01-2",
		"/api/v2/projects/P01/issues?key=P01-2",
		"/api/v2/issues?ancestor=P01-1",
		"/api/v2/projects/P01/issues?ancestor=P01-1",
	} {
		targets = append(targets, target, target+"&route_status=live")
	}
	for _, target := range targets {
		for _, trees := range []bool{false, true} {
			var page struct {
				Items []reasonTree `json:"items"`
			}
			if err := json.Unmarshal(read(target, trees), &page); err != nil {
				t.Fatalf("GET %s (trees %t): decode: %v", target, trees, err)
			}
			index := slices.IndexFunc(page.Items, func(item reasonTree) bool { return item.Key == "P01-2" })
			switch {
			case index < 0:
				t.Errorf("GET %s (trees %t) lists no P01-2: %+v", target, trees, page.Items)
			case trees && !reflect.DeepEqual(page.Items[index].Tree, own.Tree):
				t.Errorf("GET %s under the header answers P01-2's components_reason_tree %v, want its own read's %v", target, page.Items[index].Tree, own.Tree)
			case !trees && page.Items[index].Tree != nil:
				t.Errorf("GET %s without the header answers P01-2's components_reason_tree %v, want none", target, page.Items[index].Tree)
			}
		}
	}
}

// TestAUnionThatKeepsEveryIssueAnswersAsNoFilter holds the two unions that keep every issue their
// reader may read (answerIssueListV2), over SmallAccessTree with one issue that resolves no priority,
// for a reader who may not read the private project (Outsider): the lists of each value of the
// union, read alone, hold each issue of the list with no filter exactly once and no other issue, so
// advances=none&advances=any and priority= of every level with none keep them all, and for a reader
// of every project (Member) they count as many issues as the list with no filter; the union read
// without continuation=true, which tests each issue against the union's terms, answers the list
// with no filter, the same keys in the same order and the same total; and the union with
// continuation=true, whose key statement reads it as no filter, answers through every page of its
// continuation the keys and total of the same union read without continuation=true. On a project's
// route advances=none&advances=any answers Member so too.
// advances=none&advances=any&own=true, which keeps of the issues that advance a priority only those
// whose own row names it, is no such union: it answers fewer issues than the list with no filter,
// and with continuation=true the same keys and total as without. Its control reads priority= of
// every level without none, which keeps fewer issues, so the partition and the comparison can fail.
func TestAUnionThatKeepsEveryIssueAnswersAsNoFilter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.SmallAccessTree)
	if err != nil {
		t.Fatalf("seed SmallAccessTree: %v", err)
	}
	if tag, err := database.Pool.Exec(ctx, `update issues set priority = null
		where key = (select key from issues where parent_key is null and project_key = $1 order by key limit 1)`, corpus.PublicProject); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("clear the priority of a parentless issue of %s: %v (%d rows)", corpus.PublicProject, err, tag.RowsAffected())
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	const list = "/api/v2/issues"
	read := func(reader, target string) ([]string, int) {
		t.Helper()
		serve := func(target string) *httptest.ResponseRecorder { return rig.serve(t, reader, target) }
		items, total := apitest.FetchAllV2IssuePages(t, serve, target, 250)
		return v2ItemKeys(items), total
	}
	readContinued := func(reader, target string) ([]string, int) {
		t.Helper()
		var keys []string
		total := -1
		next := target + "&continuation=true&limit=250"
		for next != "" {
			resp := rig.serve(t, reader, next)
			if resp.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", next, resp.Code, resp.Body.String())
			}
			page := apitest.DecodeV2IssueListPage(t, resp)
			if page.Total == nil || (total >= 0 && *page.Total != total) {
				t.Fatalf("GET %s: total %v, want %d on every page", next, page.Total, total)
			}
			total = *page.Total
			keys = append(keys, pageKeys(page)...)
			next = ""
			if hasNextLink(resp) {
				next, _ = apitest.NextTargetOf(t, resp)
			}
		}
		return keys, total
	}
	requireContinuedAsRead := func(reader, target string, want []string, total int) {
		t.Helper()
		if keys, continued := readContinued(reader, target); continued != total || !slices.Equal(keys, want) {
			t.Errorf("%s with continuation=true answers %d keys of total %d through its pages, want the %d keys of total %d it answers without continuation=true, in their order", target, len(keys), continued, len(want), total)
		}
	}
	counted := func(reader, target string) int {
		t.Helper()
		resp := rig.serve(t, reader, target)
		page := apitest.DecodeV2IssueListPage(t, resp)
		if resp.Code != http.StatusOK || page.Total == nil {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, reader, resp.Code, resp.Body.String())
		}
		return *page.Total
	}
	every, total := read(corpus.Outsider, list)
	for _, union := range []struct {
		name   string
		values []string
	}{
		{"advances", []string{"advances=none", "advances=any"}},
		{"priority", []string{"priority=0", "priority=1", "priority=2", "priority=3", "priority=none"}},
	} {
		held := map[string]int{}
		for _, value := range union.values {
			keys, _ := read(corpus.Outsider, list+"?"+value)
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
		sum := 0
		for _, value := range union.values {
			sum += counted(corpus.Member, list+"?limit=1&"+value)
		}
		if all := counted(corpus.Member, list+"?limit=1"); sum != all || all <= total {
			t.Errorf("%s: for a reader of every project the lists %v count %d issues, want the %d of the list with no filter, which are more than the %d of a reader of one", union.name, union.values, sum, all, total)
		}
		query := strings.Join(union.values, "&")
		plain, got := read(corpus.Outsider, list+"?"+query)
		if got != total || !slices.Equal(plain, every) {
			t.Errorf("%s answers %d keys of total %d, want the %d of the list with no filter, in its order", query, len(plain), got, total)
		}
		requireContinuedAsRead(corpus.Outsider, list+"?"+query, plain, got)
	}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	inProject := project + "?advances=none&advances=any"
	everyInProject, all := read(corpus.Member, project)
	plain, got := read(corpus.Member, inProject)
	if got != all || got <= 250 || !slices.Equal(plain, everyInProject) {
		t.Errorf("%s answers %d keys of total %d, want the %d of the project's list with no filter, in its order, more than one page of 250", inProject, len(plain), got, all)
	}
	requireContinuedAsRead(corpus.Member, inProject, plain, got)
	const own = "advances=none&advances=any&own=true"
	plain, got = read(corpus.Outsider, list+"?"+own)
	if got == 0 || got >= total {
		t.Errorf("%s answers %d of the list's %d issues, want some and fewer: it keeps only the issues whose own row names a priority", own, got, total)
	}
	requireContinuedAsRead(corpus.Outsider, list+"?"+own, plain, got)
	const levels = "priority=0&priority=1&priority=2&priority=3"
	if got := counted(corpus.Outsider, list+"?limit=1&"+levels); got >= total {
		t.Errorf("control: %s answers %d of the list's %d issues, want fewer, so the partition and the comparison can fail", levels, got, total)
	}
}

// TestOnlyAReadOfThePlainListReadsThePrioritySide holds that a read of the plain list with
// priority= alone reads the planner's statistics of issue_resolved's priorities
// (prioritySideDrops). On a held clock a server reads them once and then answers what it read, so
// each read below runs on a server of its own. A read with changed_after=, ancestor= or key=, and a
// first page of such a set with continuation=true, reads its own filter terms, so none of them
// sends those statements, over AccessTree with priority= and advances= named; the same filters over
// the plain list send them. The statements are those prioritySideDrops sends when it runs alone on
// a server of its own over the same database.
//
// Control: answerIssueListV2 that asks prioritySideDrops before it tells the reads apart sends
// those statements on each of those reads, and the test fails naming each.
func TestOnlyAReadOfThePlainListReadsThePrioritySide(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	listenerURL := newFakeListenerServer(t, &apitest.FakeRoster{})
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}

	checked := newContinuationRig(t, database, listenerURL)
	counted := context.WithValue(ctx, apitest.CountedRead{}, true)
	checks := map[string]bool{}
	checked.trace.Take()
	apiissues.ServerPrioritySideDropsForTest(checked.served.Server, counted, []int16{2}, false)
	statements, _ := checked.trace.Take()
	if len(statements) == 0 {
		t.Fatal("prioritySideDrops sent no statement on a server that had not run it")
	}
	for _, statement := range statements {
		checks[statement.Sent] = true
	}

	sentChecks := func(target string) []string {
		t.Helper()
		answer := newContinuationRig(t, database, listenerURL).get(t, corpus.Member, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
		}
		var sent []string
		for _, statement := range answer.statements {
			if checks[statement.Sent] {
				sent = append(sent, abbreviatedStatement(statement.Sent))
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
			t.Errorf("GET %s read the planner's statistics of the priorities, want no such read:\n  %s", target, strings.Join(sent, "\n  "))
		}
	}
	if sent := sentChecks(filters); len(sent) == 0 {
		t.Errorf("GET %s read no statistics of the priorities, so the reads above could not have shown them", filters)
	}
}
