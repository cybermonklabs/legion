//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestADefinitionNamesAndAsksNoHiddenAgent: an agent of another project wrote the question whose words are defined. Once
// that project is private, a person outside it no longer reads the agent's id in an earlier definition, and a new one asks
// the agent nothing. The controls are the same person before that, and a member of the project after it.
func TestADefinitionNamesAndAsksNoHiddenAgent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw"})
	words := []string{"store"}
	apitest.SeedExec(t, rig.Database, "the project of the question's writer", `insert into projects (key, name, default_assignee) values ('HID', 'Hidden', $1)`, apitest.MentionCarol)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), "alice", "full", "")
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), apitest.MentionCarol, "full", "HID")
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	apitest.SeedExec(t, rig.Database, "place the question's writer", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'HID', true, $2)
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true`, apitest.AskWriter, apitest.MentionCarol)
	apitest.SeedExec(t, rig.Database, "the end of the fill of the stored sessions", `insert into key_fills (table_name, done_at) values ('agent_sessions', now())
		on conflict (table_name) do update set done_at = excluded.done_at`)
	earlier, question := rig.SentSideQuestion(askID)
	if agent := rig.AgentOf(earlier.ID); agent.Session != apitest.AskWriter || agent.Question != question {
		t.Fatalf("while nothing is private alice reads the agent of her definition as %+v, want %s with its question", agent, apitest.AskWriter)
	}

	apitest.AccessWrite(t, rig.Database, "make the writer's project private", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HID'`)
		return err
	})
	if agent := rig.AgentOf(earlier.ID); agent.Session != "" || agent.State != core.DefinitionAgentWaitingForTest || agent.Question != question {
		t.Errorf("alice reads the agent of her earlier definition as %+v, want its question and state without its id", agent)
	}
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/me/definitions", nil, "alice")
	apitest.RequireTaken(t, "list alice's definitions", response, http.StatusOK)
	if listed := apitest.DecodeBody[core.PageForTest[core.DefinitionReadForTest]](t, response).Items; len(listed) != 1 || listed[0].Agent.Session != "" || listed[0].Agent.Question != question {
		t.Errorf("alice's list holds %+v, want her one definition without the agent's id", listed)
	}
	if defined, asked := rig.DefineAsks(map[string]any{"ask_id": askID, "words": words}); asked {
		t.Errorf("a new definition of alice asks the hidden agent: %+v", defined.Agent)
	}

	defined := rig.Define(apitest.MentionCarol, map[string]any{"ask_id": askID, "words": words})
	if frames := rig.DefinitionFrames(defined.ID); defined.Agent.Session != apitest.AskWriter || len(frames) != 1 {
		t.Errorf("a definition of carol, a member of the agent's project, has the agent %+v and sent %d questions, want one to %s", defined.Agent, len(frames), apitest.AskWriter)
	}
}
