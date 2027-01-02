//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type listAccessChange struct {
	before     atomic.Pointer[func()]
	marker     string
	onlyMarker bool
}

func (h *listAccessChange) run(ctx context.Context, sql string) {
	if h.marker != "" && strings.Contains(sql, h.marker) || !h.onlyMarker && strings.HasPrefix(sql, "begin isolation level repeatable read") {
		h.change(ctx)
	}
}

func (h *listAccessChange) change(ctx context.Context) {
	if ctx.Value(apitest.ReadOfTheTest{}) == nil {
		return
	}
	if change := h.before.Swap(nil); change != nil {
		(*change)()
	}
}

func (h *listAccessChange) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.run(ctx, data.SQL)
	return ctx
}

func (*listAccessChange) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *listAccessChange) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		h.run(ctx, query.SQL)
	}
	return ctx
}

func (*listAccessChange) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*listAccessChange) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (h *listAccessChange) get(t *testing.T, handler http.Handler, path, reader string, change func()) *httptest.ResponseRecorder {
	t.Helper()
	h.before.Store(&change)
	r := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, reader)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r.WithContext(context.WithValue(r.Context(), apitest.ReadOfTheTest{}, true)))
	if h.before.Load() != nil {
		t.Fatalf("GET %s did not reach the statement that changes access", path)
	}
	return response
}

func TestHistoricalIssueListReadsAccessInItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/VAULT/issues"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			probe := &listAccessChange{marker: "priorities_live_at_cut as ("}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			hidden := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			seen := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			cut := apitest.DatabaseCut(t, database)
			apitest.AwaitDatabasePast(t, database, cut.Time())
			testserver.CreateProjectIssue(t, handler, "OPEN", "Created after the historical cut", "")
			target := testserver.WithAsOf(t, path, cut)
			response := probe.get(t, handler, target, "bob", func() { testserver.MakeMessageProjectPrivate(t, deps) })
			if path == "/api/v2/projects/VAULT/issues" {
				requireListRefusal(t, target, response, http.StatusNotFound, apicode.ProjectNotFound)
				return
			}
			apitest.WantStatus(t, target, response, http.StatusOK)
			page := apitest.DecodeBody[issuePageAtCut](t, response)
			if page.Total != 1 || !slices.Equal(page.keys(), []string{seen}) {
				t.Fatalf("GET %s must list only %s after revoking access to %s, got %s", target, seen, hidden, response.Body.String())
			}
		})
	}
}

func TestIssueListAdvancesFilterUsesTheSnapshotsMembership(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"", "key=$key", "continuation=true", "key=$key&continuation=true", "as_of", "route_status=no_holder", "route_status=no_holder&continuation=true"} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			probe := &listAccessChange{marker: "priorities_live_at_cut as ("}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}),
			})
			apitest.CreateTestProject(t, handler, "OPEN")
			apitest.CreateTestPriority(t, handler, map[string]any{"id": "delivery", "title": "Delivery"}, "alice")
			issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "OPEN", "title": "A delivery issue", "advances": []string{"delivery"}})
			const reader = "bob@example.com"
			testserver.SeedMember(t, database, deps, reader, "full", "OPEN")
			target := "/api/v2/issues?advances=any"
			switch {
			case filter == "as_of":
				target = testserver.WithAsOf(t, target, apitest.DatabaseCut(t, database))
			case strings.HasPrefix(filter, "route_status="):
				apitest.WantStatus(t, "route the delivery issue", apitest.DispatchRequest(t, handler, http.MethodPatch,
					"/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
				target += "&" + filter
			default:
				if filter != "" {
					target += "&" + strings.ReplaceAll(filter, "$key", issue.Key)
				}
			}
			first := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader)
			apitest.WantStatus(t, target, first, http.StatusOK)
			if page := apitest.DecodeBody[issuePageAtCut](t, first); !slices.Equal(page.keys(), []string{issue.Key}) {
				t.Fatalf("GET %s must match %s for a full member, got %s", target, issue.Key, first.Body.String())
			}
			response := probe.get(t, handler, target, reader, func() { testserver.SeedMember(t, database, deps, reader, "restricted", "") })
			apitest.WantStatus(t, target, response, http.StatusOK)
			if page := apitest.DecodeBody[issuePageAtCut](t, response); len(page.Items) != 0 || page.Total != 0 {
				t.Fatalf("GET %s disclosed a match for advances=any after the membership changed: %s", target, response.Body.String())
			}
			apitest.WantStatus(t, "read the issue after demotion", apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v2/issues/"+issue.Key, nil, reader), http.StatusOK)
		})
	}
}

