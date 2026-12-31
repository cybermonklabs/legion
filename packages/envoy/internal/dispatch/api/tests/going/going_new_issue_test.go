//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	newIssueWords  = "the sextant rota is nowhere written down"
	newIssueTitle  = "Write down the sextant rota"
	newIssueSpec   = "The rota for the sextant is nowhere written down."
	newIssueWriter = `{"title":"` + newIssueTitle + `","spec":"` + newIssueSpec + `"}`
	newIssuePath   = "/api/v2/issues"
)

func fileIssueInput(words string, chip *apiMoveGoing.GoingContextInputForTest) apiMoveGoing.GoingRunInputForTest {
	return apiMoveGoing.GoingRunInputForTest{Words: words, Line: "file", Kind: "new_issue", Context: chip}
}

func fileIssueCall(t *testing.T, fields map[string]any) agentwire.PlanChange {
	t.Helper()
	return apitest.CommandCall(t, http.MethodPost, newIssuePath, fields)
}

func filedCount(t *testing.T, w testserver.CommandWitness, title string) int {
	t.Helper()
	filed := 0
	for _, issue := range w.Issues(t) {
		if issue.Title == title {
			filed++
		}
	}
	return filed
}

func TestTheBarFilesANewIssueAtOnceAndOffersUndo(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	page := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Label: "from-the-bar"})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Picks: map[string]string{"parent:$0": page}}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Issue: page, Project: apitest.CommandWitnessProject}))
	run := w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if run.Plan == nil || run.Plan.State != "done" || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run's plan is not one carried-out row: %+v", run.Plan)
	}
	if row := run.Plan.Rows[0]; row.State != "done" || row.Class != "create_plain" || row.Created != made.Key {
		t.Fatalf("the run's row is %s %s and made %q, want the create done that made %s", row.State, row.Class, row.Created, made.Key)
	}
	if made.Parent != page {
		t.Fatalf("the filed issue's parent is %q, want the page's issue %s", made.Parent, page)
	}
	if spec := w.SpecOf(t, made.Key); !strings.Contains(spec, newIssueSpec) {
		t.Fatalf("the spec of %s is %q, want the written spec", made.Key, spec)
	}
	if labels := w.LabelsOf(t, made.Key); len(labels) != 1 || labels[0] != "from-the-bar" {
		t.Fatalf("the filed issue carries %v, want the deployment's label", labels)
	}
	if !run.Undoable {
		t.Fatalf("the run that filed %s is not undoable", made.Key)
	}
	apitest.RequireCommandStatus(t, "undo", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	if undone := w.Filed(t, newIssueTitle); undone.Status != "done" {
		t.Fatalf("Undo left the filed issue %s open: %+v", made.Key, undone)
	}
}

func TestAFiledIssueIsTopLevelWhenTheWordsSaySo(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	page := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Picks: map[string]string{"parent:$0": "none"}}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords+", as its own issue",
		&apiMoveGoing.GoingContextInputForTest{Issue: page, Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	if made := w.Filed(t, newIssueTitle); made.Parent != "" {
		t.Fatalf("the filed issue hangs under %q, want no parent", made.Parent)
	}
}

func TestFilingAsksWhichProjectWhenNothingNamesOne(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	before := w.Issues(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, nil))
	run := w.Reaches(t, path, "done")
	if got, want := w.Replies(t, path), "Which project should hold the new issue?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	if run.Plan != nil {
		t.Fatalf("a filing with no project made a plan: %+v", run.Plan)
	}
	w.Unchanged(t, before)
}

func TestTheSpecOfAFiledIssueIsLeftOutWhenItRunsLong(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	long := strings.Repeat("a rota line. ", 120)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, `{"title":"`+newIssueTitle+`","spec":"`+long+`"}`)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if spec := w.SpecOf(t, made.Key); strings.Contains(spec, "a rota line") {
		t.Fatalf("the long spec was filed on %s: %q", made.Key, spec)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec") {
		t.Fatalf("the run's notes are %q, want the spec said to be left out", notes)
	}
}

func TestACreateThatCopiesAnIssueFailsItsRowAndNamesTheIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	copied := apitest.CreateIssueRequest(t, w.Alice, map[string]any{"project": apitest.CommandWitnessProject, "title": newIssueTitle, "spec": newIssueSpec})
	apitest.RequireCommandStatus(t, "file the issue the new one copies", copied, http.StatusCreated)
	earlier := apitest.DecodeBody[struct{ Key string }](t, copied).Key
	before := w.Issues(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	run := w.Ends(t, path)
	if run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run's plan is %+v, want its one create", run.Plan)
	}
	if row := run.Plan.Rows[0]; row.State != "failed" || !strings.Contains(row.Reason, earlier) || row.Created != "" {
		t.Fatalf("the create row is %s with %q, want it failed with words that name %s", row.State, row.Reason, earlier)
	}
	if run.StopReason != nil && strings.Contains(*run.StopReason, "NEW_ISSUE") {
		t.Fatalf("the run's reason is %q, want no code of its own for a filing", *run.StopReason)
	}
	w.Unchanged(t, before)
}

