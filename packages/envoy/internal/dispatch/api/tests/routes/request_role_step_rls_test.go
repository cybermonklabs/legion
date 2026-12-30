//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAServerOfThisBuildGoesOnWhereALaterReleaseNamesItsRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PUB-10", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "PUB-10", "triage", "B", nil)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	write := func(idempotencyKey, status string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"status": status}, "", ""), "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, idempotencyKey)
		return mounted.Serve(t, request)
	}
	apitest.RequireTaken(t, "a keyed write before the later release", write("before-the-later-release", "todo"), http.StatusOK)
	apitest.SeedExec(t, database, "close a table to the request role", `revoke all on public.request_keys from dispatch_app`)
	apitest.RequireRefused(t, write("under-the-request-role", "in_progress"), http.StatusInternalServerError, "INTERNAL")
	apitest.SeedExec(t, database, "name the owner for the steps before the later release", `
		create or replace function public.dispatch_role_for_build(build_step integer) returns text
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
		as $$ select case when build_step < 2 then 'none' else 'dispatch_app' end $$`)
	first := write("under-the-named-role", "in_progress")
	apitest.RequireTaken(t, "a keyed write under the named role", first, http.StatusOK)
	if again := write("under-the-named-role", "in_progress"); again.Code != http.StatusOK || !apitest.Replayed(again) {
		t.Errorf("the repeated write: %d %s, want the first answer again", again.Code, again.Body)
	}
	if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = 'PUB-10' and type = $1`, contracts.DispatchChildStatus); got != 2 {
		t.Errorf("the parent holds %d events of its child's status, which each write records as the owner before it keeps its answer; want 2", got)
	}
}
