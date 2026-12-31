//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	newIssueWords  = "the sextant rota is nowhere written down"
	newIssueTitle  = "Write down the sextant rota"
	newIssueSpec   = "The rota for the sextant is nowhere written down."
	newIssueWriter = `{"title":"` + newIssueTitle + `","spec":"` + newIssueSpec + `"}`
)

func fileIssueInput(words string, chip *api.GoingContextInputForTest) api.GoingRunInputForTest {
	return api.GoingRunInputForTest{Words: words, Line: "file", Kind: "new_issue", Context: chip}
}

func TestTheBarFilesANewIssueAtOnceAndOffersUndo(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	page := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Label: "from-the-bar"})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Picks: map[string]string{"parent:$0": page}}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Issue: page, Project: apitest.CommandWitnessProject}))
	run := w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if run.Plan == nil || run.Plan.State != "done" || len(run.Plan.Rows) != 1 || run.Plan.Rows[0].State != "done" {
		t.Fatalf("the run's plan is not one carried-out row: %+v", run.Plan)
	}
	if made.Parent != page {
		t.Fatalf("the filed issue's parent is %q, want the page's issue %s", made.Parent, page)
	}
	spec := w.SpecOf(t, made.Key)
	if !strings.Contains(spec, newIssueSpec) {
		t.Fatalf("the spec of %s is %q, want the written spec", made.Key, spec)
	}
	if labels := w.LabelsOf(t, made.Key); len(labels) != 1 || labels[0] != "from-the-bar" {
		t.Fatalf("the filed issue carries %v, want the deployment's label", labels)
	}
	frame := w.EndFrame(t, path)
	if !strings.Contains(frame, `"issue":"`+made.Key+`"`) || !strings.Contains(frame, `"undo"`) {
		t.Fatalf("the end of the run is %s, want the issue it filed and the undo offer", frame)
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
		&api.GoingContextInputForTest{Issue: page, Project: apitest.CommandWitnessProject}))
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

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	spec := w.SpecOf(t, made.Key)
	if strings.Contains(spec, "a rota line") {
		t.Fatalf("the long spec was filed on %s: %q", made.Key, spec)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec") {
		t.Fatalf("the run's notes are %q, want the spec said to be left out", notes)
	}
}

func TestARefusedCreateFilesNothingAndTheRunSaysWhy(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	earlier := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, newIssueTitle)
	before := w.Issues(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	run := w.Reaches(t, path, "failed")
	want := core.GoingNewIssueDuplicateForTest + ": " + core.GoingEndWords[core.GoingNewIssueDuplicateForTest]
	if run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run's reason is %v, want %q, which Dispatch writes", run.StopReason, want)
	}
	if run.Plan == nil || len(run.Plan.Rows) != 1 || !strings.Contains(run.Plan.Rows[0].Reason, earlier) {
		t.Fatalf("the run's plan is %+v, want its one row to say which issue the new one copies", run.Plan)
	}
	w.Unchanged(t, before)
}

func TestAFilingEndNamesACodeAndDispatchWritesItsWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	end := func(reason string) error {
		return client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed, Reason: reason})
	}
	written := core.GoingNewIssueNotFiledForTest + ": " + core.GoingEndWords[core.GoingNewIssueNotFiledForTest]
	for _, told := range []string{core.GoingNewIssueNotFiledForTest + ": the upstream call broke", written, "NEW_ISSUE_LOST"} {
		var refusal *agentwire.Error
		if err := end(told); !errors.As(err, &refusal) || refusal.Code != agentwire.CodeBadRequest {
			t.Errorf("an end that names %q answered %v, want %s", told, err, agentwire.CodeBadRequest)
		}
	}
	if err := end(core.GoingNewIssueNotFiledForTest); err != nil {
		t.Fatalf("an end that names the code %s: %v", core.GoingNewIssueNotFiledForTest, err)
	}
	run := w.Ends(t, path)
	if run.StopReason == nil || *run.StopReason != written {
		t.Fatalf("the run's reason is %v, want %q, which Dispatch writes", run.StopReason, written)
	}
}

func TestAFiledIssueTakesTheDeploymentsRoute(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Label: "from-the-bar", Session: session})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want {
		t.Fatalf("the filed issue's route is %q, want %q", got, want)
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

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	if route := w.RouteOf(t, made.Key); route != "" {
		t.Fatalf("the filed issue's route is %q, want none after Dispatch refused it", route)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the route of "+made.Key) {
		t.Fatalf("the run's notes are %q, want the route said to be left out", notes)
	}
}

func TestTwoEntersFileOneIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
	input := fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject})

	first := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "the first Enter", first, http.StatusCreated)
	again := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
	apitest.RequireCommandStatus(t, "the second Enter", again, http.StatusOK)
	one, two := apitest.DecodeBody[struct{ ID string }](t, first).ID, apitest.DecodeBody[struct{ ID string }](t, again).ID
	if one != two {
		t.Fatalf("two Enters started the runs %s and %s, want one run", one, two)
	}
	w.Reaches(t, apitest.CommandBarRuns+"/"+one, "done")
	filed := 0
	for _, issue := range w.Issues(t) {
		if issue.Title == newIssueTitle {
			filed++
		}
	}
	if filed != 1 {
		t.Fatalf("two Enters filed %d issues, want 1", filed)
	}
}

func TestAFiledRunWhoseAnswerWasLostFilesNoSecondIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Reaches(t, path, "done")
	made := w.Filed(t, newIssueTitle)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_runs set state = 'queued', finished_at = null,
		lease_owner = null, lease_token = null, lease_ends_at = null where id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `select pg_notify('going_runs', $1)`, id); err != nil {
		t.Fatal(err)
	}
	w.Reaches(t, path, "done")
	filed := 0
	for _, issue := range w.Issues(t) {
		if issue.Title == newIssueTitle {
			filed++
		}
	}
	if filed != 1 {
		t.Fatalf("the run filed %d issues after its answer was lost, want 1", filed)
	}
	if frame := w.EndFrame(t, path); !strings.Contains(frame, `"issue":"`+made.Key+`"`) {
		t.Fatalf("the second end is %s, want the issue the first one filed", frame)
	}
}

func TestAFilingPlanIsApprovedAtStartWithNoReview(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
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
	if plan.State != "done" || len(plan.Rows) != 1 || plan.Rows[0].Tool != core.GoingNewIssueToolForTest {
		t.Fatalf("the stored plan is %+v, want one create carried out", plan)
	}
}

type writerFunc func(ctx context.Context, system, input string) (string, int, error)

func (f writerFunc) Write(ctx context.Context, system, input string) (string, int, error) {
	return f(ctx, system, input)
}

func TestAFilingRunPlansOneNewIssueAndNothingElse(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	other := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	var client *agentwire.Client
	leases := 0
	lease := func(words string) agentwire.CallRequest {
		t.Helper()
		id := strings.TrimPrefix(w.Ask(t, fileIssueInput(words, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject})), apitest.CommandBarRuns+"/")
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
	create := func(fields map[string]string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: core.GoingNewIssueToolForTest, Arguments: apitest.CommandJSON(t, fields)}
	}
	refused := func(what string, err error) {
		t.Helper()
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeCallRefused {
			t.Errorf("%s: the plan call answered %v, want %s", what, err, agentwire.CodeCallRefused)
		}
	}
	wanted := map[string]string{"title": newIssueTitle, "project": apitest.CommandWitnessProject}
	second := map[string]string{"title": "A second new issue", "project": apitest.CommandWitnessProject}
	for _, tc := range []struct {
		name    string
		changes []agentwire.PlanChange
	}{
		{"a close of another issue", []agentwire.PlanChange{apitest.GoingClose(t, other)}},
		{"another change beside the new issue", []agentwire.PlanChange{create(wanted), apitest.GoingClose(t, other)}},
		{"two new issues", []agentwire.PlanChange{create(wanted), create(second)}},
		{"a new issue that is closed at once", []agentwire.PlanChange{create(map[string]string{"title": newIssueTitle, "project": apitest.CommandWitnessProject, "status": "done"})}},
	} {
		request := lease(newIssueWords + ", " + tc.name)
		request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: tc.changes}
		_, err := client.Call(t.Context(), request)
		refused(tc.name, err)
		if err := client.End(t.Context(), agentwire.EndRequest{Run: request.Run, LeaseToken: request.LeaseToken, State: agentwire.StateFailed,
			Reason: core.GoingNewIssueNotFiledForTest}); err != nil {
			t.Fatalf("%s: end the run: %v", tc.name, err)
		}
	}
	request := lease(newIssueWords)
	request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{create(wanted)}}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("control: the plan of one new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Proposal = agentwire.KindRoute, 2, nil
	request.Row, request.Tool, request.Arguments = &agentwire.PlanRow{Plan: 1, Row: 0}, core.GoingNewIssueToolForTest, apitest.CommandJSON(t, wanted)
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("control: the create of the new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Row, request.Tool, request.Arguments = agentwire.KindPlan, 3, nil, "", nil
	request.Proposal = &agentwire.PlanProposal{Summary: "File one more issue", Changes: []agentwire.PlanChange{create(second)}}
	_, err := client.Call(t.Context(), request)
	refused("a second plan of the run", err)
	for _, issue := range w.Issues(t) {
		if (issue.Key == other && issue.Status == "done") || issue.Title == second["title"] {
			t.Errorf("a filing run changed what it may not: %+v", issue)
		}
	}
}

func TestAFilingThatStopsAfterItsCreateWritesTheDraftedSpecOnce(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
	path := w.FileByHand(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	made := w.Filed(t, newIssueTitle)
	testserver.RunChangePlanner(t, w.Server)

	w.Ends(t, path)
	if spec := w.SpecOf(t, made.Key); !strings.Contains(spec, newIssueSpec) {
		t.Fatalf("the spec of %s is %q after the run started again, want the drafted spec", made.Key, spec)
	}
	versions := func() int {
		t.Helper()
		var versions int
		if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.issue_key = $1`, made.Key).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	written := versions()
	w.Requeue(t, path)
	testwait.Until(t, "the second end of the run", func() (int, bool) { ends := w.EndCount(t, path); return ends, ends == 2 })
	if notes := w.Notes(t, path); strings.Count(notes, "Wrote the spec of "+made.Key) != 1 {
		t.Fatalf("the run's notes are %q, want the spec written once", notes)
	}
	if again := versions(); again != written {
		t.Fatalf("the documents of %s hold %d versions after the run started again, want the %d it wrote", made.Key, again, written)
	}
}

func TestAFilingWritesNoSpecOverTheSpecItsIssueHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, held, note string }{
		{"the drafted spec", newIssueSpec, "Wrote the spec of "},
		{"another spec", "A spec that someone else wrote.\n", "Left out: the spec of "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
			testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
			path := w.FileByHand(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
			made := w.Filed(t, newIssueTitle)
			written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues/"+made.Key+"/artifacts", map[string]string{"name": "spec.md", "content": tc.held}, "")
			apitest.RequireCommandStatus(t, "write the spec of the filed issue by hand", written, http.StatusCreated)
			versions := func() int {
				t.Helper()
				var versions int
				if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
					where a.issue_key = $1`, made.Key).Scan(&versions); err != nil {
					t.Fatal(err)
				}
				return versions
			}
			held := versions()
			testserver.RunChangePlanner(t, w.Server)

			w.Ends(t, path)
			if after := versions(); after != held {
				t.Fatalf("the documents of %s hold %d versions after the run, want the %d it held", made.Key, after, held)
			}
			if spec := w.SpecOf(t, made.Key); strings.TrimSpace(spec) != strings.TrimSpace(tc.held) {
				t.Fatalf("the spec of %s is %q, want the spec it held, %q", made.Key, spec, tc.held)
			}
			if notes := w.Notes(t, path); strings.Count(notes, tc.note+made.Key) != 1 {
				t.Fatalf("the run's notes are %q, want %q once", notes, tc.note+made.Key)
			}
		})
	}
}

