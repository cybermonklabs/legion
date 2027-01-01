//go:build testhooks

package issuelists_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func TestIssueListQAcceptsBoardFilters(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"/api/v2/issues", "/api/v2/projects/{key}/issues"} {
		t.Run(pattern, func(t *testing.T) {
			for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
				if route.Method != http.MethodGet || route.Pattern != pattern {
					continue
				}
				request := httptest.NewRequest(http.MethodGet, "/api/v2/issues?q=queue&open_asks=true&unread=true&claim=takeable&roots=true&limit=50", nil)
				if _, err := api.DecodeV2RequestForTest(request, route); err != nil {
					t.Fatalf("decode Board's filtered page: %v", err)
				}
				return
			}
			t.Fatal("issue listing route not registered")
		})
	}
}

func TestIssueListQEscapesWildcards(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "BOARD")
	other := testserver.CreateProjectIssue(t, handler, "BOARD", "Plan 20x updates", "")
	root := testserver.CreateProjectIssue(t, handler, "BOARD", "Plan 20% updates", "")
	child := apitest.CreateAtCutIssue(t, handler, "BOARD", "Plan 20% child", map[string]any{"parent": root})
	underscore := testserver.CreateProjectIssue(t, handler, "BOARD", "Retain the under_score", "")
	testserver.CreateProjectIssue(t, handler, "BOARD", "Do not match underXscore", "")

	for _, test := range []struct {
		name, path, params string
		keys               []string
		total              int
	}{
		{"literal wildcard and case", "/api/v2/issues", "project=BOARD&q=" + url.QueryEscape("PLAN 20%"), []string{root, child}, 2},
		{"literal underscore", "/api/v2/issues", "project=BOARD&q=under_score", []string{underscore}, 1},
		{"roots only and filtered total", "/api/v2/projects/BOARD/issues", "roots=true&q=" + url.QueryEscape("20%") + "&limit=1", []string{root}, 1},
		{"key substring under rank sort", "/api/v2/issues", "project=BOARD&sort=-rank&q=" + url.QueryEscape(other), []string{other}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, test.path+"?"+test.params, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("filtered listing: %d %s", response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
			keys := make([]string, 0, len(answer.Items))
			for _, item := range answer.Items {
				keys = append(keys, item.Key)
			}
			slices.Sort(keys)
			slices.Sort(test.keys)
			if answer.Total != test.total || !slices.Equal(keys, test.keys) {
				t.Errorf("got keys %v, total %d; want keys %v, total %d", keys, answer.Total, test.keys, test.total)
			}
		})
	}
}

func TestIssueListQMatchesKeyOrTitle(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "BOARD")
	want := testserver.CreateProjectIssue(t, handler, "BOARD", "ΟΣ", "")
	testserver.CreateProjectIssue(t, handler, "BOARD", "Ο", "")
	for _, query := range []string{"ος", "ΟΣ", want} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v2/issues?project=BOARD&q="+url.QueryEscape(query), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("query %q: %d %s", query, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
		if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != want {
			t.Errorf("query %q: got %+v; want only %s", query, answer, want)
		}
	}
}

func TestIssueListClaimTakeableIncludesUnclaimedDone(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.RouteStatusServer(t, &apitest.FakeRoster{})
	apitest.CreateTestProject(t, handler, "BOARD")
	done := testserver.CreateProjectIssue(t, handler, "BOARD", "Done without a claim", "")
	apitest.CloseIssue(t, handler, done)
	response := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues?project=BOARD&status=done&claim=takeable&limit=1", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list unclaimed Done: %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
	if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != done {
		t.Errorf("got %+v; want only the unclaimed Done issue %s", answer, done)
	}
}

