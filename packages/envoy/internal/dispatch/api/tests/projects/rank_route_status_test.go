//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestARouteStatusPageInTheOneOrderHoldsExactlyTheIssuesInThatState(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"session_id": "ses-live", "state": "live", "last_seen": 1700000000000, "roles": []string{"legion-merger"}},
			{"session_id": "ses-stalled", "state": "unresponsive", "last_seen": 1699999000000, "roles": []string{"legion-planner"}},
		})
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(), Settle: time.Hour})
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	routes := []struct{ route, status string }{
		{"session:ses-live", "live"}, {"role:legion-merger", "live"},
		{"session:ses-stalled", "holder_unresponsive"}, {"role:legion-planner", "holder_unresponsive"},
		{"session:ses-ended", "no_holder"}, {"role:legion-nobody", "no_holder"},
		{"", ""},
	}
	want := map[string][]string{}
	projects := []string{"RA", "RB", "RC"}
	ordinal := 0
	for round := range 3 {
		for _, project := range projects {
			for _, each := range routes {
				ordinal++
				key := r.Issue(project, []string{"F", "M", "T"}[round], ordinal)
				if each.route != "" {
					if routed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": each.route}, "alice"); routed.Code != http.StatusOK {
						t.Fatalf("route %s to %s: %d %s", key, each.route, routed.Code, routed.Body)
					}
					want[each.status] = append(want[each.status], key)
				}
			}
		}
	}
	for _, status := range []string{"live", "holder_unresponsive", "no_holder"} {
		for _, target := range []string{"/api/v1/issues?order=rank&route_status=" + status, "/api/v2/issues?sort=rank&route_status=" + status} {
			rows := crossRankPages(t, handler, target)
			if got := crossRankRowKeys(rows); !slices.Equal(got, want[status]) {
				t.Errorf("%s: %v, want the issues in that state in the one order %v", target, got, want[status])
			}
			for _, row := range rows {
				if row.RouteStatus == nil || *row.RouteStatus != status {
					t.Errorf("%s: row %s names route status %v, want %s", target, row.Key, row.RouteStatus, status)
				}
			}
		}
	}
}

func TestARouteStatusPageInTheOneOrderShowsTheRosterItWasJudgedBy(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		rows := []map[string]any{}
		if calls.Add(1) == 1 {
			rows = append(rows, map[string]any{"session_id": "ses-live", "state": "live", "last_seen": 1700000000000, "roles": []string{"legion-merger"}})
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(), Settle: time.Hour})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	key := r.Issue("RS", "M", 1)
	if routed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": "role:legion-merger"}, "alice"); routed.Code != http.StatusOK {
		t.Fatalf("route %s: %d %s", key, routed.Code, routed.Body)
	}
	calls.Store(0)
	rows, total := issuestest.CrossRankListed(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?order=rank&route_status=live&limit=10", nil, "alice"))
	if got := crossRankRowKeys(rows); !slices.Equal(got, []string{key}) || total != 1 {
		t.Fatalf("route_status=live: %v of %d, want [%s] of 1", got, total, key)
	}
	if rows[0].RouteStatus == nil || *rows[0].RouteStatus != "live" {
		t.Fatalf("the row the page picked as live shows route status %v", rows[0].RouteStatus)
	}
}

func TestARouteStatusPageInTheOneOrderAnswersAsTheListingWhileTheListenerIsDown(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, database := testserver.RouteStatusServer(t, roster)
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	r.Issue("UNROUTED", "M", 1)
	routed := r.Issue("ROUTED", "M", 2)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+routed, map[string]string{"route": "role:legion-merger"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("route %s: %d %s", routed, response.Code, response.Body)
	}
	for _, target := range []string{
		"/api/v1/issues?order=rank&route_status=live&limit=10&project=",
		"/api/v2/issues?sort=rank&route_status=live&limit=10&project=",
	} {
		for _, project := range []string{"UNROUTED", "NOISSUES"} {
			if project == "NOISSUES" && !r.Projects[project] {
				apitest.CreateTestProject(t, handler, project)
				r.Projects[project] = true
			}
			rows, total := issuestest.CrossRankListed(t, apitest.DispatchRequest(t, handler, http.MethodGet, target+project, nil, "alice"))
			if len(rows) != 0 || total != 0 {
				t.Errorf("%s%s with the listener down: %d rows of %d, want an empty page", target, project, len(rows), total)
			}
		}
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, target+"ROUTED", nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
			t.Errorf("%sROUTED with the listener down: %d %s, want 503 ENVOY_UNAVAILABLE", target, refused.Code, refused.Body)
		}
	}
}
