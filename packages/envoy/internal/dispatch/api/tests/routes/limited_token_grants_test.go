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

func limitedTokenGrantsV2(table []core.ApiRouteForTest) map[string]limitedTokenGrant {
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
	return granted
}

func TestAV2GrantStandsWithoutTheV1RouteFiles(t *testing.T) {
	t.Parallel()
	hooks := slices.DeleteFunc(core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()), func(declaration core.RouteDeclForTest) bool { return !declaration.TestHook.Marked() })
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})
	served.RouteRegistries = testserver.WithRouteRegistry(hooks)
	alone, beside := limitedTokenGrantsV2(api.ServerRoutesForTest(served)), limitedTokenGrantsV2(apptest.Table(true))
	if len(beside) == 0 {
		t.Fatal("no /api/v2 route grants a limited token")
	}
	for name, want := range beside {
		if got := alone[name]; got != want {
			t.Errorf("%s grants a limited token %+v with no /api/v1 route file, and %+v beside them", name, got, want)
		}
		delete(alone, name)
	}
	for name, got := range alone {
		t.Errorf("%s grants a limited token %+v with no /api/v1 route file alone", name, got)
	}
}
