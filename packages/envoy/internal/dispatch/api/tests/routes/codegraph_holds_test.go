//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

func TestCodegraphHoldRoutesGuardBothWritesAndStatus(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{"alice"}, CodegraphOwnerProject: "CGB"})
	apitest.CreateTestProject(t, handler, "CGB")
	const set = "/api/v2/codegraph-test-holds"
	const clear = "/api/v2/codegraph-test-hold-clears"
	engine := codegraphTestEngine(true)
	status := "/api/v2/codegraph-test-hold-status?kind=hold-replacement&test=true&repository_id=711&engine_hash=" + engine.Hash
	scope := map[string]any{"kind": "hold-replacement", "test": true, "repository_id": 711, "engine_hash": engine.Hash}
	arm := map[string]any{"kind": "hold-replacement", "test": true, "repository_id": 711, "engine_hash": engine.Hash, "seconds": 3600}
	call := func(method, path, caller string, body any, wantStatus int) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, method, path, body, caller)
		assertCodegraphStatus(t, answer, wantStatus)
		return answer.Body.String()
	}
	admin := codegraphsched.NewAdmin(database.Pool, nil)
	if err := admin.AddSource(t.Context(), codegraphsched.Source{Repo: "github.com/example/hold-source", RepositoryID: 711, DefaultBranch: "main", Test: true}); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/api/v2/codegraph-engines", "alice", engine, http.StatusNoContent)
	call(http.MethodPost, set, "alice", arm, http.StatusServiceUnavailable)

	var reads int
	guardErr := errors.New("west marker reads production")
	served.Deps.CodegraphTestGuard = func(context.Context) error {
		reads++
		return guardErr
	}
	call(http.MethodPost, set, "bob", arm, http.StatusForbidden)
	call(http.MethodGet, status, "bob", nil, http.StatusForbidden)
	call(http.MethodPost, clear, "bob", scope, http.StatusForbidden)
	if reads != 0 {
		t.Fatal("caller without operator authority reached the bucket marker guard")
	}
	call(http.MethodPost, set, "alice", arm, http.StatusServiceUnavailable)
	if got := apitest.CountRows(t, database, `select count(*) from codegraph_chains where replacement_hold_until is not null`); got != 0 {
		t.Fatalf("production-marked bucket allowed %d hold writes", got)
	}
	guardErr = nil
	call(http.MethodPost, set, "alice", arm, http.StatusNoContent)
	body := call(http.MethodGet, status, "alice", nil, http.StatusOK)
	for _, field := range []string{`"repository_id":711`, `"active":true`, `"drained":true`, `"writer_jobs":[]`} {
		if !strings.Contains(body, field) {
			t.Fatalf("inspect response lacks %s: %s", field, body)
		}
	}
	guardErr = errors.New("central marker reads production")
	call(http.MethodGet, status, "alice", nil, http.StatusServiceUnavailable)
	call(http.MethodPost, clear, "alice", scope, http.StatusServiceUnavailable)
	if got := apitest.CountRows(t, database, `select count(*) from codegraph_chains where replacement_hold_until is not null`); got != 1 {
		t.Fatalf("refused clear left %d holds, want 1", got)
	}
	guardErr = nil
	call(http.MethodPost, clear, "alice", scope, http.StatusNoContent)
	body = call(http.MethodGet, status, "alice", nil, http.StatusOK)
	if !strings.Contains(body, `"active":false`) || !strings.Contains(body, `"expires_at":null`) {
		t.Fatalf("inspect after clearing returned %s", body)
	}
}