func TestIssueListReadsBillingOwnersInThePageSnapshot(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"", "changed_after=0", "changed_after=0&route_status=no_holder"} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			readBillingOwnerDuringRevocation(t, filter)
		})
	}
}

func readBillingOwnerDuringRevocation(t *testing.T, filter string) {
	t.Helper()
	probe := &listAccessChange{marker: "select i.key, coalesce(i.assignee, p.default_assignee)", onlyMarker: true}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, &apitest.FakeRoster{}),
	})
	key := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
	const reader, before, after = "bob@example.com", "original@example.test", "new@example.test"
	apitest.SeedPeople(t, database, before, after)
	apitest.PutDefaultAssignee(t, handler, "VAULT", before)
	apitest.WantStatus(t, "assign the issue to its project default", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+key, map[string]any{"assignee": nil}, "alice"), http.StatusOK)
	testserver.SeedMember(t, database, deps, reader, "full", "")
	path := apitest.WithQuery("/api/v2/issues?project=VAULT&include=billing_owner_email", filter)
	if strings.Contains(filter, "route_status=") {
		apitest.WantStatus(t, "route the billed issue", apitest.DispatchRequest(t, handler, http.MethodPatch,
			"/api/v1/issues/"+key, map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
	}
	response := probe.get(t, handler, path, reader, func() {
		testserver.SeedMember(t, database, deps, reader, "restricted", "")
		apitest.SeedExec(t, database, "change the billing owner after revoking access",
			`update projects set default_assignee = $1 where key = 'VAULT'`, after)
	})
	apitest.WantStatus(t, path, response, http.StatusOK)
	page := apitest.DecodeBody[issuePageAtCut](t, response)
	if !slices.Equal(page.keys(), []string{key}) || page.Items[0]["billing_owner_email"] != before {
		t.Fatalf("GET %s must return %s with the billing owner from its page snapshot, got %s", path, key, response.Body.String())
	}
	apitest.WantStatus(t, "read the issue after the reader loses access", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+key, nil, reader), http.StatusNotFound)
}

func TestIssueRouteStatusHidesAHolderRevokedBeforeTheSnapshot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/api/v2/issues?route_status=live",
		"/api/v2/issues?route_status=live&sort=rank",
		"/api/v2/issues?route_status=live&continuation=true",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			const holder = "session-in-vault"
			const seenHolder = "session-in-open"
			roster := &apitest.FakeRoster{}
			roster.Set(holder, "reviewer")
			roster.Set(seenHolder, "sre")
			probe := &listAccessChange{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, roster),
			})
			apitest.CreateTestProject(t, handler, "VAULT")
			apitest.SeedSession(t, database, holder, "VAULT")
			keys := createRoutedIssues(t, handler, "OPEN", 2)
			apitest.SeedSession(t, database, seenHolder, "OPEN")
			apitest.WantStatus(t, "route to the public holder", apitest.DispatchRequest(t, handler, http.MethodPatch,
				"/api/v1/issues/"+keys[1], map[string]any{"route": "role:sre"}, "alice"), http.StatusOK)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			visible := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			apitest.WantStatus(t, path, visible, http.StatusOK)
			if !strings.Contains(visible.Body.String(), holder) || !strings.Contains(visible.Body.String(), seenHolder) {
				t.Fatalf("GET %s must list both live holders before revocation, got %s", path, visible.Body.String())
			}
			response := probe.get(t, handler, path, "bob", func() { testserver.MakeMessageProjectPrivate(t, deps) })
			apitest.WantStatus(t, path, response, http.StatusOK)
			page := apitest.DecodeV2IssueListPage(t, response)
			if len(page.Items) != 1 || page.Items[0].Key != keys[1] || page.Total == nil || *page.Total != 1 ||
				strings.Contains(response.Body.String(), holder) || !strings.Contains(response.Body.String(), seenHolder) {
				t.Fatalf("GET %s must list only %s with holder %s after revoking access to %s, got %s", path, keys[1], seenHolder, holder, response.Body.String())
			}
		})
	}
}

