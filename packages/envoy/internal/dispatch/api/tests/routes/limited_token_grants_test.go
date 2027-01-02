//go:build testhooks

package routes_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type limitedTokenGrant struct {
	approveOnly     bool
	approveStates   string
	approvalAsks    bool
	delegation      core.DelegationWrite
	delegationState string
	delegationRead  bool
}

var limitedTokenGrantsV2 = map[string]limitedTokenGrant{
	"DELETE /api/v2/credential-grants/{id}":               {approveOnly: true},
	"DELETE /api/v2/machine-logins/{id}":                  {approveOnly: true},
	"DELETE /api/v2/me/agent-tokens/{id}":                 {approveOnly: true},
	"DELETE /api/v2/me/grants/{id}":                       {approveOnly: true},
	"DELETE /api/v2/me/signins/{id}":                      {approveOnly: true},
	"DELETE /api/v2/tokens/{id}":                          {approveOnly: true},
	"GET /api/v2/_test/read-check/{kind}/{id}":            {approveOnly: true},
	"PATCH /api/v2/me/credential-requests/{id}":           {approveOnly: true, approveStates: "approved,denied"},
	"POST /api/v2/artifacts/{id}/reviews":                 {approveOnly: true},
	"POST /api/v2/machine-login-lookups":                  {approveOnly: true},
	"PUT /api/v2/asks/{id}/state":                         {approveOnly: true, approveStates: "answered", approvalAsks: true},
	"PUT /api/v2/credential-requests/{id}/state":          {approveOnly: true, approveStates: "approved,denied"},
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": {approveOnly: true, approveStates: "kept"},

	"POST /api/v2/artifacts/{id}/comments":      {delegation: core.DelegationDocumentComment},
	"POST /api/v2/comments/{id}/direct-replies": {delegation: core.DelegationDirectReply},
	"POST /api/v2/comments/{id}/replies":        {delegation: core.DelegationCommentReply},
	"POST /api/v2/issues/{key}/comments":        {delegation: core.DelegationIssueComment},
	"POST /api/v2/issues/{key}/messages":        {delegation: core.DelegationIssueMessage},
	"POST /api/v2/messages/{id}/replies":        {delegation: core.DelegationMessageReply},
	"PUT /api/v2/comments/{id}/state":           {delegation: core.DelegationResolve, delegationState: "resolved"},

	"POST /api/v2/delivery-rank":                   {delegationRead: true},
	"POST /api/v2/issues/{key}/results/dry-run":    {delegationRead: true},
	"POST /api/v2/markdown-file-round-trips":       {delegationRead: true},
	"POST /api/v2/markdown-round-trips":            {delegationRead: true},
	"POST /api/v2/projects/{key}/delivery-rank":    {delegationRead: true},
	"POST /api/v2/projects/{key}/related-searches": {delegationRead: true},
}

func holdLimitedTokenGrantsV2(t *testing.T, table []core.ApiRouteForTest) {
	t.Helper()
	granted := map[string]limitedTokenGrant{}
	for _, route := range table {
		if route.Version != core.ApiV2ForTest {
			continue
		}
		grant := limitedTokenGrant{
			approveOnly: route.ApproveOnly, approveStates: strings.Join(route.ApproveStates, ","), approvalAsks: route.ApproveApprovalAsks,
			delegation: route.Delegation, delegationState: route.DelegationState, delegationRead: route.DelegationRead,
		}
		if grant != (limitedTokenGrant{}) {
			granted[route.Method+" "+route.Pattern] = grant
		}
	}
	for name, want := range limitedTokenGrantsV2 {
		if got := granted[name]; got != want {
			t.Errorf("%s grants a limited token %+v, want %+v", name, got, want)
		}
	}
	for name, got := range granted {
		if _, listed := limitedTokenGrantsV2[name]; !listed {
			t.Errorf("%s grants a limited token %+v, want none", name, got)
		}
	}
}

func TestTheV2RoutesThatAdmitALimitedToken(t *testing.T) {
	t.Parallel()
	holdLimitedTokenGrantsV2(t, core.RoutesAndEntries(apptest.Table(true)))
}

func TestAV2GrantStandsWithoutTheV1RouteFiles(t *testing.T) {
	t.Parallel()
	hooks := slices.DeleteFunc(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()), func(declaration core.RouteDeclForTest) bool { return !declaration.TestHook.Marked() })
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})
	served.RouteRegistries = testserver.WithRouteRegistry(hooks)
	routes := api.ServerRoutesForTest(served)
	for _, composed := range apptest.ComposedModules(true) {
		if composed.Module != core.ModuleAPI && composed.Module != core.ModuleV1Legacy {
			routes = append(routes, composed.Route.Route)
		}
	}
	holdLimitedTokenGrantsV2(t, core.RoutesAndEntries(routes))
}
