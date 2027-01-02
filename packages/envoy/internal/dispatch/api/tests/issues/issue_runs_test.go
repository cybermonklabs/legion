//go:build testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type mixedRuns struct {
	testserver.TaskWorkflowRig
	path                                              string
	native, first, unplanned, second, waiting, beside string
	worker                                            testserver.TourCaller
	binding                                           string
}

func newRunsRig(t *testing.T, tour *testserver.RouteTour) testserver.TaskWorkflowRig {
	t.Helper()
	issue := tour.Issue(t)
	return testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue,
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func newMixedRuns(t *testing.T, trace pgx.QueryTracer) mixedRuns {
	t.Helper()
	rig := newRunsRig(t, testserver.NewRouteTourTracing(t, trace))
	mixed := mixedRuns{
		TaskWorkflowRig: rig,
		path:            "/api/v2/issues/" + rig.Issue.Key + "/runs",
		first:           uuid.NewString(), unplanned: uuid.NewString(), second: uuid.NewString(), waiting: uuid.NewString(),
		beside: uuid.NewString(),
	}
	mixed.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("apart"), apitest.GraphTask("later", "work", "apart"))
	team := uuid.NewString()
	mixed.native = mixed.Take(t, "work", team)
	mixed.worker = mixed.Worker(t, "issue-runs-worker")
	mixed.binding = mixed.Confirm(t, mixed.native, team, mixed.worker)
	mixed.write(t, mixed.first, "later", 1, map[string]any{"started_at": apitest.At(0), "session": "issue-runs-first"})
	mixed.write(t, mixed.unplanned, "aside", 1, map[string]any{"started_at": apitest.At(1)})
	mixed.write(t, mixed.second, "later", 2, map[string]any{"started_at": apitest.At(10)})
	mixed.write(t, mixed.waiting+"/commit-set", "later", 2, map[string]any{"start_commit": apitest.HeadX})
	mixed.write(t, mixed.beside, "work", 2, map[string]any{"started_at": apitest.At(11)})
	return mixed
}

func (mixed mixedRuns) write(t *testing.T, run, task string, generation int, fields map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "write the run "+run, mixed.Call(t, http.MethodPut, "/steps/"+run, mixed.Daemon, apitest.WithFields(map[string]any{
		"task": task, "step": 1, "kind": "step", "role": "implementer", "generation": generation,
	}, fields)), http.StatusOK)
}

func (mixed mixedRuns) made() []string {
	return []string{mixed.native, mixed.first, mixed.unplanned, mixed.second, mixed.waiting, mixed.beside}
}

func (mixed mixedRuns) holdAndAttest(t *testing.T) {
	t.Helper()
	issue := mixed.Issue.Key
	testserver.PublishRoleHolderSessionSet(t, mixed.Handler, issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: "ses-architect", Claim: testserver.ClaimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: testserver.ClaimTokenOf(issue, "tester")},
		{Role: "tester", Session: "ses-keyed", Claim: testserver.ClaimTokenOf(issue, "implementer"), WorksStep: true},
	})
	apitest.WantStatus(t, "write an attestation", mixed.Call(t, http.MethodPut, "/attestations/1/default/default/3", testserver.TourBearer("agent-token"), map[string]any{
		"actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue)),
		"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": apitest.HeadX, "read_head": apitest.HeadX, "verdict": "pass",
	}), http.StatusOK)
}

func runIDsInOrder(runs []apiissues.IssueRun) []string {
	ids := make([]string, len(runs))
	for index, run := range runs {
		ids[index] = run.ID
	}
	return ids
}

func sortedRunIDs(runs []apiissues.IssueRun) []string {
	ids := runIDsInOrder(runs)
	slices.Sort(ids)
	return ids
}

func sortedStepIDs(steps []model.StepRecord) []string {
	ids := make([]string, len(steps))
	for index, step := range steps {
		ids[index] = step.ID
	}
	slices.Sort(ids)
	return ids
}

func readAs[T any](t *testing.T, handler http.Handler, path, login string) T {
	t.Helper()
	return apitest.DecodeBody[T](t, apitest.WantStatus(t, "read "+path+" as "+login,
		apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK))
}

func TestTheRunsOfAnIssueAreWholeAndKeepTheirOrder(t *testing.T) {
	t.Parallel()
	mixed := newMixedRuns(t, nil)
	before := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	if got := runIDsInOrder(before.Runs); !slices.Equal(got, mixed.made()) {
		t.Fatalf("the runs are %v, want %v in the order in which they were made", got, mixed.made())
	}
	type place struct {
		task       string
		generation int64
	}
	want := []place{{"work", 1}, {"later", 1}, {"aside", 1}, {"later", 2}, {"later", 2}, {"work", 2}}
	for index, run := range before.Runs {
		if got := (place{run.Task, run.Generation}); got != want[index] {
			t.Errorf("the run %s is of %+v, want %+v", run.ID, got, want[index])
		}
	}
	var planned []string
	for _, task := range before.Tasks {
		planned = append(planned, task.Task)
	}
	if !slices.Equal(planned, []string{"work", "apart", "later"}) {
		t.Errorf("the tasks are %v, want those of the plan: work, apart and later", planned)
	}

	mixed.write(t, mixed.waiting, "later", 2, map[string]any{"started_at": apitest.At(-60)})
	mixed.write(t, mixed.second, "later", 2, map[string]any{"result": "passed", "ended_at": apitest.At(25)})
	after := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	if got := runIDsInOrder(after.Runs); !slices.Equal(got, mixed.made()) {
		t.Fatalf("after one run started and another ended the runs are %v, want the order %v of before", got, mixed.made())
	}
	if started := after.Runs[4].StartedAt; started == nil || !started.Equal(apitest.At(-60)) {
		t.Errorf("the run that waited started at %v, want %s", started, apitest.At(-60))
	}
	if ended := after.Runs[3]; ended.EndedAt == nil || ended.Result != "passed" {
		t.Errorf("the run that ended is %s, want its end and its result", apitest.AsJSON(t, ended))
	}
}

