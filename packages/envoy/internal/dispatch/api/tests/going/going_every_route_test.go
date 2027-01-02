//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	goingStepWrite       = "PUT /api/v2/issues/{key}/steps/{id}"
	goingStepCommits     = "PUT /api/v2/issues/{key}/steps/{id}/commit-set"
	goingControllerWrite = "PUT /api/v2/projects/{key}/controller"
	goingAcceptanceEnded = "2026-12-30T09:00:00Z"
	goingAcceptanceRun   = "5b0e3c1d-2f4a-4b6c-8d9e-0a1b2c3d4e5f"
	goingAcceptedCommit  = "9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a"
	goingPullRepo        = "acme/widgets"
	goingPullNumber      = 70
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

func goingAssignedIssue(t *testing.T, assignee string) (testserver.CommandWitness, string) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.SeedExec(t, w.Db, "make "+assignee+" the assignee", `update issues set assignee = $1 where key = $2`, assignee, issue)
	return w, issue
}

func goingAcceptanceAsk(t *testing.T, w testserver.CommandWitness, issue, words string, touches ...string) string {
	t.Helper()
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   append([]string{"instructs"}, touches...),
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed"},
	}, `{}`)
	return w.Ask(t, going.GoingRunInputForTest{Words: words, Line: "do"})
}

func goingAcceptanceAsked(t *testing.T, assignee string) (testserver.CommandWitness, string, string) {
	t.Helper()
	w, issue := goingAssignedIssue(t, assignee)
	asked := time.Now().UTC().Truncate(time.Second)
	path := goingAcceptanceAsk(t, w, issue, "record that I accept the work of "+issue+": passed", "touch:result")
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
// another end than now, the bar neither claims now nor offers a result with no end, which the route
// refuses: it makes no row and asks.
func TestCommandBarGivesAnAcceptanceNoEndButTheMomentOfTheRequest(t *testing.T) {
	t.Parallel()
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	path := goingAcceptanceAsk(t, w, issue, "record that I accepted the work of "+issue+" yesterday at 17:00: passed", "touch:result", "touch:ended_at")
	ended := w.Settled(t, path)
	if asked := w.Replies(t, path); ended.Plan != nil && len(ended.Plan.Rows) != 0 || !strings.Contains(asked, "I can only record the moment you ask as its end") {
		t.Fatalf("the run is %s with the plan %+v and says %q; want no row and a question about the end", ended.State, ended.Plan, asked)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 0 {
		t.Fatalf("the issue holds the acceptances %+v, want none", made)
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

func goingRecordedAcceptance(t *testing.T, w testserver.CommandWitness, issue, endCommit string) {
	t.Helper()
	body := map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed", "ended_at": goingAcceptanceEnded}
	if endCommit != "" {
		body["end_commit"] = endCommit
	}
	apitest.RequireCommandStatus(t, "record an acceptance", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+goingAcceptanceRun, body, ""), http.StatusOK)
}

func goingCommitsAsked(t *testing.T, w testserver.CommandWitness, issue string) string {
	t.Helper()
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "fits:path:id", "touch:end_commit"},
		Picks: map[string]string{"group": "issues", "route": goingStepCommits, "path:key": issue, "path:id": goingAcceptanceRun},
	}, `{"end_commit":"`+goingAcceptedCommit+`"}`)
	return w.Ask(t, going.GoingRunInputForTest{Words: "my acceptance of " + issue + " accepts commit " + goingAcceptedCommit, Line: "do"})
}

