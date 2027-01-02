//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheReviewerFallbackRequiresATaskWithoutATester(t *testing.T) {
	for _, row := range []struct{ name, steps, want string }{
		{"reviewer-only", "implementer reviewer acceptance:owner", model.PassStandsYes},
		{"tester-assigned", "implementer tester reviewer acceptance:owner", model.PassStandsNo},
	} {
		t.Run(row.name, func(t *testing.T) {
			const repo = "acme/widgets"
			const session = "ses-bridge-reviewer"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIATTEST", repo, "An absent job is the assigned tester's check")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
				":::plan_task{#default steps=\""+row.steps+"\"}\nVerify the implemented check.\n:::\n")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			testserver.HoldRole(t, handler, issue.Key, "reviewer", session)
			if row.name == "tester-assigned" {
				testserver.HoldRole(t, handler, issue.Key, "tester", "ses-bridge-tester")
			}
			body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("writing the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" || result.Results[0].CommitSHA != apitest.HeadCommit {
				t.Fatalf("wrong result at the fixture head %s: %+v", apitest.HeadCommit, result.Results)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read legacy gate: %+v, %v", gate, err)
			}
			t.Logf("steps=%q, only the reviewer recorded pass at %s: results=%s gate=%s", row.steps, apitest.HeadCommit, result.PassStands.Answer, gate.Checks[0].PassStands.Answer)
			if result.PassStands.Answer != row.want || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("reviewer fallback for %s: results=%s gate=%s; want %s", row.name, result.PassStands.Answer, gate.Checks[0].PassStands.Answer, row.want)
			}
		})
	}
}

func TestTheReviewersAbsentJobPassDoesNotTakeTheUnstartedTestersPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, roleType, startedType, want, afterStart string }{
		{"default tester", "", "", model.PassStandsNo, ""},
		{"custom tester", "testing", "", model.PassStandsNo, ""},
		{"custom non-tester", "implementation", "", model.PassStandsYes, ""},
		{"reviewer with owner acceptance", "", "", model.PassStandsYes, ""},
		{"untyped checker starts as testing", "", "testing", model.PassStandsNo, model.PassStandsNo},
		{"untyped checker starts as review", "", "review", model.PassStandsNo, model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			const project = "CIPLAN"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, project, repo, "The selected plan assigns the absent-job check")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			body := apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 1)
			if row.roleType != "" {
				plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
					":::plan_role{#checker type=\""+row.roleType+"\"}\nCheck this change.\n:::\n\n"+
						":::plan_task{#default steps=\"implementer checker reviewer\"}\nVerify the change.\n:::\n")
				body["source"], body["artifact_id"], body["version"] = "owner", plan.ID, 1
				body["tasks"] = []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "checker", "reviewer"}}}
			} else if row.startedType != "" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "checker+reviewer"}}}
			} else if row.name == "reviewer with owner acceptance" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}}
			}
			apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), body)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := testserver.RecordResultAsRole(t, handler, issue.Key, "reviewer", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if response.Code != http.StatusCreated {
				t.Fatalf("write the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" {
				t.Fatalf("the reviewer's result was not recorded: %+v", result.Results)
			}
			if got := result.PassStands.Answer; got != row.want || (result.Results[0].NotCounted != "") != (row.want == model.PassStandsNo) {
				t.Errorf("reviewer's pass before the custom step starts: standing=%s not_counted=%q, want standing=%s", got, result.Results[0].NotCounted, row.want)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("legacy gate before the custom step starts: %+v (%v), want standing=%s", gate.Checks, err, row.want)
			}
			if row.startedType != "" {
				apitest.SeedExec(t, database, "the merge window's read of the check's repository", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, repo, apitest.HeadCommit)
				callers, err := database.Pool.Leases()
				if err != nil {
					t.Fatal(err)
				}
				leases, err := callers.For("attester check publication")
				if err != nil {
					t.Fatal(err)
				}
				settler := delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
				testserver.SettleOwedBy(t, database, settler)
				if held, ok := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, "fixture"); !ok || held.State != row.want {
					t.Fatalf("published before the checker starts: %+v (held=%t), want %s", held, ok, row.want)
				}
				if marks := apitest.DueCheckStateMarks(t, database); marks != 0 {
					t.Fatalf("the first publication left %d due marks", marks)
				}
				var journalFloor int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_window_dispatch_changes`).Scan(&journalFloor); err != nil {
					t.Fatal(err)
				}
				step := apitest.PutStepOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
					"actor": apitest.DaemonSessionOf(project), "generation": 1, "task": "default", "step": 2, "kind": "step",
					"role": "checker", "type": row.startedType, "started_at": apitest.DatabaseClock(t, database),
				})
				if step.Type != row.startedType || step.StartedAt == nil {
					t.Fatalf("the checker did not start as %s: %+v", row.startedType, step)
				}
				if marks := apitest.DueCheckStateMarks(t, database); marks == 0 {
					t.Errorf("the checker starting as %s did not mark the check owed", row.startedType)
				}
				var journalOwed bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (
					select from merge_window_dispatch_changes where id > $1 and issue = $2 and kind = 'result'
				)`, journalFloor, issue.Key).Scan(&journalOwed); err != nil || !journalOwed {
					t.Errorf("the checker starting as %s did not schedule a results refresh for the merge window: %v", row.startedType, err)
				}
				events := apitest.EventsOfCheck(testserver.SettleOwedBy(t, database, settler), "fixture", apitest.HeadCommit)
				if held, ok := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, "fixture"); !ok || held.State != row.afterStart {
					t.Errorf("published after the checker starts as %s: %+v (held=%t), want %s; events=%v",
						row.startedType, held, ok, row.afterStart, apitest.EventLines(events))
				}
				if (row.afterStart == model.PassStandsYes && (len(events) != 1 || events[0].State() != row.afterStart)) ||
					(row.afterStart == model.PassStandsNo && len(events) != 0) {
					t.Errorf("published events after step start as %s: %v", row.startedType, apitest.EventLines(events))
				}
				got := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands.Answer
				if got != row.afterStart {
					t.Errorf("reviewer's result after the checker starts as %s: standing=%s, want %s", row.startedType, got, row.afterStart)
				}
			}
		})
	}
}