func TestTheRunsOfAnIssueTellWhatTheReadsTheyReplaceTell(t *testing.T) {
	t.Parallel()
	type records = []map[string]any
	mixed := newMixedRuns(t, nil)
	issue := mixed.Issue.Key
	mixed.holdAndAttest(t)
	reported := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the native run", mixed.Submit(t, mixed.native, mixed.binding, mixed.worker, report.Facts{
		Summary: "The summary of the run", Commit: apitest.TaskWorkflowHead, Body: "{}",
	}), http.StatusOK))
	apitest.SeedExec(t, mixed.Database, "rate the report of the native run, as the report of a retro is",
		`update workflow_run_reports set rating = 4, rating_reason = 'The plan fit the work.' where run_id = $1`, mixed.native)

	now := readAs[struct {
		Tasks        records         `json:"tasks"`
		Runs         records         `json:"runs"`
		Attestations records         `json:"attestations"`
		Holders      records         `json:"holders"`
		Revision     float64         `json:"holders_revision"`
		Next         json.RawMessage `json:"next"`
	}](t, mixed.Handler, mixed.path, "alice")
	if len(now.Runs) != len(mixed.made()) || len(now.Attestations) != 1 || len(now.Holders) != 3 || now.Revision == 0 {
		t.Fatalf("the runs answer holds %d runs, %d attestations and %d holders at revision %v, want %d, 1 and 3 at a revision",
			len(now.Runs), len(now.Attestations), len(now.Holders), now.Revision, len(mixed.made()))
	}
	if string(now.Next) != "null" {
		t.Errorf("the runs answer holds the next page %q, want null on an answer that leaves no run out", now.Next)
	}
	same := func(t *testing.T, what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the runs answer holds\n%s\nwant\n%s", what, apitest.AsJSON(t, got), apitest.AsJSON(t, want))
		}
	}
	for _, run := range now.Runs {
		if run["id"] == mixed.native && (run["report"] != reported.HandoffID || run["end_commit"] != apitest.TaskWorkflowHead ||
			run["rating"] != float64(4) || run["rating_reason"] != "The plan fit the work.") {
			t.Errorf("the reported run is %s, want its handoff %s, its commit and its rating", apitest.AsJSON(t, run), reported.HandoffID)
		}
		delete(run, "summary")
	}
	byID := func(runs records) map[string]map[string]any {
		held := make(map[string]map[string]any, len(runs))
		for _, run := range runs {
			held[run["id"].(string)] = run
		}
		return held
	}

	old := "/api/v2/issues/" + issue
	same(t, "GET "+old+"/steps", byID(now.Runs), byID(readAs[struct {
		Items records `json:"items"`
	}](t, mixed.Handler, old+"/steps?limit=200", "alice").Items))
	for path, tasks := range map[string]records{
		old + "/step-tasks": readAs[struct {
			Items records `json:"items"`
		}](t, mixed.Handler, old+"/step-tasks?limit=200", "alice").Items,
		"/api/v1/issues/" + issue + "/steps": readAs[struct {
			Tasks records `json:"tasks"`
		}](t, mixed.Handler, "/api/v1/issues/"+issue+"/steps", "alice").Tasks,
	} {
		var runs records
		for _, task := range tasks {
			for _, run := range task["steps"].([]any) {
				runs = append(runs, run.(map[string]any))
			}
		}
		same(t, "the runs of GET "+path, byID(now.Runs), byID(runs))
	}
	same(t, "GET "+old+"/attestations", now.Attestations, readAs[struct {
		Attestations records `json:"attestations"`
	}](t, mixed.Handler, old+"/attestations", "alice").Attestations)
	same(t, "GET "+old+"/role-holder-session-set", now.Holders, readAs[struct {
		Holders records `json:"holders"`
	}](t, mixed.Handler, old+"/role-holder-session-set", "alice").Holders)

	stepped := newRunsRig(t, mixed.RouteTour)
	stepped.SetPlan(t, map[string]any{"id": "work", "steps": []string{"implementer", "tester"}, "needs": []string{}},
		map[string]any{"id": "later", "steps": []string{"implementer"}, "needs": []string{"work"}})
	mixedRuns{TaskWorkflowRig: stepped}.write(t, uuid.NewString(), "work", 1, map[string]any{"started_at": apitest.At(0)})
	planned := readAs[struct {
		Tasks records `json:"tasks"`
	}](t, mixed.Handler, "/api/v2/issues/"+stepped.Issue.Key+"/runs", "alice").Tasks
	listed := readAs[struct {
		Items records `json:"items"`
	}](t, mixed.Handler, "/api/v2/issues/"+stepped.Issue.Key+"/step-tasks", "alice").Items
	for _, task := range listed {
		delete(task, "steps")
	}
	if len(planned) != 2 {
		t.Errorf("the runs answer holds the tasks %v, want the two of the plan", planned)
	}
	same(t, "the tasks of GET /step-tasks for a plan that names the steps of its tasks", planned, listed)

	type folded struct {
		Holders  []model.IssueRoleHolderRecord `json:"holders"`
		Revision *int64                        `json:"revision"`
	}
	runs := readAs[apiissues.IssueRuns](t, mixed.Handler, mixed.path, "alice")
	chosen := map[string]legionkit.IssueRoleHolderSetRecord{}
	for _, holder := range runs.Holders {
		if held, known := chosen[holder.Role]; !known || worksBefore(holder, held) {
			chosen[holder.Role] = holder
		}
	}
	for _, path := range []string{old + "/role-holder-set", "/api/v1/issues/" + issue + "/role-holders"} {
		answer := readAs[folded](t, mixed.Handler, path, "alice")
		if len(answer.Holders) != len(chosen) {
			t.Errorf("GET %s answers %+v, want one session of each role of %+v", path, answer.Holders, chosen)
		}
		for _, holder := range answer.Holders {
			if got := chosen[holder.Role]; got.Session != holder.Session || !got.RecordedAt.Equal(holder.RecordedAt) {
				t.Errorf("GET %s gives %s the holder %+v, and the runs answer gives it %+v", path, holder.Role, holder, got)
			}
		}
		if answer.Revision != nil && (runs.HoldersRevision == nil || *answer.Revision != *runs.HoldersRevision) {
			t.Errorf("GET %s answers the revision %d, and the runs answer %s", path, *answer.Revision, apitest.AsJSON(t, runs.HoldersRevision))
		}
	}
}

// TestTheRunsOfAnIssueGiveALimitedMemberNeitherItsHoldersNorItsAttestations reads one issue's runs as a full member, who
// gets each of the three parts, and as a limited member, whose answer does not hold their names. Both get every run.
func TestTheRunsOfAnIssueGiveALimitedMemberNeitherItsHoldersNorItsAttestations(t *testing.T) {
	t.Parallel()
	mixed := newMixedRuns(t, nil)
	mixed.holdAndAttest(t)
	testserver.SeedMember(t, mixed.Database, *api.ServerDepsForTest(mixed.Served), apitest.SightRestricted, "restricted", core.LegionProjectOfForTest(mixed.Issue.Key))
	cut := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, cut.Time())
	for _, read := range []struct {
		name, path string
		full       []string
	}{
		{"now", mixed.path, []string{"attestations", "holders", "holders_revision"}},
		{"at a past time", testserver.WithAsOf(t, mixed.path, cut), []string{"attestations"}},
	} {
		t.Run(read.name, func(t *testing.T) {
			full := readAs[map[string]json.RawMessage](t, mixed.Handler, read.path, "alice")
			limited := readAs[map[string]json.RawMessage](t, mixed.Handler, read.path, apitest.SightRestricted)
			for _, part := range read.full {
				if told := string(full[part]); told == "" || told == "[]" || told == "0" {
					t.Errorf("the answer to a full member holds %s %q, want what the issue has", part, told)
				}
			}
			for _, part := range []string{"attestations", "holders", "holders_revision"} {
				if told, there := limited[part]; there {
					t.Errorf("the answer to a limited member holds %s: %s", part, told)
				}
			}
			if !bytes.Equal(limited["runs"], full["runs"]) || !bytes.Equal(limited["tasks"], full["tasks"]) {
				t.Errorf("a limited member gets the runs %s and the tasks %s, want those of a full member: %s and %s", limited["runs"], limited["tasks"], full["runs"], full["tasks"])
			}
		})
	}
}

func worksBefore(left, right legionkit.IssueRoleHolderSetRecord) bool {
	if left.WorksStep != right.WorksStep {
		return left.WorksStep
	}
	return cmp.Or(left.RecordedAt.Compare(right.RecordedAt), strings.Compare(left.Session, right.Session)) > 0
}

