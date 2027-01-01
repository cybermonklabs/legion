//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunOnAPersonalTokenReadsWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const other = "OTHER"
	if made := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": other, "name": other}); made.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", other, made.Code, made.Body)
	}
	issues := map[string]string{}
	for _, project := range []string{apitest.BrokerTestProject, other, apitest.PrivateTestProject} {
		issues[project] = rig.Issue(t, project, "An issue of "+project, nil)
	}
	const restricted, full, unlisting = "dave@example.com", "erin@example.com", "frank@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", other)
	testserver.SeedMember(t, rig.Database, rig.Deps, full, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, unlisting, "full", apitest.PrivateTestProject)
	rig.MakePrivate(t)
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}

	for _, of := range []struct {
		name, login string
		lists       []string
		reads       map[string]int
	}{
		{"a restricted member's token that lists one project", restricted, []string{apitest.BrokerTestProject},
			map[string]int{apitest.BrokerTestProject: http.StatusOK, other: http.StatusNotFound}},
		{"a full member's token that lists a private project", full, []string{apitest.PrivateTestProject},
			map[string]int{apitest.PrivateTestProject: http.StatusOK, apitest.BrokerTestProject: http.StatusOK}},
		{"a full member's token that lists none", unlisting, nil,
			map[string]int{apitest.PrivateTestProject: http.StatusNotFound, apitest.BrokerTestProject: http.StatusOK}},
	} {
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": of.name, "scopes": []string{model.ScopePerson}, "projects": of.lists}, of.login)
		apitest.RequireTaken(t, "mint "+of.name, minted, http.StatusCreated)
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
		started := apitest.AgentRequest(t, rig.Handler, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What changed?"}, token)
		apitest.RequireTaken(t, "start a run with "+of.name, started, http.StatusCreated)
		run := apitest.DecodeBody[struct{ ID string }](t, started).ID
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "token-projects"})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim the run of %s: %+v, %v", of.name, claim.Run, err)
		}
		for project, want := range of.reads {
			direct := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issues[project], nil, token)
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
				Arguments: apitest.ReadCall(t, "/api/v2/issues/"+issues[project]),
			})
			if err != nil {
				t.Fatalf("%s reads %s in its run: %v", of.name, project, err)
			}
			if answer.Status != want || direct.Code != want {
				t.Errorf("%s reads %s: %d in its run and %d by itself, want %d", of.name, project, answer.Status, direct.Code, want)
			}
		}
	}
}

func TestAPlanThatClearsAPriorityIsJudgedWithTheParentThatStays(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	hidden := testserver.CreateTestIssue(t, w.Alice, "VAULT", "At once, in a private project")
	seen := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "At once, in a public project")
	apitest.SeedExec(t, w.Db, "give both issues the priority zero", `update issues set priority = 0`)
	apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessAlice)
	token := apitest.MintPersonalToken(t, w.Bob, "", "a token without p0", []string{model.ScopePerson}).Token
	for _, row := range []struct {
		title   string
		parent  *string
		fields  map[string]any
		refused bool
	}{
		{"below a hidden parent, the priority alone", &hidden, map[string]any{"priority": nil}, true},
		{"below a hidden parent, the parent too", &hidden, map[string]any{"priority": nil, "parent": nil}, true},
		{"below a seen parent, the priority alone", &seen, map[string]any{"priority": nil}, true},
		{"below a seen parent, the parent too", &seen, map[string]any{"priority": nil, "parent": nil}, false},
		{"with no parent, the priority alone", nil, map[string]any{"priority": nil}, false},
		{"with no parent, the parent too", nil, map[string]any{"priority": nil, "parent": nil}, false},
	} {
		issue := apitest.CreatedIssue(t, row.title, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.CommandWitnessProject, "title": row.title, "parent": row.parent, "priority": 2, "force": true}, "")).Key
		run, client, err := proposeChange(t, w, token, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, row.fields))
		if err != nil {
			t.Fatalf("%s: propose the plan: %v", row.title, err)
		}
		path := apitest.CommandBarRuns + "/" + run
		read := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, "")
		apitest.RequireTaken(t, "read the plan", read, http.StatusOK)
		plan := apitest.DecodeBody[goingplan.Plan](t, read)
		apitest.RequireTaken(t, "approve the plan", apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
		}, ""), http.StatusOK)
		claimed, step := apitest.ClaimCommandRows(t, client, run, []int{0})
		write := claimed.Rows[0]
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: claimed.ID, LeaseToken: claimed.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &write.PlanRow, Tool: write.Tool, Arguments: write.Arguments})
		refused := answer.Status == http.StatusForbidden && strings.Contains(string(answer.Body), apicode.OAuthScopeRequired.Name())
		if err != nil || refused != row.refused || !row.refused && (answer.Status < 200 || answer.Status >= 300) {
			t.Errorf("%s: the approved row answers %d %s (%v), want it refused for the p0 scope: %t", row.title, answer.Status, answer.Body, err, row.refused)
		}
		apitest.RequireTaken(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state",
			map[string]string{"state": "stopped"}, ""), http.StatusOK)
	}
}
