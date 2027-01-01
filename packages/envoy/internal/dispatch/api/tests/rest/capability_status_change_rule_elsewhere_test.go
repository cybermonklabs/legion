//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAStatusChangeOutsideTheRulesProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
	}{
		{"the rule in no project", nil},
		{"the rule in another project", []string{apitest.PrivateTestProject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: row.projects})
			writer := rig.Class(t, "person-broker")
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				response := httptest.NewRecorder()
				twin.Handler.ServeHTTP(response, writer.Request(t, http.MethodPatch, "/api/v2/issues/"+apitest.CapabilityPriorityTwo,
					map[string]any{"parent": apitest.CapabilityTitled}))
				if response.Code != http.StatusOK {
					t.Fatalf("file %s under %s: %d %s", apitest.CapabilityPriorityTwo, apitest.CapabilityTitled, response.Code, response.Body)
				}
			}
			targets, policy := map[string]string{"issue": apitest.CapabilityTitled}, map[string]any{"status": "done", "include_children": true}
			step := apitest.OneStep(t, row.name, rig.Ask(t, writer, "dispatch_issue_update", targets, policy).Answer)
			t.Logf("%s: the step is %+v", row.name, step)
			call := rig.MakeCall(t, writer, "dispatch_issue_update", callArguments(targets, policy), nil)
			t.Logf("%s: the call answered %d %s", row.name, call.Status, call.Body)
			requirePairedWithCall(t, row.name, step, call)
		})
	}
}
