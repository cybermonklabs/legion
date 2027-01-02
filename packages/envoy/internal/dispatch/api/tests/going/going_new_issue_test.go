//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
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
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+made.Key+"/messages", nil, "")
	apitest.RequireCommandStatus(t, "read the messages of the filed issue after Undo", read, http.StatusOK)
	if messages := apitest.DecodeBody[struct{ Items []json.RawMessage }](t, read).Items; len(messages) != 0 {
		t.Fatalf("after Undo %s holds the messages %s, want none", made.Key, messages)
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

func TestFilingAsksWhichProjectWhenAProjectsNameStandsOnlyInsideAWord(t *testing.T) {
	t.Parallel()
	const words = "add a webhook that writes down the sextant rota"
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.CreateTestIssue(t, w.Alice, "WEB", "The front page")
	apitest.SeedExec(t, w.Db, "name the project Web", `update projects set name = 'Web' where key = 'WEB'`)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(words, nil))
	run := w.Reaches(t, path, "done")
	var filed string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(key, ' '), '') from issues where title = $1`, newIssueTitle).Scan(&filed); err != nil {
		t.Fatal(err)
	}
	if filed != "" {
		t.Fatalf("the words %q filed %s without a question, though Web stands in them only inside webhook", words, filed)
	}
	if got, want := w.Replies(t, path), "Which project should hold the new issue?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	if run.Plan != nil {
		t.Fatalf("a filing whose words name no project made a plan: %+v", run.Plan)
	}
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
	if notes := w.Notes(t, path); strings.Contains(notes, "Routed ") {
		t.Fatalf("the run's step lines are %q, want no line for the route, which is a write", notes)
	}
	if notes := w.StoredNotes(t, path); strings.Count(notes, "Routed "+made.Key) != 1 {
		t.Fatalf("the run's stored notes are %q, want the route noted once", notes)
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

// A filing sent again under its Idempotency-Key is the first run, answered from the key, also after
// the 30 s in which goingrun.Repeated matches a start by its words: a page that lost the answer of a
// filing and kept its key files one issue, however late its Try again comes. The keyless start after
// the window is the control: Repeated no longer matches it, so only the key made the repeat the same run.
func TestAFilingSentAgainUnderItsKeyPastTheRepeatWindowIsTheSameRun(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
	input := fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject})
	keyed := func(label string) *httptest.ResponseRecorder {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodPost, apitest.CommandBarRuns, input, "")
		req.Header.Set(contracts.IdempotencyKeyHeader, "filing-past-the-repeat-window")
		res := httptest.NewRecorder()
		w.Alice.ServeHTTP(res, req)
		apitest.RequireCommandStatus(t, label, res, http.StatusCreated)
		return res
	}

	first := keyed("the first Enter")
	one := apitest.DecodeBody[struct{ ID string }](t, first).ID
	w.Reaches(t, apitest.CommandBarRuns+"/"+one, "done")
	facts.Exec(t, w.Db.Pool, `update going_runs set created_at = created_at - interval '1 minute' where id = $1`, one)

	again := keyed("Try again under the same key")
	if two := apitest.DecodeBody[struct{ ID string }](t, again).ID; two != one || !apitest.Replayed(again) {
		t.Fatalf("Try again under the key answered run %s (replayed %v), want the first run %s from the key", two, apitest.Replayed(again), one)
	}
	if filed := filedCount(t, w, newIssueTitle); filed != 1 {
		t.Fatalf("a filing and its Try again under one key filed %d issues, want 1", filed)
	}

	unkeyed := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "control: the same words with no key past the window", unkeyed, http.StatusCreated)
	if other := apitest.DecodeBody[struct{ ID string }](t, unkeyed).ID; other == one {
		t.Fatalf("control: a keyless start past the window answered the first run %s, want a run of its own", one)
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

func TestAFilingRunWhoseWordsSplitAnIssueWaitsWithItsPlanAndFilesNothing(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	project := apitest.CommandWitnessProject
	split := testserver.CreateTestIssue(t, w.Alice, project, "The ferry's watch")
	before := w.Issues(t)
	titles := []string{"Keyboard: move a card up and down", "Keyboard: move a card to another column", "Keyboard: announce card moves to screen readers"}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"several", "from", "op:create"},
		Picks: map[string]string{"wants": "file", "project:$0": project, "project:$1": project, "project:$2": project}},
		`{"title":"Split `+split+` into three issues","spec":"","issues":[{"title":"`+titles[0]+`"},{"title":"`+titles[1]+`"},{"title":"`+titles[2]+`"}]}`)

	words := "Split " + split + " into three issues: “" + titles[0] + "”, “" + titles[1] + "”, and “" + titles[2] + "”."
	path := w.Ask(t, fileIssueInput(words, &apiMoveGoing.GoingContextInputForTest{Project: project}))
	run := testwait.Until(t, "the run to wait or end", func() (apiMoveGoing.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res)
		return run, run.State == "waiting" || run.State == "done" || run.State == "failed"
	})
	if run.State != "waiting" || run.Plan == nil || run.Plan.State != "waiting" || len(run.Plan.Rows) != len(titles) {
		t.Fatalf("the run is %s with the plan %+v, want it waiting with a plan of the three new issues", run.State, run.Plan)
	}
	w.Unchanged(t, before)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	var filed bool
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(bool_or((proposal->>'filed')::boolean), false) from going_plans
		where run_id = $1::uuid`, id).Scan(&filed); err != nil {
		t.Fatal(err)
	}
	if filed {
		t.Fatalf("the waiting plan is stored as filed at once")
	}
	w.Approve(t, path)
	w.Reaches(t, path, "done")
	for _, title := range titles {
		if made := filedCount(t, w, title); made != 1 {
			t.Errorf("the approved plan filed %d issues titled %q, want 1", made, title)
		}
	}
	if made := filedCount(t, w, "Split "+split+" into three issues"); made != 0 {
		t.Errorf("the run filed its words as %d issues, want none", made)
	}
}

