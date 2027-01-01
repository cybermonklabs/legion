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
			rig := testserver.NewWriteRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: row.projects})
			writer := rig.Class(t, "person-broker")
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, writer.Request(t, http.MethodPatch, "/api/v2/issues/"+apitest.WriteIssuePriorityTwo,
				map[string]any{"parent": apitest.WriteIssueTitled}))
			if response.Code != http.StatusOK {
				t.Fatalf("file %s under %s: %d %s", apitest.WriteIssuePriorityTwo, apitest.WriteIssueTitled, response.Code, response.Body)
			}
			call := rig.MakeCall(t, writer, "dispatch_issue_update", map[string]any{"issue": apitest.WriteIssueTitled, "status": "done", "include_children": true}, nil)
			apitest.RequireCall(t, row.name, call, apitest.CallTaken())
		})
	}
}
