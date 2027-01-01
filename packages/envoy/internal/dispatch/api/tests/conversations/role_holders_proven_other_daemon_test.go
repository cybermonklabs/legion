//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

func TestAnotherProjectsDaemonPublishesRoleHoldersOfAProvenSessionsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	caller := testserver.NewBrokerCaller(t)
	for _, project := range []string{apitest.BrokerTestProject, "OTH"} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	apitest.RequireTaken(t, "turn proven sessions on for OTH", rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/OTH", map[string]any{"proven_sessions": true}), http.StatusOK)
	issue := apitest.CreatedIssue(t, "file an issue of the proven-sessions project", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OTH", "title": "An issue of a proven-sessions project", "force": true,
	})).Key
	const daemonToken = "a-daemon-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))

	set := []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a"}}
	published := rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", daemonToken, map[string]any{"holders": set}))
	apitest.RequireTaken(t, "the publication of another project's daemon under its own broker token", published, http.StatusOK)
	testserver.RequireStoredRoleHolders(t, apitest.ReadStoredRoleHolders(t, rig.Database, issue), set, true)
}