func TestLaterRouteStatusPageRefusesARevokedProject(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("session-in-open", "reviewer")
	probe := &listAccessChange{marker: continuation.HeaderStatement}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, roster),
	})
	createRoutedIssues(t, handler, "OPEN", 1)
	createRoutedIssues(t, handler, "VAULT", 1)
	apitest.SeedSession(t, database, "session-in-open", "OPEN")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	const path = "/api/v2/issues?continuation=true&route_status=live&limit=1"
	first := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	apitest.WantStatus(t, path, first, http.StatusOK)
	next, _ := apitest.NextTargetOf(t, first)
	response := probe.get(t, handler, next, "bob", func() { testserver.MakeMessageProjectPrivate(t, deps) })
	requireListRefusal(t, next, response, http.StatusGone, apicode.PageTokenExpired)
}

func TestLaterRouteStatusPageHidesItsHolderWhenTheirSessionBecomesPrivate(t *testing.T) {
	t.Parallel()
	const holder = "session-in-open"
	roster := &apitest.FakeRoster{}
	roster.Set(holder, "reviewer")
	probe := &listAccessChange{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, roster),
	})
	createRoutedIssues(t, handler, "OPEN", 2)
	apitest.CreateTestProject(t, handler, "VAULT")
	testserver.MakeMessageProjectPrivate(t, deps)
	apitest.SeedSession(t, database, holder, "OPEN")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	const path = "/api/v2/issues?continuation=true&route_status=live&limit=1"
	first := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	apitest.WantStatus(t, path, first, http.StatusOK)
	next, _ := apitest.NextTargetOf(t, first)
	before := apitest.DispatchRequest(t, handler, http.MethodGet, next, nil, "bob")
	apitest.WantStatus(t, next, before, http.StatusOK)
	want := apitest.DecodeBody[issuePageAtCut](t, before).keys()
	if len(want) != 1 || !strings.Contains(before.Body.String(), holder) {
		t.Fatalf("the kept page must show one issue and its holder %s, got %s", holder, before.Body.String())
	}
	after := probe.get(t, handler, next, "bob", func() {
		apitest.SeedSession(t, database, holder, "VAULT")
	})
	apitest.WantStatus(t, next, after, http.StatusOK)
	if got := apitest.DecodeBody[issuePageAtCut](t, after).keys(); !slices.Equal(got, want) || strings.Contains(after.Body.String(), holder) {
		t.Fatalf("the kept page must show %v with the holder hidden, got %s", want, after.Body.String())
	}
}