func TestAFilingTriesItsSpecAndItsRouteAgainWhileDispatchFailsForATime(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: session})
	var specs, routes atomic.Int32
	w.FailWrites(func(req *http.Request) bool {
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/artifacts"):
			return specs.Add(1) == 1
		case req.Method == http.MethodPatch:
			return routes.Add(1) == 1
		}
		return false
	})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Ends(t, path)
	made := w.Filed(t, newIssueTitle)
	notes := w.Notes(t, path)
	if spec := w.SpecOf(t, made.Key); !strings.Contains(spec, newIssueSpec) || !strings.Contains(notes, "Wrote the spec of "+made.Key) {
		t.Fatalf("the spec of %s is %q and the notes are %q, want the spec written on a later try", made.Key, spec, notes)
	}
	if got, want := w.RouteOf(t, made.Key), "session:"+session; got != want || !strings.Contains(notes, "Routed "+made.Key) {
		t.Fatalf("the route of %s is %q and the notes are %q, want %q on a later try", made.Key, got, notes, want)
	}
	if specs.Load() < 2 || routes.Load() < 2 {
		t.Fatalf("the spec was tried %d times and the route %d times, want each tried again", specs.Load(), routes.Load())
	}
}

func TestASpecThatDispatchCannotStoreIsLeftOutOnTheLastTry(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	var specs atomic.Int32
	w.FailWrites(func(req *http.Request) bool {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/artifacts") {
			specs.Add(1)
			return true
		}
		return false
	})
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter, func(a *core.AgentListener) { (*core.AgentListenerRowTimeForTest(a)) = 0 })

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	if run := w.Ends(t, path); run.State != "done" {
		t.Fatalf("the run is %s %v, want it done with the issue it filed", run.State, run.StopReason)
	}
	made := w.Filed(t, newIssueTitle)
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec of "+made.Key+", which Dispatch could not store") {
		t.Fatalf("the run's notes are %q, want the spec left out on the last try", notes)
	}
	if specs.Load() < 3 {
		t.Fatalf("the spec was tried %d times, want a try in each of the run's three turns", specs.Load())
	}
}

