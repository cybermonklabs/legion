//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnOutsiderFollowsOnlyTheAgentsThatTheyMaySee(t *testing.T) {
	t.Parallel()
	const hidden, visible = "01a0e090-4848-7473-acc5-0000000000dd", "01a0e090-4848-7473-acc5-0000000000ee"
	const said = `{"kind":"message","text":"what the agent says"}`
	source := agentstream.NewMemory()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{AgentStream: source})
	for _, login := range []string{"bob", "dave"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	for agent, project := range map[string]string{hidden: apitest.PrivateTestProject, visible: apitest.BrokerTestProject} {
		apitest.SeedExec(t, rig.Database, "place the agent in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, project)
		apitest.SeedExec(t, rig.Database, "tie the agent to dave", `insert into session_owners (session_id, login) values ($1, 'dave')`, agent)
		source.SetReplay(agent, agentstream.Frame(said))
		source.SetHistory(agent, "cursor", agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":"history","session_id":%q,"frames":[%s]}`, agent, said)))
	}
	apitest.SeedFilledSessionPairs(t, rig.Database)
	rig.MakePrivate(t)
	client := serveSockets(t, rig)(apitest.AsUser("bob"))
	for _, tc := range []struct {
		name, agent, responder string
		history                int
	}{
		{"visible", visible, responding, http.StatusOK},
		{"hidden", hidden, noResponder, http.StatusConflict},
	} {
		client.SubscribeAgent(t, tc.name, tc.agent)
		if got := client.AgentFrame(t, tc.name, api.AgentEventResponderForTest); got != tc.responder {
			t.Fatalf("the live view of the %s agent opened with %s, want %s", tc.name, got, tc.responder)
		}
		if tc.responder == responding {
			if got := client.AgentFrame(t, tc.name, api.AgentEventReplayForTest); got != said {
				t.Errorf("the replay of the %s agent = %s, want %s", tc.name, got, said)
			}
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			path := version + "/agents/" + tc.agent + "/stream/history?before=cursor"
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob"); response.Code != tc.history {
				t.Errorf("GET %s of the %s agent = %d %s, want %d", path, tc.name, response.Code, response.Body, tc.history)
			}
		}
	}
	if watches := source.Watches(hidden); watches != 0 {
		t.Errorf("%d watches reached the hidden agent, want none", watches)
	}
}
