//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingStepWrite       = "PUT /api/v2/issues/{key}/steps/{id}"
	goingStepCommits     = "PUT /api/v2/issues/{key}/steps/{id}/commit-set"
	goingControllerWrite = "PUT /api/v2/projects/{key}/controller"
	goingAcceptanceEnded = "2026-12-30T09:00:00Z"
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
		Yes:   []string{"instructs", "touch:result"},
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed"},
	}, `{}`)
	asked := time.Now().UTC().Truncate(time.Second)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "record that I accept the work of " + issue + ": passed", Line: "do"})
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 || run.Plan.Rows[0].Class != "call" || !strings.HasPrefix(run.Plan.Rows[0].Says, "Record your acceptance of") || run.Plan.Rows[0].Undoable {
		t.Fatalf("plan = %+v and reply %q; want the acceptance's one row, which has no Undo", run.Plan, w.Replies(t, path))
	}
	call, err := goingapi.ParseCall(run.Plan.Rows[0].Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if ended, _ := time.Parse(time.RFC3339, fmt.Sprint(call.Body["ended_at"])); call.Body["result"] != "passed" || ended.Before(asked) || ended.After(time.Now()) {
		t.Fatalf("the row sends %v before its approval; want result passed and the end at the moment of the request, after %s", call.Body, asked.Format(time.RFC3339))
	}
	w.Approve(t, path)
	return w, issue, path
}

// TestCommandBarGivesAnAcceptanceNoEndButTheMomentOfTheRequest: where the person's words name
// another end than now, the row does not claim now: it leaves the end out and says so.
func TestCommandBarGivesAnAcceptanceNoEndButTheMomentOfTheRequest(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "make alice the assignee", `update issues set assignee = $1 where key = $2`, apitest.CommandWitnessAlice, issue)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:result", "touch:ended_at"},
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed"},
	}, `{}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "record that I accepted the work of " + issue + " yesterday at 17:00: passed", Line: "do"})
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 {
		t.Fatalf("plan = %+v and reply %q; want the acceptance's one row", run.Plan, w.Replies(t, path))
	}
	call, err := goingapi.ParseCall(run.Plan.Rows[0].Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if _, stamped := call.Body["ended_at"]; stamped || !strings.Contains(w.Notes(t, path), "Left out: the end") {
		t.Fatalf("the row sends %v and the run notes %q; want no end, and the end named as left out", call.Body, w.Notes(t, path))
	}
}

func goingAcceptances(t *testing.T, w testserver.CommandWitness, issue string) []model.StepRecord {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue+"/steps", nil, "")
	apitest.RequireCommandStatus(t, "read the steps", res, http.StatusOK)
	return slices.DeleteFunc(apitest.DecodeBody[core.Page[model.StepRecord]](t, res).Items, func(step model.StepRecord) bool { return step.Role != "acceptance" })
}

// TestCommandBarRecordsTheAcceptanceOfTheIssuesAssignee: the assignee asks the bar to record that
// it accepts the issue's work, and after its approval the issue holds that acceptance, with the
// identity the route's declaration fixes and the result the person gave.
func TestCommandBarRecordsTheAcceptanceOfTheIssuesAssignee(t *testing.T) {
	t.Parallel()
	w, issue, path := goingAcceptanceAsked(t, apitest.CommandWitnessAlice)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	made := goingAcceptances(t, w, issue)
	if len(made) != 1 || made[0].Result != "passed" || made[0].Kind != "step" || made[0].Task != "assignee-acceptance" || made[0].EndedAt == nil {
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
		map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed", "ended_at": goingAcceptanceEnded}, ""), http.StatusOK)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "fits:path:id", "touch:end_commit"},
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

// TestCommandBarRecordsNoCommitOverTheOneAnAcceptanceHolds: the commits write sets a commit only
// where the acceptance holds none, so where it holds one already the bar makes no row that would say
// it recorded another, and the acceptance keeps its own.
func TestCommandBarRecordsNoCommitOverTheOneAnAcceptanceHolds(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "make alice the assignee", `update issues set assignee = $1 where key = $2`, apitest.CommandWitnessAlice, issue)
	const run, held, asked = "5b0e3c1d-2f4a-4b6c-8d9e-0a1b2c3d4e5f", "1111111111111111111111111111111111111111", "9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a"
	apitest.RequireCommandStatus(t, "record an acceptance", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+run,
		map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed", "ended_at": goingAcceptanceEnded, "end_commit": held}, ""), http.StatusOK)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "fits:path:id", "touch:end_commit"},
		Picks: map[string]string{"group": "issues", "route": goingStepCommits, "path:key": issue, "path:id": run},
	}, `{"end_commit":"`+asked+`"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "my acceptance of " + issue + " accepts commit " + asked, Line: "do"})
	if ended := w.Settled(t, path); ended.State != "done" || ended.Plan != nil && len(ended.Plan.Rows) != 0 {
		t.Fatalf("the run is %s with the plan %+v; want it done with no row, since the acceptance keeps the commit %s it holds", ended.State, ended.Plan, held)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 1 || made[0].EndCommit == nil || *made[0].EndCommit != held {
		t.Fatalf("the issue holds the acceptances %+v, want run %s with its own end commit %s", made, run, held)
	}
}

