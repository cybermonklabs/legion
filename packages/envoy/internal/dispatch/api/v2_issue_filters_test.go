package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// baseListIssuesV2PageSQL is the plain paged /api/v2 issue-list statement of main at 20f7ea15e309
// (internal/dispatch/api/issue_queries.go, listIssuesV2PageQuery), frozen as the negative control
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
		       i.labels, i.route, i.closed_at,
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
			&m.CreatedAt, &m.Labels, &m.Route, &m.ClosedAt, &m.LastEventID); err != nil {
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
	children := map[string][]string{}
	for k, m := range issues {
		if m.Parent != nil {
			children[*m.Parent] = append(children[*m.Parent], k)
		}
	}
	seen := map[string]bool{}
	frontier := []string{anchor}
	for depth := 1; depth <= refs.IssueDepthCap && len(frontier) > 0; depth++ {
		var next []string
		for _, p := range frontier {
			for _, child := range children[p] {
				if child == anchor || seen[child] {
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

// oracleResolvedPriority computes an issue's resolved priority in Go by walking stored parents up
// to refs.IssueDepthCap links.
func oracleResolvedPriority(issues map[string]storedIssueMeta, key string) *int16 {
	cur := key
	for depth := 0; depth <= refs.IssueDepthCap; depth++ {
		m, ok := issues[cur]
		if !ok {
			return nil
		}
		if m.Priority != nil {
			return m.Priority
		}
		if m.Parent == nil {
			return nil
		}
		cur = *m.Parent
	}
	return nil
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
		sep := "?"
		if strings.Contains(baseTarget, "?") {
			sep = "&"
		}
		target := fmt.Sprintf("%s%slimit=%d&offset=%d", baseTarget, sep, pageSize, offset)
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
	t.Cleanup(listener.Close)
	return listener.URL
}

// TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead verifies `ancestor=` on
// both /api/v2 issue-list routes over issuelistseed.AccessTree, as a member of private project PB
// and as a non-member, including paging, depth cap (32nd link kept, 33rd excluded), hidden middle,
// cross-project walk, combined filters, route_status with a live roster, and reparent exclusion.
//
// Base verdict: fails at the base commit (ancestor is 400 QUERY_KEY_UNKNOWN and no access clause).
func TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listenerURL,
		clock:    clocktest.Held(),
	})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0

	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}

	// Insert a 33rd link directly below ChainEnd (depth 33 below ChainTop) via SQL so the depth
	// cap boundary is actively proven: ChainEnd (depth 32) is answered and the 33rd link is not.
	const link33 = "PA-99933"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		values ($1, 'PA', 99933, 'Link 33 past depth cap', 'todo', $2, '{"kind":"user","id":"person-0"}', 'z')
	`, link33, corpus.ChainEnd); err != nil {
		t.Fatalf("insert 33rd chain link: %v", err)
	}

	// Ensure two open PA descendants under Root carry distinct routes: one live, one no_holder.
	issues := loadStoredIssues(t, database)
	rootSubtree := oracleSubtree(issues, corpus.Root)
	var liveRouteIssue, noHolderRouteIssue string
	var sampleStatus, sampleLabel string
	for k := range rootSubtree {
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
		t.Fatalf("AccessTree did not provide two open PA descendants under %s", corpus.Root)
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

	asBrowser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}

	// checkOracle verifies that joined pages of 50 match the Go oracle in exact membership, order,
	// parent pointers, total, absence of anchor, and last_event_id.
	checkOracle := func(t *testing.T, label, login, baseTarget, anchor string, filterFn func(storedIssueMeta) bool) []v2IssueListTestItem {
		t.Helper()
		seesPB := login == corpus.Member || login == corpus.Owner
		sub := oracleSubtree(issues, anchor)
		var want []storedIssueMeta
		for k := range sub {
			m := issues[k]
			if m.Project == corpus.PrivateProject && !seesPB {
				continue
			}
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
			gotParent, wantParent := "", ""
			if item.Parent != nil {
				gotParent = *item.Parent
			}
			if want[i].Parent != nil {
				wantParent = *want[i].Parent
			}
			if gotParent != wantParent {
				t.Errorf("%s (%s): item %s parent=%q, want %q", label, login, item.Key, gotParent, wantParent)
			}
			switch {
			case want[i].LastEventID == nil && item.LastEventID != nil:
				t.Errorf("%s (%s): item %s last_event_id=%d, want null", label, login, item.Key, *item.LastEventID)
			case want[i].LastEventID != nil && (item.LastEventID == nil || *item.LastEventID != *want[i].LastEventID):
				t.Errorf("%s (%s): item %s last_event_id=%v, want %d", label, login, item.Key, item.LastEventID, *want[i].LastEventID)
			}
		}
		return got
	}

	readers := []struct{ name, login string }{
		{"member", corpus.Member},
		{"outsider", corpus.Outsider},
	}

	for _, reader := range readers {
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
			got := checkOracle(t, "hidden middle", reader.login, "/api/v2/issues?ancestor="+corpus.HiddenMiddle, corpus.HiddenMiddle, nil)
			foundVisible := false
			for _, item := range got {
				if item.Key == corpus.VisibleChild {
					foundVisible = true
					if item.Parent == nil || *item.Parent != corpus.HiddenMiddle {
						t.Errorf("visible child %s parent=%v, want %s", corpus.VisibleChild, item.Parent, corpus.HiddenMiddle)
					}
				}
			}
			if !foundVisible {
				t.Fatalf("%s: expected visible child %s under hidden middle %s", reader.name, corpus.VisibleChild, corpus.HiddenMiddle)
			}
		})

		t.Run("cross-project-through-PB-on-PA-route/"+reader.name, func(t *testing.T) {
			got := checkOracle(t, "PA route through PB", reader.login, "/api/v2/projects/"+corpus.PublicProject+"/issues?ancestor="+corpus.Root, corpus.Root,
				func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject })
			if !slices.ContainsFunc(got, func(it v2IssueListTestItem) bool { return it.Key == corpus.VisibleChild }) {
				t.Fatalf("%s: PA route ancestor=%s missed PA child %s under PB parent %s",
					reader.name, corpus.Root, corpus.VisibleChild, corpus.HiddenMiddle)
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
					p := oracleResolvedPriority(issues, m.Key)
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
		})
	}

	// Negative control (c-filters): reparent a branch out of ThreeBelowRoot and verify it is no
	// longer answered under ThreeBelowRoot.
	t.Run("reparent-moves-branch-out", func(t *testing.T) {
		var movedChild string
		for k, m := range issues {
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
		for k := range issues {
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

// TestEachV2IssueFilterReadsOnlyItsOwnRows measures every statement sent by ancestor= and key=
// requests (alone, per project, with priority=/advances=, and with ref=) over AccessTree and
// Production on both custom and generic plans via EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON). Every
// scan of `issues` must belong to one of R1's allowed parts (starting set, parent chain, or page
// item's own keyed reads) and stay within its row bound. Controls prove that the plain list's
// `parent=` arm and a project-scanning text fail the same measurement.
//
// Base verdict: fails at the base commit (filters are 400 QUERY_KEY_UNKNOWN).
func TestEachV2IssueFilterReadsOnlyItsOwnRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	assertNoUnclassified := func(t *testing.T, label string, rep issueScanReport) {
		t.Helper()
		if bad := rep.unclassified(); len(bad) > 0 {
			t.Errorf("%s has %d unclassified scans of issues:\n%s\noutlines:\n%s",
				label, len(bad), rep.summary(), strings.Join(rep.Outlines, "\n"))
		}
	}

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
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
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
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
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
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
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
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 5 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 5\n%s", target, kind, parts[issueScanStart], rep.summary())
				}
			}
		}

		// 6. key=A&ref=B with unrelated A and B: ref= reads B's row (1 row), intersection is empty,
		// no other issue row read.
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
		database := storetest.Open(t)
		corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Production)
		if err != nil {
			t.Fatalf("seed Production: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
			t.Fatalf("vacuum analyze Production: %v", err)
		}
		rig := newV2IssueScanRig(t, database, testServerOptions{}, false)

		get := func(target string) *http.Request {
			return newDispatchRequest(t, http.MethodGet, target, nil, "person-0")
		}

		// 869-issue subtree alone, on project route, and with priority=1 / advances=<largest>.
		for _, target := range []string{
			"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&limit=50",
			"/api/v2/projects/" + corpus.LargestProject + "/issues?ancestor=" + corpus.Subtree869 + "&limit=50",
			"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&priority=1&limit=50",
			"/api/v2/issues?ancestor=" + corpus.Subtree869 + "&advances=" + corpus.Priorities[0].ID + "&limit=50",
		} {
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 871 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 871 (869 subtree + anchor)\n%s", target, kind, parts[issueScanStart], rep.summary())
				}
				if parts[issueScanChain] > float64(refs.IssueDepthCap) {
					t.Errorf("%s (%s): chain read %.0f rows, want <= %d\n%s", target, kind, parts[issueScanChain], refs.IssueDepthCap, rep.summary())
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
			_, rep := rig.measureRequest(t, get(target))
			assertNoUnclassified(t, target, rep)
			for _, kind := range []string{"custom", "generic"} {
				parts := rep.rowsByPart(kind)
				if parts[issueScanStart] > 5 {
					t.Errorf("%s (%s): start read %.0f rows, want <= 5\n%s", target, kind, parts[issueScanStart], rep.summary())
				}
			}
		}
	})
}

// TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead is the inventory test of the /api/v2
// issue-list access rule: it names every statement text the /api/v2 builder writes (and fails for
// any text not in the table), reads each under every credential kind over AccessTree, verifies
// every page and total against the Go oracle, checks GET /api/v2/projects/PB/issues as a
// non-member answers the 404 of a missing project, and runs the frozen base plain /api/v2 text as
// a negative control showing it leaks PB's issues to the non-member.
//
// Base verdict: fails at the base commit (plain /api/v2 text leaks PB to non-member, new filters
// are 400 QUERY_KEY_UNKNOWN, and /api/v2/projects/PB/issues answers 200 to non-member).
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
	for k := range rootSub {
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
	type textRow struct {
		name     string
		target   string
		pinned   bool
		expected func(c accessCred) []storedIssueMeta
	}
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
			name: "plain_paged", target: "/api/v2/issues",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(storedIssueMeta) bool { return true })
			},
		},
		{
			name: "plain_pinned_paged", target: "/api/v2/issues?pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return isPinned(c, m) })
			},
		},
		{
			name: "plain_unpaged", target: "/api/v2/issues?route_status=live",
			expected: func(c accessCred) []storedIssueMeta { return filterOracle(c, isLiveRoute) },
		},
		{
			name: "plain_pinned_unpaged", target: "/api/v2/issues?pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return isPinned(c, m) && isLiveRoute(m) })
			},
		},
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
				return filterOracle(c, func(m storedIssueMeta) bool { return rootSub[m.Key] })
			},
		},
		{
			name: "ancestor_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return rootSub[m.Key] && isPinned(c, m) })
			},
		},
		{
			name: "ancestor_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&route_status=live",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return rootSub[m.Key] && isLiveRoute(m) })
			},
		},
		{
			name: "ancestor_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return rootSub[m.Key] && isPinned(c, m) && isLiveRoute(m) })
			},
		},
		{
			name: "ancestor_key_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool { return rootSub[m.Key] && (m.Key == paDesc || m.Key == pbDesc) })
			},
		},
		{
			name: "ancestor_key_pinned_paged", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&pinned=true", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return rootSub[m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m)
				})
			},
		},
		{
			name: "ancestor_key_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&route_status=live",
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return rootSub[m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isLiveRoute(m)
				})
			},
		},
		{
			name: "ancestor_key_pinned_routes", target: "/api/v2/issues?ancestor=" + corpus.Root + "&" + keyPair + "&pinned=true&route_status=live", pinned: true,
			expected: func(c accessCred) []storedIssueMeta {
				return filterOracle(c, func(m storedIssueMeta) bool {
					return rootSub[m.Key] && (m.Key == paDesc || m.Key == pbDesc) && isPinned(c, m) && isLiveRoute(m)
				})
			},
		},
	}

	// Read every text the /api/v2 builder writes via reflection so the test compiles at base too.
	builtTexts := map[string]string{}
	if method := reflect.ValueOf(rig.served).MethodByName("V2IssueListTexts"); method.IsValid() {
		builtTexts = method.Call(nil)[0].Interface().(map[string]string)
	}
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

	for _, row := range inventory {
		t.Run(row.name, func(t *testing.T) {
			sawExpectedSQL := false
			wantSQL := builtTexts[row.name]
			for _, cred := range creds {
				t.Run(cred.name, func(t *testing.T) {
					if row.pinned && !cred.hasPerson {
						resp := cred.send(row.target)
						if resp.Code != http.StatusForbidden {
							t.Fatalf("%s as %s: status=%d body=%s, want 403", row.target, cred.name, resp.Code, resp.Body.String())
						}
						return
					}
					before := len(sent.Statements())
					got, total := fetchAllV2IssuePages(t, cred.send, row.target, 250)
					if wantSQL != "" {
						for _, st := range sent.Statements()[before:] {
							if st.SQL == wantSQL {
								sawExpectedSQL = true
								break
							}
						}
					}
					want := row.expected(cred)
					if total != len(want) || len(got) != len(want) {
						t.Fatalf("%s as %s: got %d (total=%d), want %d", row.target, cred.name, len(got), total, len(want))
					}
					for i, item := range got {
						if !cred.seesPB && strings.HasPrefix(item.Key, corpus.PrivateProject+"-") {
							t.Fatalf("%s as %s leaked private issue %s", row.target, cred.name, item.Key)
						}
						if item.Key != want[i].Key {
							t.Fatalf("%s as %s: item[%d]=%s, want %s", row.target, cred.name, i, item.Key, want[i].Key)
						}
					}
				})
			}
			if wantSQL != "" && !sawExpectedSQL {
				t.Errorf("inventory row %q (%s) never executed builder text %q", row.name, row.target, row.name)
			}
		})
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

// TestTheV2IssueListServesNoReadAtACut verifies that both /api/v2 issue-list routes, plain and
// with each new filter, refuse as_of= with 400 QUERY_KEY_UNKNOWN naming as_of, and refuse a
// read-only broker token carrying a cut with 403 AS_OF_TOKEN_NOT_SERVED.
//
// Base verdict: fails at the base commit (ancestor= and key= are themselves unknown query keys,
// so a request carrying ancestor=&as_of= or key=&as_of= can refuse ancestor before as_of, and a
// cut token on ancestor=/key= fails or lacks the filters).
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
	filters := []struct {
		name  string
		query string
	}{
		{"plain", ""},
		{"ancestor", "ancestor=" + corpus.Root},
		{"key", "key=" + corpus.Root},
		{"ancestor+key", "ancestor=" + corpus.Root + "&key=" + corpus.VisibleChild},
	}

	for _, route := range routes {
		for _, f := range filters {
			t.Run(route.pattern+"/"+f.name, func(t *testing.T) {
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
			})
		}
	}
}