func TestChangedIssueListIncludesAccessGrantedBeforeItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		filter string
		ref    bool
		only   bool
	}{
		{name: "two projects", filter: "&project=VAULT&project=OPEN"},
		{name: "one project", filter: "&project=VAULT", only: true},
		{name: "a shared reference", filter: "&ref=example-org%2Fsync%237", ref: true},
		{name: "a reference with one holder", filter: "&ref=example-org%2Fsync%237", ref: true, only: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &listAccessChange{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			key := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			seen := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			testserver.MakeMessageProjectPrivate(t, deps)
			if tc.ref {
				apitest.SeedExec(t, database, "link the private issue", `insert into issue_external_links (issue_key, url, kind)
					values ($1, 'https://github.com/example-org/sync/issues/7', 'github_issue')`, key)
				if !tc.only {
					apitest.SeedExec(t, database, "link the public issue", `insert into issue_external_links (issue_key, url, kind)
						values ($1, 'https://github.com/Example-Org/sync/issues/7', 'github_issue')`, seen)
				}
			}
			target := "/api/v2/issues?changed_after=0" + tc.filter
			before := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			apitest.WantStatus(t, target, before, http.StatusOK)
			var beforeKeys []string
			afterKeys := []string{key}
			if !tc.only {
				beforeKeys = []string{seen}
				afterKeys = append(afterKeys, seen)
			}
			if got := decodeChangedAfterPage(t, before).Keys(); !slices.Equal(got, beforeKeys) {
				t.Fatalf("GET %s lists %v before the grant, want %v", target, got, beforeKeys)
			}
			response := probe.get(t, handler, target, "bob", func() {
				apitest.AccessWrite(t, deps.Store, "make VAULT public", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			})
			apitest.WantStatus(t, target, response, http.StatusOK)
			if got := decodeChangedAfterPage(t, response).Keys(); !slices.Equal(got, afterKeys) {
				t.Fatalf("GET %s lists %v after the grant, want %v: %s", target, got, afterKeys, response.Body.String())
			}
		})
	}
}

func TestChangedIssueListUsesNewlyVisibleAdvancesBeforeItReturnsACursor(t *testing.T) {
	t.Parallel()
	probe := &listAccessChange{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	apitest.CreateTestProject(t, handler, "OPEN")
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "delivery", "title": "Delivery"}, "alice")
	keys := make([]string, 0, 2)
	for _, title := range []string{"First delivery issue", "Second delivery issue"} {
		issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "OPEN", "title": title, "advances": []string{"delivery"}})
		keys = append(keys, issue.Key)
	}
	const reader = "bob@example.com"
	testserver.SeedMember(t, database, deps, reader, "restricted", "OPEN")
	const path = "/api/v2/issues?changed_after=0&advances=any&limit=1"
	first := probe.get(t, handler, path, reader, func() { testserver.SeedMember(t, database, deps, reader, "full", "") })
	apitest.WantStatus(t, path, first, http.StatusOK)
	page := decodeChangedAfterPage(t, first)
	if !slices.Equal(page.Keys(), keys[:1]) || page.Items[0].LastEventID == nil ||
		page.ChangedThrough != *page.Items[0].LastEventID || page.ChangedComplete {
		t.Fatalf("GET %s must include %s and keep a cursor to %s, got %s", path, keys[0], keys[1], first.Body.String())
	}
	if page.Next == nil {
		t.Fatalf("GET %s must link to changed_after=%d, got %s", path, page.ChangedThrough, first.Body.String())
	}
	next := *page.Next
	second := apitest.DispatchRequest(t, handler, http.MethodGet, next, nil, reader)
	apitest.WantStatus(t, next, second, http.StatusOK)
	if page := decodeChangedAfterPage(t, second); !slices.Equal(page.Keys(), keys[1:]) {
		t.Fatalf("GET %s must resume at %s, got %s", next, keys[1], second.Body.String())
	}
}

func TestProjectIssueListChecksAccessWhenACheckInHasNoKeys(t *testing.T) {
	t.Parallel()
	probe := &listAccessChange{marker: "select ci.issue_key from check_ins"}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	apitest.CreateTestProject(t, handler, "VAULT")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	const path = "/api/v2/projects/VAULT/issues?check_in=idle-session"
	response := probe.get(t, handler, path, "bob", func() { testserver.MakeMessageProjectPrivate(t, deps) })
	requireListRefusal(t, path, response, http.StatusNotFound, apicode.ProjectNotFound)
}
