//go:build testhooks

package access_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestTheReferencesOfAQuestionShowTheFollowersThatItsReaderFinds: the followed_by links of a question are its list of
// followers. A reader outside a private project misses the agent of that project and the follow that a known agent wrote
// for that project's work. A follow that started so, and that the agent then wrote again in the open, starts there.
//
// Control: answer the stored links.
func TestTheReferencesOfAQuestionShowTheFollowersThatItsReaderFinds(t *testing.T) {
	t.Parallel()
	const inside, outside = apitest.BrokerTestPerson, "bob"
	const known, again = "agent-that-everybody-knows", "agent-that-came-back"
	rig := newAgentAuthorRig(t)
	for agent, project := range map[string]string{
		known: apitest.BrokerTestProject, again: apitest.BrokerTestProject, agentOfTwo: apitest.BrokerTestProject,
		agentOfHidden: apitest.PrivateTestProject,
	} {
		apitest.PlaceSession(t, rig.Database, agent, project, inside)
	}
	ask := testserver.IdOf(t, "question", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "Which way does it go?", "options": []map[string]string{{"label": "Left"}, {"label": "Right"}},
	}))
	comment := func(agent, project string) {
		t.Helper()
		testserver.CreatedID(t, rig.Send(t, rig.token(agent, inside, project), http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": "I take part.", "ask_id": ask, "actor": map[string]any{"kind": "session", "id": agent}}))
	}
	follow := func(agent string) {
		t.Helper()
		apitest.RequireTaken(t, "make "+agent+" follow the question",
			rig.AsPerson(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+agent, nil), http.StatusNoContent)
	}
	comment(again, apitest.PrivateTestProject)
	follow(known)
	comment(again, apitest.BrokerTestProject)
	comment(agentOfTwo, apitest.PrivateTestProject)
	follow(agentOfHidden)

	from := "?from=" + url.QueryEscape("dispatch://"+rig.issue+"/ask/"+ask) + "&kind=followed_by"
	ids := func(edges []core.GraphEdgeRead) (agents []string) {
		for _, edge := range edges {
			agents = append(agents, edge.Node.ID)
		}
		return agents
	}
	require := func(when, login string, want ...string) {
		t.Helper()
		read := func(path string) []byte {
			t.Helper()
			response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login})
			apitest.RequireTaken(t, when+", "+login+" reads "+path, response, http.StatusOK)
			return response.Body.Bytes()
		}
		whole := apitest.DecodeAnswer[core.GraphReferencesRead](t, read("/api/v1/references"+from))
		if got := ids(whole.Edges); !slices.Equal(got, want) {
			t.Errorf("%s, %s reads the followers %v, want %v", when, login, got, want)
		}
		page := apitest.DecodeAnswer[core.Page[core.GraphEdgeRead]](t, read("/api/v2/references"+from+"&limit=1&offset=1"))
		if got := ids(page.Items); !slices.Equal(got, want[1:2]) || page.Total != len(want) {
			t.Errorf("%s, %s reads the second page %v of %d, want %v of %d", when, login, got, page.Total, want[1:2], len(want))
		}
	}
	everyone := []string{agentOfHidden, agentOfTwo, known, again}
	for _, login := range []string{inside, outside} {
		require("while everything is public", login, everyone...)
	}
	rig.MakePrivate(t)
	require("once the project is private", inside, everyone...)
	require("once the project is private", outside, again, known)
}