func TestAFiledIssueTakesTheDeploymentsRouteAndNoMessage(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Label: "from-the-bar", Session: session})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want {
		t.Fatalf("the filed issue's route is %q, want %q", got, want)
	}
	if notes := w.Notes(t, path); strings.Count(notes, "Routed "+made.Key) != 1 {
		t.Fatalf("the run's notes are %q, want the route noted once", notes)
	}
	if labels := w.LabelsOf(t, made.Key); len(labels) != 1 || labels[0] != "from-the-bar" {
		t.Fatalf("the filed issue carries %v, want the deployment's label", labels)
	}
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+made.Key+"/messages", nil, "")
	apitest.RequireCommandStatus(t, "read the messages of the filed issue", read, http.StatusOK)
	if messages := apitest.DecodeBody[struct{ Items []json.RawMessage }](t, read).Items; len(messages) != 0 {
		t.Fatalf("the filing posted the messages %s on %s, want none", messages, made.Key)
	}
}

func TestARefusedRouteLeavesTheIssueFiledWithANote(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: "the watch office"})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if route := w.RouteOf(t, made.Key); route != "" {
		t.Fatalf("the filed issue's route is %q, want none after Dispatch refused it", route)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the route of "+made.Key+" to the session that takes new issues, which Dispatch refused") {
		t.Fatalf("the run's notes are %q, want the route said to be left out", notes)
	}
}

func TestTwoEntersFileOneIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
	input := fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject})

	first := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "the first Enter", first, http.StatusCreated)
	again := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "the second Enter", again, http.StatusOK)
	one, two := apitest.DecodeBody[struct{ ID string }](t, first).ID, apitest.DecodeBody[struct{ ID string }](t, again).ID
	if one != two {
		t.Fatalf("two Enters started the runs %s and %s, want one run", one, two)
	}
	w.Reaches(t, apitest.CommandBarRuns+"/"+one, "done")
	if filed := filedCount(t, w, newIssueTitle); filed != 1 {
		t.Fatalf("two Enters filed %d issues, want 1", filed)
	}
}

func TestACreateWhoseAnswerWasLostAfterItsCommitStillNamesTheIssueItFiled(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	var lost atomic.Int32
	w.LoseAnswers(func(req *http.Request) bool {
		return req.Method == http.MethodPost && req.URL.Path == newIssuePath && lost.Add(1) == 1
	})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	run := w.Ends(t, path)
	if lost.Load() < 1 {
		t.Fatal("control: no answer of a create was lost")
	}
	made := w.Filed(t, newIssueTitle)
	if filed := filedCount(t, w, newIssueTitle); filed != 1 {
		t.Fatalf("the run filed %d issues after the answer of its create was lost, want 1", filed)
	}
	if run.State != "done" || run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run is %s with the plan %+v, want it done with its one create", run.State, run.Plan)
	}
	if row := run.Plan.Rows[0]; row.State != "done" || row.Created != made.Key {
		t.Fatalf("the create row is %s and made %q, want it done and naming %s", row.State, row.Created, made.Key)
	}
}

func TestAFilingPlanIsApprovedAtStartWithNoReview(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	var kind string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(approver_kind, '') from going_plans
		where run_id = $1::uuid order by plan desc limit 1`, id).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "sign_in" {
		t.Fatalf("the filed plan's approver is %q, want the sign-in the run carries", kind)
	}
	var decisions string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body->>'decision', ','), '')
		from going_run_steps where run_id = $1::uuid and kind = 'person'`, id).Scan(&decisions); err != nil {
		t.Fatal(err)
	}
	if decisions != "approve" {
		t.Fatalf("the run holds the person steps %q, want one approval at its start", decisions)
	}
	plan := w.ReadPlan(t, path)
	if plan.State != "done" || len(plan.Rows) != 1 || plan.Rows[0].Tool != agentwire.ToolDispatch {
		t.Fatalf("the stored plan is %+v, want one call carried out", plan)
	}
	call, err := goingapi.ParseCall(plan.Rows[0].Arguments)
	if err != nil || call.Method != http.MethodPost || call.Path != newIssuePath {
		t.Fatalf("the stored row calls %s %s (%v), want POST %s", call.Method, call.Path, err, newIssuePath)
	}
}

