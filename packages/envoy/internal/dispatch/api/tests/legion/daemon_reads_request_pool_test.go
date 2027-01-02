//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestLegionReadsAnswerTheSameInEachStateOfRowSecurity reads the handoffs of an issue, the controller and the daemon of a
// project, and a day's changes of design gates and of workflows, for a public project and for a private one, beside a request
// pool: with row security off, with it off and a member limited, and with it on. Each caller gets the same answers in all the
// states in which it can ask, and two callers who see the same projects get the same answers. Who doesn't see a project gets for
// it what a project that doesn't exist answers, and finds nothing of it in the lists of a day. The public issue also holds a
// handoff and a run that the private project's daemon wrote: only who sees that project finds the run, and who wrote the handoff.
// At the end the rows that the routes read are hidden from the role of requests, table by table, and what each route answered
// from them is gone: none of it was read as the owner.
func TestLegionReadsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		public, private     = apitest.BrokerTestProject, apitest.PrivateTestProject
		missing             = "NOSUCH"
		inPublic, inPrivate = "dave@example.com", "carol@example.com"
		ownDaemon           = "the private project's own daemon"
		placedSession       = "a-session-of-the-private-project"
		day                 = "2026-12-07"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, private)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	type seeded struct{ issue, handoff, word, controller, stateURL, plan string }
	projects := map[string]seeded{}
	var planned []string
	for _, project := range []string{public, private} {
		made := seeded{
			issue: rig.Issue(t, project, "An issue of "+project, nil), word: "the-handoff-of-" + project,
			controller: "the-controller-of-" + project, stateURL: "https://legion-" + strings.ToLower(project) + ".invalid", plan: uuid.NewString(),
		}
		made.handoff = apitest.RecordedHandoff(t, rig.Handler, made.issue, "implement", `{"note":"`+made.word+`"}`).ID
		apitest.RequireTaken(t, "name the daemon of "+project,
			rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]any{"state_url": made.stateURL}), http.StatusOK)
		apitest.SeedExec(t, rig.Database, "the controller of "+project, `insert into project_controllers (project_key, session, status_session, written_at, publication_revision)
			values ($1, $2, $2, now(), 1)`, project, made.controller)
		apitest.SeedExec(t, rig.Database, "a change of the design gates of "+made.issue,
			`insert into design_gate_changes (issue, changed_at) values ($1, $2::date + interval '9 hours')`, made.issue, day)
		apitest.PutPlanRecordOK(t, rig.Handler, made.issue, made.plan, map[string]any{
			"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "default",
			"tasks": []map[string]any{{"id": "a", "steps": []string{"implementer", "acceptance:owner"}, "needs": []string{}}},
		})
		planned = append(planned, made.plan)
		projects[project] = made
	}
	apitest.StartRun(t, rig.Handler, public, projects[public].issue, "a", "implementer", 1, 1, apitest.At(0))
	run := apitest.StartRun(t, rig.Handler, public, projects[public].issue, "a", "acceptance", 2, 1, apitest.At(10))
	privateDaemon, err := json.Marshal(apitest.DaemonSessionOf(private))
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedChange(t, rig.Database, "the private project's daemon as the writer of a run", `update workflow_nodes set made_by = $2 where kind = 'step' and id = $1`, run, privateDaemon)
	apitest.SeedChange(t, rig.Database, "the day of the workflow's writes", `update workflow_tuples set at = $2::date + interval '9 hours' where from_id = any($1)`, append(planned, run), day)
	apitest.SeedExec(t, rig.Database, "a handoff of the private project's daemon", `insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1, 'test', 1, '{}', $2, $3)`, projects[public].issue, privateDaemon, placedSession)
	apitest.SeedExec(t, rig.Database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, $2)`, placedSession, private)
	apitest.SeedExec(t, rig.Database, "the mark that the sessions' projects are filled", `insert into session_projects_filled default values on conflict do nothing`)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")

	type caller struct {
		name string
		send func(path string) *httptest.ResponseRecorder
		sees []string
	}
	person := func(name, login string, sees ...string) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}, sees}
	}
	member := person("a member", apitest.BrokerTestPerson, public, private)
	full := []caller{
		member,
		person("a full member who isn't on the list", apitest.UnlistedPerson, public),
		{ownDaemon + ", whose person isn't on the list", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, ownDaemon, http.MethodGet, path, nil)
		}, []string{public, private}},
	}
	limited := []caller{
		person("a limited member of the public project", inPublic, public),
		person("a limited member of the private project", inPrivate, private),
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", public)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", private)
	}

	type route struct {
		path  string
		table string
		holds func(seeded) string
	}
	handoff := func(made seeded) string { return made.handoff }
	word := func(made seeded) string { return made.word }
	stateURL := func(made seeded) string { return made.stateURL }
	ofProject := []route{
		{"/api/v1/issues/{issue}/handoffs", "handoffs", handoff},
		{"/api/v2/issues/{issue}/handoffs", "handoffs", handoff},
		{"/api/v2/issues/{issue}/handoffs?include=body&phase=implement", "handoffs", word},
		{"/api/v1/issues/{issue}/handoffs/bodies?ids={handoff}", "handoffs", word},
		{"/api/v2/issues/{issue}/handoffs/bodies?ids={handoff}", "handoffs", word},
		{"/api/v1/issues/{issue}/handoffs/implement/latest", "handoffs", word},
		{"/api/v2/projects/{project}/controller", "project_controllers", func(made seeded) string { return made.controller }},
		{"/api/v1/projects/{project}/legion/daemon", "legion_settings", stateURL},
		{"/api/v2/projects/{project}/legion/daemon", "legion_settings", stateURL},
	}
	ofDay := []route{
		{"/api/v2/design-gate-changes?day=" + day, "design_gate_changes", func(made seeded) string { return `"` + made.issue + `"` }},
		{"/api/v2/workflow-changes?day=" + day, "workflow_nodes", func(made seeded) string { return made.plan }},
	}
	at := func(path, project, issue string) string {
		return strings.NewReplacer("{project}", project, "{issue}", issue, "{handoff}", projects[public].handoff).Replace(path)
	}
	of := func(path, project string) string {
		return at(strings.ReplaceAll(path, "{handoff}", projects[project].handoff), project, projects[project].issue)
	}
	first := map[string]string{}
	requireSame := func(who string, caller caller, path string, answer *httptest.ResponseRecorder) string {
		t.Helper()
		body := answer.Body.String()
		if answer.Code != http.StatusOK {
			t.Errorf("%s reads %s: %d %s, want 200", who, path, answer.Code, body)
		}
		read := strings.Join(caller.sees, " ") + " " + path
		if before, known := first[read]; known && body != before {
			t.Errorf("%s reads %s: %s, want what everybody who sees the same projects gets, %s", who, path, body, before)
		} else if !known {
			first[read] = body
		}
		return body
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		for _, route := range ofProject {
			state.RequireRole(t, route.path, func() {
				for _, caller := range callers {
					who := "while " + state.Name + ", " + caller.name
					for _, project := range []string{public, private} {
						path, made := of(route.path, project), projects[project]
						answer := caller.send(path)
						if slices.Contains(caller.sees, project) {
							if body := requireSame(who, caller, path, answer); !strings.Contains(body, route.holds(made)) {
								t.Errorf("%s reads %s: %s, want %s in it", who, path, body, route.holds(made))
							}
							continue
						}
						gone := caller.send(at(strings.ReplaceAll(route.path, "{handoff}", made.handoff), missing, missing+"-1"))
						if gone.Code != http.StatusNotFound {
							t.Errorf("%s reads %s of a project that doesn't exist: %d %s, want 404", who, route.path, gone.Code, gone.Body)
						}
						if got := strings.NewReplacer(made.issue, missing+"-1", project, missing).Replace(answer.Body.String()); answer.Code != gone.Code || got != gone.Body.String() {
							t.Errorf("%s reads %s: %d %s, want what a project that doesn't exist answers, %d %s", who, path, answer.Code, answer.Body, gone.Code, gone.Body)
						}
					}
				}
			})
		}
		for _, route := range ofDay {
			state.RequireRole(t, route.path, func() {
				for _, caller := range callers {
					who := "while " + state.Name + ", " + caller.name
					body := requireSame(who, caller, route.path, caller.send(route.path))
					for project, made := range projects {
						if sees := slices.Contains(caller.sees, project); strings.Contains(body, route.holds(made)) != sees {
							t.Errorf("%s reads %s: %s, want %s in it: %t", who, route.path, body, route.holds(made), sees)
						}
					}
				}
			})
		}
	})
	for _, writer := range []struct{ path, text string }{
		{of("/api/v1/issues/{issue}/handoffs", public), "legion-daemon:" + private},
		{of("/api/v2/issues/{issue}/handoffs", public), "legion-daemon:" + private},
		{of("/api/v1/issues/{issue}/handoffs", public), placedSession},
		{of("/api/v2/issues/{issue}/handoffs", public), placedSession},
		{"/api/v2/workflow-changes?day=" + day, run},
	} {
		if inside, outside := first[public+" "+private+" "+writer.path], first[public+" "+writer.path]; !strings.Contains(inside, writer.text) || strings.Contains(outside, writer.text) {
			t.Errorf("%s has to name %s to who sees the private project, %s, and to nobody else, %s", writer.path, writer.text, inside, outside)
		}
	}

	routes := slices.Concat(ofProject, ofDay)
	for _, table := range []string{"handoffs", "project_controllers", "legion_settings", "design_gate_changes", "workflow_nodes"} {
		storetest.HideFromRequests(t, rig.Database, table, "true")
		for _, route := range routes {
			if answer := member.send(of(route.path, public)); route.table == table && strings.Contains(answer.Body.String(), route.holds(projects[public])) {
				t.Errorf("with the rows of %s hidden from the role of requests, a member reads %s: %d %s, want nothing of them", table, route.path, answer.Code, answer.Body)
			}
		}
	}
	storetest.HideFromRequests(t, rig.Database, "issues", "true")
	storetest.HideFromRequests(t, rig.Database, "projects", "true")
	for _, route := range ofProject {
		if answer := member.send(of(route.path, public)); answer.Code != http.StatusNotFound {
			t.Errorf("with the issues and the projects hidden from the role of requests, a member reads %s: %d %s, want 404", route.path, answer.Code, answer.Body)
		}
	}
}