func TestTheRunsOfAnIssueHoldARunWhoseLaunchOrPlanIsNotKnown(t *testing.T) {
	t.Parallel()
	rig := newRunsRig(t, testserver.NewRouteTour(t))
	path := "/api/v2/issues/" + rig.Issue.Key + "/runs"
	var order []string
	runOf := func(stage, id string) model.StepRecord {
		t.Helper()
		read := readAs[apiissues.IssueRuns](t, rig.Handler, path, "alice")
		if got := runIDsInOrder(read.Runs); read.Runs == nil || !slices.Equal(got, order) {
			t.Fatalf("%s: the runs are %v, want the array %v", stage, got, order)
		}
		for _, run := range read.Runs {
			if run.ID == id {
				return run.StepRecord
			}
		}
		return model.StepRecord{}
	}
	type member struct {
		name      string
		got, want any
	}
	same := func(stage string, members ...member) {
		t.Helper()
		for _, held := range members {
			if !reflect.DeepEqual(held.got, held.want) {
				t.Errorf("%s: the run has the %s %v, want %v", stage, held.name, held.got, held.want)
			}
		}
	}
	runOf("no run", "")

	planned := newRunsRig(t, rig.RouteTour)
	testserver.ActivateTaskTeamIssue(t, planned)
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the planning task",
		planned.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	planning := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the planning task", planned.Call(t, http.MethodPost,
		"/tasks/@plan/take", planned.Daemon, apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), custody.ReadinessRevision)), http.StatusOK)).Attempt
	before := readAs[apiissues.IssueRuns](t, rig.Handler, "/api/v2/issues/"+planned.Issue.Key+"/runs", "alice")
	if got := runIDsInOrder(before.Runs); !slices.Equal(got, []string{planning}) || len(before.Tasks) != 0 {
		t.Fatalf("an issue with no plan: the runs are %v with the tasks %v, want the planning run %s alone and no task", got, before.Tasks, planning)
	}
	planner := before.Runs[0]
	same("a planning run", member{"task", planner.Task, "@plan"}, member{"step", planner.Step, 1}, member{"kind", planner.Kind, "step"},
		member{"role", planner.Role, "planner"}, member{"generation", planner.Generation, int64(0)},
		member{"plan", planner.PlanDocument, (*model.StepPlanDocument)(nil)}, member{"session", planner.Session, ""})

	rig.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("again"))
	team := uuid.NewString()
	work := rig.Take(t, "work", team)
	order = append(order, work)
	bind := func(launch, binding string, worker testserver.TourCaller) {
		t.Helper()
		body := map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, work)}
		if worker.Token != "" {
			body["session"] = worker.Token
		}
		apitest.WantStatus(t, "bind the launch "+launch, rig.Call(t, http.MethodPut, "/runs/"+work+"/launches/"+launch+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK)
	}
	first, second := rig.Worker(t, "issue-runs-first-worker"), rig.Worker(t, "issue-runs-second-worker")
	firstBinding, secondBinding := uuid.NewString(), uuid.NewString()
	for _, stage := range []struct {
		name    string
		act     func()
		session string
		result  string
	}{
		{"a run without a launch", func() {}, "", ""},
		{"a launch without a session", func() { bind("1", firstBinding, testserver.TourCaller{}) }, "", ""},
		{"a launch with its session", func() { bind("1", firstBinding, first) }, first.Token, ""},
		{"a retired launch", func() {
			apitest.WantStatus(t, "retire the launch 1", rig.Call(t, http.MethodDelete, "/runs/"+work+"/launches/1", rig.Daemon, nil), http.StatusOK)
		}, first.Token, "stopped"},
		{"a second launch without a session", func() { bind("2", secondBinding, testserver.TourCaller{}) }, first.Token, "stopped"},
		{"a second launch with its session", func() { bind("2", secondBinding, second) }, second.Token, ""},
		{"a late report of the first launch", func() {
			late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the run late", rig.Submit(t, work, firstBinding, first,
				report.Facts{Summary: "Late", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
			if late.Status != "historical" {
				t.Fatalf("the late report is %q, want historical", late.Status)
			}
		}, second.Token, ""},
		{"a report of the second launch", func() {
			apitest.WantStatus(t, "report the run", rig.Serve(rig.ReportRequest(t, work, second, report.Submission{Launch: 2, BindingID: secondBinding,
				Facts: report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}}, uuid.NewString())), http.StatusOK)
		}, second.Token, "passed"},
	} {
		stage.act()
		run := runOf(stage.name, work)
		same(stage.name, member{"task", run.Task, "work"}, member{"step", run.Step, 1}, member{"generation", run.Generation, int64(1)},
			member{"attempt", run.Attempt, 1}, member{"session", run.Session, stage.session}, member{"result", run.Result, stage.result})
		if stage.session == "" {
			continue
		}
		for name, read := range readsOfRun(t, rig, work, "alice") {
			step := read()
			same(stage.name+" in "+name, member{"session", step["session"], stage.session}, member{"result", step["result"], stage.result})
		}
	}

	dropped := rig.Take(t, "again", team)
	order = append(order, dropped)
	same("a run that no launch has yet", member{"result", runOf("a run that no launch has yet", dropped).Result, ""})
	letGoOf(t, rig, "again", team, dropped)
	retaken := rig.Take(t, "again", team)
	order = append(order, retaken)
	gone, next := runOf("a run let go before a launch", dropped), runOf("the run after it", retaken)
	same("a run let go before a launch", member{"result", gone.Result, "stopped"}, member{"end", gone.EndedAt, (*time.Time)(nil)}, member{"attempt", gone.Attempt, 1})
	same("the run after it", member{"result", next.Result, ""}, member{"attempt", next.Attempt, 2})
	rig.SetPlan(t, apitest.GraphTask("work"))
	left := runOf("a run whose task left the plan before a launch", retaken)
	same("a run whose task left the plan before a launch", member{"result", left.Result, "stopped"}, member{"end", left.EndedAt, (*time.Time)(nil)}, member{"attempt", left.Attempt, 2})

	apitest.SeedExec(t, rig.Database, "name a plan that Dispatch does not hold",
		`update workflow_task_attempts set plan_id = $2 where issue_key = $1 and id = $3`, rig.Issue.Key, uuid.NewString(), work)
	unplanned := runOf("a run of a plan that is not held", work)
	same("a run of a plan that is not held", member{"task", unplanned.Task, "work"}, member{"role", unplanned.Role, "implementer"},
		member{"generation", unplanned.Generation, int64(0)}, member{"plan", unplanned.PlanDocument, (*model.StepPlanDocument)(nil)},
		member{"session", unplanned.Session, second.Token})

	apitest.SeedExec(t, rig.Database, "store a run without a role",
		`update workflow_task_attempts set task = task - 'role' where issue_key = $1 and id = $2`, rig.Issue.Key, work)
	apitest.WantStatus(t, "read a run that names no role", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"),
		http.StatusInternalServerError)
}

func letGoOf(t *testing.T, rig testserver.TaskWorkflowRig, task, team, attempt string, ended ...report.LaunchEnd) {
	t.Helper()
	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the release of "+task,
		rig.Call(t, http.MethodPost, "/tasks/"+task+"/release/close", rig.Daemon, report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK))
	apitest.WantStatus(t, "let go of "+task, rig.Call(t, http.MethodPost, "/tasks/"+task+"/release/open", rig.Daemon,
		report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: append([]report.LaunchEnd{}, ended...)}), http.StatusOK)
}