// TestCommandBarRecordsNoAcceptanceOfAnotherPersonsIssue: the gate of a step's write admits only
// the issue's assignee, so the row of a person who is not the assignee is refused with the gate's
// code and the issue holds no acceptance.
func TestCommandBarRecordsNoAcceptanceOfAnotherPersonsIssue(t *testing.T) {
	t.Parallel()
	w, issue, path := goingAcceptanceAsked(t, apitest.CommandWitnessBob)
	ended := w.Ends(t, path)
	if len(ended.Plan.Rows) != 1 || ended.Plan.Rows[0].State != "failed" || !strings.Contains(ended.Plan.Rows[0].Reason, "an issue it is the assignee of") {
		t.Fatalf("the run ended %s with %+v, want its one row refused by the gate of the assignee", ended.State, ended.Plan)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 0 {
		t.Fatalf("the issue holds the acceptances %+v, and its assignee is another person", made)
	}
}

// TestCommandBarClearsAProjectsControllerOnlyAfterThePersonApproves: a person who may change a
// project's settings asks the bar to clear its Legion controller; the row says what the clear
// stops, shows the controller's sessions now, a status-only binding's too, and waits for the
// person, and after approval the project holds no controller session.
func TestCommandBarClearsAProjectsControllerOnlyAfterThePersonApproves(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, session, status string }{
		{"a controller session", "controller-session", ""},
		{"a status session alone", "", "status-session"},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			project := apitest.CommandWitnessProject
			testserver.CreateTestIssue(t, w.Alice, project, "Ferry timetable")
			apitest.SeedExec(t, w.Db, "seed a controller", `insert into project_controllers (project_key, session, status_session, written_at)
				values ($1, nullif($2, ''), nullif($3, ''), now())`, project, held.session, held.status)
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
				Yes:   []string{"instructs"},
				Picks: map[string]string{"group": "projects", "route": goingControllerWrite, "path:key": project},
			}, `{}`)
			path := w.Ask(t, going.GoingRunInputForTest{Words: "clear the Legion controller of " + project, Line: "do"})
			run := w.Reaches(t, path, "waiting")
			if len(run.Plan.Rows) != 1 || !strings.Contains(run.Plan.Rows[0].Says, "its writes stop for the whole project") {
				t.Fatalf("plan = %+v and reply %q; want the clear's one row, which says what it stops", run.Plan, w.Replies(t, path))
			}
			if shown := string(run.Plan.Rows[0].Before); !strings.Contains(shown, held.session+held.status) {
				t.Fatalf("the clear's row shows %s of the controller now, want the session it ends, %q", shown, held.session+held.status)
			}
			controller := func() string {
				return apitest.StoredText(t, w.Db, "the controller", `select coalesce(session, '') || coalesce(status_session, '') from project_controllers where project_key = $1`, project)
			}
			if now := controller(); now != held.session+held.status {
				t.Fatalf("before its approval the project's controller is %q", now)
			}
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
			if now := controller(); now != "" {
				t.Fatalf("after the approved clear the project's controller is %q, want none", now)
			}
		})
	}
}
