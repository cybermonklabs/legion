//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireReach(t *testing.T, handler http.Handler, key, status, holder, reason string) {
	t.Helper()
	orNull := func(value string) string {
		if value == "" {
			return "null"
		}
		return value
	}
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	want := "route_status=" + orNull(status) + " route_holder=" + orNull(holder) + " route_status_reason=" + orNull(reason)
	reads := func(issue apitest.RoutedIssue) string {
		return "route_status=" + text(issue.RouteStatus) + " route_holder=" + text(issue.RouteHolder) +
			" route_status_reason=" + text(issue.RouteStatusReason)
	}
	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, detail.Code, detail.Body.String())
	}
	if got := reads(apitest.DecodeBody[apitest.RoutedIssue](t, detail)); got != want {
		t.Fatalf("GET /issues/%s reads %s, want %s", key, got, want)
	}
	for _, listing := range []string{"project=TEST", "pinned=true"} {
		list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+listing, nil, "alice")
		if list.Code != http.StatusOK {
			t.Fatalf("list issues ?%s: status=%d body=%s", listing, list.Code, list.Body.String())
		}
		rows := apitest.DecodeBody[[]apitest.RoutedIssue](t, list)
		row := slices.IndexFunc(rows, func(issue apitest.RoutedIssue) bool { return issue.Key == key })
		if row < 0 {
			t.Fatalf("?%s has no row for %s", listing, key)
		}
		if got := reads(rows[row]); got != want {
			t.Fatalf("the ?%s row for %s reads %s, want %s", listing, key, got, want)
		}
	}
}

func TestRoleRouteReadsNoHolderUntilASessionClaimsTheRole(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-other", "reviewer")
	handler, _ := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")

	requireReach(t, handler, key, "no_holder", "", "")

	roster.Set("ses-sre", "sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.End("ses-sre")
	requireReach(t, handler, key, "no_holder", "", "")
}

func TestSessionRouteReadsLiveOnlyWhileTheSessionIsListed(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-worker")
	handler, _ := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "session:ses-worker")

	requireReach(t, handler, key, "live", "ses-worker", "")

	roster.End("ses-worker")
	requireReach(t, handler, key, "no_holder", "", "")
}

func TestRouteStatusIsUnknownWhenTheListenerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _ := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.Down.Store(true)
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

// While the listener refuses its list as refilling, the role's holder is still running: the
// route reads unknown with the reason, never no_holder, and reads live again once the list is
// back.
func TestRouteStatusIsUnknownWhileTheListenerRefills(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _ := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	roster.Refilling.Store(true)
	requireReach(t, handler, key, "unknown", "", "refilling")

	roster.Refilling.Store(false)
	requireReach(t, handler, key, "live", "ses-sre", "")
}

func TestRouteStatusIsUnknownWithoutAConfiguredListener(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

// An issue with no route has no route_status, whichever way it is read, and the reads that judge
// no route cost no listener call: the detail and the page of a listing (finishIssueListing reads the
// roster only for a routed row). The unpaged listings (`?project=TEST`, the pinned list) stream,
// and a stream resolves the roster once before it holds its connection, whether or not a row is
// routed: each of those two reads makes one listener call, where the TTLs of this server are zero,
// and shows the issue with a null route_status as before.
func TestUnroutedIssueHasNoRouteStatusAndCostsNoListenerCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	handler, _ := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "")

	before := roster.Lookups.Load()
	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, detail.Code, detail.Body.String())
	}
	page := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&limit=50", nil, "alice")
	if page.Code != http.StatusOK {
		t.Fatalf("list issues ?project=TEST&limit=50: status=%d body=%s", page.Code, page.Body.String())
	}
	if calls := roster.Lookups.Load() - before; calls != 0 {
		t.Fatalf("reading an unrouted issue's detail and page made %d listener calls, want 0", calls)
	}

	before = roster.Lookups.Load()
	requireReach(t, handler, key, "", "", "")
	if calls := roster.Lookups.Load() - before; calls != 2 {
		t.Fatalf("reading an unrouted issue's detail and its two streamed listings made %d listener calls, want 2: one resolution before each stream", calls)
	}
}