func TestAFilingRunPlansOneNewIssueAndNothingElse(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	other := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	var client *agentwire.Client
	leases := 0
	lease := func(words string) agentwire.CallRequest {
		t.Helper()
		id := strings.TrimPrefix(w.Ask(t, fileIssueInput(words, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject})), apitest.CommandBarRuns+"/")
		if leases++; client == nil {
			leased, request := testserver.E4Lease(t, w.Server, id)
			client = &leased
			return request
		}
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: fmt.Sprintf("filing-plans-%d", leases)})
		if err != nil || claim.Run == nil || claim.Run.ID != id {
			t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
		}
		return agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan}
	}
	refused := func(what string, err error) {
		t.Helper()
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != apicode.AgentCallRefused.FrameName() {
			t.Errorf("%s: the plan call answered %v, want %s", what, err, apicode.AgentCallRefused.FrameName())
		}
	}
	wanted := map[string]any{"title": newIssueTitle, "project": apitest.CommandWitnessProject}
	second := map[string]any{"title": "A second new issue", "project": apitest.CommandWitnessProject}
	needed := fileIssueCall(t, wanted)
	needed.Needs = []int{0}
	for _, tc := range []struct {
		name    string
		changes []agentwire.PlanChange
	}{
		{"a close of another issue", []agentwire.PlanChange{apitest.GoingClose(t, other)}},
		{"another change beside the new issue", []agentwire.PlanChange{fileIssueCall(t, wanted), apitest.GoingClose(t, other)}},
		{"two new issues", []agentwire.PlanChange{fileIssueCall(t, wanted), fileIssueCall(t, second)}},
		{"a new issue that is closed at once", []agentwire.PlanChange{fileIssueCall(t, map[string]any{"title": newIssueTitle, "project": apitest.CommandWitnessProject, "status": "done"})}},
		{"a new issue with labels of the agent's own", []agentwire.PlanChange{fileIssueCall(t, map[string]any{"title": newIssueTitle, "project": apitest.CommandWitnessProject, "labels": []string{"urgent"}})}},
		{"a new issue that needs another change", []agentwire.PlanChange{needed}},
	} {
		request := lease(newIssueWords + ", " + tc.name)
		request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: tc.changes}
		_, err := client.Call(t.Context(), request)
		refused(tc.name, err)
		if err := client.End(t.Context(), agentwire.EndRequest{Run: request.Run, LeaseToken: request.LeaseToken, State: agentwire.StateFailed,
			Reason: apicode.AgentCallRefused.FrameName()}); err != nil {
			t.Fatalf("%s: end the run: %v", tc.name, err)
		}
	}
	request := lease(newIssueWords)
	request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{fileIssueCall(t, wanted)}}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("control: the plan of one new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Proposal = agentwire.KindRoute, 2, nil
	request.Row, request.Tool, request.Arguments = &agentwire.PlanRow{Plan: 1, Row: 0}, agentwire.ToolDispatch, fileIssueCall(t, wanted).Arguments
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("control: the create of the new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Row, request.Tool, request.Arguments = agentwire.KindPlan, 3, nil, "", nil
	request.Proposal = &agentwire.PlanProposal{Summary: "File one more issue", Changes: []agentwire.PlanChange{fileIssueCall(t, second)}}
	_, err := client.Call(t.Context(), request)
	refused("a second plan of the run", err)
	for _, issue := range w.Issues(t) {
		if (issue.Key == other && issue.Status == "done") || issue.Title == second["title"] {
			t.Errorf("a filing run changed what it may not: %+v", issue)
		}
	}
	if made := w.Filed(t, newIssueTitle); len(w.LabelsOf(t, made.Key)) != 0 {
		t.Errorf("control: the one new issue carries the labels %v, want none", w.LabelsOf(t, made.Key))
	}
}

func TestAFilingTriesItsCreateAndItsRouteAgainWhileDispatchFailsForATime(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: session})
	var creates, routes atomic.Int32
	w.FailWrites(func(req *http.Request) bool {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == newIssuePath:
			return creates.Add(1) == 1
		case req.Method == http.MethodPatch:
			return routes.Add(1) == 1
		}
		return false
	})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	if run := w.Ends(t, path); run.State != "done" {
		t.Fatalf("the run is %s %v, want it done", run.State, run.StopReason)
	}
	made := w.Filed(t, newIssueTitle)
	if filed := filedCount(t, w, newIssueTitle); filed != 1 {
		t.Fatalf("the run filed %d issues, want 1", filed)
	}
	notes := w.Notes(t, path)
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want || strings.Count(notes, "Routed "+made.Key) != 1 {
		t.Fatalf("the route of %s is %q and the notes are %q, want %q on a later try", made.Key, got, notes, want)
	}
	if creates.Load() < 2 || routes.Load() < 2 {
		t.Fatalf("the create was tried %d times and the route %d times, want each tried again", creates.Load(), routes.Load())
	}
}

