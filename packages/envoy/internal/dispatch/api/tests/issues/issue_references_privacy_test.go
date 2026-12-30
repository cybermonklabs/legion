//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssuesReferencesNameNoHiddenRequester(t *testing.T) {
	t.Parallel()
	const agent = "a-token-of-the-private-projects-agent"
	rig := newShownRosterRig(t)
	cited := rig.Issue(t, apitest.BrokerTestProject, "Cited by an approval request", nil)
	asking := rig.Issue(t, apitest.BrokerTestProject, "Asks for an approval", map[string]any{"spec": "# Spec\n\nReadable.\n"})
	rig.MakePrivate(t)
	token := apitest.LiveNamedToken(rig.Caller.Jkt)
	token.Session, token.Projects = hiddenHolder, []string{apitest.PrivateTestProject}
	rig.Broker.Says(agent, token)
	owner := apitest.DecodeBody[model.Issue](t, rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+asking, nil))
	asked := rig.Send(t, agent, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests",
		map[string]any{"summary": "It serves dispatch://" + cited + "."})
	apitest.RequireTaken(t, "ask for the approval as an agent of the private project", asked, http.StatusCreated)
	ask := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, asked).Ask

	for _, path := range []string{"/api/v1/issues/" + cited + "/references", "/api/v2/issues/" + cited + "/references?relation=linked_from"} {
		if body := rig.read(t, path, apitest.BrokerTestPerson); !strings.Contains(body, ask.ID) || !strings.Contains(body, hiddenHolder) {
			t.Errorf("a member of %s reads %s as %s, want the request %s by %s", apitest.PrivateTestProject, path, body, ask.ID, hiddenHolder)
		}
		for _, login := range []string{fullOutsider, limitedOutsider} {
			body := rig.read(t, path, login)
			if !strings.Contains(body, ask.ID) || strings.Contains(body, hiddenHolder) || !strings.Contains(body, contracts.DispatchHiddenWorkflowActorID) {
				t.Errorf("%s reads %s as %s, want the request %s by Dispatch", login, path, body, ask.ID)
			}
		}
	}
}

func TestAProjectsNearCopyChecksNameNoHiddenAsker(t *testing.T) {
	t.Parallel()
	rig := newShownRosterRig(t)
	ofHidden := rig.Issue(t, apitest.BrokerTestProject, "Filed by the private project's agent", nil)
	ofVisible := rig.Issue(t, apitest.BrokerTestProject, "Filed by the public project's agent", nil)
	for issue, session := range map[string]string{ofHidden: hiddenHolder, ofVisible: visibleHolder} {
		apitest.SeedExec(t, rig.Database, "the asker of the check of "+issue,
			`update near_copy_checks set actor_kind = 'session', actor_id = $2 where issue_key = $1`, issue, session)
	}
	rig.MakePrivate(t)
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/near-copy-checks"
	if body := rig.read(t, path, apitest.BrokerTestPerson); !strings.Contains(body, hiddenHolder) || !strings.Contains(body, visibleHolder) {
		t.Errorf("a member of %s reads the checks %s, want both askers", apitest.PrivateTestProject, body)
	}
	body := rig.read(t, path, fullOutsider)
	if strings.Contains(body, hiddenHolder) || !strings.Contains(body, contracts.DispatchHiddenWorkflowActorID) ||
		!strings.Contains(body, visibleHolder) || !strings.Contains(body, ofHidden) {
		t.Errorf("an outsider reads the checks %s, want both checks and Dispatch in the place of the hidden asker", body)
	}
}