func seedRoutedIssues(t *testing.T, handler http.Handler, database *store.Store, count int) {
	t.Helper()
	apitest.RoutedIssueKey(t, handler, "")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, status, created_by, rank, route)
		select 'TEST-' || (n + 100), 'TEST', n + 100, 'Seeded ' || n, 'todo', '{"kind":"user","id":"alice"}',
		       lpad(n::text, 6, '0'),
		       case n % 3 when 0 then 'role:sre' when 1 then 'role:platform-po' else 'session:ses-gone' end
		from generate_series(1, $1) as n
	`, count); err != nil {
		t.Fatalf("seed %d routed issues: %v", count, err)
	}
}

func TestIssueListResolvesEveryRouteWithOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, database := testserver.RouteStatusServer(t, roster)
	seedRoutedIssues(t, handler, database, 200)
	before := roster.Lookups.Load()

	list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if list.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", list.Code, list.Body.String())
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("listing 200 routed issues made %d listener calls, want exactly 1", calls)
	}
	counts := map[string]int{}
	for _, row := range apitest.DecodeBody[[]apitest.RoutedIssue](t, list) {
		if row.Route == nil {
			continue
		}
		counts[*row.Route+" "+apitest.ReachText(row.RouteStatus, row.RouteHolder)]++
	}
	want := map[string]int{
		"role:sre live ses-sre":           66,
		"role:platform-po no_holder null": 67,
		"session:ses-gone no_holder null": 67,
	}
	if len(counts) != len(want) {
		t.Fatalf("route reach counts = %v, want %v", counts, want)
	}
	for shape, count := range want {
		if counts[shape] != count {
			t.Fatalf("route reach counts = %v, want %v", counts, want)
		}
	}
}

func TestRouteStatusFilterListsOnlyOpenIssuesInThatState(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _ := testserver.RouteStatusServer(t, roster)
	unheld := apitest.RoutedIssueKey(t, handler, "role:platform-po")
	held := apitest.RoutedIssueKey(t, handler, "role:sre")
	gone := apitest.RoutedIssueKey(t, handler, "session:ses-gone")
	apitest.RoutedIssueKey(t, handler, "")
	closed := apitest.RoutedIssueKey(t, handler, "role:platform-po")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}

	type filtered struct {
		keys    []string
		reasons map[string]int
	}
	list := func(filter string) filtered {
		t.Helper()
		before := roster.Lookups.Load()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("filter %s: status=%d body=%s", filter, response.Code, response.Body.String())
		}
		if calls := roster.Lookups.Load() - before; calls != 1 {
			t.Fatalf("filter %s made %d listener calls, want 1", filter, calls)
		}
		got := filtered{reasons: map[string]int{}}
		for _, row := range apitest.DecodeBody[[]apitest.RoutedIssue](t, response) {
			if row.RouteStatus == nil || *row.RouteStatus != filter {
				t.Fatalf("filter %s returned %s", filter, row.Key)
			}
			got.keys = append(got.keys, row.Key)
			reason := "null"
			if row.RouteStatusReason != nil {
				reason = *row.RouteStatusReason
			}
			got.reasons[reason]++
		}
		sort.Strings(got.keys)
		return got
	}
	keys := func(filter string) []string {
		t.Helper()
		return list(filter).keys
	}
	want := []string{unheld, gone}
	sort.Strings(want)
	if got := keys("no_holder"); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("route_status=no_holder returned %v, want %v", got, want)
	}
	if got := keys("live"); len(got) != 1 || got[0] != held {
		t.Fatalf("route_status=live returned %v, want [%s]", got, held)
	}

	invalid := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=held", nil, "alice")
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("route_status=held: status=%d body=%s, want 400", invalid.Code, invalid.Body.String())
	}

	roster.Down.Store(true)
	blind := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable || !strings.Contains(blind.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("route_status=no_holder with the listener down: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", blind.Code, blind.Body.String())
	}
	if got := list("unknown"); len(got.keys) != 3 || got.reasons["unreachable"] != 3 {
		t.Fatalf("route_status=unknown with the listener down returned %v, want the three open routed issues, each unreachable", got)
	}

	roster.Down.Store(false)
	roster.Refilling.Store(true)
	for _, filter := range []string{"no_holder", "live"} {
		target := "/api/v1/issues?project=TEST&route_status=" + filter
		testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), "7")
	}
	if got := list("unknown"); len(got.keys) != 3 || got.reasons["refilling"] != 3 {
		t.Fatalf("route_status=unknown while the listener refills returned %v, want the three open routed issues, each refilling", got)
	}
}

func stateRosterServer(t *testing.T, rows []map[string]any) *api.ServerForTest {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		answer := rows
		if r.URL.Query().Get("include") != "unresponsive" {
			answer = []map[string]any{}
			for _, row := range rows {
				if row["state"] == "live" {
					answer = append(answer, row)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	testcleanup.Add(t, listener.Close)
	held := clocktest.Held()
	return api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithClock(held)), Clock: held}, Lifetime: context.Background()})
}

func listedRoster(t *testing.T, served *api.ServerForTest) core.RouteRosterForTest {
	t.Helper()
	var listed core.RouteRosterForTest
	testwait.Returns(t, "the listener's answer to the roster read", func() {
		listed = api.ServerListRouteRosterForTest(served, context.Background())
	})
	return listed
}

// A session past its live window still holds its role and still receives: what is sent to it is
// stored and waits. So a route to it reads holder_unresponsive, naming that holder, and neither
// live (which would promise a session that answers now) nor no_holder (which the owner audit
// reads as "nobody is working this", and which would have a person hand the work to someone
// else). Both kinds of route answer the same way, since both reach one session.
func TestRouteReachNamesAnUnresponsiveHolderRatherThanDroppingIt(t *testing.T) {
	t.Parallel()
	served := stateRosterServer(t, []map[string]any{
		{"session_id": "ses-live", "state": "live", "last_seen": 1700000000000, "roles": []string{"legion-merger"}},
		{"session_id": "ses-stalled", "state": "unresponsive", "last_seen": 1699999000000, "roles": []string{"legion-planner"}},
	})
	roster := listedRoster(t, served)
	if !core.RouteRosterAnsweredForTest(&roster) {
		t.Fatalf("the roster did not answer: %v", core.RouteRosterErrForTest(&roster))
	}
	for _, tc := range []struct {
		route  string
		status string
		holder string
	}{
		{route: "session:ses-stalled", status: "holder_unresponsive", holder: "ses-stalled"},
		{route: "role:legion-planner", status: "holder_unresponsive", holder: "ses-stalled"},
		{route: "session:ses-live", status: "live", holder: "ses-live"},
		{route: "role:legion-merger", status: "live", holder: "ses-live"},
		{route: "session:ses-ended", status: "no_holder", holder: "null"},
		{route: "role:legion-nobody", status: "no_holder", holder: "null"},
	} {
		reach := core.RouteRosterReachForTest(roster, &tc.route)
		if got, want := apitest.ReachText(reach.RouteStatus, reach.RouteHolder), tc.status+" "+tc.holder; got != want {
			t.Errorf("%s reaches %s, want %s", tc.route, got, want)
		}
	}
}

func TestARouteReadsUnknownUnlessItsHolderIsLiveWhileTheReadServiceIsAway(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	sessions.Stand(apitest.ReadServiceAway(), map[string]time.Time{"ses-live": time.Now(), "ses-old": time.Now().Add(-30 * time.Minute)})
	handler := testserver.NativeServer(t, sessions)
	var live, unknown []string
	for _, row := range []struct{ route, status, holder, reason string }{
		{"session:ses-live", "live", "ses-live", ""},
		{"session:ses-old", "unknown", "", "absence_unknown"},
		{"session:ses-missing", "unknown", "", "absence_unknown"},
		{"role:legion-nobody", "unknown", "", "absence_unknown"},
	} {
		key := apitest.RoutedIssueKey(t, handler, row.route)
		requireReach(t, handler, key, row.status, row.holder, row.reason)
		if row.status == "live" {
			live = append(live, key)
		} else {
			unknown = append(unknown, key)
		}
	}
	for status, want := range map[string][]string{"live": live, "unknown": unknown, "holder_unresponsive": nil, "no_holder": nil} {
		for _, list := range []string{"/api/v1/issues?project=TEST&route_status=", "/api/v2/issues?project=TEST&limit=100&route_status="} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, list+status, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s%s: status=%d body=%s", list, status, response.Code, response.Body.String())
			}
			var rows []apitest.RoutedIssue
			if strings.HasPrefix(list, "/api/v2") {
				rows = apitest.DecodeBody[core.PageForTest[apitest.RoutedIssue]](t, response).Items
			} else {
				rows = apitest.DecodeBody[[]apitest.RoutedIssue](t, response)
			}
			var got []string
			for _, row := range rows {
				got = append(got, row.Key)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("GET %s%s lists %v, want %v", list, status, got, want)
			}
		}
	}
}

// The route_status filter takes the new state by name, so a reader can list exactly the issues
// whose holder has stopped answering - and no_holder, which is the filter an audit uses to find
// unworked issues, keeps excluding them.
func TestRouteStatusFilterTakesHolderUnresponsive(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"live", "holder_unresponsive", "no_holder", "unknown", ""} {
		if got, err := lists.ParseRouteStatusFilterForTest(value); err != nil || got != value {
			t.Errorf("route_status=%q: %q, %v; want it accepted", value, got, err)
		}
	}
	_, err := lists.ParseRouteStatusFilterForTest("unresponsive")
	if err == nil || !strings.Contains(err.Error(), "holder_unresponsive") {
		t.Fatalf("route_status=unresponsive: %v, want a refusal naming holder_unresponsive", err)
	}
}

// What an issue read says about the session holding its claim. The read's source is this
// roster, so it answers for a holder the roster lists (live or unresponsive) and reads one it
// does not list as gone; takeable_at is the instant another agent may take the claim without a
// person, which is only ever answered for a holder that will come free.
func TestClaimLivenessDatesWhenAnUnresponsiveHoldersClaimComesFree(t *testing.T) {
	t.Parallel()
	const lastSeen = 1700000000000
	served := stateRosterServer(t, []map[string]any{
		{"session_id": "ses-live", "state": "live", "last_seen": lastSeen},
		{"session_id": "ses-stalled", "state": "unresponsive", "last_seen": lastSeen},
	})
	roster := listedRoster(t, served)
	now := time.UnixMilli(lastSeen).Add(7 * time.Minute).UTC()
	claim := func(kind, id string) *model.IssueClaim {
		return &model.IssueClaim{Actor: model.Actor{Kind: kind, ID: id}, At: now}
	}
	text := func(liveness model.IssueClaimLiveness) string {
		part := func(value *time.Time) string {
			if value == nil {
				return "null"
			}
			return value.UTC().Format(time.RFC3339)
		}
		state := "null"
		if liveness.HolderState != nil {
			state = *liveness.HolderState
		}
		return state + " " + part(liveness.LastSeen) + " " + part(liveness.TakeableAt)
	}
	seen := time.UnixMilli(lastSeen).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name  string
		claim *model.IssueClaim
		want  string
	}{
		{name: "a live holder", claim: claim("session", "ses-live"), want: "live " + seen + " null"},
		{name: "an unresponsive holder", claim: claim("session", "ses-stalled"),
			want: "unresponsive " + seen + " " + time.UnixMilli(lastSeen).Add(20*time.Minute).UTC().Format(time.RFC3339)},
		{name: "a holder the registry has no record of", claim: claim("session", "ses-ended"),
			want: "gone null " + now.Format(time.RFC3339)},
		{name: "a human holder", claim: claim("user", "alice@example.com"), want: "null null null"},
		{name: "nobody", claim: nil, want: "null null null"},
	} {
		if got := text(core.RouteRosterClaimLivenessForTest(roster, tc.claim, now)); got != tc.want {
			t.Errorf("%s: holder_state/last_seen/takeable_at = %s, want %s", tc.name, got, tc.want)
		}
	}
	silent := *core.NewRouteRosterForTest(core.RouteRosterFieldsForTest{Reason: model.RouteReasonUnreachable})
	if got := text(core.RouteRosterClaimLivenessForTest(silent, claim("session", "ses-live"), now)); got != "unknown null null" {
		t.Fatalf("with no list to judge by: %s, want unknown null null", got)
	}
}

// The route_roster row the release before session states stored carries its sessions with no
// state at all, and every process reads that one row until an answer replaces it. Left at the
// zero state each of those sessions would be nobody: every route to one no_holder and every
// claim it holds gone, so a rolling deploy would report the whole fleet absent. That release
// asked the listener for the live list alone, so a session on its row is one it read live, and
// that is how this one reads it. The empty field is the whole difference: a row this release
// stores names a state on every session it carries - and never gone, which is a session the
// list does not carry at all - so a state it does name is read as it stands.
func TestAStoredRowFromBeforeSessionStatesReadsItsSessionsLive(t *testing.T) {
	t.Parallel()
	const lastSeen = 1700000000000
	stored := []byte(`[
		{"session_id":"ses-old","title":"worker ses-old","roles":["sre"],"last_seen":1700000000000},
		{"session_id":"ses-stalled","title":"worker ses-stalled","roles":["planner"],
		 "last_seen":1700000000000,"state":"unresponsive"}
	]`)
	cache := &core.RosterCacheForTest{}
	roster, err := core.RosterCacheRememberForTest(cache, time.UnixMilli(lastSeen), true, "", "", stored)
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	for _, tc := range []struct{ route, want string }{
		{route: "session:ses-old", want: "live ses-old"},
		{route: "role:sre", want: "live ses-old"},
		{route: "session:ses-stalled", want: "holder_unresponsive ses-stalled"},
		{route: "role:planner", want: "holder_unresponsive ses-stalled"},
		{route: "session:ses-ended", want: "no_holder null"},
	} {
		reach := core.RouteRosterReachForTest(roster, &tc.route)
		if got := apitest.ReachText(reach.RouteStatus, reach.RouteHolder); got != tc.want {
			t.Errorf("%s reaches %s, want %s", tc.route, got, tc.want)
		}
	}
	now := time.UnixMilli(lastSeen).Add(time.Minute).UTC()
	claim := &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "ses-old"}, At: now}
	liveness := core.RouteRosterClaimLivenessForTest(roster, claim, now)
	if liveness.HolderState == nil || *liveness.HolderState != envoy.StateLive {
		t.Fatalf("holder_state = %v, want live", liveness.HolderState)
	}
	if liveness.TakeableAt != nil {
		t.Fatalf("takeable_at = %v, want null for a live holder", liveness.TakeableAt)
	}
}

func TestARouteStatusFilterNeedsTheListenerForASessionsClaimAlone(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, database := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "")
	for _, c := range []struct {
		holder string
		status int
		body   string
	}{
		{"user", http.StatusOK, "[]"},
		{"session", http.StatusServiceUnavailable, `"code":"ENVOY_UNAVAILABLE"`},
	} {
		if _, err := database.Pool.Exec(t.Context(), `update issues set claimed_by = jsonb_build_object('kind', $2::text, 'id', 'holder-1'), claimed_at = now() where key = $1`, key, c.holder); err != nil {
			t.Fatalf("claim %s as a %s: %v", key, c.holder, err)
		}
		for _, filter := range []string{"live", "holder_unresponsive", "no_holder"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
			if response.Code != c.status || !strings.Contains(response.Body.String(), c.body) {
				t.Errorf("route_status=%s with the listener down and one issue, which a %s claims and which has no route: status=%d body=%s, want %d %s",
					filter, c.holder, response.Code, response.Body.String(), c.status, c.body)
			}
		}
	}
}

var routeFilterForms = map[string]func(t *testing.T, handler http.Handler, query string) []displaymodel.IssueSummary{
	"": issuestest.V1ListedIssues,
	"&limit=50": func(t *testing.T, handler http.Handler, query string) []displaymodel.IssueSummary {
		t.Helper()
		page, _ := issuestest.ReadPage(t, handler, query)
		return page.Issues
	},
}

// The filter's lists hold no closed issue, so a closed issue's route needs no listener.
func TestARouteStatusFilterNeedsNoListenerForAClosedIssuesRoute(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, database := testserver.RouteStatusServer(t, roster)
	open, closed := apitest.RoutedIssueKey(t, handler, ""), apitest.RoutedIssueKey(t, handler, "role:sre")
	if _, err := database.Pool.Exec(t.Context(), `update issues set claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now() where key = $1`, open); err != nil {
		t.Fatalf("claim %s as a person: %v", open, err)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}
	for _, listener := range []struct {
		state           string
		refilling, down bool
	}{{state: "answers"}, {state: "refills", refilling: true}, {state: "is down", down: true}} {
		roster.Refilling.Store(listener.refilling)
		roster.Down.Store(listener.down)
		for _, filter := range []string{"live", "holder_unresponsive", "no_holder", "unknown"} {
			for form, listed := range routeFilterForms {
				if rows := listed(t, handler, "project=TEST&route_status="+filter+form); rows == nil || len(rows) != 0 {
					t.Errorf("route_status=%s%s while the listener %s lists %#v, want an empty list", filter, form, listener.state, rows)
				}
			}
		}
	}
}

// A claim that does not decode fails the list that holds its issue, and no list that the filter
// leaves the issue out of.
func TestARouteStatusFilterFailsOnlyWhereItKeepsAClaimThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, database := testserver.RouteStatusServer(t, roster)
	broken, unheld := apitest.RoutedIssueKey(t, handler, "role:sre"), apitest.RoutedIssueKey(t, handler, "role:platform-po")
	if _, err := database.Pool.Exec(t.Context(), `update issues set claimed_by = '[]', claimed_at = now() where key = $1`, broken); err != nil {
		t.Fatalf("store a claim of %s that does not decode: %v", broken, err)
	}
	for form, listed := range routeFilterForms {
		if kept := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status=live"+form, nil, "alice"); kept.Code != http.StatusInternalServerError {
			t.Errorf("route_status=live%s, which keeps %s: status=%d body=%s, want 500", form, broken, kept.Code, kept.Body.String())
		}
		if keys := issuestest.SummaryKeys(listed(t, handler, "project=TEST&route_status=no_holder"+form)); !slices.Equal(keys, []string{unheld}) {
			t.Errorf("route_status=no_holder%s, which leaves %s out, lists %v, want %s alone", form, broken, keys, unheld)
		}
	}
}

// A route is judged against the stored listener answer, the route_roster row. When the database
// cannot read that row, the failure is the database's: a filter for a judged state answers it as
// one, never as the listener's silence (503 ENVOY_UNAVAILABLE, whose remedy - route_status=unknown
// - points an operator at the listener). A read that only shows a route still serves the issue,
// with its route unknown.
func TestARouteStatusFilterAnswersAFailedRosterReadAsTheDatabases(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, database := testserver.RouteStatusServer(t, roster)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "live", "ses-sre", "")

	if _, err := database.Pool.Exec(context.Background(), `alter table route_roster rename to route_roster_unreadable`); err != nil {
		t.Fatalf("make the route_roster row unreadable: %v", err)
	}
	for _, filter := range []string{"live", "no_holder"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
		code := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response).Code
		if response.Code != http.StatusInternalServerError || code == "ENVOY_UNAVAILABLE" {
			t.Fatalf("route_status=%s with the roster unreadable: status=%d body=%s, want 500 naming no listener failure",
				filter, response.Code, response.Body.String())
		}
	}
	requireReach(t, handler, key, "unknown", "", "unreachable")
}

func secondRouteStatusServer(t *testing.T, served *api.ServerForTest) (http.Handler, *api.ServerForTest) {
	t.Helper()
	deps := (*api.ServerDepsForTest(served))
	deps.Store = storetest.SecondProcess(t, api.ServerDepsForTest(served).Store)
	deps.Notices = nil
	mux := http.NewServeMux()
	other := api.RegisterForTest(mux, (*api.ServerLifetimeForTest(served)), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, other) })
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(other))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(other))) = (*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served)))
	(*core.RosterCacheTimeoutForTest(api.ServerRostersForTest(other))) = (*core.RosterCacheTimeoutForTest(api.ServerRostersForTest(served)))
	return mux, other
}

// Two server processes judge a route against one listener answer: the one the first stored
// serves the second for its TTL, so a route the first reads live is never read as reaching nobody
// on the second because the second asked the listener a moment later, and the second makes no
// call of its own. The answered TTL is past the run (pastTheRun), so a slow machine's reads stay
// inside it.
func TestTwoServersJudgeARouteAgainstTheOneStoredListenerAnswer(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("the first server reads %s, want live ses-sre", got)
	}
	testwait.Returns(t, "the storage of the listener's answer to end", served.Hooks.ReadWorkers.Wait)
	roster.End("ses-sre")
	if got := apitest.DetailReach(t, other, key); got != "live ses-sre" {
		t.Fatalf("the second server reads %s inside the TTL of the answer the first stored, want live ses-sre", got)
	}
	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("the first server reads %s on its second read, want live ses-sre", got)
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads on two servers inside the TTL made %d listener calls, want 1", calls)
	}
}

// A listener failure one server meets is every server's: the stored silence has the second read
// unknown too, without a call of its own, even though the listener answers again by then. Both
// TTLs are past the run (pastTheRun), so a slow machine's reads stay inside the silence.
func TestAListenerFailureOneServerMetReadsUnknownOnTheOther(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := apitest.DetailReach(t, handler, key); got != "unknown null" {
		t.Fatalf("the first server reads %s with the listener down, want unknown null", got)
	}
	testwait.Returns(t, "the storage of the listener's failure to end", served.Hooks.ReadWorkers.Wait)
	roster.Down.Store(false)
	roster.Set("ses-sre", "sre")
	if got := apitest.DetailReach(t, other, key); got != "unknown null" {
		t.Fatalf("the second server reads %s inside the silence the first stored, want unknown null", got)
	}
	blind := apitest.DispatchRequest(t, other, http.MethodGet, "/api/v1/issues?project=TEST&route_status=no_holder", nil, "alice")
	if blind.Code != http.StatusServiceUnavailable {
		t.Fatalf("route_status=no_holder on the second server inside the silence: status=%d body=%s, want 503", blind.Code, blind.Body.String())
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("three reads on two servers inside the silence made %d listener calls, want 1", calls)
	}
}

// A refill one server met is a refill on every server. dispatch://INFRA-261's approved spec
// (version 14) has every Dispatch view that reads the agent list - the Agents page and route
// status among them - show a refilling state while the listener refills, and never an agent's
// absence or an unreachable listener. The second server reads the answer the first stored, so it
// must show that same refilling state: route status unknown for the refilling reason, and the
// Agents read the ENVOY_REFILLING answer with the listener's own Retry-After. Both TTLs are past
// the run (pastTheRun), so a slow machine's reads stay inside them.
func TestARefillOneServerMetIsARefillOnTheOther(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	roster.Refilling.Store(true)
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := apitest.RoutedIssueKey(t, handler, "role:sre")

	requireReach(t, handler, key, "unknown", "", "refilling")
	testwait.Returns(t, "the storage of the listener's refill to end", served.Hooks.ReadWorkers.Wait)
	requireReach(t, other, key, "unknown", "", "refilling")
	testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), "/api/v2/agents", apitest.DispatchRequest(t, other, http.MethodGet, "/api/v2/agents", nil, "alice"), "7")
}

// A listener answer is stored only over an older one, by when its call was sent: a fetch that was
// sent first and answers last does not replace the answer a later fetch on the other server
// stored, and the reads waiting on it are served that newer answer. The listener holds its first
// call and answers it with nobody; every later call lists ses-sre holding sre. Both servers run
// on a clock that stands still (clocktest.Held), so neither the listener client's window nor the
// fetch's bound ends the first fetch while the test holds it, and an answer serves past the run
// (pastTheRun), so the reads below stay inside the newer one however slow the machine.
func TestAnOlderListenerAnswerNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			<-gate
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	_, _, _, first := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(first))) = apitest.PastTheRun
	_, second := secondRouteStatusServer(t, first)

	older := startRosterRead(first)
	apitest.AwaitCalls(t, &calls, 1)
	if got := sreReach(readRoster(t, second, context.Background())); got != "live ses-sre" {
		t.Fatalf("the second server's own fetch reads %s, want live ses-sre", got)
	}
	release()
	if got := sreReach(receiveRoster(t, "the read waiting on the older fetch to return", older)); got != "live ses-sre" {
		t.Fatalf("the read waiting on the older fetch reads %s, want the newer stored live ses-sre", got)
	}
	if got := sreReach(readRoster(t, first, context.Background())); got != "live ses-sre" {
		t.Fatalf("the first server's next read reads %s, want the newer stored live ses-sre", got)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("the listener saw %d calls, want 2: one fetch per server", got)
	}
}