func TestAnAbsentJobUsesTheRecordedStepTypeForACustomRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stepType, standing string
		active                   bool
		startedBy                string
	}{
		{name: "testing", stepType: "testing", standing: model.PassStandsYes},
		{name: "active testing", stepType: "testing", standing: model.PassStandsYes, active: true},
		{name: "active testing that an import carried on from another session", stepType: "testing", standing: model.PassStandsNo,
			active: true, startedBy: "ses-started-the-run"},
		{name: "implementation", stepType: "implementation", standing: model.PassStandsNo},
		{name: "review", stepType: "review", standing: model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "ACME"
			const repo = "acme/widgets"
			const role = "checker"
			const session = "ses-ci-checker"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, project, repo, "An absent job uses the role type of the recorded step")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			daemon := apitest.DaemonSessionOf(project)
			apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
				"actor": daemon, "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", role, "reviewer"}}},
			})
			agent := testserver.ClaimTokenOf(issue.Key, role)
			id := uuid.NewString()
			step := map[string]any{
				"actor": daemon, "generation": 1, "task": "default", "step": 2, "kind": "step",
				"role": role, "type": row.stepType, "agent": agent, "started_at": apitest.StepStart,
			}
			if !row.active {
				step["session"] = session
			}
			run := apitest.PutStepOK(t, handler, issue.Key, id, step)
			if run.Type != row.stepType || row.active && run.Session != "" || !row.active && run.Session != session {
				t.Fatalf("wrong identity for %s step to test: %+v", row.name, run)
			}
			if row.startedBy != "" {
				apitest.SeedTaskRun(t, database, apitest.TaskRun{ID: id, Issue: issue.Key, TaskKey: "default/default", Role: role, Type: row.stepType,
					Started: apitest.StepStart, Starts: []apitest.TaskRunStart{{Session: row.startedBy, Agent: agent, Place: report.Placement{Repository: repo}}}})
			}
			testserver.PublishRoleHolderSessionSet(t, handler, issue.Key, []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: role, Session: session, Claim: agent, WorksStep: true},
			})
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("write the %s step's result: %d %s", row.stepType, response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != role {
				t.Fatalf("results = %+v, want one result stored under %s", result.Results, role)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read the legacy gate: %+v, %v", gate, err)
			}
			if read, gate := result.PassStands.Answer, gate.Checks[0].PassStands.Answer; read != row.standing || gate != row.standing {
				t.Errorf("%s held by the %s step: results=%s gate=%s; want %s", role, row.stepType, read, gate, row.standing)
			}
			if row.active && row.startedBy == "" {
				apitest.PutStepOK(t, handler, issue.Key, id, apitest.WithFields(step, map[string]any{
					"session": session, "result": "passed", "ended_at": apitest.StepEnd,
				}))
				testserver.PublishRoleHolderSessionSet(t, handler, issue.Key, []legionkit.IssueRoleHolderSetEntryForTest{})
				if after := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture"); after.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the testing step's pass was lost after its live role assignment ended: %+v", after.PassStands)
				}
			}
		})
	}
}

