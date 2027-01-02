//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const listIssueReference = "example-org%2Fsync%237"
const linkIssueReference = `insert into issue_external_links (issue_key, url, kind)
	values ($1, $2, 'github_issue')`

func TestContinuedIssueListReadsReferencesInItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"", "&route_status=no_holder"} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			readContinuedIssueReferences(t, filter)
		})
	}
}

func readContinuedIssueReferences(t *testing.T, filter string) {
	t.Helper()
	probe := &holdFirstStatementOf{prefixes: []string{"begin isolation level repeatable read"}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}),
	})
	keys := createRoutedIssues(t, handler, "OPEN", 2)
	apitest.SeedExec(t, database, "link one issue to the reference", linkIssueReference, keys[0], "https://github.com/example-org/sync/issues/7")
	addLink := func() {
		apitest.SeedExec(t, database, "link the other issue before the snapshot", linkIssueReference, keys[1], "https://github.com/Example-Org/sync/issues/7")
	}
	probe.before.Store(&addLink)
	if filter != "" {
		afterPreflight := func() { probe.before.Store(&addLink) }
		probe.before.Store(&afterPreflight)
	}
	path := "/api/v2/issues?continuation=true&limit=1&ref=" + listIssueReference + filter
	r := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, r.WithContext(context.WithValue(r.Context(), apitest.ReadOfTheTest{}, true)))
	apitest.WantStatus(t, path, first, http.StatusOK)
	if probe.before.Load() != nil {
		t.Fatal("the list did not open its snapshot")
	}
	page := apitest.DecodeBody[issuePageAtCut](t, first)
	if page.Total != len(keys) || page.Next == nil {
		t.Fatalf("GET %s must keep both linked issues, got %s", path, first.Body.String())
	}
	second := apitest.DispatchRequest(t, handler, http.MethodGet, *page.Next, nil, "alice")
	apitest.WantStatus(t, *page.Next, second, http.StatusOK)
	got := append(page.keys(), apitest.DecodeBody[issuePageAtCut](t, second).keys()...)
	slices.Sort(got)
	if !slices.Equal(got, keys) {
		t.Fatalf("the two pages gave %v, want %v", got, keys)
	}
}

func TestChangedIssueListCombinesReferencesCheckInAndBillingOwner(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	const session, owner = "ref-check-in", "billing@example.test"
	key, checkInID := testserver.TourDueCheckInOf(t, tour, session)
	project, _, _ := strings.Cut(key, "-")
	apitest.SeedPeople(t, tour.Database, owner)
	apitest.PutDefaultAssignee(t, tour.Handler, project, owner)
	apitest.WantStatus(t, "use the project billing owner", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch,
		"/api/v1/issues/"+key, map[string]any{"assignee": nil, "route": "role:reviewer"}, "alice"), http.StatusOK)
	apitest.SeedExec(t, tour.Database, "link the checked-in issue to the reference", linkIssueReference, key, "https://github.com/example-org/sync/issues/7")

	for _, filter := range []string{
		"&key=" + key + "&include=check_in,billing_owner_email",
		"&ref=" + listIssueReference + "&include=check_in",
		"&ref=" + listIssueReference + "&include=check_in,billing_owner_email",
		"&ref=" + listIssueReference + "&include=check_in,billing_owner_email&route_status=no_holder",
	} {
		t.Run(filter, func(t *testing.T) {
			path := "/api/v2/issues?changed_after=0" + filter
			resp := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path, nil, "alice")
			apitest.WantStatus(t, path, resp, http.StatusOK)
			page := apitest.DecodeBody[issuePageAtCut](t, resp)
			if !slices.Equal(page.keys(), []string{key}) {
				t.Fatalf("GET %s must list %s, got %s", path, key, resp.Body.String())
			}
			row := page.Items[0]
			checkIn, _ := row["check_in"].(map[string]any)
			if checkIn["id"] != checkInID {
				t.Errorf("GET %s must include check-in %s, got %s", path, checkInID, resp.Body.String())
			}
			if strings.Contains(filter, "billing_owner_email") && row["billing_owner_email"] != owner {
				t.Errorf("GET %s must include billing owner %s, got %s", path, owner, resp.Body.String())
			}
		})
	}
}
