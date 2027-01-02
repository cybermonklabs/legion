//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

type workedAgent struct {
	name, session   string
	issues          []string
	projectDocument string
	projectSetting  string
	ended           bool
	seen            bool
}

func TestAMemberOffAPrivateProjectSeesTheAgentsOfOtherProjectsAlone(t *testing.T) {
	t.Parallel()
	const (
		public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
		member          = "member@example.com"
		agentsPerson    = "agents-person@example.com"
	)
	worked := []workedAgent{
		{name: "worked in the public project alone", session: "ses_public_0001", issues: []string{public}, seen: true},
		{name: "worked in the private project alone", session: "ses_private_0001", issues: []string{private}},
		{name: "worked in both", session: "ses_both_0001", issues: []string{public, private}},
		{name: "worked in the public project alone and ended", session: "ses_ended_0001", issues: []string{public}, ended: true, seen: true},
		{name: "wrote a document of the private project outside its issues", session: "ses_document_0001", issues: []string{public}, projectDocument: private},
		{name: "changed a setting of the private project", session: "ses_setting_0001", issues: []string{public}, projectSetting: private},
	}
	seen, listener := time.Now(), envoytest.New(t)
	for index, agent := range worked {
		if !agent.ended {
			session := envoytest.Live(agent.session, agent.name).SeenAt(seen.Add(time.Duration(index-len(worked)) * time.Second))
			session.MachineID = "example-machine"
			listener.Set(session)
		}
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, agentsPerson, "full", "")
	issues := map[string]string{public: rig.Issue(t, public, "Public work", nil), private: rig.Issue(t, private, "Private work", nil)}
	for _, agent := range worked {
		token := "token-of-" + agent.session
		proved := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		proved.Session, proved.Person = agent.session, agentsPerson
		rig.Broker.Says(token, proved)
		for _, project := range agent.issues {
			apitest.RequireTaken(t, agent.session+"'s comment in "+project,
				rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+issues[project]+"/comments", map[string]any{"body": "Done."}), http.StatusCreated)
		}
		if agent.projectDocument != "" {
			apitest.RequireTaken(t, agent.session+"'s document in "+agent.projectDocument,
				rig.Send(t, token, http.MethodPost, "/api/v1/projects/"+agent.projectDocument+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"}), http.StatusCreated)
		}
		if agent.projectSetting != "" {
			apitest.RequireTaken(t, agent.session+"'s setting of "+agent.projectSetting,
				rig.Send(t, token, http.MethodPut, "/api/v1/projects/"+agent.projectSetting+"/gated-steps", map[string]any{"steps": []string{"spec"}}), http.StatusOK)
		}
	}

	uploads := 0
	requireSeen := func(when, login string, sees func(workedAgent) bool) {
		t.Helper()
		list := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents", nil, login)
		if list.Code != http.StatusOK {
			t.Fatalf("%s, the agents list for %s: %d %s", when, login, list.Code, list.Body)
		}
		var ids []string
		for _, row := range apitest.DecodeBody[[]struct {
			SessionID string `json:"session_id"`
		}](t, list) {
			ids = append(ids, row.SessionID)
		}
		for _, agent := range worked {
			want := sees(agent)
			if got := slices.Contains(ids, agent.session); got != (want && !agent.ended) {
				t.Errorf("%s, %s's list holds the agent that %s: %t, want %t", when, login, agent.name, got, want && !agent.ended)
			}
			uploads++
			name := fmt.Sprintf("shot-%d.png", uploads)
			opened := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+agent.session+"/artifacts", map[string]string{"name": name}, name, "image/png", apitest.PngBytes(name), login)
			status := http.StatusNotFound
			if want {
				status = http.StatusCreated
			}
			if opened.Code != status {
				t.Errorf("%s, %s's upload into the conversation of the agent that %s: %d %s, want %d", when, login, agent.name, opened.Code, opened.Body, status)
			}
		}
	}
	everyone := func(workedAgent) bool { return true }
	requireSeen("with every project public", member, everyone)
	rig.MakePrivate(t)
	requireSeen("with one project private", member, func(agent workedAgent) bool { return agent.seen })
	requireSeen("with one project private", apitest.BrokerTestPerson, everyone)
}
