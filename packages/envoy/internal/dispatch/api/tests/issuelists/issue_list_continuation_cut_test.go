//go:build testhooks

package issuelists_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestAContinuedListBesideAPinOrARouteReadsTheStoredMembershipByItsReadersCut holds the stored key
// statement of a continued first page with pinned=true and with route_status, which a list without
// continuation=true reads by walking the parent chains, to that list and to the Go oracle, over
// cutChains and for its two restricted readers. In each list the test first requires what tells the
// two readings apart: for advances=, an issue the reader may read that the reader who sees every
// project reads otherwise, and for priority=, an issue whose priority comes from an issue above it
// that the reader may not read. The pins and the routes each leave out issues that the filter keeps,
// so a statement that drops the pinned join or the routes answers too many. Each list of a reader has
// a server of its own, so the lists run side by side, and each reader reads two of the four orders, so
// that every list in every order is read by one of them.
func TestAContinuedListBesideAPinOrARouteReadsTheStoredMembershipByItsReadersCut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	apitest.WriteCutChains(t, database)
	apitest.SeedExec(t, database, "pin all but every fifth issue for each reader", `
		insert into user_issue_state (login, issue_key, pinned)
		select r.login, i.key, true from issues i cross join unnest($1::text[]) r (login) where i.number % 5 <> 0`,
		[]string{apitest.CutChainWholeReader, apitest.CutChainSeenReader, apitest.CutChainHiddenReader})
	apitest.SeedExec(t, database, "route all but every fourth issue to a live role", `update issues set route = 'role:' || $1::text where number % 4 <> 0`, continuationLiveRole)

	roster := &apitest.FakeRoster{}
	roster.Set("ses_continuation_live", continuationLiveRole)
	apitest.SeedSession(t, database, "ses_continuation_live", "SEEN")
	listenerURL := testserver.RosterListenerURL(t, roster)
	names := testserver.V2TextNames()
	issues := apitest.LoadStoredIssues(t, database)
	pinned := map[string]bool{}
	rows, err := database.Pool.Query(ctx, `select distinct issue_key from user_issue_state where pinned`)
	if err != nil {
		t.Fatalf("read the pins: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the pins: %v", err)
	}
	for _, key := range keys {
		pinned[key] = true
	}
	stated := apitest.LoadIssueAdvances(t, database)
	everything := func(apitest.StoredIssueMeta) bool { return true }

	readers := []struct {
		login string
		sees  func(apitest.StoredIssueMeta) bool
	}{
		{apitest.CutChainSeenReader, func(m apitest.StoredIssueMeta) bool { return m.Project == "SEEN" || m.Project == "SIDE" }},
		{apitest.CutChainHiddenReader, func(m apitest.StoredIssueMeta) bool { return m.Project != "HIDE" }},
	}
	lists := []struct {
		query          string
		pinned, routes bool
		keep           func(apitest.StoredIssueMeta) bool
	}{
		{"pinned=true", true, false, func(m apitest.StoredIssueMeta) bool { return pinned[m.Key] }},
		{"route_status=live", false, true, func(m apitest.StoredIssueMeta) bool { return m.Route != nil }},
	}
	reads := []apitest.CutChainRead{
		{Query: "priority=1", Levels: []int16{1}},
		{Query: "priority=none", None: true},
		{Query: "advances=" + apitest.CutChainA, Advances: apitest.CutChainA},
		{Query: "advances=" + apitest.CutChainA + "&own=true", Advances: apitest.CutChainA, Own: true},
		{Query: "advances=" + apitest.CutChainB, Advances: apitest.CutChainB},
		{Query: "advances=" + apitest.CutChainB + "&own=true", Advances: apitest.CutChainB, Own: true},
	}
	sorts := []struct {
		order   apiissues.V2OrderForTest
		sort    string
		compare func(a, b apitest.StoredIssueMeta) int
	}{
		{apiissues.V2OrderStatusForTest, "status", oracleCompareIssues},
		{apiissues.V2OrderStatusReversedForTest, "-status", func(a, b apitest.StoredIssueMeta) int { return oracleCompareIssues(b, a) }},
		{apiissues.V2OrderRankForTest, "rank", oracleCompareRank},
		{apiissues.V2OrderRankReversedForTest, "-rank", func(a, b apitest.StoredIssueMeta) int { return oracleCompareRank(b, a) }},
	}
	routes := []struct{ path, project, prefix string }{
		{"/api/v2/issues", "", "plain"}, {"/api/v2/projects/SEEN/issues", "SEEN", "plain_project"},
	}

	for number, reader := range readers {
		for _, list := range lists {
			t.Run(list.query+" as "+reader.login, func(t *testing.T) {
				t.Parallel()
				trace := &testserver.SpeedTrace{}
				handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database), EnvoyURL: listenerURL, Clock: clocktest.Held(),
				})
				send := func(target string) *httptest.ResponseRecorder {
					request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader.login)
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
					return response
				}
				decided := map[string]bool{}
				for _, route := range routes {
					for _, read := range reads {
						query := list.query + "&" + read.Query
						var want []apitest.StoredIssueMeta
						for _, key := range slices.Sorted(maps.Keys(issues)) {
							m := issues[key]
							if !reader.sees(m) || !list.keep(m) || route.project != "" && m.Project != route.project {
								continue
							}
							kept := read.Keeps(issues, stated, key, reader.sees)
							if kept {
								want = append(want, m)
							}
							if read.Advances != "" && kept != read.Keeps(issues, stated, key, everything) {
								decided[query] = true
							}
							if _, from := apitest.OracleReadablePriority(issues, key, reader.sees); read.Advances == "" && !read.None && kept && m.Priority == nil && from == nil {
								decided[query] = true
							}
						}
						sides := []core.PrioritySideForTest{core.PrioritySideOfStatisticsForTest}
						if read.Advances == "" {
							sides = []core.PrioritySideForTest{core.PrioritySideKeepForTest, core.PrioritySideDropForTest}
						}
						for place, sort := range sorts {
							if place%2 != number {
								continue
							}
							slices.SortStableFunc(want, sort.compare)
							wantKeys := make([]string, len(want))
							for index, m := range want {
								wantKeys[index] = m.Key
							}
							target := route.path + "?sort=" + sort.sort + "&" + query
							plain, _ := apitest.FetchAllV2IssuePages(t, send, target, 250)
							if got := v2ItemKeys(plain); !slices.Equal(got, wantKeys) {
								t.Errorf("GET %s as %s answers %v, want the oracle's %v", target, reader.login, got, wantKeys)
							}
							for _, side := range sides {
								(*api.ServerPrioritySideForTest(served)) = side
								trace.Take()
								continued, total := readContinuedList(t, database, send, target+"&continuation=true&limit=1")
								sent, _ := trace.Take()
								if got := v2ItemKeys(continued); !slices.Equal(got, wantKeys) || total != len(wantKeys) {
									t.Errorf("GET %s with continuation=true as %s (side %d) keeps %v of total %d, want the same list without it, %v", target, reader.login, side, got, total, wantKeys)
								}
								name := storedKeyStatementName(route.prefix, list.pinned, side == core.PrioritySideDropForTest, list.routes) + apiissues.V2OrderNameForTest(sort.order)
								if !slices.ContainsFunc(sent, func(s apitest.SpeedStatement) bool { return names[s.Sql] == name }) {
									t.Errorf("GET %s with continuation=true as %s sent no %s, so it does not read the stored membership", target, reader.login, name)
								}
							}
							(*api.ServerPrioritySideForTest(served)) = core.PrioritySideOfStatisticsForTest
						}
					}
				}
				for _, read := range reads {
					if query := list.query + "&" + read.Query; !read.None && !decided[query] {
						t.Errorf("no issue of %s as %s has a value that comes through an issue the reader may not read, so the list decides nothing", query, reader.login)
					}
				}
			})
		}
	}
}