func TestTheRunsOfAnIssueAtAPastTime(t *testing.T) {
	t.Parallel()
	mixed := newMixedRuns(t, nil)
	live := func(tag string) *httptest.ResponseRecorder {
		t.Helper()
		return mixed.Serve(conditionalRead(t, mixed.path, tag))
	}
	type answer = map[string]any
	runsOf := func(read answer) []any { return read["runs"].([]any) }
	team := uuid.NewString()
	taken := mixed.Take(t, "apart", team)
	then := apitest.DecodeBody[answer](t, apitest.WantStatus(t, "read the runs before the cut", live(""), http.StatusOK))
	cut := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, cut.Time())

	mixed.write(t, mixed.first, "later", 1, map[string]any{"result": "passed", "ended_at": apitest.At(25)})
	mixed.write(t, mixed.waiting, "later", 2, map[string]any{"started_at": apitest.At(30)})
	mixed.write(t, uuid.NewString(), "later", 2, map[string]any{"started_at": apitest.At(40)})
	apitest.WantStatus(t, "report the native run", mixed.Submit(t, mixed.native, mixed.binding, mixed.worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	mixed.Confirm(t, taken, team, mixed.Worker(t, "issue-runs-later-worker"))
	now := apitest.WantStatus(t, "read the runs after the cut", live(""), http.StatusOK)
	if got := len(runsOf(apitest.DecodeBody[answer](t, now))); got != len(runsOf(then))+1 {
		t.Fatalf("the present answer holds %d runs, want the %d of before the cut and one more", got, len(runsOf(then)))
	}

	past := apitest.WantStatus(t, "read the runs at the cut", mixed.Serve(conditionalRead(t, testserver.WithAsOf(t, mixed.path, cut), "")), http.StatusOK)
	read := apitest.DecodeBody[answer](t, past)
	for _, member := range []string{"holders", "holders_revision"} {
		if value, given := read[member]; given {
			t.Errorf("the answer at the cut holds %s %v, and no record gives it", member, value)
		}
		delete(then, member)
	}
	launched := []string{"agent", "pull_request", "repo", "session", "start_commit", "type"}
	requireRunsOfThen(t, runsOf(then), runsOf(read), map[string][]string{mixed.native: launched, taken: launched})
	for _, member := range []string{"issue", "tasks", "attestations"} {
		if !reflect.DeepEqual(read[member], then[member]) {
			t.Errorf("the %s at the cut are %v, want the %v of then", member, read[member], then[member])
		}
	}

	liveTag, pastTag := now.Header().Get("ETag"), past.Header().Get("ETag")
	if liveTag == "" || pastTag == liveTag {
		t.Errorf("the present answer has the tag %q and the one at the cut %q, want two tags", liveTag, pastTag)
	}
	apitest.WantStatus(t, "read the cut with the present answer's tag",
		mixed.Serve(conditionalRead(t, testserver.WithAsOf(t, mixed.path, cut), liveTag)), http.StatusOK)
	if pastTag != "" {
		apitest.WantStatus(t, "read the present with the tag of the cut", live(pastTag), http.StatusOK)
	}
	apitest.WantStatus(t, "read the present with its own tag", live(liveTag), http.StatusNotModified)
}

func requireRunsOfThen(t *testing.T, then, read []any, absent map[string][]string) {
	t.Helper()
	if len(read) != len(then) {
		t.Fatalf("the answer at the cut holds %d runs, want the %d of then", len(read), len(then))
	}
	for index := range read {
		held, run := then[index].(map[string]any), read[index].(map[string]any)
		for member, value := range run {
			if !reflect.DeepEqual(value, held[member]) {
				t.Errorf("the run %v at the cut has the %s %v, want the %v of then", held["id"], member, value, held[member])
			}
		}
		var missing []string
		for member := range held {
			if _, given := run[member]; !given {
				missing = append(missing, member)
			}
		}
		if slices.Sort(missing); !slices.Equal(missing, absent[held["id"].(string)]) {
			t.Errorf("the run %v at the cut leaves out %v, want %v", held["id"], missing, absent[held["id"].(string)])
		}
	}
}

// TestTheReportOfARunIsTheHandoffThatItMade reads the report of each run in every read of an issue's runs, and the
// report's text beside it in the one read of them that gives it, before the reports and after them. A limited member
// gets the texts that the issue's workflow gives them.
func TestTheReportOfARunIsTheHandoffThatItMade(t *testing.T) {
	t.Parallel()
	rig := newRunsRig(t, testserver.NewRouteTour(t))
	_, cutNow := runsAndCutsOf(t, rig.RouteTour)
	rig.SetPlan(t, apitest.GraphTask("handed"), map[string]any{"id": "silent", "role": "retro", "needs": []string{"handed"}})
	team := uuid.NewString()
	var unreported string
	reported := func(task, body string) (run, handoff string) {
		t.Helper()
		run = rig.Take(t, task, team)
		worker := rig.Worker(t, "issue-runs-"+task)
		if unreported == "" {
			unreported = cutNow()
		}
		return run, apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the run of "+task, rig.Submit(t, run, rig.Confirm(t, run, team, worker), worker,
			report.Facts{Summary: "The summary of " + task, Commit: apitest.TaskWorkflowHead, Body: body}), http.StatusOK)).HandoffID
	}
	handed, made := reported("handed", "{}")
	silent, none := reported("silent", "")
	if made == "" || none != "" {
		t.Fatalf("the reports made the handoffs %q and %q, want one and none", made, none)
	}
	recorded, filed := uuid.NewString(), uuid.NewString()
	mixedRuns{TaskWorkflowRig: rig}.write(t, recorded, "aside", 1, map[string]any{
		"started_at": apitest.At(0), "ended_at": apitest.At(25), "result": "passed", "report": filed})

	key := rig.Issue.Key
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), apitest.SightRestricted, "restricted", core.LegionProjectOfForTest(key))
	summaries := map[string]any{handed: "The summary of handed", silent: "The summary of silent", recorded: nil}
	for _, read := range []struct {
		tail, login string
		want        map[string]any
	}{
		{"", "alice", summaries},
		{"", apitest.SightRestricted, summaries},
		{cutNow(), "alice", summaries},
		{unreported, "alice", map[string]any{handed: nil}},
	} {
		got := map[string]any{}
		for _, item := range readAs[map[string]any](t, rig.Handler, "/api/v2/issues/"+key+"/runs"+read.tail, read.login)["runs"].([]any) {
			run := item.(map[string]any)
			summary, told := run["summary"]
			if !told {
				t.Errorf("the runs%s as %s give the run %v no summary, want a text or null", read.tail, read.login, run["id"])
			}
			got[run["id"].(string)] = summary
		}
		if !reflect.DeepEqual(got, read.want) {
			t.Errorf("the runs%s as %s give the summaries %v, want %v", read.tail, read.login, got, read.want)
		}
	}

	workflow := map[string]any{recorded: nil}
	for _, attempt := range readAs[struct {
		Attempts []report.TaskAttempt `json:"attempts"`
	}](t, rig.Handler, "/api/v2/issues/"+key+"/workflow", apitest.SightRestricted).Attempts {
		if attempt.Report != nil {
			workflow[attempt.ID] = attempt.Report.Summary
		}
	}
	if !reflect.DeepEqual(workflow, summaries) {
		t.Errorf("the workflow gives a limited member the summaries %v, want those of the runs: %v", workflow, summaries)
	}

	want := map[string]any{handed: made, silent: nil, recorded: filed}
	for path, member := range map[string]string{
		"/api/v2/issues/" + key + "/runs":            "runs",
		"/api/v2/issues/" + key + "/runs" + cutNow(): "runs",
		"/api/v2/issues/" + key + "/steps":           "items",
		"/api/v2/issues/" + key + "/step-tasks":      "items",
		"/api/v1/issues/" + key + "/steps":           "tasks",
		"/api/v2/issues?include=steps&key=" + key:    "items",
	} {
		got := map[string]any{}
		for _, item := range readAs[map[string]any](t, rig.Handler, path, "alice")[member].([]any) {
			runs, nested := item.(map[string]any)["steps"].([]any)
			if !nested {
				runs = []any{item}
			}
			for _, item := range runs {
				run := item.(map[string]any)
				got[run["id"].(string)] = run["report"]
				if _, told := run["summary"]; told != (member == "runs") {
					t.Errorf("GET %s gives a run a summary: %v, want one in the read of the runs alone", path, told)
				}
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("GET %s gives the runs the reports %v, want %v", path, got, want)
		}
	}
}

func runsAndCutsOf(t *testing.T, tour *testserver.RouteTour) (runs func(key, tail string) []any, cutNow func() string) {
	t.Helper()
	runs = func(key, tail string) []any {
		t.Helper()
		return readAs[map[string]any](t, tour.Handler, "/api/v2/issues/"+key+"/runs"+tail, "alice")["runs"].([]any)
	}
	cutNow = func() string {
		t.Helper()
		cut := apitest.DatabaseCut(t, tour.Database)
		apitest.AwaitDatabasePast(t, tour.Database, cut.Time())
		return strings.TrimPrefix(testserver.WithAsOf(t, "/", cut), "/")
	}
	return runs, cutNow
}

