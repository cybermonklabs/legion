//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	goingStepWrite       = "PUT /api/v2/issues/{key}/steps/{id}"
	goingStepCommits     = "PUT /api/v2/issues/{key}/steps/{id}/commit-set"
	goingControllerWrite = "PUT /api/v2/projects/{key}/controller"
)

// TestTheGoingCatalogueOffersTheWritesAPersonsOwnSignInMayCall: the gate of a step's write and of
// its commits lets the issue's assignee record an acceptance, and the gate of a project's
// controller lets a person who may change the project's settings clear it, so the catalogue offers
// all three: each waits for the person, an acceptance under a new id with its identity fixed, and
// the controller's write only as the clear.
func TestTheGoingCatalogueOffersTheWritesAPersonsOwnSignInMayCall(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for name, own := range map[string]goingapi.Own{goingStepWrite: goingapi.OwnApproval, goingStepCommits: goingapi.OwnApproval, goingControllerWrite: goingapi.OwnAccess} {
		if left := slices.IndexFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return out.Name == name }); left >= 0 {
			t.Errorf("the catalogue leaves out %s as %q, and a person's own sign-in may call it", name, catalogue.LeftOut()[left].Reason)
			continue
		}
		operation, offered := catalogue.Named(name)
		if !offered || !operation.Writes() || operation.Own != own || operation.Waits() == "" {
			t.Errorf("the catalogue offers %s %t, writing %t as %q, waiting %q; want a write that is %q and waits for the person",
				name, offered, operation.Writes(), operation.Own, operation.Waits(), own)
		}
	}
	for _, name := range []string{goingStepWrite, goingStepCommits} {
		operation, _ := catalogue.Named(name)
		if operation.Picks["role"] != "acceptance" || operation.Picks["kind"] != "step" {
			t.Errorf("%s fixes %v, want the role and kind of an acceptance", name, operation.Picks)
		}
	}
	if step, _ := catalogue.Named(goingStepWrite); step.New != "id" {
		t.Errorf("%s fills %q with a new id, want {id}", goingStepWrite, step.New)
	}
	clear, _ := catalogue.Named(goingControllerWrite)
	if session, fixed := clear.Picks["session"]; !fixed || session != nil {
		t.Errorf("%s fixes %v, want the session null of a clear", goingControllerWrite, clear.Picks)
	}
}

