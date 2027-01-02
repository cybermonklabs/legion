//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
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
	before atomic.Pointer[func()]
	prefix string
}

func (h *listAccessChange) run(ctx context.Context, sql string) {
	if ctx.Value(apitest.ReadOfTheTest{}) == nil ||
		!(strings.HasPrefix(sql, "begin isolation level repeatable read") || h.prefix != "" && strings.HasPrefix(sql, h.prefix)) {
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
			probe := &listAccessChange{prefix: "with recursive priorities_live_at_cut"}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			hidden := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			seen := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			target := testserver.WithAsOf(t, path, apitest.DatabaseCut(t, database))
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
	for _, path := range []string{"/api/v2/issues?route_status=live", "/api/v2/issues?route_status=live&continuation=true"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			const holder = "session-in-vault"
			roster := &apitest.FakeRoster{}
			roster.Set(holder, "reviewer")
			probe := &listAccessChange{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				Tracer: probe, EnvoyURL: testserver.RosterListenerURL(t, roster),
			})
			apitest.CreateTestProject(t, handler, "VAULT")
			apitest.SeedSession(t, database, holder, "VAULT")
			key := createRoutedIssues(t, handler, "OPEN", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			visible := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			apitest.WantStatus(t, path, visible, http.StatusOK)
			if !strings.Contains(visible.Body.String(), holder) || !strings.Contains(visible.Body.String(), key) {
				t.Fatalf("GET %s must list %s with holder %s before revocation, got %s", path, key, holder, visible.Body.String())
			}
			response := probe.get(t, handler, path, func() { testserver.MakeMessageProjectPrivate(t, deps) })
			apitest.WantStatus(t, path, response, http.StatusOK)
			page := apitest.DecodeV2IssueListPage(t, response)
			if len(page.Items) != 0 || page.Total == nil || *page.Total != 0 || strings.Contains(response.Body.String(), holder) {
				t.Fatalf("GET %s exposed the revoked holder %s of %s: %s", path, holder, key, response.Body.String())
			}
		})
	}
}

func TestChangedIssueListIncludesAccessGrantedBeforeItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{"&project=VAULT&project=OPEN", "&ref=example-org%2Fsync%237"} {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			probe := &listAccessChange{}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			key := apitest.CreateListedIssues(t, handler, "VAULT", 1)[0]
			seen := apitest.CreateListedIssues(t, handler, "OPEN", 1)[0]
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			testserver.MakeMessageProjectPrivate(t, deps)
			apitest.SeedExec(t, database, "link both issues", `insert into issue_external_links (issue_key, url, kind)
				select issue_key, 'https://github.com/example-org/sync/issues/7', 'github_issue' from unnest($1::text[]) as issue_key`, []string{key, seen})
			target := "/api/v2/issues?changed_after=0" + filter
			before := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			apitest.WantStatus(t, target, before, http.StatusOK)
			if page := decodeChangedAfterPage(t, before); len(page.Items) != 1 || page.Items[0].Key != seen {
				t.Fatalf("GET %s must list only %s while %s is private, got %s", target, seen, key, before.Body.String())
			}
			response := probe.get(t, handler, target, func() {
				apitest.AccessWrite(t, deps.Store, "make VAULT public", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			})
			apitest.WantStatus(t, target, response, http.StatusOK)
			page := decodeChangedAfterPage(t, response)
			if len(page.Items) != 2 || page.Items[0].Key != key || page.Items[1].Key != seen {
				t.Fatalf("GET %s omitted %s and advanced the cursor: %s", target, key, response.Body.String())
			}
		})
	}
}

func TestProjectIssueListChecksAccessWhenACheckInHasNoKeys(t *testing.T) {
	t.Parallel()
	probe := &listAccessChange{prefix: "select ci.issue_key from check_ins"}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	apitest.CreateTestProject(t, handler, "VAULT")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	const path = "/api/v2/projects/VAULT/issues?check_in=idle-session"
	response := probe.get(t, handler, path, func() { testserver.MakeMessageProjectPrivate(t, deps) })
	requireListRefusal(t, path, response, http.StatusNotFound, apicode.ProjectNotFound)
}