const taskRunRepo = "acme/widgets"

type absentJobRig struct {
	testserver.TaskWorkflowRig
	settler *delivery.CheckStatesSettlerForTest
}

func newAbsentJobRig(t *testing.T) absentJobRig {
	t.Helper()
	ci := &apitest.ListenerBridgeFixture{}
	ci.Set(settledBridgeFixture(""), true, nil)
	tour := testserver.NewRouteTourServing(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		deps.StagedCI, deps.CIRecords = true, ci
		return api.RegisterForTest(mux, lifetime, deps)
	})
	issue := tour.Issue(t)
	project := core.LegionProjectOfForTest(issue.Key)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
	rig.ServeRepositoryRead(taskRunRepo)
	testserver.SetDefaultRepository(t, rig.Handler, project, taskRunRepo)
	apitest.WriteHeadOf(t, rig.Database, taskRunRepo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
	apitest.SeedExec(t, rig.Database, "the merge window's read of the check's repository", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, taskRunRepo, apitest.HeadCommit)
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("attester check publication")
	if err != nil {
		t.Fatal(err)
	}
	return absentJobRig{rig, delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
}

func (rig absentJobRig) checker(more map[string]any) map[string]any {
	return apitest.WithFields(map[string]any{"id": "check", "role": "checker", "type": "testing", "needs": []string{}, "merges": false}, more)
}

func (rig absentJobRig) hold(t *testing.T, holders ...legionkit.IssueRoleHolderSetEntryForTest) {
	t.Helper()
	testserver.PublishRoleHolderSessionSet(t, rig.Handler, rig.Issue.Key, holders)
}

func (rig absentJobRig) pass(t *testing.T, session string) {
	t.Helper()
	body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"actor": map[string]string{"kind": "session", "id": session}})
	delete(body, "role")
	response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+rig.Issue.Key+"/results", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("write the result of %s: %d %s", session, response.Code, response.Body.String())
	}
}

func (rig absentJobRig) standing(t *testing.T) (answer, notCounted string) {
	t.Helper()
	read := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), "fixture")
	if len(read.Results) != 1 {
		t.Fatalf("the check holds %+v, want the one result of the run", read.Results)
	}
	return read.PassStands.Answer, read.Results[0].NotCounted
}

func (rig absentJobRig) published(t *testing.T) string {
	t.Helper()
	testserver.SettleOwedBy(t, rig.Database, rig.settler)
	held, ok := apitest.PublishedRow(t, rig.Database, rig.Issue.Key, taskRunRepo, apitest.HeadCommit, "fixture")
	if !ok {
		t.Fatal("no state of the check is stored")
	}
	return held.State
}