func TestIssueListClaimTakeablePagesAfterFiltering(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("active-session")
	handler, database := testserver.RouteStatusServer(t, roster)
	apitest.CreateTestProject(t, handler, "BOARD")
	active := testserver.CreateProjectIssue(t, handler, "BOARD", "An active claim", "")
	gone := testserver.CreateProjectIssue(t, handler, "BOARD", "An ended claim", "")
	free := testserver.CreateProjectIssue(t, handler, "BOARD", "No claim yet", "")
	closed := testserver.CreateProjectIssue(t, handler, "BOARD", "Done without a claim", "")
	apitest.CloseIssue(t, handler, closed)
	person := testserver.CreateProjectIssue(t, handler, "BOARD", "A person holds this claim", "")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+person+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("person claim: %d %s", response.Code, response.Body.String())
	}
	for _, test := range []struct{ issue, session string }{{active, "active-session"}, {gone, "ended-session"}} {
		response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+test.issue+"/claim",
			map[string]any{"actor": apitest.ClaimActorBody(test.session, "Implementer")})
		if response.Code != http.StatusOK {
			t.Fatalf("claim %s: %d %s", test.issue, response.Code, response.Body.String())
		}
	}
	// The normal read must encounter this row and fail to decode it. The filtered
	// query must never build a summary for a row the active claim rules out.
	if _, err := database.Pool.Exec(t.Context(), `update issues set created_by = '[]'::jsonb where key = $1`, active); err != nil {
		t.Fatal(err)
	}
	control := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?ref="+active, nil, "alice")
	if control.Code != http.StatusInternalServerError {
		t.Fatalf("unfiltered unreadable summary control: %d %s; want 500", control.Code, control.Body.String())
	}
	const path = "/api/v2/issues?project=BOARD&sort=rank&limit=1&claim=takeable"
	var keys []string
	for _, offset := range []string{"&offset=0", "&offset=1", "&offset=2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+offset, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list takeable claims: %d %s", response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
		if answer.Total != 3 || len(answer.Items) != 1 {
			t.Fatalf("page %s returned %d items, total %d; want one item, total three", offset, len(answer.Items), answer.Total)
		}
		keys = append(keys, answer.Items[0].Key)
	}
	want := []string{gone, free, closed}
	slices.Sort(want)
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Errorf("takeable keys %v; want %v", keys, want)
	}

	roster.Refilling.Store(true)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "ENVOY_REFILLING" || response.Header().Get("Retry-After") != "7" {
		t.Errorf("list claims while the roster refills: %d %s; want 503 ENVOY_REFILLING with a 7s retry", response.Code, response.Body.String())
	}
	unclaimed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/BOARD/issues?limit=1&claim=unclaimed&sort=rank", nil, "alice")
	if unclaimed.Code != http.StatusOK {
		t.Fatalf("list unclaimed issues while the roster refills: %d %s", unclaimed.Code, unclaimed.Body.String())
	}
	answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, unclaimed)
	if answer.Total != 2 || len(answer.Items) != 1 || (answer.Items[0].Key != free && answer.Items[0].Key != closed) {
		t.Errorf("fallback page: got %+v; want a page of %s and %s with their total", answer, free, closed)
	}
}

func TestIssueListClaimTakeableFollowsTheTakeRule(t *testing.T) {
	t.Parallel()
	now := time.Unix(100000, 0)
	grace := contracts.IssueClaimUnresponsiveGrace
	roster := core.BuildRouteRosterForTest([]envoy.Session{
		{SessionID: "active", State: envoy.StateLive},
		{SessionID: "at-grace", State: envoy.StateUnresponsive, LastSeen: now.Add(-grace).UnixMilli()},
		{SessionID: "past-grace", State: envoy.StateUnresponsive, LastSeen: now.Add(-grace - time.Second).UnixMilli()},
	})
	blocked := core.RouteRosterBlockingClaimHoldersForTest(roster, now)
	slices.Sort(blocked)
	if want := []string{"active", "at-grace"}; !slices.Equal(blocked, want) {
		t.Errorf("sessions whose claims cannot be taken = %v; want %v", blocked, want)
	}
}
