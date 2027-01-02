//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheWorkflowForProgramsFollowsItsReadersAccess reads the workflow of an issue of a private
// project at /api/internal as agents whose tokens name the project. The agent of a person who never
// saw the project gets the answer of an issue that does not exist, and so do the agents of a full and
// of a limited member from the first read after their person is off the project's list.
func TestTheWorkflowForProgramsFollowsItsReadersAccess(t *testing.T) {
	t.Parallel()
	const limited = "limited@example.com"
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.PrivateTestProject)
	agentOf := func(person string) string {
		token := "an-agent-of-" + person
		names := apitest.LiveNamedToken(rig.Caller.Jkt)
		names.Session, names.Person, names.Projects = "ses_of_"+strings.ReplaceAll(person, "@", "_at_"), person, []string{apitest.PrivateTestProject}
		rig.Broker.Says(token, names)
		return token
	}
	owner, stranger, leavers := agentOf(apitest.BrokerTestPerson), agentOf(apitest.UnlistedPerson), []string{agentOf(apitest.ListedPerson), agentOf(limited)}
	read := func(token, issue string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Send(t, token, http.MethodGet, "/api/internal/issues/"+issue+"/workflow", nil)
	}
	requireMissing := func(what, token string) {
		t.Helper()
		const missing = apitest.PrivateTestProject + "-9999"
		hidden := read(token, rig.Private.Issue)
		apitest.RequireRefused(t, hidden, http.StatusNotFound, apicode.IssueNotFound.Name())
		if want := strings.ReplaceAll(read(token, missing).Body.String(), missing, rig.Private.Issue); hidden.Body.String() != want {
			t.Errorf("%s reads %s, want the answer of an issue that does not exist: %s", what, hidden.Body.String(), want)
		}
	}
	for _, token := range append([]string{owner}, leavers...) {
		if answer := apitest.WantStatus(t, token+" reads the workflow", read(token, rig.Private.Issue), http.StatusOK); !strings.Contains(answer.Body.String(), `"issue":"`+rig.Private.Issue+`"`) {
			t.Errorf("%s reads %s, want the workflow of %s", token, answer.Body.String(), rig.Private.Issue)
		}
	}
	requireMissing("the agent of a stranger to the project", stranger)
	apitest.SeedExec(t, rig.Database, "both members leave the project", `delete from project_access where project_key = $1 and principal = any($2)`,
		apitest.PrivateTestProject, []string{apitest.ListedPerson, limited})
	for _, token := range leavers {
		requireMissing(token+", first read after the loss", token)
		requireMissing(token+", second read after the loss", token)
	}
	apitest.WantStatus(t, "the owner's agent reads on", read(owner, rig.Private.Issue), http.StatusOK)
}
