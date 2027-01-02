//go:build testhooks

package closes_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestACloseOnTheRequestPoolConfirmsItsChecksAsTheTablesOwner closes an issue whose merged pull request no request finds, and
// one of whose checks is judged on a deploy that no request may read. The
// server judges the checks before the write and confirms in the write what it judged. So the answer names the check without a
// result only when both of them read the same rows.
func TestACloseOnTheRequestPoolConfirmsItsChecksAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged in a linked repository").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+testserver.LiveDeployCheck("api"))
	apitest.SeedExec(t, database, "a deploy of the repository", `insert into deploys
		(repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
		values ($1, 'api', $2, clock_timestamp() - interval '1 minute', 'route', '', $3, null)`,
		apitest.CloseCheckRepo, apitest.AfterMergeC1, testserver.CloseDeployActor)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/gadgets/pull/5")
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	testserver.AwaitBackgroundWrites(t, served)
	storetest.HideFromRequests(t, database, "issue_external_links", "true")
	testserver.CloseToRequests(t, database, "deploys")

	onRequests := testserver.MovedToRequests(t, served, handler, &roles, "PATCH /api/v2/issues/{key}")
	limit := func() { testserver.SeedMember(t, database, deps, "dave@example.com", "restricted", "CLOSE") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "while "+state.Name+", a close", func() {
			refused := apitest.DispatchRequest(t, onRequests, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"}, "alice")
			apitest.RequireRefused(t, refused, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
		})
	})
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}