// TestCommandBarRecordsTheCommitsOfTheAssigneesAcceptance: the assignee asks the bar to record the
// commit its acceptance accepts; the bar finds the run in the issue's list of step runs, and after
// approval the run holds that commit.
func TestCommandBarRecordsTheCommitsOfTheAssigneesAcceptance(t *testing.T) {
	t.Parallel()
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingRecordedAcceptance(t, w, issue, "")
	path := goingCommitsAsked(t, w, issue)
	if plan := w.Reaches(t, path, "waiting").Plan; len(plan.Rows) != 1 || !strings.HasPrefix(plan.Rows[0].Says, "Record the commits of your acceptance") {
		t.Fatalf("plan = %+v and reply %q; want the one row of the acceptance's commits", plan, w.Replies(t, path))
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	made := goingAcceptances(t, w, issue)
	if len(made) != 1 || made[0].ID != goingAcceptanceRun || made[0].EndCommit == nil || *made[0].EndCommit != goingAcceptedCommit {
		t.Fatalf("the issue holds the acceptances %+v, want run %s with the end commit %s", made, goingAcceptanceRun, goingAcceptedCommit)
	}
}

// TestCommandBarRecordsNoCommitOverTheOneAnAcceptanceHolds: the commits write sets a commit only
// where the acceptance holds none, so where it holds one already the bar makes no row that would say
// it recorded another, and the acceptance keeps its own.
func TestCommandBarRecordsNoCommitOverTheOneAnAcceptanceHolds(t *testing.T) {
	t.Parallel()
	const held = "1111111111111111111111111111111111111111"
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingRecordedAcceptance(t, w, issue, held)
	path := goingCommitsAsked(t, w, issue)
	if ended := w.Settled(t, path); ended.State != "done" || ended.Plan != nil && len(ended.Plan.Rows) != 0 {
		t.Fatalf("the run is %s with the plan %+v; want it done with no row, since the acceptance keeps the commit %s it holds", ended.State, ended.Plan, held)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 1 || made[0].EndCommit == nil || *made[0].EndCommit != held {
		t.Fatalf("the issue holds the acceptances %+v, want run %s with its own end commit %s", made, goingAcceptanceRun, held)
	}
}

// TestCommandBarRecordsNoAcceptanceOfAnotherPersonsIssue: the gate of a step's write admits only
// the issue's assignee, so the row of a person who is not the assignee is refused with the gate's
// reason and the issue holds no acceptance.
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
			apitest.CreateTestProject(t, w.Alice, project)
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

// TestReviewAnAcceptanceFromTheBarLeavesThePullRequestAccepted: the merge gate counts only the
// person's newest acceptance of a pull request, and only with a result of passed and a commit. An
// acceptance of a pull request Dispatch knows no head of, asked in the bar, writes no passed
// acceptance without a commit over the one that counts.
func TestReviewAnAcceptanceFromTheBarLeavesThePullRequestAccepted(t *testing.T) {
	t.Parallel()
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	accepted := func(when string) bool {
		t.Helper()
		step, found, err := workflowstore.AcceptanceForPR(t.Context(), w.Db.Pool, issue, "acme/widgets", 70, "feature/x")
		if err != nil {
			t.Fatal(err)
		}
		commit, passed := workflowstore.AcceptedCommit(step)
		t.Logf("%s: found %t, record %s, result %q, commit %q, accepted %t", when, found, step.ID, step.Result, commit, passed)
		return found && passed
	}
	body := map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed",
		"ended_at": goingAcceptanceEnded, "repo": "acme/widgets", "pull_request": 70, "end_commit": goingAcceptedCommit}
	apitest.RequireCommandStatus(t, "record an acceptance", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+goingAcceptanceRun, body, ""), http.StatusOK)
	if !accepted("before the bar") {
		t.Fatal("control: the acceptance that names its commit does not count")
	}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:result", "touch:repo", "touch:pull_request"},
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed", "value:pull_request": "70"},
	}, `{"repo":"acme/widgets"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "record that I accept pull request 70 of acme/widgets on " + issue + ": passed", Line: "do"})
	run := w.Settled(t, path)
	t.Logf("the run is %s and says %q", run.State, w.Replies(t, path))
	if run.State == "waiting" {
		for _, row := range run.Plan.Rows {
			t.Logf("row: %q %s also %q", row.Says, row.Arguments, row.Also)
		}
		w.Approve(t, path)
		w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	}
	if !accepted("after the bar") {
		t.Fatal("after the person accepted the pull request again in the bar, the merge gate no longer counts it as accepted")
	}
}

func goingCreditedPull(t *testing.T, w testserver.CommandWitness, issue, repo string, head string) {
	t.Helper()
	apitest.WritePullRequestHeads(t, w.Db, apitest.PullRequestHead{Repo: repo, Number: goingPullNumber, State: "open", Issue: issue})
	apitest.SeedExec(t, w.Db, "give "+repo+" its head", `update pull_request_heads set head_sha = $1 where repo = $2 and number = $3`, head, repo, goingPullNumber)
}

func goingPullAcceptanceAsk(t *testing.T, w testserver.CommandWitness, issue, repo, result, commit string) string {
	t.Helper()
	yes := []string{"instructs", "touch:result", "touch:repo", "touch:pull_request"}
	written := map[string]any{"repo": repo}
	if commit != "" {
		yes, written["end_commit"] = append(yes, "touch:end_commit"), commit
	}
	writer, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   yes,
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": result, "value:pull_request": fmt.Sprint(goingPullNumber)},
	}, string(writer))
	return w.Ask(t, going.GoingRunInputForTest{Words: fmt.Sprintf("record that I accept pull request %d of %s on %s: %s", goingPullNumber, repo, issue, result), Line: "do"})
}

func goingPullAccepted(t *testing.T, w testserver.CommandWitness, issue, repo string) (string, bool) {
	t.Helper()
	step, found, err := workflowstore.AcceptanceForPR(t.Context(), w.Db.Pool, issue, repo, goingPullNumber, "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	commit, passed := workflowstore.AcceptedCommit(step)
	return commit, found && passed
}

// TestCommandBarAcceptsAPullRequestAtTheHeadDispatchKnows: the person accepts a pull request of
// the issue and names no commit, so the bar fills the head Dispatch knows. The row names the pull
// request with the short commit and none of the values the route fixes, and once approved the
// merge gate counts the acceptance at that head.
func TestCommandBarAcceptsAPullRequestAtTheHeadDispatchKnows(t *testing.T) {
	t.Parallel()
	const head = "1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d"
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingCreditedPull(t, w, issue, goingPullRepo, head)
	path := goingPullAcceptanceAsk(t, w, issue, goingPullRepo, "passed", "")
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 {
		t.Fatalf("plan = %+v and reply %q; want the acceptance's one row", run.Plan, w.Replies(t, path))
	}
	row := run.Plan.Rows[0]
	call, err := goingapi.ParseCall(row.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if call.Body["end_commit"] != head {
		t.Fatalf("the row sends %v, want the head %s that Dispatch knows", call.Body, head)
	}
	if !strings.Contains(row.Says, "acme/widgets#70 at its head 1a2b3c4") || strings.Contains(row.Says, head) || strings.Contains(row.Says, "assignee-acceptance") ||
		strings.Contains(row.Says, "role") {
		t.Fatalf("the row says %q; want the pull request with its short head, and none of the values the route fixes", row.Says)
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	if commit, counted := goingPullAccepted(t, w, issue, goingPullRepo); !counted || commit != head {
		t.Fatalf("the merge gate reads the acceptance at %q (counted %t), want it counted at the head %s", commit, counted, head)
	}
}

// TestCommandBarAcceptanceOfAPullRequestWaitsAgainOnceItsHeadMoves: the pull request takes a new
// head between the person's approval and the write, so the row writes nothing, says the commit is
// no longer the head, and waits for the person again.
func TestCommandBarAcceptanceOfAPullRequestWaitsAgainOnceItsHeadMoves(t *testing.T) {
	t.Parallel()
	const head, moved = "1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d", "5e6f7a8b5e6f7a8b5e6f7a8b5e6f7a8b5e6f7a8b"
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingCreditedPull(t, w, issue, goingPullRepo, head)
	body := map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed",
		"ended_at": goingAcceptanceEnded, "repo": goingPullRepo, "pull_request": goingPullNumber, "end_commit": head}
	path, client := w.Propose(t, "accept pull request 70", apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+goingAcceptanceRun, body))
	if shown := w.ReadPlan(t, path).Rows[0]; !strings.Contains(shown.Says, "acme/widgets#70 at its head 1a2b3c4") {
		t.Fatalf("the row says %q, want the pull request at its head", shown.Says)
	}
	apitest.RequireCommandStatus(t, "approve the acceptance", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	apitest.SeedExec(t, w.Db, "move the head", `update pull_request_heads set head_sha = $1 where repo = $2 and number = $3`, moved, goingPullRepo, goingPullNumber)
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	fresh := w.ReadPlan(t, path)
	if fresh.Rows[0].State != "waiting" || !fresh.Rows[0].ChangedSinceApproval || !strings.Contains(fresh.Rows[0].Says, "not at its head 5e6f7a8") {
		t.Fatalf("the row is %s (changed since approval %t) and says %q, want it waiting again and saying the commit is no longer the head",
			fresh.Rows[0].State, fresh.Rows[0].ChangedSinceApproval, fresh.Rows[0].Says)
	}
	if made := goingAcceptances(t, w, issue); len(made) != 0 {
		t.Fatalf("the issue holds the acceptances %+v, want none", made)
	}
}

// TestCommandBarRecordsTheCommitAPersonNamesAndSaysWhetherItIsTheHead: the person names a commit
// of the pull request that is not its head. The bar writes that commit, which the merge gate then
// judges, and the row says it is not the head.
func TestCommandBarRecordsTheCommitAPersonNamesAndSaysWhetherItIsTheHead(t *testing.T) {
	t.Parallel()
	const head = "1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d"
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingCreditedPull(t, w, issue, goingPullRepo, head)
	path := goingPullAcceptanceAsk(t, w, issue, goingPullRepo, "passed", goingAcceptedCommit)
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 || !strings.Contains(run.Plan.Rows[0].Says, "acme/widgets#70 at 9f2e1c0, not at its head 1a2b3c4") {
		t.Fatalf("plan = %+v and reply %q; want one row that names the commit and says it is not the head", run.Plan, w.Replies(t, path))
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	if made := goingAcceptances(t, w, issue); len(made) != 1 || made[0].EndCommit == nil || *made[0].EndCommit != goingAcceptedCommit {
		t.Fatalf("the issue holds the acceptances %+v, want one at the commit %s the person named", made, goingAcceptedCommit)
	}
}

// TestCommandBarNamesThePullRequestByItsRepositoryWhereTwoShareItsNumber: two repositories of the
// issue hold a pull request 70. The bar takes the head of the one the person names, and the row
// names it by its repository.
func TestCommandBarNamesThePullRequestByItsRepositoryWhereTwoShareItsNumber(t *testing.T) {
	t.Parallel()
	const widgets, gears = "1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d1a2b3c4d", "2c3d4e5f2c3d4e5f2c3d4e5f2c3d4e5f2c3d4e5f"
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	goingCreditedPull(t, w, issue, goingPullRepo, widgets)
	goingCreditedPull(t, w, issue, "acme/gears", gears)
	path := goingPullAcceptanceAsk(t, w, issue, "acme/gears", "passed", "")
	run := w.Reaches(t, path, "waiting")
	if len(run.Plan.Rows) != 1 {
		t.Fatalf("plan = %+v and reply %q; want the acceptance's one row", run.Plan, w.Replies(t, path))
	}
	call, err := goingapi.ParseCall(run.Plan.Rows[0].Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if says := run.Plan.Rows[0].Says; call.Body["end_commit"] != gears || !strings.Contains(says, "acme/gears#70 at its head 2c3d4e5") || strings.Contains(says, "widgets") {
		t.Fatalf("the row sends %v and says %q, want the head of acme/gears#70, named by its repository", call.Body, says)
	}
}

// TestCommandBarAsksForTheCommitOfAPullRequestTheIssueDoesNotHold: Dispatch credits no pull
// request 70 of the repository to the issue, so it knows no head of it. A passed acceptance asks for
// the commit and writes nothing; a failed one needs no commit, so its row waits without one.
func TestCommandBarAsksForTheCommitOfAPullRequestTheIssueDoesNotHold(t *testing.T) {
	t.Parallel()
	t.Run("passed", func(t *testing.T) {
		t.Parallel()
		w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
		path := goingPullAcceptanceAsk(t, w, issue, goingPullRepo, "passed", "")
		ended := w.Settled(t, path)
		if asked := w.Replies(t, path); ended.Plan != nil && len(ended.Plan.Rows) != 0 || !strings.Contains(asked, "Dispatch knows no head of acme/widgets#70") {
			t.Fatalf("the run is %s with the plan %+v and says %q; want no row and a question about the commit", ended.State, ended.Plan, asked)
		}
		if made := goingAcceptances(t, w, issue); len(made) != 0 {
			t.Fatalf("the issue holds the acceptances %+v, want none", made)
		}
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
		path := goingPullAcceptanceAsk(t, w, issue, goingPullRepo, "failed", "")
		run := w.Reaches(t, path, "waiting")
		if len(run.Plan.Rows) != 1 {
			t.Fatalf("plan = %+v and reply %q; want the failed acceptance's one row", run.Plan, w.Replies(t, path))
		}
		call, err := goingapi.ParseCall(run.Plan.Rows[0].Arguments)
		if err != nil {
			t.Fatal(err)
		}
		if _, sent := call.Body["end_commit"]; sent || call.Body["result"] != "failed" {
			t.Fatalf("the row sends %v, want a failed result and no commit", call.Body)
		}
	})
}

var goingComputations = []string{
	"POST /api/v2/delivery-rank", "POST /api/v2/projects/{key}/delivery-rank", "POST /api/v2/markdown-round-trips",
	"POST /api/v2/projects/{key}/related-searches", "POST /api/v2/issues/{key}/results/dry-run", "POST /api/v2/issues/{key}/result-carries/dry-run",
}

// TestTheGoingCatalogueOffersTheRoutesThatComputeAsReads: a route's kind decides whether a call of
// it is a read, so each route that computes its answer is offered as a read the bar may run at
// once, a route added with that kind and no declaration of its own too, and a route that makes the
// same act as another under a second name is left out with that reason.
func TestTheGoingCatalogueOffersTheRoutesThatComputeAsReads(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	added := goingRouteNamed(t, served, goingIssueComment)
	added.Pattern, added.Kind, added.Going = "/api/v2/_test/ferry-fares", core.KindComputationForTest, goingapi.Declared{}
	catalogue, err := api.BuildGoingAPIForTest(append(slices.Clone(served), added))
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	for _, name := range append(slices.Clone(goingComputations), "POST /api/v2/_test/ferry-fares") {
		if operation, offered := catalogue.Named(name); !offered || operation.Writes() || operation.Waits() != "" {
			t.Errorf("the catalogue offers %s %t, writing %t, waiting %q; want a read the bar runs at once", name, offered, operation.Writes(), operation.Waits())
		}
	}
	if comment, _ := catalogue.Named(goingIssueComment); !comment.Writes() {
		t.Errorf("%s is offered as a read beside the route of its kind that computes", goingIssueComment)
	}
	for _, name := range []string{"POST /api/v2/asks/{id}/instructed-rewrites", "POST /api/v2/asks/{id}/rewrites", "POST /api/v2/markdown-file-round-trips"} {
		left := slices.IndexFunc(catalogue.LeftOut(), func(out goingapi.LeftOut) bool { return out.Name == name })
		if left < 0 || !strings.Contains(catalogue.LeftOut()[left].Reason, "one act takes one name") {
			t.Errorf("the catalogue leaves out %s (%t) without the route that makes the same act", name, left >= 0)
		}
	}
}

// TestCommandBarAnswersWhyAnIssueRanksAboveAnotherFromTheDeliveryRank: the delivery rank is a route
// that computes, so a question of why one issue ranks above another reads it at once with the two
// issues the words name, and the answer is written from what it answered: the issue that lends its
// rank.
func TestCommandBarAnswersWhyAnIssueRanksAboveAnotherFromTheDeliveryRank(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	lender := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour crane inspection")
	other := apitest.CreateIssue(t, w.Alice, map[string]any{"project": apitest.CommandWitnessProject, "title": "Winter timetable"}, "").Key
	asked := apitest.CreateIssue(t, w.Alice, map[string]any{"project": apitest.CommandWitnessProject, "title": "Ferry ramp repair"}, "").Key
	apitest.ChangeIssue(t, w.Alice, lender, map[string]any{"blocked_by": []string{asked}}, "")
	writer := &apitest.RecordedWriter{Answer: "[" + asked + "](1) takes its rank from the issue it blocks."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"records"},
		Picks: map[string]string{"read_group": "delivery-rank", "route": "POST /api/v2/delivery-rank"},
	}, "", testserver.AgentWrites(writer))
	run := w.Settled(t, w.Ask(t, going.GoingRunInputForTest{Words: "why does " + asked + " rank above " + other, Line: "ask", Level: "fast"}))
	if run.State != "done" {
		t.Fatalf("the question ended %s %q; want it answered", run.State, testserver.StopReason(run))
	}
	if read := writer.Since(0); !strings.Contains(read, "rank_source: "+lender) {
		t.Fatalf("the answer was written from %q; want the delivery rank of %s and %s, which names %s as the source of the rank", read, asked, other, lender)
	}
}

// TestCommandBarAsksForARewriteOfASideQuestionOnlyAfterThePersonApproves: a person asks the bar to
// rewrite a side question for its reader; the row waits, says that the question stays sent, and
// after approval the rewrite runs as that person.
func TestCommandBarAsksForARewriteOfASideQuestionOnlyAfterThePersonApproves(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}})
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.RewriteDefine = requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules})
	})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	ask := w.SessionAsk(t, issue, "Should the ferry timetable ship with the winter sailings?")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs"},
		Picks: map[string]string{"group": "asks", "route": "PUT /api/v2/asks/{id}/rewrite", "path:id": ask.ID},
	}, `{}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "rewrite the side question on " + issue + " so that its reader understands it", Line: "do"})
	plan := w.Reaches(t, path, "waiting").Plan
	if len(plan.Rows) != 1 || !strings.HasPrefix(plan.Rows[0].Says, "Rewrite for its reader") || plan.Rows[0].Undoable {
		t.Fatalf("plan = %+v and reply %q; want the rewrite's one row, which has no Undo", plan, w.Replies(t, path))
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/asks/"+ask.ID+"/rewrite", nil, "")
	apitest.RequireCommandStatus(t, "read the rewrite", res, http.StatusOK)
	if by := apitest.DecodeBody[struct{ By string }](t, res).By; by != apitest.CommandWitnessAlice {
		t.Fatalf("the rewrite was asked by %q, want %s", by, apitest.CommandWitnessAlice)
	}
}