func TestARunThatAContinuedImportBroughtIsItsOldRecordAtAPastTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	runs, cutNow := runsAndCutsOf(t, rig.RouteTour)
	early := cutNow()
	plan := apitest.DefaultPlanBody(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key)), 1)
	plan["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "tester", "acceptance:owner"}}}
	apitest.WantStatus(t, "write the plan that the import replaces", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, plan), http.StatusOK)
	rig.WriteEarlierTester(t, nil, nil)
	path := "/api/v2/issues/" + rig.Issue.Key + "/runs"
	before, unimported := readAs[apiissues.IssueRuns](t, rig.Handler, path, "alice"), cutNow()
	if len(before.Tasks) != 1 || !slices.ContainsFunc(before.Tasks[0].Planned, func(step model.PlannedStep) bool {
		return step.Step == 2 && step.State == contracts.PlannedStepRunning
	}) {
		t.Fatalf("before the import the tasks are %+v, want one whose second step is running", before.Tasks)
	}
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-0123456789abcdef").Token, testserver.TesterWithEmptyPlan)
	held, recorded := runs(rig.Issue.Key, ""), cutNow()
	if len(held) != 1 || held[0].(map[string]any)["id"] != continued.Attempt["id"] {
		t.Fatalf("before the import is continued the runs are %v, want the record of %v", held, continued.Attempt["id"])
	}
	continueTheImport(t, rig, continued)
	if now := runs(rig.Issue.Key, ""); len(now) != 1 || now[0].(map[string]any)["id"] != continued.Attempt["id"] {
		t.Fatalf("after the import is continued the runs are %v, want %v alone", now, continued.Attempt["id"])
	}
	if before := runs(rig.Issue.Key, early); len(before) != 0 {
		t.Errorf("at a time after the start of the run and before its record the runs are %v, want none: Dispatch did not hold the run then", before)
	}
	requireRunsOfThen(t, held, runs(rig.Issue.Key, recorded), nil)

	task, team, run := continued.Attempt["task"].(string), continued.Attempt["team_run"].(string), continued.Attempt["id"].(string)
	letGoOf(t, rig, task, team, run, report.LaunchEnd{Attempt: run, Number: 1,
		BindingID: continued.Attempt["launches"].([]map[string]any)[0]["binding_id"].(string)})
	letGo := map[string][]string{run: {"ended_at", "model", "result"}}
	requireRunsOfThen(t, held, runs(rig.Issue.Key, recorded), letGo)
	requireRunsOfThen(t, held, runs(rig.Issue.Key, unimported), letGo)
	if past := readAs[apiissues.IssueRuns](t, rig.Handler, path+unimported, "alice").Tasks; !reflect.DeepEqual(past, before.Tasks) {
		t.Errorf("at a time before the import the tasks are %+v, want those of then %+v", past, before.Tasks)
	}
	again := rig.Take(t, task, team)
	then := runs(rig.Issue.Key, "")
	if len(then) != 2 || then[1].(map[string]any)["id"] != again || then[1].(map[string]any)["attempt"] != float64(2) {
		t.Fatalf("after the task is taken again the runs are %v, want %s as the second attempt", then, again)
	}
	if result := then[0].(map[string]any)["result"]; result != "stopped" {
		t.Errorf("the continued run that its task let go has the result %q, want stopped", result)
	}
	letGo[again] = []string{"result"}
	requireRunsOfThen(t, []any{held[0], then[1]}, runs(rig.Issue.Key, cutNow()), letGo)
}

func endFirstLaunchNow(t *testing.T, rig testserver.TaskWorkflowRig, continued testserver.TaskContinuation) {
	t.Helper()
	at := apitest.DatabaseClock(t, rig.Database)
	apitest.WantStatus(t, "end the launch", rig.Call(t, http.MethodPut, "/runs/"+continued.Attempt["id"].(string)+"/launches/1/execution", rig.Daemon,
		report.LaunchExecution{TeamRun: continued.Attempt["team_run"].(string), EndedAt: &at,
			BindingID: continued.Attempt["launches"].([]map[string]any)[0]["binding_id"].(string)}), http.StatusOK)
}

func TestARunThatAContinuedImportBroughtNamesWhatItsLaterLaunchHidesAtAPastTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	runs, cutNow := runsAndCutsOf(t, rig.RouteTour)
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-0123456789abcdef").Token, testserver.TesterWithEmptyPlan)
	continueTheImport(t, rig, continued)
	run, held := continued.Attempt["id"].(string), runs(rig.Issue.Key, "")
	endFirstLaunchNow(t, rig, continued)
	apitest.WantStatus(t, "retire the launch 1", rig.Call(t, http.MethodDelete, "/runs/"+run+"/launches/1", rig.Daemon, nil), http.StatusOK)
	stopped, between := runs(rig.Issue.Key, "")[0].(map[string]any), cutNow()
	if stopped["ended_at"] == nil || stopped["result"] != "stopped" {
		t.Fatalf("between its two launches the run has the end %v and the result %q, want an end and stopped", stopped["ended_at"], stopped["result"])
	}
	undated := map[string][]string{run: {"ended_at", "model", "result"}}
	requireRunsOfThen(t, held, runs(rig.Issue.Key, between), undated)

	next := rig.Worker(t, "issue-runs-next-worker")
	apitest.WantStatus(t, "bind the launch 2", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": continued.Attempt["team_run"], "session": next.Token, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, run)}), http.StatusOK)
	requireRunsOfThen(t, held, runs(rig.Issue.Key, between), undated)
	if now := runs(rig.Issue.Key, "")[0].(map[string]any); now["ended_at"] != nil || now["result"] != "" {
		t.Errorf("with its second launch the run has the end %v and the result %q, want neither", now["ended_at"], now["result"])
	}
}

func readsOfRun(t *testing.T, rig testserver.TaskWorkflowRig, id, login string) map[string]func() map[string]any {
	t.Helper()
	type answer = map[string]any
	runOf := func(what string, records []any) answer {
		t.Helper()
		for _, record := range records {
			if run := record.(answer); run["id"] == id {
				return run
			}
		}
		t.Fatalf("%s holds no run %s: %v", what, id, records)
		return nil
	}
	stepsOf := func(tasks []any) (steps []any) {
		for _, task := range tasks {
			steps = append(steps, task.(answer)["steps"].([]any)...)
		}
		return steps
	}
	return map[string]func() answer{
		"the runs": func() answer {
			return runOf("the runs", readAs[answer](t, rig.Handler, "/api/v2/issues/"+rig.Issue.Key+"/runs", login)["runs"].([]any))
		},
		"the steps of /api/v1": func() answer {
			return runOf("the steps of /api/v1", stepsOf(readAs[answer](t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key+"/steps", login)["tasks"].([]any)))
		},
		"the steps of /api/v2": func() answer {
			return runOf("the steps of /api/v2", readAs[answer](t, rig.Handler, "/api/v2/issues/"+rig.Issue.Key+"/steps", login)["items"].([]any))
		},
		"the step-tasks": func() answer {
			return runOf("the step-tasks", stepsOf(readAs[answer](t, rig.Handler, "/api/v2/issues/"+rig.Issue.Key+"/step-tasks", login)["items"].([]any)))
		},
		"the list with its steps": func() answer {
			for _, item := range readAs[answer](t, rig.Handler, "/api/v2/issues?include=steps&limit=20", login)["items"].([]any) {
				if issue := item.(answer); issue["key"] == rig.Issue.Key {
					return runOf("the list with its steps", issue["steps"].([]any))
				}
			}
			t.Fatalf("the list holds no issue %s", rig.Issue.Key)
			return nil
		},
	}
}

