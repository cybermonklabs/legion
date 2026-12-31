//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAPrivateProjectsHandoffAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	const word = "cobaltlantern"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	hidden := apitest.RecordedHandoff(t, rig.Handler, rig.Issue(t, apitest.PrivateTestProject, "A private build", nil), "implement", `{"note":"`+word+`"}`).ID
	public := apitest.RecordedHandoff(t, rig.Handler, rig.Issue(t, apitest.BrokerTestProject, "A public build", nil), "implement", `{"note":"`+word+`"}`).ID
	read := func(version, id, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/handoffs/"+id, nil, login)
	}
	requireRead := func(stage, version, id, login string) {
		t.Helper()
		if answer := read(version, id, login); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s, %s as %s: status=%d body=%s, want the handoff's body", stage, version, login, answer.Code, answer.Body.String())
		}
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, version := range versions {
		requireRead("while no project is private", version, hidden, apitest.UnlistedPerson)
	}
	rig.MakePrivate(t)
	const listedPersonsAgent = "the listed person's agent for the public project"
	agent := rig.AgentOf(t, apitest.ListedPerson, apitest.BrokerTestProject)
	asPerson := read
	read = func(version, id, login string) *httptest.ResponseRecorder {
		t.Helper()
		if login == listedPersonsAgent {
			return agent(http.MethodGet, version+"/handoffs/"+id, nil)
		}
		return asPerson(version, id, login)
	}
	for _, version := range versions {
		requireRead("the private project's handoff", version, hidden, apitest.BrokerTestPerson)
		requireRead("the private project's handoff", version, hidden, apitest.ListedPerson)
		for _, outside := range []string{apitest.UnlistedPerson, listedPersonsAgent} {
			requireRead("the public project's handoff", version, public, outside)
			unseen, missing := read(version, hidden, outside), read(version, apitest.MissingDocument, outside)
			if unseen.Code != http.StatusNotFound {
				t.Errorf("%s as %s: the private project's handoff answers %d %s, want 404", version, outside, unseen.Code, unseen.Body.String())
			}
			for _, difference := range apitest.AnswerDifferences(unseen, missing, strings.NewReplacer(apitest.MissingDocument, hidden)) {
				t.Errorf("%s as %s: the private project's handoff %s", version, outside, difference)
			}
		}
	}
}
