//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// versions.Pass takes from its caller how it waits for the search upkeep slot of a document's issue
// (versions.LockWait). Here a server's own caller, the test hook, runs the pass behind a slot held
// past the role's default statement_timeout. A first pass has sent each statement once, so none is
// prepared under that default behind the slot.
//
// Control: a hook that hands over a plain tx.Exec fails the document with SQLSTATE 57014 and answers 500.
//
//nolint:paralleltest // it runs the pass under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheVersionPassOfAServerWaitsForASlotPastTheRolesDefault(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	const project = "PASS"
	apitest.CreateReferenceAPIProject(t, handler, project)
	issue := apitest.CreateSpecIssue(t, handler, project, "A spec.\n").Key
	upload := func(name string) {
		t.Helper()
		testserver.AwaitSettled(t, database, apitest.UploadVersionsTo(t, handler, issue, name, "# Notes\n\nFirst.\n", "# Notes\n\nSecond.\n"))
	}
	runPass := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/version-pass", nil, "alice")
	}
	deps := api.ServerDepsForTest(served)
	usual := deps.Store
	upload("first.md")
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	deps.Store = slow
	if first := runPass(); first.Code != http.StatusOK {
		t.Fatalf("the first pass, with no slot held: status=%d body=%s", first.Code, first.Body.String())
	}
	deps.Store = usual
	upload("second.md")
	deps.Store = slow

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write that holds the slot: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select public.search_upkeep_touch_slots(array[public.search_upkeep_slot('issue', $1)])`, issue); err != nil {
		t.Fatalf("hold the slot of %s: %v", issue, err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- runPass() }()
	storetest.WaitForLockWaiters(t, holder, 1)
	storetest.HoldPastTheDefault(t)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("let the slot go: %v", err)
	}
	answer := testwait.Receive(t, "the pass to answer once the slot was let go", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("the pass behind a slot held %s past the role's default of %s: status=%d body=%s, want 200",
			storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault, answer.Code, answer.Body.String())
	}
	if done := apitest.DecodeBody[struct{ Changed, Failed int }](t, answer); done.Changed == 0 || done.Failed != 0 {
		t.Fatalf("the pass changed %d versions and failed %d documents, want the held document's older version changed and none failed", done.Changed, done.Failed)
	}
}