func TestTheCIRuleFindsARunOfTheNewForm(t *testing.T) {
	t.Parallel()
	started := time.Now().Add(-time.Hour)
	starts := func(sessions ...string) []apitest.TaskRunStart {
		launches := make([]apitest.TaskRunStart, len(sessions))
		for i, session := range sessions {
			launches[i] = apitest.TaskRunStart{Session: session, Agent: "agent-of-" + session, Place: report.Placement{Repository: taskRunRepo}}
		}
		return launches
	}
	before, after := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	again := func(first string, ended *time.Time, second string) []apitest.TaskRunStart {
		launches := starts("worker", "worker")
		launches[0].Type, launches[0].Ended, launches[0].Retired, launches[1].Type = first, ended, true, second
		return launches
	}
	const notItsStep = "Only the testing step or its fallback attesting review step can decide this check when its CI job does not run."
	startedAgain := func(first, second apitest.TaskRunStart) []apitest.TaskRunStart {
		launches := starts("worker", "next-worker")
		launches[0].Type, launches[1].Type = first.Type, second.Type
		launches[0].Place.PullRequest, launches[1].Place.PullRequest = first.Place.PullRequest, second.Place.PullRequest
		launches[1].Place.Repository = cmp.Or(second.Place.Repository, taskRunRepo)
		return launches
	}
	for _, row := range []struct {
		name, role, roleType string
		starts               []apitest.TaskRunStart
		tester               bool
		want, notCounted     string
	}{
		{name: "a testing run", role: "checker", roleType: "testing", starts: starts("worker"), want: model.PassStandsYes},
		{name: "a testing run that another session started again", role: "checker", roleType: "testing", starts: starts("worker", "next-worker"), want: model.PassStandsYes},
		{name: "an implementation run", role: "checker", roleType: "implementation", starts: starts("worker"), want: model.PassStandsNo,
			notCounted: "Only the testing step or its fallback attesting review step can decide this check when its CI job does not run."},
		{name: "a review beside a tester", role: "reviewer", roleType: "review", starts: starts("worker"), tester: true, want: model.PassStandsNo,
			notCounted: "The task's assigned tester records this check when its CI job does not run."},
		{name: "a review without a tester", role: "reviewer", roleType: "review", starts: starts("worker"), want: model.PassStandsYes},
		{name: "a run of the type reviewing without a tester", role: "reviewer", roleType: "reviewing", starts: starts("worker"), want: model.PassStandsYes},
		{name: "a run of the type reviewing beside a tester", role: "reviewer", roleType: "reviewing", starts: starts("worker"), tester: true, want: model.PassStandsNo,
			notCounted: "The task's assigned tester records this check when its CI job does not run."},
		{name: "an implementation start before a testing one", role: "checker", roleType: "implementation",
			starts: startedAgain(apitest.TaskRunStart{Type: "implementation"}, apitest.TaskRunStart{Type: "testing"}), want: model.PassStandsNo,
			notCounted: "Only the testing step or its fallback attesting review step can decide this check when its CI job does not run."},
		{name: "a testing start before an implementation one", role: "checker", roleType: "testing",
			starts: startedAgain(apitest.TaskRunStart{Type: "testing"}, apitest.TaskRunStart{Type: "implementation"}), want: model.PassStandsYes},
		{name: "a testing start before one in another repository", role: "checker", roleType: "testing",
			starts: startedAgain(apitest.TaskRunStart{Place: report.Placement{PullRequest: 5}},
				apitest.TaskRunStart{Place: report.Placement{PullRequest: 6, Repository: "acme/other"}}), want: model.PassStandsYes},
		{name: "a pass before the session's implementation start ends and its testing one begins", role: "checker", roleType: "testing",
			starts: again("implementation", &after, "testing"), want: model.PassStandsNo, notCounted: notItsStep},
		{name: "a pass before the session's testing start ends and its implementation one begins", role: "checker", roleType: "implementation",
			starts: again("testing", &after, "implementation"), want: model.PassStandsYes},
		{name: "a testing start retired without an end, before the session's implementation one", role: "checker", roleType: "implementation",
			starts: again("testing", nil, "implementation"), want: model.PassStandsNo, notCounted: notItsStep},
		{name: "a pass after the session's implementation start ended and its testing one began", role: "checker", roleType: "testing",
			starts: again("implementation", &before, "testing"), want: model.PassStandsNo, notCounted: notItsStep},
		{name: "two testing starts of one session, the first without an end", role: "checker", roleType: "testing",
			starts: again("testing", nil, "testing"), want: model.PassStandsYes},
		{name: "a pass after the one testing start ended", role: "checker", roleType: "testing",
			starts: []apitest.TaskRunStart{{Session: "worker", Ended: &before, Place: report.Placement{Repository: taskRunRepo}}}, want: model.PassStandsYes},
		{name: "a tester's start without a type beside an implementation one", role: "tester", roleType: "",
			starts: again("implementation", nil, ""), want: model.PassStandsNo, notCounted: notItsStep},
		{name: "a tester of the default steps, whose starts have no type", role: "tester", roleType: "", starts: again("", nil, ""), want: model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAbsentJobRig(t)
			rig.SetPlan(t, rig.checker(map[string]any{"role": row.role, "type": row.roleType}), map[string]any{"id": "build", "role": "implementer"})
			apitest.SeedTaskRun(t, rig.Database, apitest.TaskRun{Issue: rig.Issue.Key, TaskKey: "default/check", Role: row.role, Type: row.roleType,
				Started: started, Starts: row.starts})
			testserver.HoldRole(t, rig.Handler, rig.Issue.Key, row.role, "worker")
			if row.tester {
				testserver.HoldRole(t, rig.Handler, rig.Issue.Key, "tester", "the-tester")
			}
			rig.pass(t, "worker")
			if got, notCounted := rig.standing(t); got != row.want || notCounted != row.notCounted {
				t.Errorf("the pass stands: %s (%q), want %s (%q)", got, notCounted, row.want, row.notCounted)
			}
		})
	}
}

