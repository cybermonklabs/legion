//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

// TestAnAnswerAboutAnEndedSessionIsWithheldFromAPersonWhoLostItsProject: a read of a session keeps
// the projects Dispatch placed it in then as sources of the answer. Once the session ends, and once
// Dispatch holds no record of it at all, the answer stays shown while the person sees each of those
// projects and is withheld once they lose one.
func TestAnAnswerAboutAnEndedSessionIsWithheldFromAPersonWhoLostItsProject(t *testing.T) {
	t.Parallel()
	const session = "ses_rekeys_the_harbour"
	for _, tc := range []struct {
		name, project              string
		private, hidden, forgotten bool
	}{
		{"listed for a project that was private then", "VAULT", true, true, false},
		{"listed for a project that was public then", "VAULT", false, true, false},
		{"listed for a project the person still sees", apitest.CommandWitnessProject, false, false, false},
		{"no longer held, of a project that was private then", "VAULT", true, true, true},
		{"no longer held, of a project that was public then", "VAULT", false, true, true},
		{"no longer held, of a project the person still sees", apitest.CommandWitnessProject, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
			apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
			bobInVault := "/api/v2/projects/VAULT/access/persons/" + apitest.CommandWitnessBob
			if tc.private {
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
				apitest.RequireCommandStatus(t, "let bob see VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodPut, bobInVault, nil, ""), http.StatusOK)
			}
			apitest.SeedExec(t, w.Db, "list the session", `insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 minute')
				on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session, tc.project)
			apitest.SeedExec(t, w.Db, "pair the session with its project", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, tc.project)
			var listener *going.AgentListener
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(_ *goingagent.Agent, a *going.AgentListener) { listener = a })
			reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
			var sources going.GoingSourceListForTest
			before, err := api.ServerViewerOfForTest(w.Server, t.Context(), reader)
			if err != nil {
				t.Fatal(err)
			}
			if err := going.AgentListenerRecordReadForTest(listener, t.Context(), &sources, reader, before, "/api/v2/agents",
				agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(`{"items":[{"session_id":"` + session + `","title":"Rekey the harbour"}],"total":1}`)}); err != nil {
				t.Fatal(err)
			}
			withheld := func() bool {
				t.Helper()
				lost, err := api.ServerHiddenSourcesForTest(w.Server, t.Context(), reader, going.GoingSourceListAllForTest(&sources))
				if err != nil {
					t.Fatal(err)
				}
				return len(lost) != 0
			}
			if withheld() {
				t.Fatal("an answer about a session bob sees is withheld from him while it runs")
			}
			apitest.SeedExec(t, w.Db, "end the session", `update route_roster set sessions = '[]'::jsonb`)
			if tc.forgotten {
				apitest.SeedExec(t, w.Db, "forget the session's pairs", `delete from session_projects where session_id = $1`, session)
				apitest.SeedExec(t, w.Db, "forget the private projects it reached", `delete from session_reached_projects where session_id = $1`, session)
				var held bool
				if err := w.Db.Pool.QueryRow(t.Context(), `select exists (`+access.SessionProjectsSQL("array[$1::text]")+`)`, session).Scan(&held); err != nil || held {
					t.Fatalf("control: Dispatch still places the forgotten session in a project: %t, %v", held, err)
				}
			}
			if withheld() {
				t.Error("an answer about a session that ended is withheld from bob, who lost nothing")
			}
			if tc.private {
				apitest.RequireCommandStatus(t, "take VAULT from bob", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, bobInVault, nil, ""), http.StatusOK)
			} else {
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			}
			if withheld() != tc.hidden {
				t.Errorf("after bob lost VAULT the answer about the ended session of %s is withheld: %t, want %t", tc.project, !tc.hidden, tc.hidden)
			}
		})
	}
}

// TestARunJudgesASessionByTheRuleOfTheAgentRoutes: Dispatch places a session in a project by what it
// recorded itself, and the listener's list of projects counts for nothing. The rows a run reads and
// the sources of its answer take that one rule, so a run hides a session from its person exactly
// where the agent routes hide it. For a full member they hide the session in a private project he
// does not see; a restricted member sees somebody else's agent by its id, its kind and its person
// alone and reads no agent route, so they hide both sessions from him.
func TestARunJudgesASessionByTheRuleOfTheAgentRoutes(t *testing.T) {
	t.Parallel()
	const listed, placed = "ses-listed-vault", "ses-placed-vault"
	for _, kind := range []string{"full", "restricted"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessBob, kind, apitest.CommandWitnessProject)
			apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
			apitest.SeedExec(t, w.Db, "place both sessions in the ferry project and one of them in VAULT",
				`insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3), ($2, 'VAULT')`, listed, placed, apitest.CommandWitnessProject)
			apitest.SeedExec(t, w.Db, "start the listener", `insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, '[]'::jsonb, now(), now() + interval '1 hour')
				on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at`)
			apitest.SeedExec(t, w.Db, "let the listener's list name VAULT for the other session", `insert into route_roster_session_projects (id, projects)
				values (true, jsonb_build_object($1::text, jsonb_build_array('VAULT'))) on conflict (id) do update set projects = excluded.projects`, listed)
			reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
			viewer, err := api.ServerViewerOfForTest(w.Server, t.Context(), reader)
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range []string{listed, placed} {
				outOfSight, err := sessionanswers.OutOfSight(t.Context(), w.Db.Pool, viewer, session)
				if err != nil {
					t.Fatal(err)
				}
				if want := session == placed || kind == "restricted"; outOfSight != want {
					t.Fatalf("control: Dispatch places %s out of bob's sight: %t, want %t", session, outOfSight, want)
				}
				path := "/api/v2/agents/" + session + "/artifacts"
				own := apitest.DispatchRequest(t, w.Bob, http.MethodGet, path, nil, "")
				refused := own.Code == http.StatusForbidden && strings.Contains(own.Body.String(), `"code":"RESTRICTED_MEMBER"`)
				if refused != (kind == "restricted") || !refused && own.Code != http.StatusOK {
					t.Fatalf("control: bob reads %s himself as %d %s", path, own.Code, own.Body.String())
				}
				hidden := outOfSight || refused
				listener, run := w.PlannerLease(t, w.Bob, "what did "+session+" make")
				answer, refusal := going.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 1, Call: 1,
					Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, path)})
				if refusal != nil {
					t.Fatalf("read %s: %v", path, refusal)
				}
				want := http.StatusOK
				switch {
				case refused:
					want = http.StatusForbidden
				case hidden:
					want = http.StatusNotFound
				}
				if answer.Status != want {
					t.Errorf("bob's run reads %s as %d %s, want %d, where the agent routes hide the session: %t", path, answer.Status, answer.Body, want, hidden)
				}
				var sources going.GoingSourceListForTest
				if err := going.AgentListenerRecordReadForTest(listener, t.Context(), &sources, reader, viewer, "/api/v2/agents",
					agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(`{"items":[{"session_id":"` + session + `","title":"Rekey the harbour"}],"total":1}`)}); err != nil {
					t.Fatal(err)
				}
				lost, err := api.ServerHiddenSourcesForTest(w.Server, t.Context(), reader, going.GoingSourceListAllForTest(&sources))
				if err != nil {
					t.Fatal(err)
				}
				if withheld := len(lost) != 0; withheld != hidden {
					t.Errorf("an answer of bob's run about %s is withheld: %t %v, where the agent routes hide the session: %t", session, withheld, lost, hidden)
				}
			}
		})
	}
}