func TestARunThatAContinuedImportBroughtEndsAsItsReportSays(t *testing.T) {
	t.Parallel()
	type answer = map[string]any
	rig := testserver.NewTaskWorkflowRig(t)
	runs, cutNow := runsAndCutsOf(t, rig.RouteTour)
	const session = "session-0123456789abcdef"
	worker := rig.Worker(t, session)
	continued := testserver.PrepareTaskContinuation(t, rig, worker.Token, testserver.TesterWithEmptyPlan)
	id := continued.Attempt["id"].(string)
	launch := continued.Attempt["launches"].([]map[string]any)[0]
	launch["placement"].(map[string]any)["repository"] = apitest.SettlementRepo
	continueTheImport(t, rig, continued)
	reads := readsOfRun(t, rig, id, "alice")
	before := map[string]answer{}
	for name, read := range reads {
		before[name] = read()
		if before[name]["result"] != "" || before[name]["ended_at"] != nil {
			t.Errorf("%s: the continued run has the result %v and the end %v before its report, want neither", name, before[name]["result"], before[name]["ended_at"])
		}
	}
	then, unreported := runs(rig.Issue.Key, ""), cutNow()
	endFirstLaunchNow(t, rig, continued)
	for name, read := range reads {
		if got := read(); got["ended_at"] == nil || got["result"] != "" || got["session"] != session {
			t.Errorf("%s: with its launch over and no report the run has the end %v, the result %v and the session %v, want an end, no result and %s",
				name, got["ended_at"], got["result"], got["session"], session)
		}
	}
	between := cutNow()
	failTheCheckAt(t, rig, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	reported := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the continued run", rig.Submit(t, id, launch["binding_id"].(string), worker,
		report.Facts{Summary: "Tested to the end", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: `{"tested":"HEAD"}`}), http.StatusOK))

	nameOtherFacts(t, rig, id)

	for name, read := range reads {
		got, want := read(), before[name]
		want["result"], want["report"], want["end_commit"] = "failed", reported.HandoffID, apitest.TaskWorkflowHead
		want["session"], want["model"], want["start_commit"] = session, "provider/ran", apitest.HeadX
		want["repo"], want["pull_request"], want["rating"], want["rating_reason"] = apitest.SettlementRepo, float64(7), float64(4), "It held."
		if got["ended_at"] == nil {
			t.Errorf("%s: the continued run has no end after its report", name)
		}
		want["ended_at"] = got["ended_at"]
		if name == "the runs" {
			want["summary"] = "Tested to the end"
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the continued run is %v after its report, want %v", name, got, want)
		}
	}
	requireRunsOfThen(t, then, runs(rig.Issue.Key, unreported), nil)
	requireRunsOfThen(t, then, runs(rig.Issue.Key, between), map[string][]string{id: {"ended_at", "model", "result"}})

	after, undated := runs(rig.Issue.Key, ""), map[string][]string{id: {"model", "result"}}
	for _, run := range after {
		if next := run.(answer)["id"].(string); next != id {
			undated[next] = []string{"result"}
		}
	}
	requireRunsOfThen(t, after, runs(rig.Issue.Key, cutNow()), undated)
}

func nameOtherFacts(t *testing.T, rig testserver.TaskWorkflowRig, id string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "give the launch and the report values that the old record does not hold", `
		with launched as (
			update workflow_run_launches set ended_at = coalesce(ended_at, clock_timestamp()), execution_model = 'provider/ran', placement = placement || jsonb_build_object('pull_request', 7, 'revision', $2::text)
			where run_id = $1
		)
		update workflow_run_reports set rating = 4, rating_reason = 'It held.' where run_id = $1`, id, apitest.HeadX)
}

func continueTheImport(t *testing.T, rig testserver.TaskWorkflowRig, continued testserver.TaskContinuation) {
	t.Helper()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, continued.Body(continued.Attempt)),
		continued.Import, continued.Plan, 1)
}

