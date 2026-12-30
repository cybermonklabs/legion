//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan(t *testing.T) {
	t.Parallel()
	sent := &apitest.ListReadStatements{}
	served := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.RuntimeParams["jit"] = "on"
		config.ConnConfig.Tracer = sent
	})
	handler, _, _, registered := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: served})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	settings := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) [2]string {
		t.Helper()
		var read [2]string
		if err := q.QueryRow(t.Context(), "select current_setting('jit'), current_setting('plan_cache_mode')").Scan(&read[0], &read[1]); err != nil {
			t.Fatalf("read the session's settings: %v", err)
		}
		return read
	}

	reader := core.WithRequestViewerForTest(api.ServerRequestContextForTest(registered, t.Context()), model.BrowserActor("alice"))
	if err := api.ServerInSettingsReadForTest(registered, reader, api.ClosureSettingsForTest, func(tx pgx.Tx) error {
		if got, want := settings(tx), [2]string{"off", "force_generic_plan"}; got != want {
			t.Errorf("the closure's settings leave jit and plan_cache_mode at %q in their transaction, want %q", got, want)
		}
		return nil
	}); err != nil {
		t.Fatalf("read under the closure's settings: %v", err)
	}

	recorded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apitest.CountedRead{}, true)))
	})
	if response := apitest.IssueReferencesRequest(t, recorded, issue.Key, ""); response.Code != http.StatusOK {
		t.Fatalf("references of %s: status=%d body=%s, want 200", issue.Key, response.Code, response.Body.String())
	}
	statements := make([]string, 0, 16)
	for _, statement := range sent.Take() {
		statements = append(statements, statement.Sql)
	}
	ofClosure := func(sql string) bool { return strings.HasPrefix(sql, refs.ClosureTag) }
	first := slices.IndexFunc(statements, ofClosure)
	if first < 1 || !strings.HasPrefix(statements[first-1], "begin") || statements[first] != api.ClosureSettingsForTest {
		t.Fatalf("the closure's transaction does not open with its settings; the route sent:\n%s", strings.Join(statements, "\n---\n"))
	}
	ended := first + slices.IndexFunc(statements[first:], func(sql string) bool { return sql == "commit" || sql == "rollback" })
	if ended < first || !slices.ContainsFunc(statements[first+1:ended], func(sql string) bool { return strings.Contains(sql, "targets (kind, id)") }) ||
		slices.ContainsFunc(statements[ended:], ofClosure) {
		t.Errorf("the closure's statements do not all run in the transaction its settings open; the route sent:\n%s", strings.Join(statements, "\n---\n"))
	}
	if got, want := settings(served.Pool), [2]string{"on", "auto"}; got != want {
		t.Errorf("the read's session reads jit and plan_cache_mode at %q after the read, want %q, as it started", got, want)
	}
}