func goingAcceptanceAsked(t *testing.T, assignee string) (testserver.CommandWitness, string, string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "make "+assignee+" the assignee", `update issues set assignee = $1 where key = $2`, assignee, issue)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs"},
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed"},
	}, `{}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "record that I accept the work of " + issue + ": passed", Line: "do"})
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 || run.Plan.Rows[0].Class != "call" || !strings.HasPrefix(run.Plan.Rows[0].Says, "Record your acceptance of") || run.Plan.Rows[0].Undoable {
		t.Fatalf("plan = %+v and reply %q; want the acceptance's one row, which has no Undo", run.Plan, w.Replies(t, path))
	}
	w.Approve(t, path)
	return w, issue, path
}

func goingAcceptances(t *testing.T, w testserver.CommandWitness, issue string) []report.StepRecord {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue+"/steps", nil, "")
	apitest.RequireCommandStatus(t, "read the steps", res, http.StatusOK)
	return slices.DeleteFunc(apitest.DecodeBody[core.Page[report.StepRecord]](t, res).Items, func(step report.StepRecord) bool { return step.Role != "acceptance" })
}

// TestCommandBarRecordsTheAcceptanceOfTheIssuesAssignee: the assignee asks the bar to record that
// it accepts the issue's work, and after its approval the issue holds that acceptance, with the
// identity the route's declaration fixes and the result the person gave.
func TestCommandBarRecordsTheAcceptanceOfTheIssuesAssignee(t *testing.T) {
	t.Parallel()
	w, issue, path := goingAcceptanceAsked(t, apitest.CommandWitnessAlice)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	made := goingAcceptances(t, w, issue)
	if len(made) != 1 || made[0].Result != "passed" || made[0].Kind != "step" || made[0].Task != "assignee-acceptance" {
		t.Fatalf("the issue holds the acceptances %+v, want the one passed acceptance the plan recorded", made)
	}
}

// TestCommandBarRecordsTheCommitsOfTheAssigneesAcceptance: the assignee asks the bar to record the
// commit its acceptance accepts; the bar finds the run in the issue's list of step runs, and after
// approval the run holds that commit.
func TestCommandBarRecordsTheCommitsOfTheAssigneesAcceptance(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "make alice the assignee", `update issues set assignee = $1 where key = $2`, apitest.CommandWitnessAlice, issue)
	const run, commit = "5b0e3c1d-2f4a-4b6c-8d9e-0a1b2c3d4e5f", "9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a"
	apitest.RequireCommandStatus(t, "record an acceptance", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+run,
		map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed"}, ""), http.StatusOK)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:end_commit"},
		Picks: map[string]string{"group": "issues", "route": goingStepCommits, "path:key": issue, "path:id": run},
	}, `{"end_commit":"`+commit+`"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "my acceptance of " + issue + " accepts commit " + commit, Line: "do"})
	if plan := w.Reaches(t, path, "waiting").Plan; len(plan.Rows) != 1 || !strings.HasPrefix(plan.Rows[0].Says, "Record the commits of your acceptance") {
		t.Fatalf("plan = %+v and reply %q; want the one row of the acceptance's commits", plan, w.Replies(t, path))
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	made := goingAcceptances(t, w, issue)
	if len(made) != 1 || made[0].ID != run || made[0].EndCommit == nil || *made[0].EndCommit != commit {
		t.Fatalf("the issue holds the acceptances %+v, want run %s with the end commit %s", made, run, commit)
	}
}

// TestCommandBarRecordsNoAcceptanceOfAnotherPersonsIssue: the gate of a step's write admits only
// the issue's assignee, so the row of a person who is not the assignee is refused with the gate's
// code and the issue holds no acceptance.
func TestCommandBarRecordsNoAcceptanceOfAnotherPersonsIssue(t *testing.T) {
	t.Parallel()
	w, issue, path := goingAcceptanceAsked(t, apitest.CommandWitnessBob)
	ended := w.Ends(t, path)
	if len(ended.Plan.Rows) != 1 || ended.Plan.Rows[0].State != "failed" || !strings.Contains(ended.Plan.Rows[0].Reason, "acceptance") {
		t.Fatalf("the run ended %s with %+v, want its one row refused by the gate of the assignee", ended.State, ended.Plan)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 0 {
		t.Fatalf("the issue holds the acceptances %+v, and its assignee is another person", made)
	}
}

// TestCommandBarClearsAProjectsControllerOnlyAfterThePersonApproves: a person who may change a
// project's settings asks the bar to clear its Legion controller; the row says what the clear
// stops and waits for the person, and after approval the project holds no controller session.
func TestCommandBarClearsAProjectsControllerOnlyAfterThePersonApproves(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	project := apitest.CommandWitnessProject
	apitest.SeedExec(t, w.Db, "seed a controller", `insert into project_controllers (project_key, session, written_at) values ($1, 'controller-session', now())`, project)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs"},
		Picks: map[string]string{"group": "projects", "route": goingControllerWrite, "path:key": project},
	}, `{}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "clear the Legion controller of " + project, Line: "do"})
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 || !strings.Contains(run.Plan.Rows[0].Says, "its writes stop for the whole project") {
		t.Fatalf("plan = %+v and reply %q; want the clear's one row, which says what it stops", run.Plan, w.Replies(t, path))
	}
	controller := func() string {
		return apitest.StoredText(t, w.Db, "the controller", `select coalesce(session, 'none') from project_controllers where project_key = $1`, project)
	}
	if held := controller(); held != "controller-session" {
		t.Fatalf("before its approval the project's controller is %q", held)
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	if held := controller(); held != "none" {
		t.Fatalf("after the approved clear the project's controller is %q, want none", held)
	}
}
