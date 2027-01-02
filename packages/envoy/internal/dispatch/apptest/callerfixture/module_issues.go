//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&CallerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"POST /api/v2/issues/{key}/role-failures",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"PUT /api/v2/issues/{key}/claim-plan": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		t.Helper()
		issue, _ := testserver.ClaimedPlanTourIssue(t, tour, apitest.TourSession)
		return CallerSend{Target: "/api/v2/issues/" + issue.Key + "/claim-plan", Body: testserver.TourClaimPlanBody()}
	},
	"PUT /api/v2/issues/{key}/claim-steps/{task}/state": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		t.Helper()
		issue, _ := testserver.ClaimedStepTourIssue(t, tour, apitest.TourSession)
		return CallerSend{Target: "/api/v2/issues/" + issue.Key + "/claim-steps/prepare/state", Body: map[string]string{"action": "start"}}
	},
})
