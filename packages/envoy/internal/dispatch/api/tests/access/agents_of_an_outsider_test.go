//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAFullMemberOutsideAPrivateProjectFindsTheOtherAgents holds the rules for agents to the rows that production has.
// Only tests ever write session_projects_filled, and a rule that waits for its row hides every agent from each full member
// who is not in the first private project. The live view and the history of an agent are read by SessionContentClause.
func TestAFullMemberOutsideAPrivateProjectFindsTheOtherAgents(t *testing.T) {
	t.Parallel()
	const shown, hidden = "agent-of-the-shown-project", "agent-of-the-private-project"
	agents := []string{shown, hidden}
	listener, _ := apitest.NewBroadcastListener(t, `[{"session_id":"`+shown+`"},{"session_id":"`+hidden+`"}]`)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), EnvoyURL: listener.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, fullOutsider, "full", "")
	apitest.SeedExec(t, rig.Database, "an agent of each project", `
		insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		values ($1, $2, true, $5, array[$2]), ($3, $4, true, $5, array[$4])`,
		shown, apitest.BrokerTestProject, hidden, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	rig.MakePrivate(t)
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from session_projects_filled`); rows != 0 {
		t.Fatalf("session_projects_filled has %d rows, so this test cannot tell the two rules apart", rows)
	}

	for _, path := range []string{"/api/v1/agents", "/api/v2/agents"} {
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, fullOutsider)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, answer.Code, answer.Body)
		}
		found := slices.DeleteFunc(slices.Clone(agents), func(agent string) bool { return !strings.Contains(answer.Body.String(), agent) })
		if !slices.Equal(found, []string{shown}) {
			t.Errorf("GET %s names %v, want %s alone: %s", path, found, shown, answer.Body)
		}
	}

	uploads := map[string]int{}
	for _, agent := range []string{shown, hidden, "agent-that-nobody-has"} {
		answer := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+agent+"/artifacts",
			map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("For the agent.\n"), fullOutsider)
		uploads[agent] = answer.Code
	}
	if uploads[shown] != http.StatusCreated || uploads[hidden] != http.StatusNotFound || uploads["agent-that-nobody-has"] != http.StatusNotFound {
		t.Errorf("a file to each agent is answered %v, want 201 for %s and 404 for the hidden agent as for an unknown one", uploads, shown)
	}

	viewer, err := access.Resolve(t.Context(), rig.Database.Pool, model.BrowserActor(fullOutsider))
	if err != nil {
		t.Fatalf("resolve the member: %v", err)
	}
	asked := asCaller(t, rig, model.BrowserActor(fullOutsider))
	const waitsForTheRow = `exists (select from session_projects_filled)`
	for _, rule := range []struct {
		name, clause string
		want         []string
	}{
		{"an agent's name", access.SessionClause("listed.id", "$2"), []string{shown}},
		{"an agent's live view and history", access.SessionContentClause("listed.id", "$2"), []string{shown}},
		{"control: a name by the rule that waits for the row", `session_clause_visible(listed.id, $2::jsonb, ` + waitsForTheRow + `)`, nil},
		{"control: a history by the rule that waits for the row", `session_content_visible(listed.id, $2::jsonb)`, nil},
	} {
		pool, ctx := api.ServerDepsForTest(rig.Served).Store.Pool, asked
		if rule.want == nil {
			pool, ctx = rig.Database.Pool, t.Context()
		}
		var found []string
		if err := pool.QueryRow(ctx, `select array_agg(listed.id order by listed.id) from unnest($1::text[]) listed(id) where `+rule.clause,
			agents, access.VisibilityArgument(viewer)).Scan(&found); err != nil {
			t.Fatalf("%s: %v", rule.name, err)
		}
		if !slices.Equal(found, rule.want) {
			t.Errorf("%s is found for %v, want %v", rule.name, found, rule.want)
		}
	}
}
