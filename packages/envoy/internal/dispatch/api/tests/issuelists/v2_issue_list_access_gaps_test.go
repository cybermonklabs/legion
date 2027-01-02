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
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type listAccessChange struct {
	before      atomic.Pointer[func()]
	marker      string
	afterViewer bool
}

type resolvedListViewer struct{}

func (h *listAccessChange) run(ctx context.Context, sql string) {
	if strings.HasPrefix(sql, "begin isolation level repeatable read") || h.marker != "" && strings.Contains(sql, h.marker) {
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
	if h.afterViewer && strings.Contains(data.SQL, access.VisibleProjectsSQL) {
		return context.WithValue(ctx, resolvedListViewer{}, true)
	}
	h.run(ctx, data.SQL)
	return ctx
}

func (h *listAccessChange) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(resolvedListViewer{}) != nil && data.Err == nil {
		h.change(ctx)
	}
}

func (h *listAccessChange) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		h.run(ctx, query.SQL)
	}
	return ctx
}

func (*listAccessChange) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*listAccessChange) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (h *listAccessChange) get(t *testing.T, handler http.Handler, path string, change func()) *httptest.ResponseRecorder {
	t.Helper()
	h.before.Store(&change)
	r := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "bob")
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
			response := probe.get(t, handler, target, func() { testserver.MakeMessageProjectPrivate(t, deps) })
			if path == "/api/v2/projects/VAULT/issues" {
				requireListRefusal(t, target, response, http.StatusNotFound, apicode.ProjectNotFound)
				return
			}
			apitest.WantStatus(t, target, response, http.StatusOK)
			page := apitest.DecodeV2IssueListPage(t, response)
			if page.Total == nil || *page.Total != 1 || len(page.Items) != 1 || page.Items[0].Key != seen {
				t.Fatalf("GET %s must list only %s after revoking access to %s, got %s", target, seen, hidden, response.Body.String())
			}
		})
	}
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
			response := probe.get(t, handler, path, func() { testserver.MakeMessageProjectPrivate(t, deps) })
			apitest.WantStatus(t, path, response, http.StatusOK)
			page := apitest.DecodeV2IssueListPage(t, response)
			if len(page.Items) != 1 || page.Items[0].Key != keys[1] || page.Total == nil || *page.Total != 1 ||
				strings.Contains(response.Body.String(), holder) || !strings.Contains(response.Body.String(), seenHolder) {
				t.Fatalf("GET %s must list only %s with holder %s after revoking access to %s, got %s", path, keys[1], seenHolder, holder, response.Body.String())
			}
		})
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
			probe := &listAccessChange{afterViewer: tc.only}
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
			if got := changedIssueKeys(decodeChangedAfterPage(t, before)); !slices.Equal(got, beforeKeys) {
				t.Fatalf("GET %s lists %v before the grant, want %v", target, got, beforeKeys)
			}
			response := probe.get(t, handler, target, func() {
				apitest.AccessWrite(t, deps.Store, "make VAULT public", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			})
			apitest.WantStatus(t, target, response, http.StatusOK)
			if got := changedIssueKeys(decodeChangedAfterPage(t, response)); !slices.Equal(got, afterKeys) {
				t.Fatalf("GET %s lists %v after the grant, want %v: %s", target, got, afterKeys, response.Body.String())
			}
		})
	}
}

func changedIssueKeys(page v2ChangedAfterTestPage) []string {
	keys := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	return keys
}

func TestProjectIssueListChecksAccessWhenACheckInHasNoKeys(t *testing.T) {
	t.Parallel()
	probe := &listAccessChange{marker: "select ci.issue_key from check_ins"}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	apitest.CreateTestProject(t, handler, "VAULT")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	const path = "/api/v2/projects/VAULT/issues?check_in=idle-session"
	response := probe.get(t, handler, path, func() { testserver.MakeMessageProjectPrivate(t, deps) })
	requireListRefusal(t, path, response, http.StatusNotFound, apicode.ProjectNotFound)
}