func TestAWriteOfARunOfTheNewFormOwesTheStateOfItsCheck(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	type change struct{ name, before, after string }
	for _, row := range []struct {
		change
		arrange func(t *testing.T, rig absentJobRig) (session string, write func(t *testing.T))
	}{
		{change{"a start gets its session", model.PassStandsNo, model.PassStandsYes}, func(t *testing.T, rig absentJobRig) (string, func(*testing.T)) {
			rig.SetPlan(t, rig.checker(nil))
			team := uuid.NewString()
			attempt := rig.Take(t, "check", team)
			binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt)}
			bind := func(t *testing.T) {
				t.Helper()
				apitest.WantStatus(t, "bind the start", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, binding), http.StatusOK)
			}
			bind(t)
			binding.Session = rig.Worker(t, "session-of-the-run").Token
			return binding.Session, bind
		}},
		{change{"a report names a pull request of another repository", model.PassStandsYes, model.PassStandsNo}, func(t *testing.T, rig absentJobRig) (string, func(*testing.T)) {
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), nil)
			rig.ServeTaskPullIdentity(otherRepo, 5)
			apitest.WriteHead(t, rig.Database, otherRepo, 5, apitest.NewHeadCommit, "open", rig.Issue.Key)
			apitest.VerifyFixturePullRepository(t, rig.Database, otherRepo, 5)
			rig.SetPlan(t, rig.checker(nil))
			team := uuid.NewString()
			attempt, worker := rig.Take(t, "check", team), rig.Worker(t, "session-of-the-run")
			binding := rig.Confirm(t, attempt, team, worker)
			repositoryID, pullID := apitest.TestPullIDs(otherRepo, 5)
			return worker.Token, func(t *testing.T) {
				t.Helper()
				apitest.WantStatus(t, "report", rig.Submit(t, attempt, binding, worker, report.Facts{Summary: "Checked", Commit: apitest.NewHeadCommit,
					PullRequest: &report.ResultPullRequest{Repository: otherRepo, Number: 5, RepositoryID: repositoryID, PullID: pullID}}), http.StatusOK)
			}
		}},
		{change{"the continuation of an import", model.PassStandsNo, model.PassStandsYes}, func(t *testing.T, rig absentJobRig) (string, func(*testing.T)) {
			worker := rig.Worker(t, "session-of-the-run")
			continuation := testserver.PrepareTaskContinuationOf(t, rig.TaskWorkflowRig, worker.Token, testserver.TesterRunning, "checker")
			return worker.Token, func(t *testing.T) {
				t.Helper()
				apitest.WantStatus(t, "continue the import", rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, continuation.Body(continuation.Attempt)), http.StatusOK)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAbsentJobRig(t)
			session, write := row.arrange(t, rig)
			rig.hold(t, legionkit.IssueRoleHolderSetEntryForTest{Role: "checker", Session: session})
			rig.pass(t, session)
			if got := rig.published(t); got != row.before {
				t.Fatalf("the stored state before the write is %s, want %s", got, row.before)
			}
			if marks := apitest.DueCheckStateMarks(t, rig.Database); marks != 0 {
				t.Fatalf("the settlement before the write left %d due marks", marks)
			}
			write(t)
			if answer, _ := rig.standing(t); answer != row.after {
				t.Errorf("after the write the pass stands: %s, want %s", answer, row.after)
			}
			if got := rig.published(t); got != row.after {
				t.Errorf("the stored state after the write is %s, want %s", got, row.after)
			}
		})
	}
}

type ciAttesterPlanReads struct {
	core.QueryerForTest
	reads []string
}

func (q *ciAttesterPlanReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from artifact_versions v") && len(args) == 2 {
		q.reads = append(q.reads, fmt.Sprintf("%s@%v", args[0], args[1]))
	}
	return q.QueryerForTest.QueryRow(ctx, sql, args...)
}

func (q *ciAttesterPlanReads) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