func TestAFilingFilesNothingOfARecordThePersonLosesWhileItIsWritten(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	block, revoke := w.VaultBlock(t, "The launch code is violet-tide.\n")
	testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, "")
	api.ServerDepsForTest(w.Server).ChangeWriter = writerFunc(func(_ context.Context, _, input string) (string, int, error) {
		if !strings.Contains(input, "violet-tide") {
			t.Errorf("control: the writer was not shown the selected text: %s", input)
		}
		revoke(t.Errorf)
		return `{"title":"Change the launch code","spec":"The launch code is violet-tide."}`, 7, nil
	})
	testserver.RunChangePlanner(t, w.Server)
	before := w.Issues(t)

	path := w.Ask(t, fileIssueInput("file an issue about this paragraph", &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	run := w.Ends(t, path)
	want, _ := core.GoingEndReason(core.GoingGrantSourceLostForTest)
	if run.State != "stopped" || run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run is %s %v, want it stopped with %q", run.State, run.StopReason, want)
	}
	w.Unchanged(t, before)
}

func TestAFilingCreatesNothingOfARecordThePersonLosesBeforeItsCreate(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	block, revoke := w.VaultBlock(t, "The launch code is violet-tide.\n")
	testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, `{"title":"Change the violet-tide launch code","spec":"The launch code is violet-tide."}`)
	path := w.Ask(t, fileIssueInput("file an issue about this paragraph", &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	planner, claim := w.PlannerClaims(t, time.Minute)
	work := core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: planner, Run: claim})
	if state, err := core.ChangeWorkProposeFilingForTest(work, t.Context(), apitest.CommandWitnessAlice); state != "" || err != nil {
		t.Fatalf("propose the filing: state %q, %v", state, err)
	}
	revoke(t.Fatalf)
	before := w.Issues(t)
	w.Requeue(t, path)
	testserver.RunChangePlanner(t, w.Server)

	run := w.Ends(t, path)
	want := core.GoingNewIssueSourceGoneForTest + ": " + core.GoingEndWords[core.GoingNewIssueSourceGoneForTest]
	if run.State != "failed" || run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run is %s %v, want it failed with %q", run.State, run.StopReason, want)
	}
	w.Unchanged(t, before)
}

func TestAFiledIssueGetsNoSpecOfARecordThePersonLostAfterItsCreate(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	block, revoke := w.VaultBlock(t, "The launch code is violet-tide.\n")
	testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, `{"title":"Change the launch code","spec":"The launch code is violet-tide."}`)
	path := w.FileByHand(t, fileIssueInput("file an issue about this paragraph", &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Blocks: []string{block}, Selection: "The launch code is violet-tide."}))
	made := w.Filed(t, "Change the launch code")
	revoke(t.Fatalf)
	testserver.RunChangePlanner(t, w.Server)

	w.Ends(t, path)
	if spec := w.SpecOf(t, made.Key); strings.Contains(spec, "violet-tide") {
		t.Fatalf("%s holds the text of a record alice can no longer read: %q", made.Key, spec)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec of "+made.Key+", which came from a record you can no longer read") {
		t.Fatalf("the run's notes are %q, want the spec left out", notes)
	}
}

func TestAFilingLeavesOutWhatNeitherTheWordsNorTheRecordsSay(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
	testserver.ScriptChangeModels(t, w.Server, &apitest.ScriptedDecisions{}, "")
	api.ServerDepsForTest(w.Server).ChangeWriter = writerFunc(func(_ context.Context, _, input string) (string, int, error) {
		if strings.Contains(input, "the lost rota") {
			return `{"title":"Find the rota that Mallory lost","spec":""}`, 7, nil
		}
		return `{"title":"` + newIssueTitle + `","spec":"The rota was lost on 2099-01-01, says Mallory."}`, 7, nil
	})
	testserver.RunChangePlanner(t, w.Server)

	path := w.Ask(t, fileIssueInput(newIssueWords, &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Ends(t, path)
	made := w.Filed(t, newIssueTitle)
	if spec := w.SpecOf(t, made.Key); spec != "" {
		t.Fatalf("%s was filed with the spec %q, which no record gives", made.Key, spec)
	}
	if notes := w.Notes(t, path); !strings.Contains(notes, "Left out: the spec, which says what neither your words nor the records I read say") {
		t.Fatalf("the run's notes are %q, want the spec left out", notes)
	}
	before := w.Issues(t)
	asked := w.Ask(t, fileIssueInput("the lost rota", &api.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
	w.Ends(t, asked)
	if got, want := w.Replies(t, asked), "What should the title of the new issue be?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	w.Unchanged(t, before)
}