func TestAFilingRunApprovesAtOnceOnlyItsFirstPlainNewIssueAndEveryOtherPlanWaits(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	other := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Label: "from-the-bar"})
	before := w.Issues(t)
	var client *agentwire.Client
	leases := 0
	lease := func(input apiMoveGoing.GoingRunInputForTest) agentwire.CallRequest {
		t.Helper()
		id := strings.TrimPrefix(w.Ask(t, input), apitest.CommandBarRuns+"/")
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
	filing := func(words string) apiMoveGoing.GoingRunInputForTest {
		return fileIssueInput(words, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject})
	}
	waits := func(what string, request agentwire.CallRequest, proposal agentwire.PlanProposal) {
		t.Helper()
		request.Proposal = &proposal
		answer, err := client.Call(t.Context(), request)
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("%s: the plan call answered HTTP %d %s, %v; want the plan kept", what, answer.Status, answer.Body, err)
		}
		var plan agentwire.PlanAnswer
		if err := json.Unmarshal(answer.Body, &plan); err != nil {
			t.Fatalf("%s: read the kept plan: %v", what, err)
		}
		if len(plan.Run) != 0 || strings.Contains(string(answer.Body), "from-the-bar") {
			t.Errorf("%s: the kept plan %s is approved at once or carries the deployment's label, want it waiting as proposed", what, answer.Body)
		}
		var state string
		var filed bool
		if err := w.Db.Pool.QueryRow(t.Context(), `select state, coalesce((proposal->>'filed')::boolean, false) from going_plans
			where run_id = $1::uuid and plan = $2`, request.Run, plan.Plan).Scan(&state, &filed); err != nil {
			t.Fatalf("%s: read the stored plan: %v", what, err)
		}
		if state != "waiting" || filed {
			t.Errorf("%s: the stored plan is %s and filed %t, want it waiting and not filed", what, state, filed)
		}
		if err := client.End(t.Context(), agentwire.EndRequest{Run: request.Run, LeaseToken: request.LeaseToken, State: agentwire.StateWaiting}); err != nil {
			t.Fatalf("%s: end the run: %v", what, err)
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
		{"a new issue with labels of the agent's own", []agentwire.PlanChange{fileIssueCall(t, map[string]any{"title": newIssueTitle, "project": apitest.CommandWitnessProject, "labels": []string{"urgent"}})}},
		{"a new issue that needs another change", []agentwire.PlanChange{apitest.GoingClose(t, other), needed}},
	} {
		waits(tc.name, lease(filing(newIssueWords+", "+tc.name)), agentwire.PlanProposal{Summary: "File one issue", Changes: tc.changes, Filed: true})
	}
	waits("one new issue that the run did not read as File", lease(filing(newIssueWords+", read as do")),
		agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{fileIssueCall(t, wanted)}})
	waits("one new issue filed from a run that is not a filing", lease(apiMoveGoing.GoingRunInputForTest{Words: newIssueWords + ", as a change", Line: "do"}),
		agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{fileIssueCall(t, wanted)}, Filed: true})
	w.Unchanged(t, before)

	request := lease(filing(newIssueWords))
	request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{fileIssueCall(t, wanted)}, Filed: true}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("control: the plan of one new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Run) != 1 {
		t.Fatalf("control: the plan of one new issue is %s (%v), want its one row approved at once", answer.Body, err)
	}
	request.Kind, request.Step, request.Proposal = agentwire.KindRoute, 2, nil
	request.Row, request.Tool, request.Arguments = &plan.Run[0].PlanRow, plan.Run[0].Tool, plan.Run[0].Arguments
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("control: the create of the new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Row, request.Tool, request.Arguments = agentwire.KindPlan, 3, nil, "", nil
	waits("a second plan of the run", request, agentwire.PlanProposal{Summary: "File one more issue", Changes: []agentwire.PlanChange{fileIssueCall(t, second)}, Filed: true})
	for _, issue := range w.Issues(t) {
		if (issue.Key == other && issue.Status == "done") || issue.Title == second["title"] {
			t.Errorf("a filing run changed what it may not: %+v", issue)
		}
	}
	if made := w.Filed(t, newIssueTitle); filedCount(t, w, newIssueTitle) != 1 || !slices.Equal(w.LabelsOf(t, made.Key), []string{"from-the-bar"}) {
		t.Errorf("control: %d issues are titled %q and %s carries %v, want one with the deployment's label", filedCount(t, w, newIssueTitle), newIssueTitle, made.Key, w.LabelsOf(t, made.Key))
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
	notes := w.StoredNotes(t, path)
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want || strings.Count(notes, "Routed "+made.Key) != 1 {
		t.Fatalf("the route of %s is %q and the notes are %q, want %q on a later try", made.Key, got, notes, want)
	}
	if lines := w.Notes(t, path); strings.Contains(lines, "Routed ") {
		t.Fatalf("the run's step lines are %q, want no line for the route, which is a write", lines)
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
		func(agent *goingagent.Agent, _ *apiMoveGoing.AgentListener) {
			agent.Clock = testserver.PausesUpTo(agent.Clock, 0)
		})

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

// The row of a filed issue is done and counts its own tries for the issue's route, which three tries
// of a change do not bound: a row done after its third try is still sent for its route, and the
// route is made.
func TestAFiledIssueDoneAfterThreeTriesIsStillSentForItsRoute(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	id := strings.TrimPrefix(w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject})), apitest.CommandBarRuns+"/")
	client, request := testserver.E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Filed: true,
		Changes: []agentwire.PlanChange{fileIssueCall(t, map[string]any{"title": newIssueTitle, "project": apitest.CommandWitnessProject})}}
	answer, err := client.Call(t.Context(), request)
	var plan agentwire.PlanAnswer
	if err != nil || json.Unmarshal(answer.Body, &plan) != nil || len(plan.Run) != 1 {
		t.Fatalf("the plan of one new issue answered HTTP %d %s, %v; want its one row approved at once", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Proposal = agentwire.KindRoute, 2, nil
	request.Row, request.Tool, request.Arguments = &plan.Run[0].PlanRow, plan.Run[0].Tool, plan.Run[0].Arguments
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("the create of the new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	const session = "ses-0000000000000000000000000001"
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: session})
	apitest.SeedExec(t, w.Db, "count three tries of the filed issue's row", `update going_plan_rows set tries = $2 where run_id = $1::uuid`, id, agentwire.RowTries)
	request.Step = 3
	if answer, err := client.Call(t.Context(), request); err != nil {
		t.Fatalf("the filed issue's row sent again for its route answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	made := w.Filed(t, newIssueTitle)
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want {
		t.Fatalf("the route of %s is %q after its row was sent again at its fourth try, want %q", made.Key, got, want)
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
	state, reason := w.StoredEnd(t, path)
	want, _ := apiMoveGoing.GoingEndReason(apiMoveGoing.GoingGrantSourceLostForTest, "")
	if state != "stopped" || reason != want {
		t.Fatalf("the stored run is %s %q, want it stopped with %q", state, reason, want)
	}
	requireRunGoneTo(t, w.Alice, path, true, "alice lost VAULT, which the filing was given a paragraph of", "violet-tide")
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
		func(agent *goingagent.Agent, _ *apiMoveGoing.AgentListener) {
			agent.Wire = revokeBeforeRow{Wire: agent.Wire, once: new(sync.Once), revoke: func() {
				revoke(t.Errorf)
				revoked.Store(true)
			}}
		})
	before := w.Issues(t)

	path := w.Ask(t, fileIssueInput("file an issue about this paragraph", &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	state, reason := w.StoredEnd(t, path)
	if !revoked.Load() {
		t.Fatalf("control: the run reached no create to lose its record before: %s %q", state, reason)
	}
	if rows := w.StoredRowStates(t, path); !slices.Equal(rows, []string{"skipped"}) {
		t.Fatalf("the run's stored plan rows are %v, want its one create skipped for the record alice lost", rows)
	}
	requireRunGoneTo(t, w.Alice, path, true, "alice lost VAULT, which the filing was given a paragraph of", "violet-tide")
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