func TestARouteThatDispatchCannotStoreIsLeftOutOnTheLastTry(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: "ses-0000000000000000000000000001"})
	var routes atomic.Int32
	w.FailWrites(func(req *http.Request) bool {
		if req.Method == http.MethodPatch {
			routes.Add(1)
			return true
		}
		return false
	})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter,
		func(agent *goingagent.Agent, _ *core.AgentListener) { agent.RowTime = time.Nanosecond })

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	if run := w.Ends(t, path); run.State != "done" {
		t.Fatalf("the run is %s %v, want it done with the issue it filed", run.State, run.StopReason)
	}
	made := w.Filed(t, newIssueTitle)
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the route of "+made.Key+" to the session that takes new issues, which Dispatch could not store") {
		t.Fatalf("the run's notes are %q, want the route left out on the last try", notes)
	}
	if routes.Load() < 1 {
		t.Fatal("control: the route was never tried")
	}
}

func TestAFilingFilesNothingOfARecordThePersonLosesWhileItIsWritten(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	block, revoke := w.VaultBlock(t, "The launch code is violet-tide.\n")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{})
	api.ServerDepsForTest(w.Server).ChangeWriter = writerFunc(func(input string) string {
		if !strings.Contains(input, "violet-tide") {
			t.Errorf("control: the writer was not shown the selected text: %s", input)
		}
		revoke(t.Errorf)
		return `{"title":"Change the launch code","spec":"The launch code is violet-tide."}`
	})
	testserver.RunPlanner(t, w.Server)
	before := w.Issues(t)

	path := w.Ask(t, fileIssueInput("file an issue about this paragraph", &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	run := w.Ends(t, path)
	want, _ := core.GoingEndReason(core.GoingGrantSourceLostForTest, "")
	if run.State != "stopped" || run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run is %s %v, want it stopped with %q", run.State, run.StopReason, want)
	}
	w.Unchanged(t, before)
}

type revokeBeforeRow struct {
	goingagent.Wire
	revoke func()
	once   *sync.Once
}

func (r revokeBeforeRow) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	if request.Kind == agentwire.KindRoute && request.Row != nil {
		r.once.Do(r.revoke)
	}
	return r.Wire.Call(ctx, request)
}

func TestAFilingCreatesNothingOfARecordThePersonLosesBeforeItsCreate(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	block, revoke := w.VaultBlock(t, "The launch code is violet-tide.\n")
	var revoked atomic.Bool
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{},
		`{"title":"Change the violet-tide launch code","spec":"The launch code is violet-tide."}`,
		func(agent *goingagent.Agent, _ *core.AgentListener) {
			agent.Wire = revokeBeforeRow{Wire: agent.Wire, once: new(sync.Once), revoke: func() {
				revoke(t.Errorf)
				revoked.Store(true)
			}}
		})
	before := w.Issues(t)

	path := w.Ask(t, fileIssueInput("file an issue about this paragraph", &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	run := w.Ends(t, path)
	if !revoked.Load() {
		t.Fatalf("control: the run reached no create to lose its record before: %s %v", run.State, run.StopReason)
	}
	if run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run's plan is %+v, want its one create", run.Plan)
	}
	if row := run.Plan.Rows[0]; row.State != "skipped" || row.Reason != core.GoingWordsHidden {
		t.Fatalf("the create row is %s with %q, want it skipped for the record alice lost", row.State, row.Reason)
	}
	w.Unchanged(t, before)
}

type writerFunc func(input string) string

func (f writerFunc) Write(_ context.Context, _ changeplan.Bound, _, input string) (changeplan.Written, error) {
	return changeplan.Written{Words: f(input), Tokens: apitest.ProseTokens}, nil
}

func TestAFilingLeavesOutWhatNeitherTheWordsNorTheRecordsSay(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{})
	api.ServerDepsForTest(w.Server).ChangeWriter = writerFunc(func(input string) string {
		if strings.Contains(input, "the lost rota") {
			return `{"title":"Find the rota that Mallory lost","spec":""}`
		}
		return `{"title":"` + newIssueTitle + `","spec":"The rota was lost on 2099-01-01, says Mallory."}`
	})
	testserver.RunPlanner(t, w.Server)

	path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Ends(t, path)
	made := w.Filed(t, newIssueTitle)
	if spec := w.SpecOf(t, made.Key); spec != "" {
		t.Fatalf("%s was filed with the spec %q, which no record gives", made.Key, spec)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec, which says what neither your words nor the records I read say") {
		t.Fatalf("the run's notes are %q, want the spec left out", notes)
	}
	before := w.Issues(t)
	asked := w.Ask(t, fileIssueInput("the lost rota", &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Ends(t, asked)
	if got, want := w.Replies(t, asked), "What should the title of the new issue be?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	w.Unchanged(t, before)
}