func TestCIAttesterPlanFailuresFollowCheckAndResultOrder(t *testing.T) {
	t.Parallel()
	const project = "CIORDER"
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	parent := apitest.CreateInteractionIssue(t, handler, project, "Two inherited checks", "A spec.\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md",
		apitest.CheckStatesBlock("alpha", "", "The first check runs.")+apitest.CheckStatesBlock("zeta", "", "The last check runs.")).Artifact.ID
	var children, plans []string
	for _, name := range []string{"last", "first"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": project, "title": "The " + name + " reviewer's results", "parent": parent.Key, "force": true,
		}, "alice")
		apitest.RequireTaken(t, "file the "+name+" descendant", response, http.StatusCreated)
		child := apitest.DecodeBody[model.Issue](t, response).Key
		children = append(children, child)
		plan := testserver.CreateIssueDocument(t, handler, child, "plan.md",
			":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the inherited check.\n:::\n")
		plans = append(plans, plan.ID)
		apitest.PutPlanRecordOK(t, handler, child, uuid.NewString(), map[string]any{
			"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "owner", "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
		})
	}
	record := func(child, block string) string {
		t.Helper()
		check := "dispatch://" + parent.Key + "/artifact/verification-md#b-" + block + "@v1"
		response := testserver.RecordResultAsRole(t, handler, child, "reviewer", apitest.ResultBody(check, "pass", apitest.HeadCommit, nil))
		apitest.RequireTaken(t, "record "+child+"'s inherited "+block+" result", response, http.StatusCreated)
		result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
		if result.CheckArtifactID != verification || result.CheckIssueKey != parent.Key || result.CheckBlockID != block || result.Role != "reviewer" {
			t.Fatalf("recorded %+v, want %s's reviewer result on the ancestor's %s check", result, child, block)
		}
		return result.ID
	}
	older := record(children[0], "alpha")
	last := record(children[0], "zeta")
	newer := record(children[1], "alpha")
	for index, id := range []string{older, last, newer} {
		apitest.SeedExec(t, database, "the stored reviewer fallback's ordered recording time", `
			update check_results set ci_absent = true, commit_repo = 'acme/order',
				recorded_at = '2026-12-01 12:00:00+00'::timestamptz + $2::integer * interval '1 minute'
			where id = $1::uuid`, id, index)
	}
	q := &ciAttesterPlanReads{QueryerForTest: database.Pool}
	loaded, err := checkkit.LoadCheckResultsForTest(t.Context(), q, verification)
	if err != nil {
		t.Fatalf("load the reviewer's stored ancestor results: %v", err)
	}
	alpha, zeta := loaded["alpha"], loaded["zeta"]
	if len(alpha) != 2 || alpha[0].ID != newer || alpha[1].ID != older || len(zeta) != 1 || zeta[0].ID != last {
		t.Fatalf("loaded alpha=%+v zeta=%+v, want alpha newest %s before %s and zeta %s", alpha, zeta, newer, older, last)
	}
	if !alpha[0].CIAbsent || !alpha[1].CIAbsent || !zeta[0].CIAbsent {
		t.Fatal("the loaded reviewer results lost their stored absent-job markers")
	}
	for index, plan := range plans {
		apitest.SeedExec(t, database, "the selected plan's unreadable schema", `
			insert into artifact_version_forms (version_id, schema_version)
			select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
			on conflict (version_id) do update set schema_version = excluded.schema_version`, plan, pmdoc.SchemaVersion()+index+1)
	}
	for _, first := range []struct {
		name string
		plan int
	}{
		{name: "first block before last block", plan: 1},
		{name: "newest result within the first block", plan: 0},
	} {
		t.Run(first.name, func(t *testing.T) {
			if first.plan == 0 {
				apitest.SeedExec(t, database, "the first block's now-newest reviewer result", `
					update check_results set recorded_at = '2026-12-01 12:03:00+00'::timestamptz where id = $1::uuid`, older)
			}
			q.reads = nil
			_, err := checkkit.LoadCheckResultsForTest(t.Context(), q, verification)
			want := fmt.Sprintf("read roles of the selected plan %s at version 1: outside Proof schema: element this build does not know: "+
				"the version declares schema version %d, and this build reads schema version %d and below",
				plans[first.plan], pmdoc.SchemaVersion()+first.plan+1, pmdoc.SchemaVersion())
			if !errors.Is(err, pmdoc.ErrUnknownElement) || err.Error() != want {
				t.Fatalf("the first selected-plan failure was %v, want %s", err, want)
			}
			if want := []string{plans[first.plan] + "@1"}; !slices.Equal(q.reads, want) {
				t.Errorf("selected-plan reads before refusal were %v, want only the first block's newest result: %v", q.reads, want)
			}
		})
	}
}