func TestAContinuedRunWhoseNewestLaunchHasNoSessionStopsInEveryRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	worker := rig.Worker(t, "session-0123456789abcdef")
	continued := testserver.PrepareTaskContinuation(t, rig, worker.Token, testserver.TesterWithEmptyPlan)
	continueTheImport(t, rig, continued)
	run := continued.Attempt["id"].(string)
	launches := "/runs/" + run + "/launches/"
	retire := func(launch string) {
		t.Helper()
		apitest.WantStatus(t, "retire the launch "+launch, rig.Call(t, http.MethodDelete, launches+launch, rig.Daemon, nil), http.StatusOK)
	}
	endFirstLaunchNow(t, rig, continued)
	retire("1")
	for _, stage := range []struct {
		name string
		act  func()
	}{
		{"with its launch retired", func() {}},
		{"with a second launch that has no session yet", func() {
			apitest.WantStatus(t, "bind the launch 2", rig.Call(t, http.MethodPut, launches+"2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
				"team_run": continued.Attempt["team_run"], "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, run)}), http.StatusOK)
		}},
		{"with that launch retired before it had one", func() { retire("2") }},
	} {
		stage.act()
		for name, read := range readsOfRun(t, rig, run, "alice") {
			if step := read(); step["result"] != "stopped" || step["ended_at"] == nil || step["session"] != "session-0123456789abcdef" {
				t.Errorf("%s: the run %s has the result %v, the end %v and the session %v, want stopped, the end and the session of its first launch",
					name, stage.name, step["result"], step["ended_at"], step["session"])
			}
		}
	}
}

// TestThePullRequestOfAHiddenRunIsTheOneOfTheLaunchThatIsShown: while the newest launch has no
// session, the pull request kept back from a reader is the one of the launch that the run shows.
func TestThePullRequestOfAHiddenRunIsTheOneOfTheLaunchThatIsShown(t *testing.T) {
	t.Parallel()
	const hidden = "PULLTEAM"
	rig := testserver.NewTaskWorkflowRig(t)
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-0123456789abcdef").Token, testserver.TesterWithEmptyPlan)
	continued.Attempt["launches"].([]map[string]any)[0]["placement"].(map[string]any)["repository"] = apitest.SettlementRepo
	continueTheImport(t, rig, continued)
	run := continued.Attempt["id"].(string)
	nameOtherFacts(t, rig, run)
	apitest.WantStatus(t, "retire the launch 1", rig.Call(t, http.MethodDelete, "/runs/"+run+"/launches/1", rig.Daemon, nil), http.StatusOK)
	apitest.WantStatus(t, "bind the launch 2", rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/2"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": continued.Attempt["team_run"], "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, run)}), http.StatusOK)
	testserver.CreateTestIssue(t, rig.Handler, hidden, "An issue of the team's project")
	apitest.SeedExec(t, rig.Database, "give the run to that team", `update workflow_task_attempts set team_project = $2 where id = $1`, run, hidden)
	plans, err := workflowstore.IssuesPlans(t.Context(), rig.Database.Pool, []string{rig.Issue.Key})
	if err != nil {
		t.Fatal(err)
	}
	var kept []workflowstore.StepPullRequest
	seen, _, err := workflowstore.IssueNativeSteps(t.Context(), rig.Database.Pool, rig.Issue.Key, plans[rig.Issue.Key].Versions,
		func(project string) bool { return project != hidden }, func(model.StepRecord) {},
		func(_ string, pull workflowstore.StepPullRequest) { kept = append(kept, pull) })
	if err != nil {
		t.Fatal(err)
	}
	if want := []workflowstore.StepPullRequest{{Repo: apitest.SettlementRepo, Number: 7}}; len(seen) != 0 || !reflect.DeepEqual(kept, want) {
		t.Errorf("for a reader who does not see the team the read shows %v and keeps back the pull requests %v, want no run and %v", seen, kept, want)
	}
}

func TestAContinuedRunOfAHiddenTeamIsItsOldRecordForAReaderWhoDoesNotSeeTheTeam(t *testing.T) {
	t.Parallel()
	const hidden = "RUNTEAM"
	rig := testserver.NewTaskWorkflowRig(t)
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-0123456789abcdef").Token, testserver.TesterWithEmptyPlan)
	continueTheImport(t, rig, continued)
	run := continued.Attempt["id"].(string)
	before := map[string]map[string]any{}
	for name, read := range readsOfRun(t, rig, run, "bob") {
		before[name] = read()
	}
	endFirstLaunchNow(t, rig, continued)
	apitest.WantStatus(t, "retire the launch 1", rig.Call(t, http.MethodDelete, "/runs/"+run+"/launches/1", rig.Daemon, nil), http.StatusOK)
	testserver.CreateTestIssue(t, rig.Handler, hidden, "An issue of the team's project")
	apitest.SeedExec(t, rig.Database, "make the team's project private", `update projects set visibility = 'private' where key = $1`, hidden)
	apitest.SeedExec(t, rig.Database, "give the run to that team", `update workflow_task_attempts set team_project = $2 where id = $1`, run, hidden)
	for name, read := range readsOfRun(t, rig, run, "alice") {
		if step := read(); step["result"] != "stopped" || step["ended_at"] == nil {
			t.Errorf("%s: for a reader who sees the team the run has the result %v and the end %v, want stopped and an end", name, step["result"], step["ended_at"])
		}
	}
	for name, read := range readsOfRun(t, rig, run, "bob") {
		if step := read(); !reflect.DeepEqual(step, before[name]) {
			t.Errorf("%s: for a reader who does not see the team the run is %v, want its old record %v", name, step, before[name])
		}
	}
}

func TestAStepThatHasAnEndOfItsOwnKeepsItWhenItsImportIsContinued(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	continued := testserver.PrepareTaskContinuation(t, rig, rig.Worker(t, "session-0123456789abcdef").Token, testserver.TesterPassed)
	reads, before := readsOfRun(t, rig, continued.Attempt["id"].(string), "alice"), map[string]map[string]any{}
	for name, read := range reads {
		before[name] = read()
	}
	continueTheImport(t, rig, continued)
	nameOtherFacts(t, rig, continued.Attempt["id"].(string))
	for name, read := range reads {
		if got := read(); got["result"] != "passed" || got["ended_at"] == nil || !reflect.DeepEqual(got, before[name]) {
			t.Errorf("%s: after the import is continued the step is %v, want the one of before %v", name, got, before[name])
		}
	}
}

func failTheCheckAt(t *testing.T, rig testserver.TaskWorkflowRig, repo, head string) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		with state as (
			insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, reason, roles, event_seq)
			values ($1, $2, $3, 'proof', $4, 1, 'no', 'fail', '{tester}', 1)
		), serial as (
			insert into check_state_serials (issue_key, serial, verification_serial) values ($1, 1, 1)
			on conflict (issue_key) do update set serial = excluded.serial, verification_serial = excluded.verification_serial
		)
		insert into check_state_sets (issue_key, repo, head_sha, checks, event_seq, verification_serial, pull_checks)
		values ($1, $2, $3, '{proof}', 1, 1, '{"event_seq": 1, "verification_version": 0, "pulls": [],
			"revision_checks": [{"check": "proof", "state": "no", "reason": "fail", "results": []}]}')
	`, rig.Issue.Key, repo, head, rig.Issue.Document); err != nil {
		t.Fatalf("store a failed check at %s: %v", head, err)
	}
}

func TestTheTakenRunsOfAnIssueAtAPastTimeNameWhatNoRecordGives(t *testing.T) {
	t.Parallel()
	rig := newRunsRig(t, testserver.NewRouteTour(t))
	runs, cutNow := runsAndCutsOf(t, rig.RouteTour)
	_, imported := taskImportOfWorkAlone(t, rig.RouteTour, core.ApiRouteForTest{})
	importing := testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: apitest.TourIssue{Key: imported.Path["key"]}}
	run := imported.Body.(map[string]any)["attempts"].([]any)[0].(map[string]any)
	run["started_at"] = apitest.At(0)

	rig.SetPlan(t, apitest.GraphTask("reported"), apitest.GraphTask("relaunched"), apitest.GraphTask("dropped"))
	teams := []string{uuid.NewString(), uuid.NewString()}
	dropped := rig.Take(t, "dropped", teams[1])
	reported, relaunched := rig.Take(t, "reported", teams[0]), rig.Take(t, "relaunched", teams[1])
	worker, next := rig.Worker(t, "issue-runs-reporter"), rig.Worker(t, "issue-runs-next")
	apitest.WantStatus(t, "report the run", rig.Submit(t, reported, rig.Confirm(t, reported, teams[0], worker), worker,
		report.Facts{Summary: "Finished", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	rig.Confirm(t, relaunched, teams[1], worker)
	apitest.WantStatus(t, "retire the first launch", rig.Call(t, http.MethodDelete, "/runs/"+relaunched+"/launches/1", rig.Daemon, nil), http.StatusOK)
	apitest.WantStatus(t, "bind the second launch", rig.Call(t, http.MethodPut, "/runs/"+relaunched+"/launches/2"+apitest.DurableReportBind, rig.Daemon,
		map[string]any{"team_run": teams[1], "session": next.Token, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, relaunched)}), http.StatusOK)
	then, cut := runs(rig.Issue.Key, ""), cutNow()
	letGoOf(t, rig, "dropped", teams[1], dropped)
	rig.Take(t, "dropped", teams[1])
	requireRunsOfThen(t, then, runs(rig.Issue.Key, cut), map[string][]string{
		dropped:    {"result"},
		reported:   {"result"},
		relaunched: {"agent", "ended_at", "model", "pull_request", "repo", "result", "session", "start_commit", "type"},
	})

	apitest.WantStatus(t, "import a run", importing.Call(t, http.MethodPut, "/workflow/import", imported.As, imported.Body), http.StatusOK)
	then = runs(importing.Issue.Key, "")
	if len(then) != 1 || then[0].(map[string]any)["id"] != run["id"] {
		t.Fatalf("after the import the runs are %v, want the imported run %v", then, run["id"])
	}
	if before := runs(importing.Issue.Key, cut); len(before) != 0 {
		t.Errorf("at a time before the import the runs are %v, want none: Dispatch did not hold the run then", before)
	}
	cut = cutNow()
	apitest.SeedExec(t, rig.Database, "date the imported report after the cut, as a migration does",
		`update workflow_run_reports set received_at = clock_timestamp() where issue_key = $1`, importing.Issue.Key)
	requireRunsOfThen(t, then, runs(importing.Issue.Key, cut), map[string][]string{
		run["id"].(string): {"agent", "end_commit", "pull_request", "rating", "rating_reason", "repo", "report", "result", "session", "start_commit", "summary", "type"},
	})
}

func conditionalRead(t *testing.T, path, tag string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	return request
}

func TestTheRunsOfAnIssueRefuseWhatNoRecordGivesAtAPastTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	issue := testserver.CreateTestIssue(t, handler, "LEG", "An issue made after the cut")
	path := "/api/v2/issues/" + issue + "/runs"
	get := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	}
	apitest.RequireRefused(t, get(testserver.WithAsOf(t, path, cut)), http.StatusNotFound, "ISSUE_NOT_FOUND")
	later := asof.CutAt(apitest.DatabaseClock(t, database))
	apitest.AwaitDatabasePast(t, database, later.Time())
	apitest.RequireRefused(t, get(testserver.WithAsOf(t, path+"?include=conversation_sessions", later)), http.StatusBadRequest, "AS_OF_NOT_SERVED")
	apitest.WantStatus(t, "read an issue with no plan and no run at a past time", get(testserver.WithAsOf(t, path, later)), http.StatusOK)
}

func TestTheRunsOfAnIssueHideTheRunsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.BrokerTestProject)
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with the runs of two projects", nil)
	hidden, seen := uuid.NewString(), uuid.NewString()
	for minute, run := range []struct{ project, id string }{{apitest.PrivateTestProject, hidden}, {apitest.BrokerTestProject, seen}} {
		token := "issue-runs-daemon-" + run.project
		rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, run.project))
		apitest.RequireTaken(t, "write the run of "+run.project, rig.Send(t, token, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+run.id,
			apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(run.project)), map[string]any{"started_at": apitest.At(minute)})), http.StatusOK)
	}
	rig.MakePrivate(t)

	daemon, agent := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject), apitest.LiveNamedToken(rig.Caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.PrivateTestProject}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-outsiders-agent-that-names-it"
	rig.Broker.Says(daemonToken, daemon)
	rig.Broker.Says(agentToken, agent)
	byToken := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	byPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	for _, reader := range []struct {
		name string
		read func(path string) *httptest.ResponseRecorder
		want []string
	}{
		{"the hidden project's owner", byPerson(apitest.BrokerTestPerson), []string{hidden, seen}},
		{"an agent that names the hidden project", byToken(apitest.NamingToken), []string{hidden, seen}},
		{"the hidden project's own daemon for an outsider", byToken(daemonToken), []string{hidden, seen}},
		{"an agent that names another project", byToken(apitest.ScopedToken), []string{seen}},
		{"an outsider's agent that names the hidden project", byToken(agentToken), []string{seen}},
		{"an outsider", byPerson(apitest.SightOutsider), []string{seen}},
		{"a restricted member", byPerson(apitest.SightRestricted), []string{seen}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			old := apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, apitest.WantStatus(t, "read the steps",
				reader.read("/api/v2/issues/"+issue+"/steps"), http.StatusOK))
			for _, path := range []string{"/api/v2/issues/" + issue + "/runs", testserver.WithAsOf(t, "/api/v2/issues/"+issue+"/runs", cut)} {
				response := apitest.WantStatus(t, "read "+path, reader.read(path), http.StatusOK)
				read := apitest.DecodeBody[apiissues.IssueRuns](t, response)
				if got := runIDsInOrder(read.Runs); !slices.Equal(got, reader.want) {
					t.Errorf("GET %s answers the runs %v, want %v", path, got, reader.want)
				}
				if got, want := sortedRunIDs(read.Runs), sortedStepIDs(old.Items); !slices.Equal(got, want) {
					t.Errorf("GET %s answers the runs %v, and the steps read %v", path, got, want)
				}
				for index, run := range read.Runs {
					if run.Attempt != index+1 {
						t.Errorf("GET %s gives the run %s the attempt %d, want %d, its place among the runs that the reader sees", path, run.ID, run.Attempt, index+1)
					}
				}
				if body := response.Body.String(); len(reader.want) == 1 && (strings.Contains(body, hidden) || strings.Contains(body, apitest.PrivateTestProject)) {
					t.Errorf("GET %s names the hidden run or its project: %s", path, body)
				}
			}
		})
	}
}

func TestTheRunsOfAnIssueHideTheNativeRunOfAHiddenTeam(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	taker, team, attempt := issuestest.TakeNativeStepFromPrivateTeam(t, source)
	worker := taker.Worker(t, "issue-runs-private-team")
	outsider := testserver.OutageByItsDaemon(t, source.RouteTour, source.Project(t), nil).As
	requireRunsOfTheTeam(t, source, attempt, taker.Daemon, outsider)
	apitest.WantStatus(t, "confirm the private team's launch", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, attempt)}), http.StatusOK)
	requireRunsOfTheTeam(t, source, attempt, taker.Daemon, outsider)
}

func requireRunsOfTheTeam(t *testing.T, source testserver.TaskWorkflowRig, attempt string, team, outsider testserver.TourCaller) {
	t.Helper()
	for _, reader := range []struct {
		name   string
		caller testserver.TourCaller
		want   []string
	}{
		{"the team's daemon", team, []string{attempt}},
		{"another project's daemon", outsider, []string{}},
	} {
		response := apitest.WantStatus(t, "read the runs as "+reader.name, source.Call(t, http.MethodGet, "/runs", reader.caller, nil), http.StatusOK)
		if got := runIDsInOrder(apitest.DecodeBody[apiissues.IssueRuns](t, response).Runs); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads the runs %v, want %v", reader.name, got, reader.want)
		}
		if body := response.Body.String(); len(reader.want) == 0 && strings.Contains(body, attempt) {
			t.Errorf("the answer to %s names the hidden run: %s", reader.name, body)
		}
	}
}

func TestTheRunsOfAnIssueDoNotMixOldAccessWithNewRuns(t *testing.T) {
	t.Parallel()
	const project = "RUNSNAP"
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := testserver.CreateTestIssue(t, writer, project, "An issue that turns private")
	path := "/api/v2/issues/" + issue + "/runs"
	var run string
	commits.Arm(func() {
		run = apitest.StartRun(t, writer, project, issue, "work", "implementer", 1, 1, apitest.StepStart)
		testserver.MakeProjectPrivate(t, database, deps, project)
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	if !commits.Fired() || run == "" {
		t.Fatal("no run landed while the request read project access")
	}
	apitest.RequireRefused(t, response, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if got := runIDsInOrder(readAs[apiissues.IssueRuns](t, handler, path, "alice").Runs); !slices.Equal(got, []string{run}) {
		t.Errorf("the owner reads the runs %v, want the new run %s", got, run)
	}
}

func TestTheRunsOfAnIssueTakeTheSameStatementsForAnyNumberOfRuns(t *testing.T) {
	t.Parallel()
	trips := &testserver.RoundTrips{}
	mixed := newMixedRuns(t, trips)
	count := func(path string) []string {
		t.Helper()
		trips.Take()
		apitest.WantStatus(t, "read "+path, apitest.CountedGet(t, mixed.Handler, path), http.StatusOK)
		return trips.Take()
	}
	cut := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, cut.Time())
	paths := []string{mixed.path, testserver.WithAsOf(t, mixed.path, cut)}
	few := make([][]string, len(paths))
	for index, path := range paths {
		count(path)
		few[index] = count(path)
	}
	for index := range 60 {
		mixed.write(t, uuid.NewString(), []string{"later", "aside", "another"}[index%3], 1+index%2,
			map[string]any{"started_at": apitest.StepStart.Add(time.Duration(index) * time.Hour)})
	}
	apitest.SeedExec(t, mixed.Database, "copy the native run five times", `
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		select issue_key, gen_random_uuid(), task_key, task_id, team_run, team_project, plan_id, plan_version, task
		from workflow_task_attempts, generate_series(1, 5) where issue_key = $1 and id = $2`, mixed.Issue.Key, mixed.native)
	apitest.SeedExec(t, mixed.Database, "copy its launch for each", `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement)
		select a.issue_key, a.id, l.launch, a.id::text, l.kind, l.place, l.start_no, l.session, gen_random_uuid(), l.agent_key, l.placement
		from workflow_task_attempts a join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = $2
		where a.issue_key = $1 and a.id <> $2`, mixed.Issue.Key, mixed.native)
	later := apitest.DatabaseCut(t, mixed.Database)
	apitest.AwaitDatabasePast(t, mixed.Database, later.Time())
	paths[1] = testserver.WithAsOf(t, mixed.path, later)
	for index, path := range paths {
		if many := count(path); len(many) != len(few[index]) {
			t.Errorf("GET %s sends %d statements with 65 more runs, 5 of them native, and %d before, want the same number:\n%s",
				path, len(many), len(few[index]), strings.Join(many, "\n---\n"))
		}
	}
	for table, want := range map[string]int{
		"public.workflow_task_attempts a": 1, "issue_role_session_holders": 1, "'attestation_run'": 1,
	} {
		got := 0
		for _, statement := range few[0] {
			if strings.Contains(statement, table) {
				got++
			}
		}
		if got != want {
			t.Errorf("a read of the runs names %s in %d statements, want %d", table, got, want)
		}
	}
}
