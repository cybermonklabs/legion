//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestUnplannedIssueOffersOneStablePlanTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, "backlog")
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the backlogged source workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	start := read()
	if start.Plan != nil || start.PlanCustody == nil || len(start.Tasks) != 0 || len(start.Attempts) != 0 ||
		start.PlanCustody.Key != "@plan" || !start.PlanCustody.Ready || start.PlanCustody.ReadinessRevision < 1 {
		t.Fatalf("unplanned source has plan %v and workflow %+v; want its one ready plan task", start.Plan, start.TaskWorkflow)
	}
	plan := start.PlanCustody
	if again := read(); again.PlanCustody == nil || again.PlanCustody.Key != plan.Key || again.PlanCustody.ReadinessRevision != plan.ReadinessRevision {
		t.Fatalf("plan task changed on read: before %+v, after %+v", plan, again.PlanCustody)
	}
	taker, team := testserver.ActiveTaskTeam(t, rig.RouteTour)
	other, otherTeam := testserver.ActiveTaskTeam(t, rig.RouteTour)
	body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, plan.ReadinessRevision, "acme/source", "planner")
	path := "/tasks/" + plan.Key
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the unplanned source's plan task",
		rig.Call(t, http.MethodPost, path+"/take", taker.Daemon, body), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("grant %+v does not name the taking team and an attempt", grant)
	}
	held := read()
	if held.Plan != nil || len(held.Tasks) != 0 || held.PlanCustody == nil || held.PlanCustody.Key != plan.Key ||
		held.PlanCustody.Attempt != grant.Attempt || len(held.Attempts) != 1 {
		t.Fatalf("take selected a plan or changed its task identity: %+v", held.TaskWorkflow)
	}
	competing := apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, held.PlanCustody.ReadinessRevision, "acme/source", "planner")
	apitest.WantStatus(t, "a silent holder keeps its plan task", rig.Call(t, http.MethodPost, path+"/take", other.Daemon, competing), http.StatusConflict)
	if after := read(); after.PlanCustody == nil || after.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("competing take changed the plan holder: %+v", after.PlanCustody)
	}
	var status string
	var holders int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select i.status,
		(select count(*) from issue_role_session_holders h where h.issue_key = i.key)
		from issues i where i.key = $1`, rig.Issue.Key).Scan(&status, &holders); err != nil {
		t.Fatal(err)
	}
	if status != "backlog" || holders != 0 {
		t.Fatalf("taking the plan changed source status to %q or assigned %d role holders", status, holders)
	}
}

func TestTaskTakeAndConfirmRequireCurrentSourceApproval(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	apitest.WantStatus(t, "record the original source spec gate", rig.Call(t, http.MethodPatch, "", rig.Daemon, map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
	}), http.StatusOK)
	team := uuid.NewString()
	path := "/tasks/work/take"
	body := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
	apitest.WantStatus(t, "the pending source spec holds implementation", rig.Call(t, http.MethodPost, path, rig.Daemon, body), http.StatusConflict)
	if got := rig.Snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("pending approval created attempts: %+v", got.Attempts)
	}
	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-0123456789abcdef")
	revision := rig.LaunchRevision(t, attempt)
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": revision}
	apitest.ReviewDocument(t, rig.Handler, rig.Issue.Document, "alice", "changes_requested", "The approved implementation scope must be revised.")
	if current := rig.LaunchRevision(t, attempt); current <= revision {
		t.Fatalf("withdrawing the source approval kept the launch readiness at %d, had %d", current, revision)
	}
	apitest.WantStatus(t, "withdrawing source approval stops the first launch",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.LaunchRevision(t, attempt)
	apitest.WantStatus(t, "a fresh readiness revision still waits on the withdrawn approval",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, confirm), http.StatusConflict)
	if got := rig.Snapshot(t); len(got.Attempts) != 1 || len(got.Attempts[0].Launches) != 0 {
		t.Fatalf("a refused confirmation changed the attempt or stored a launch: %+v", got.Attempts)
	}
}

func TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	other, otherTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	revision := source.Revision(t, "work")
	takeBody := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, revision, "acme/source", "implementer")
	path := "/tasks/work"
	deny := func(name string, caller testserver.TourCaller, changed map[string]any) {
		t.Helper()
		apitest.WantStatus(t, name, source.Call(t, http.MethodPost, path+"/take", caller, apitest.WithFields(takeBody, changed)), http.StatusForbidden)
	}
	deny("source daemon cannot use an unrelated team's authority", source.Daemon, nil)
	deny("another team run does not authorize a take", taker.Daemon, map[string]any{"team_run": otherTeam})
	missingCapability := apitest.WithFields(takeBody, nil)
	delete(missingCapability, "capability")
	apitest.WantStatus(t, "a missing runtime capability does not authorize a take",
		source.Call(t, http.MethodPost, path+"/take", taker.Daemon, missingCapability), http.StatusForbidden)
	deny("access to a different repository does not authorize a take", taker.Daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/fork", "role": "implementer",
	}})
	deny("a different runtime role does not authorize a take", taker.Daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/source", "role": "reviewer",
	}})
	deny("a credential without daemon scope does not authorize a take", taker.Worker(t, "session-read-only"), nil)
	if got := source.Snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("refused takes wrote source attempts: %+v", got.Attempts)
	}

	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original backlogged task on the executing team's capacity",
		source.Call(t, http.MethodPost, path+"/take", taker.Daemon, takeBody), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	replayed := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "recover the exact outside take after a lost answer",
		source.Call(t, http.MethodPost, path+"/take", taker.Daemon, takeBody), http.StatusOK))
	if replayed != grant {
		t.Fatalf("retry changed the grant from %+v to %+v", grant, replayed)
	}
	confirmPath := "/runs/" + grant.Attempt + "/launches/1"
	worker := taker.Worker(t, "session-foreign-worker")
	confirmation := map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": source.LaunchRevision(t, grant.Attempt),
	}
	apitest.WantStatus(t, "the source daemon cannot confirm work for the other team",
		source.Call(t, http.MethodPut, confirmPath, source.Daemon, confirmation), http.StatusForbidden)
	apitest.WantStatus(t, "the taking daemon cannot confirm a checkout in another repository",
		source.Call(t, http.MethodPut, confirmPath, taker.Daemon, apitest.WithFields(confirmation, map[string]any{"repository": "acme/fork"})),
		http.StatusConflict)
	apitest.WantStatus(t, "the taking daemon confirms the original attempt",
		source.Call(t, http.MethodPut, confirmPath, taker.Daemon, confirmation), http.StatusOK)
	apitest.WantStatus(t, "the foreign worker can receive the exact task",
		source.Call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusOK)
	contender := apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, source.Revision(t, "work"), "acme/source", "implementer")
	apitest.WantStatus(t, "the competing eligible team cannot take from a current holder",
		source.Call(t, http.MethodPost, path+"/take", other.Daemon, contender), http.StatusConflict)
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "the executing daemon closes its task",
		source.Call(t, http.MethodPost, path+"/release/close", taker.Daemon, map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	open := map[string]any{
		"team_run": team, "release_id": release.ID,
		"ended": []map[string]any{{"attempt": grant.Attempt, "number": 1, "binding_id": confirmation["binding_id"]}},
	}
	apitest.WantStatus(t, "the executing daemon cannot open before Dispatch records the end",
		source.Call(t, http.MethodPost, path+"/release/open", taker.Daemon, open), http.StatusConflict)
	endedAt := time.Now()
	apitest.WantStatus(t, "the executing daemon records the exact launch end",
		source.Call(t, http.MethodPut, confirmPath+"/execution", taker.Daemon,
			stoppedOutsideExecution(team, confirmation["binding_id"].(string), worker.Token, endedAt)), http.StatusOK)
	apitest.WantStatus(t, "the executing daemon opens after Dispatch records the end",
		source.Call(t, http.MethodPost, path+"/release/open", taker.Daemon, open), http.StatusOK)
	apitest.WantStatus(t, "the original team can replay its completed open",
		source.Call(t, http.MethodPost, path+"/release/open", taker.Daemon, map[string]any{
			"team_run": team, "release_id": release.ID, "ended": []map[string]any{{"attempt": grant.Attempt, "number": 1}},
		}), http.StatusOK)
	selected := "/tasks/default%2Fwork/release/"
	untaken := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "the source daemon closes the task again while nobody holds it",
		source.Call(t, http.MethodPost, selected+"close", source.Daemon, map[string]any{}), http.StatusOK))
	apitest.WantStatus(t, "the historical team's run cannot open later untaken custody",
		source.Call(t, http.MethodPost, selected+"open", taker.Daemon, map[string]any{
			"team_run": team, "release_id": untaken.ID, "ended": []any{},
		}), http.StatusConflict)
	apitest.WantStatus(t, "the foreign daemon cannot use the source-only untaken Open",
		source.Call(t, http.MethodPost, selected+"open", taker.Daemon, map[string]any{
			"release_id": untaken.ID, "ended": []any{},
		}), http.StatusForbidden)
	apitest.WantStatus(t, "the source daemon opens the exact untaken release",
		source.Call(t, http.MethodPost, selected+"open", source.Daemon, map[string]any{
			"release_id": untaken.ID, "ended": []any{},
		}), http.StatusOK)
	contender["readiness_revision"] = source.Revision(t, "work")
	next := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "another eligible team takes a new attempt after release",
		source.Call(t, http.MethodPost, path+"/take", other.Daemon, contender), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != otherTeam {
		t.Fatalf("fresh take returned %+v after releasing %+v", next, grant)
	}
	apitest.WantStatus(t, "the old take request cannot revive released authority",
		source.Call(t, http.MethodPost, path+"/take", taker.Daemon, takeBody), http.StatusConflict)
	apitest.WantStatus(t, "the old confirmation cannot revive released authority",
		source.Call(t, http.MethodPut, confirmPath, taker.Daemon, confirmation), http.StatusConflict)
	apitest.WantStatus(t, "the released worker cannot receive work after the new take",
		source.Call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusConflict)
	apitest.WantStatus(t, "the previous Open cannot release the new holder",
		source.Call(t, http.MethodPost, path+"/release/open", taker.Daemon, open), http.StatusConflict)
	after := source.Snapshot(t)
	if len(after.Tasks) != 1 || after.Tasks[0].Attempt != next.Attempt || len(after.Attempts) != 2 {
		t.Fatalf("stale writes changed custody: %+v", after)
	}
}

func TestOutsideTaskLegacyOpenRequiresTheRecordedLaunchEnd(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "other", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	worker := taker.Worker(t, "session-legacy-open-worker")
	takeAndClose := func(task, session string) (string, string, workflowstore.TaskRelease) {
		t.Helper()
		path := "/tasks/" + task
		take := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), "acme/source", "implementer")
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task,
			source.Call(t, http.MethodPost, path+"/take", taker.Daemon, take), http.StatusOK))
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm "+task, source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1",
			taker.Daemon, map[string]any{"team_run": team, "session": session, "binding_id": binding,
				"readiness_revision": source.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
		closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close "+task,
			source.Call(t, http.MethodPost, path+"/release/close", taker.Daemon,
				map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
		if closed.ClosedAt == nil || closed.ReleaseID == "" || len(closed.Launches) != 1 ||
			closed.Launches[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
			t.Fatalf("close %s = %+v, want the exact launch without a binding or end observation", task, closed)
		}
		return grant.Attempt, binding, closed
	}
	attempt, binding, closed := takeAndClose("work", worker.Token)
	otherAttempt, otherBinding, otherClose := takeAndClose("other", "")
	openPath := "/tasks/work/release/open"
	legacy := map[string]any{"team_run": team, "release_id": closed.ReleaseID,
		"ended": []map[string]any{{"attempt": attempt, "number": 1}}}
	bound := apitest.WithFields(legacy, map[string]any{
		"ended": []map[string]any{{"attempt": attempt, "number": 1, "binding_id": binding}},
	})
	apitest.WantStatus(t, "the exact binding alone cannot open a launch that Dispatch still records as active",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, bound), http.StatusConflict)
	apitest.WantStatus(t, "the legacy Open needs a recorded process end",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, legacy), http.StatusConflict)
	otherOpen := map[string]any{"team_run": team, "release_id": otherClose.ReleaseID,
		"ended": []workflowstore.LaunchEnd{{Attempt: otherAttempt, Number: 1, BindingID: otherBinding}}}
	apitest.WantStatus(t, "an unregistered launch also needs a recorded end",
		source.Call(t, http.MethodPost, "/tasks/other/release/open", taker.Daemon, otherOpen), http.StatusConflict)

	endedAt := otherClose.ClosedAt.Add(time.Second)
	executionPath := "/runs/" + attempt + "/launches/1/execution"
	end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &endedAt}
	apitest.WantStatus(t, "the source daemon cannot record the outside launch end",
		source.Call(t, http.MethodPut, executionPath, source.Daemon, end), http.StatusForbidden)
	apitest.WantStatus(t, "the confirmed worker cannot record its launch end",
		source.Call(t, http.MethodPut, executionPath, worker, end), http.StatusForbidden)
	wrongBinding := uuid.NewString()
	wrongEnd := end
	wrongEnd.BindingID = wrongBinding
	apitest.WantStatus(t, "the executing daemon needs the exact binding to record an end",
		source.Call(t, http.MethodPut, executionPath, taker.Daemon, wrongEnd), http.StatusConflict)
	model := "anthropic/claude-opus-5-5"
	apitest.WantStatus(t, "record the first task's execution model without an end",
		source.Call(t, http.MethodPut, executionPath, taker.Daemon,
			report.LaunchExecution{TeamRun: team, BindingID: binding, ExecutionModel: &model}), http.StatusOK)
	apitest.WantStatus(t, "record the second held task's end", source.Call(t, http.MethodPut,
		"/runs/"+otherAttempt+"/launches/1/execution", taker.Daemon,
		stoppedOutsideExecution(team, otherBinding, "", endedAt)), http.StatusOK)
	apitest.WantStatus(t, "a model observation and a different launch's end cannot open the first task",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, legacy), http.StatusConflict)

	apitest.WantStatus(t, "record the exact launch end through the executing daemon",
		source.Call(t, http.MethodPut, executionPath, taker.Daemon, stoppedOutsideExecution(team, binding, worker.Token, endedAt)), http.StatusOK)
	apitest.WantStatus(t, "retry the same end after losing the response",
		source.Call(t, http.MethodPut, executionPath, taker.Daemon, end), http.StatusOK)
	changedAt := endedAt.Add(time.Second)
	changedEnd := end
	changedEnd.EndedAt = &changedAt
	apitest.WantStatus(t, "a retry cannot replace the stored end time",
		source.Call(t, http.MethodPut, executionPath, taker.Daemon, changedEnd), http.StatusConflict)
	apitest.WantStatus(t, "the exact recorded end cannot replace a wrong supplied binding",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, apitest.WithFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": attempt, "number": 1, "binding_id": wrongBinding}},
		})), http.StatusConflict)
	apitest.WantStatus(t, "a recorded end for a different attempt cannot open this task",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, apitest.WithFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": otherAttempt, "number": 1}},
		})), http.StatusConflict)
	apitest.WantStatus(t, "a different launch number cannot open this task",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, apitest.WithFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": attempt, "number": 2}},
		})), http.StatusConflict)
	apitest.WantStatus(t, "an exact end cannot open a different close",
		source.Call(t, http.MethodPost, openPath, taker.Daemon,
			apitest.WithFields(legacy, map[string]any{"release_id": otherClose.ReleaseID})), http.StatusConflict)
	apitest.WantStatus(t, "the legacy Open succeeds after the exact launch end is recorded",
		source.Call(t, http.MethodPost, openPath, taker.Daemon, legacy), http.StatusOK)

	workflow := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
	if work := apitest.TaskSlotIn(t, *workflow, "work"); work.ClosedAt != nil || work.Attempt != "" || work.ReleaseID != closed.ReleaseID {
		t.Fatalf("legacy Open did not clear its exact release: %+v", work)
	}
	if other := apitest.TaskSlotIn(t, *workflow, "other"); other.ClosedAt == nil || other.Attempt != otherAttempt || other.ReleaseID != otherClose.ReleaseID {
		t.Fatalf("legacy Open changed the other task's held release: %+v", other)
	}
	apitest.WantStatus(t, "the daemon can Open the unregistered launch after its exact end",
		source.Call(t, http.MethodPost, "/tasks/other/release/open", taker.Daemon, otherOpen), http.StatusOK)
}

func TestOutsideTaskOpenRequiresRecordedEndAfterOrdinaryRetirement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		retireBeforeClose bool
	}{
		{name: "retired before close", retireBeforeClose: true},
		{name: "retired after close"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := testserver.NewTaskWorkflowRig(t)
			source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "helper", "role": "implementer"})
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
			apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
			taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
			worker := taker.Worker(t, "session-retired-open-worker")
			const taskPath = "/tasks/work"
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the outside task", source.Call(t, http.MethodPost, taskPath+"/take",
				taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
			binding := uuid.NewString()
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			apitest.WantStatus(t, "confirm the worker's launch", source.Call(t, http.MethodPut, launchPath, taker.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, grant.Attempt),
			}), http.StatusOK)
			helperWorker := taker.Worker(t, "session-unrelated-helper")
			helper := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the same team takes an unrelated task", source.Call(t, http.MethodPost, "/tasks/helper/take",
				taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "helper"), "acme/source", "implementer")), http.StatusOK))
			apitest.WantStatus(t, "confirm the unrelated helper's launch, which never ends", source.Call(t, http.MethodPut, "/runs/"+helper.Attempt+"/launches/1", taker.Daemon, map[string]any{
				"team_run": team, "session": helperWorker.Token, "binding_id": uuid.NewString(), "readiness_revision": source.LaunchRevision(t, helper.Attempt),
			}), http.StatusOK)
			retire := func() {
				t.Helper()
				apitest.WantStatus(t, "retire the launch without recording an execution end",
					source.Call(t, http.MethodDelete, launchPath, taker.Daemon, nil), http.StatusOK)
			}
			if test.retireBeforeClose {
				retire()
			}
			closeBody := map[string]any{"team_run": team, "attempt": grant.Attempt, "release_id": uuid.NewString()}
			close := func() workflowstore.TaskRelease {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "read the standing Close", source.Call(t, http.MethodPost,
					taskPath+"/release/close", taker.Daemon, closeBody), http.StatusOK))
			}
			closed := close()
			if closed.ClosedAt == nil || closed.ReleaseID == "" {
				t.Fatalf("Close did not return a standing release: %+v", closed)
			}
			if !test.retireBeforeClose {
				if len(closed.Launches) != 1 || closed.Launches[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
					t.Fatalf("initial Close did not name the active launch: %+v", closed)
				}
				retire()
			}
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
			openUnder := func(key string) *httptest.ResponseRecorder {
				t.Helper()
				request := source.RequestFor(t, http.MethodPost, taskPath+"/release/open", taker.Daemon, open)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return source.Serve(request)
			}
			refusedKey := uuid.NewString()
			refused := apitest.WantStatus(t, "ordinary retirement alone cannot Open the outside grant", openUnder(refusedKey), http.StatusConflict)
			other, otherTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
			apitest.WantStatus(t, "the other team cannot take the task while its work still runs", source.Call(t, http.MethodPost, taskPath+"/take",
				other.Daemon, apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusConflict)
			held := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "work")
			if held.Attempt != grant.Attempt || held.TeamRun != team || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
				t.Fatalf("a refused Open or take changed the held release: %+v", held)
			}
			replayed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "replay Close after retirement", source.Call(t, http.MethodPost,
				taskPath+"/release/close", taker.Daemon, closeBody), http.StatusOK))
			if replayed.ReleaseID != closed.ReleaseID || replayed.ClosedAt == nil || !replayed.ClosedAt.Equal(*closed.ClosedAt) ||
				len(replayed.Launches) != 0 || len(replayed.RetiredWithoutEnd) != 1 ||
				replayed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
				t.Fatalf("Close replay lost the standing release or its retired launch: %+v", replayed)
			}
			endedAt := closed.ClosedAt.Add(time.Second)
			end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &endedAt}
			revision := source.Snapshot(t).Revision
			executionPath := launchPath + "/execution"
			apitest.WantStatus(t, "the source daemon cannot write a retired outside launch's end",
				source.Call(t, http.MethodPut, executionPath, source.Daemon, end), http.StatusForbidden)
			wrongTeam := end
			wrongTeam.TeamRun = otherTeam
			apitest.WantStatus(t, "the executing daemon cannot write the end for a different team run",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, wrongTeam), http.StatusConflict)
			wrongBinding := end
			wrongBinding.BindingID = uuid.NewString()
			apitest.WantStatus(t, "the executing daemon cannot write the end for a different binding",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, wrongBinding), http.StatusConflict)
			if got := source.Snapshot(t).Revision; got != revision {
				t.Fatalf("refused execution observations changed the source revision: %d to %d", revision, got)
			}
			apitest.WantStatus(t, "record the exact retired outside launch's end",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, end), http.StatusOK)
			afterEnd := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
			if afterEnd.Revision <= revision {
				t.Fatalf("the exact execution end did not advance the source revision: %d to %d", revision, afterEnd.Revision)
			}
			var observed *time.Time
			for _, attempt := range afterEnd.Attempts {
				if attempt.ID != grant.Attempt {
					continue
				}
				for _, launch := range attempt.Launches {
					if launch.Number == 1 && launch.Retired {
						observed = launch.EndedAt
					}
				}
			}
			if observed == nil || !observed.Equal(endedAt) {
				t.Fatalf("the original retired launch's recorded end is %v, want %s", observed, endedAt)
			}
			apitest.WantStatus(t, "replay the same end after losing the response",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, end), http.StatusOK)
			if got := source.Snapshot(t).Revision; got != afterEnd.Revision {
				t.Fatalf("execution observation replay changed the source revision: %d to %d", afterEnd.Revision, got)
			}
			response := apitest.WantStatus(t, "replay Close with only the old execution timestamp",
				source.Call(t, http.MethodPost, taskPath+"/release/close", taker.Daemon, closeBody), http.StatusOK)
			wire := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			// The daemon decodes this wire key independently of the producer type.
			if string(wire["scope_end_census"]) != "true" {
				t.Fatalf("Close did not certify its scope-end census on the wire: %s", wire["scope_end_census"])
			}
			replayed = apitest.DecodeBody[workflowstore.TaskRelease](t, response)
			if len(replayed.Launches) != 0 || len(replayed.RetiredWithoutEnd) != 1 ||
				replayed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
				t.Fatalf("Close omitted the retired launch with a date but no scope proof: %+v", replayed)
			}
			apitest.WantStatus(t, "an execution timestamp alone cannot certify the retired task scope",
				source.Call(t, http.MethodPost, taskPath+"/release/open", taker.Daemon, open), http.StatusConflict)
			proofAt := endedAt.Add(time.Second)
			proofAt = proofAt.UTC().Truncate(time.Microsecond)
			proof := report.LaunchExecution{TeamRun: team, BindingID: binding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: worker.Token, Generation: 1, At: proofAt}}
			wrong := *proof.ScopeEnd
			wrong.Session = taker.Worker(t, "other-scope-session").Token
			mismatched := proof
			mismatched.ScopeEnd = &wrong
			apitest.WantStatus(t, "a scope observation for another session is refused",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, mismatched), http.StatusConflict)
			for range 2 {
				receipt := apitest.DecodeBody[report.LaunchExecutionReceipt](t, apitest.WantStatus(t, "record or replay exact scope end separately from execution",
					source.Call(t, http.MethodPut, executionPath, taker.Daemon, proof), http.StatusOK))
				if receipt.ScopeEnd == nil || receipt.ScopeEnd.Kind != proof.ScopeEnd.Kind || receipt.ScopeEnd.Session != worker.Token ||
					receipt.ScopeEnd.Generation != proof.ScopeEnd.Generation || !receipt.ScopeEnd.At.Equal(proofAt) {
					t.Fatalf("receipt did not bind the exact scope end: %+v", receipt.ScopeEnd)
				}
			}
			wrong.Session, wrong.Generation = worker.Token, 2
			apitest.WantStatus(t, "a retry cannot replace the original generation's scope end",
				source.Call(t, http.MethodPut, executionPath, taker.Daemon, mismatched), http.StatusConflict)
			view := *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
			original := apitest.TaskAttemptIn(t, view, grant.Attempt)
			launch := original.LatestLaunch()
			if launch == nil || launch.EndedAt == nil || !launch.EndedAt.Equal(endedAt) ||
				launch.ScopeEndedAt == nil || !launch.ScopeEndedAt.Equal(proofAt) {
				t.Fatalf("upgrading scope proof must retain the original execution timestamp: %+v", launch)
			}
			holding := source.Snapshot(t).Revision
			retried := apitest.WantStatus(t, "a retry of the refused Open after the job ends gets its original refusal", openUnder(refusedKey), http.StatusConflict)
			if !apitest.Replayed(retried) || retried.Body.String() != refused.Body.String() {
				t.Fatalf("the retried Open was decided again: replayed %t, %s, want %s", apitest.Replayed(retried), retried.Body, refused.Body)
			}
			if kept := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "work"); kept.Attempt != grant.Attempt ||
				kept.TeamRun != team || kept.ClosedAt == nil || kept.ReleaseID != closed.ReleaseID || source.Snapshot(t).Revision != holding {
				t.Fatalf("the retried Open changed custody: %+v", kept)
			}
			freshKey := uuid.NewString()
			apitest.WantStatus(t, "a fresh Open after recording the retired launch end", openUnder(freshKey), http.StatusOK)
			openedRevision := source.Snapshot(t).Revision
			if again := apitest.WantStatus(t, "retry the fresh Open after losing the response", openUnder(freshKey), http.StatusOK); !apitest.Replayed(again) {
				t.Fatalf("the retried fresh Open was decided again: %s", again.Body)
			}
			apitest.WantStatus(t, "the same Open without a key after losing the response, as the daemon sends it",
				source.Call(t, http.MethodPost, taskPath+"/release/open", taker.Daemon, open), http.StatusOK)
			if got := source.Snapshot(t).Revision; got != openedRevision {
				t.Fatalf("repeating Open changed the source revision: %d to %d", openedRevision, got)
			}
			opened := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "work")
			if opened.Attempt != "" || opened.ClosedAt != nil || opened.ReleaseID != closed.ReleaseID {
				t.Fatalf("Open did not settle the exact release: %+v", opened)
			}
			next := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the other team takes the released task while the unrelated helper still runs",
				source.Call(t, http.MethodPost, taskPath+"/take", other.Daemon,
					apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
			if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != otherTeam {
				t.Fatalf("the other team's take after the release returned %+v", next)
			}
			view = *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
			helping := apitest.TaskAttemptIn(t, view, helper.Attempt)
			if slot, still := apitest.TaskSlotIn(t, view, "helper"), helping.LatestLaunch(); slot.Attempt != helper.Attempt || slot.TeamRun != team ||
				slot.ClosedAt != nil || still == nil || still.Retired || still.EndedAt != nil {
				t.Fatalf("releasing the task changed the unrelated helper: slot %+v, launch %+v", slot, still)
			}
		})
	}
}

func TestOutsideTaskOpenRequiresRetiredPredecessorEndAfterCIRepair(t *testing.T) {
	for _, beforeClose := range []bool{true, false} {
		name := "retire after Close"
		if beforeClose {
			name = "retire before Close"
		}
		t.Run(name, func(t *testing.T) {
			source := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), apitest.SettlementRepo)
			taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
			const path = "/tasks/join/release/"
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the outside join", source.Call(t, http.MethodPost,
				"/tasks/join/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "join"), apitest.SettlementRepo, "joiner")), http.StatusOK))
			worker := taker.Worker(t, "session-outside-repair-joiner")
			binding := uuid.NewString()
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			apitest.WantStatus(t, "confirm the original outside join", source.Call(t, http.MethodPut, launchPath+apitest.DurableReportBind, taker.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
				"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead,
				"readiness_revision": source.LaunchRevision(t, grant.Attempt),
			}), http.StatusOK)
			produced := source.ReportFor(t, grant.Attempt, binding, worker,
				report.Facts{Summary: "Joined the work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
			source.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
			source.TaskWorkflowRig.TakeReturnedAs(t, taker.Daemon, "join", "session-architect", produced, nil, "build")
			workflow := source.Workflow(t)
			slot := apitest.TaskSlotIn(t, workflow, "join")
			fix := apitest.TaskAttemptIn(t, workflow, slot.Attempt)
			if len(workflow.CIFailures) != 1 || workflow.CIFailures[0].Fix != fix.ID || fix.Previous != grant.Attempt ||
				fix.TeamIssue != taker.Issue.Key || fix.TeamRun != team || fix.FixCheck != "build" || len(fix.Launches) != 0 {
				t.Fatalf("CI did not replace the original attempt under its held outside grant: %+v, failures %+v", fix, workflow.CIFailures)
			}
			requireOutsideCustodyPredecessor(t, source.TaskWorkflowRig, fix.ID, grant.Attempt)
			retire := func() {
				t.Helper()
				apitest.WantStatus(t, "retire the predecessor launch while keeping its report",
					source.Call(t, http.MethodDelete, launchPath+"?cancel=true", taker.Daemon, nil), http.StatusOK)
				previous := apitest.TaskAttemptIn(t, source.Workflow(t), grant.Attempt)
				launch := previous.LatestLaunch()
				if launch == nil || !launch.Retired || launch.EndResult != "" || launch.EndedAt != nil {
					t.Fatalf("retirement changed the predecessor's exact end evidence: %+v", launch)
				}
			}
			closeBody := map[string]any{"team_run": team, "attempt": fix.ID, "release_id": uuid.NewString()}
			close := func() workflowstore.TaskRelease {
				t.Helper()
				return apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the held CI repair",
					source.Call(t, http.MethodPost, path+"close", taker.Daemon, closeBody), http.StatusOK))
			}
			if beforeClose {
				retire()
			}
			closed := close()
			if closed.ClosedAt == nil || closed.ReleaseID == "" {
				t.Fatalf("the CI repair did not close: %+v", closed)
			}
			if !beforeClose {
				retire()
			}
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
			apitest.WantStatus(t, "a retired predecessor with no recorded end cannot release its CI replacement",
				source.Call(t, http.MethodPost, path+"open", taker.Daemon, open), http.StatusConflict)
			held := apitest.TaskSlotIn(t, source.Workflow(t), "join")
			if held.Attempt != fix.ID || held.ReleaseID != closed.ReleaseID || held.ClosedAt == nil {
				t.Fatalf("refused Open changed the closed CI repair: %+v", held)
			}
			replayed := close()
			if replayed.ReleaseID != closed.ReleaseID || replayed.ClosedAt == nil || !replayed.ClosedAt.Equal(*closed.ClosedAt) ||
				len(replayed.Launches) != 0 || len(replayed.RetiredWithoutEnd) != 1 ||
				replayed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
				t.Fatalf("Close replay lost the retired predecessor or the release: %+v", replayed)
			}
			endedAt := closed.ClosedAt.Add(time.Second)
			end := stoppedOutsideExecution(team, binding, worker.Token, endedAt)
			for range 2 {
				apitest.WantStatus(t, "record or replay the predecessor's exact end",
					source.Call(t, http.MethodPut, launchPath+"/execution", taker.Daemon, end), http.StatusOK)
			}
			changed := endedAt.Add(time.Second)
			end.EndedAt = &changed
			apitest.WantStatus(t, "changing the predecessor's recorded end is refused",
				source.Call(t, http.MethodPut, launchPath+"/execution", taker.Daemon, end), http.StatusConflict)
			for range 2 {
				apitest.WantStatus(t, "open or replay the repair's exact release",
					source.Call(t, http.MethodPost, path+"open", taker.Daemon, open), http.StatusOK)
			}
			released := apitest.TaskSlotIn(t, source.Workflow(t), "join")
			if released.Attempt != "" || released.ClosedAt != nil || released.ReleaseID != closed.ReleaseID {
				t.Fatalf("the exact recorded end did not settle the repair's release: %+v", released)
			}
		})
	}
}

func TestOnlyTheIssueDaemonRecordsAnOutsideReviewAttestation(t *testing.T) {
	t.Parallel()
	for _, mount := range []struct {
		name, version string
		named         bool
	}{
		{"v1 positional", "v1", false},
		{"v2 positional", "v2", false},
		{"v2 named", "v2", true},
		{"internal positional", "internal", false},
		{"internal named", "internal", true},
	} {
		t.Run(mount.name, func(t *testing.T) {
			t.Parallel()
			checkOutsideReviewAttestation(t, mount.version, mount.named)
		})
	}
}

func checkOutsideReviewAttestation(t *testing.T, version string, named bool) {
	t.Helper()
	source := testserver.NewTaskSettlementFixtureServing(t, apptest.RegisterHTTPRouter,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "other-review", "role": "reviewer", "attests": []string{"work"}})
	person := testserver.TourPerson("alice")
	readIssue := func(t *testing.T) model.Issue {
		t.Helper()
		return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "read the issue",
			source.Call(t, http.MethodGet, "", person, nil), http.StatusOK))
	}
	issue := readIssue(t)
	work := source.Take(t, "work", source.Team)
	producer := source.Worker(t, "session-producer")
	produced := source.ReportFor(t, work, source.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Produced the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})

	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	takerProject := source.ProjectOf(t, taker.Issue)
	if issue.Key != source.Issue.Key || issue.Project == "" || issue.Project == takerProject {
		t.Fatalf("expected the issue in its original project and the review team in a different one: issue %s project %q, team project %q", issue.Key, issue.Project, takerProject)
	}
	issueDaemon := "legion-daemon:" + issue.Project
	assignment := report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
	outsideReview := func(task string) (report.Receipt, testserver.TourCaller) {
		t.Helper()
		granted := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the outside review",
			source.Call(t, http.MethodPost, "/tasks/"+task+"/take", taker.Daemon,
				apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), assignment.Repository, "reviewer")), http.StatusOK))
		reviewer := taker.Worker(t, "session-outside-"+task)
		binding := uuid.NewString()
		apitest.WantStatus(t, "bind the outside review launch",
			source.Call(t, http.MethodPut, "/runs/"+granted.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, report.Binding{
				TeamRun: team, Session: reviewer.Token, BindingID: binding, AgentKey: reviewer.Token,
				ReadinessRevision: source.LaunchRevision(t, granted.Attempt),
				Repository:        assignment.Repository, PullRequest: assignment.Number, Revision: apitest.TaskWorkflowHead,
			}), http.StatusOK)
		return source.ReportFor(t, granted.Attempt, binding, reviewer, report.Facts{
			Summary: "Reviewed the input in " + task, Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}", PullRequest: &assignment,
		}), reviewer
	}
	receipt, reviewer := outsideReview("review")
	other, _ := outsideReview("other-review")
	if receipt.HandoffID == "" || other.HandoffID == "" || receipt.HandoffID == other.HandoffID || receipt.Verdict != other.Verdict {
		t.Fatalf("the fixture needs two distinct signed reports with the same verdict: %+v and %+v", receipt, other)
	}
	workflow := source.Workflow(t)
	checked := apitest.TaskAttemptIn(t, workflow, receipt.Run)
	if !workflow.Open || !checked.Current || checked.Task != "review" || checked.TeamRun != team || checked.TeamIssue != taker.Issue.Key ||
		checked.TeamProject != takerProject || checked.Report == nil || checked.Report.ID != receipt.ID || checked.Decision != report.TaskPass {
		t.Fatalf("the outside review did not settle on the executing team's attempt: %+v", checked)
	}
	step := apitest.StepOf(t, source.Handler, source.Issue.Key, receipt.Run)
	if step.Generation != 1 || step.Task != checked.Task || step.Step != 1 || step.Role != "reviewer" || step.Attempt < 1 ||
		step.Report == nil || *step.Report != receipt.HandoffID || step.EndCommit == nil || *step.EndCommit != receipt.Commit {
		t.Fatalf("the recorded review step did not identify the signed report: %+v", step)
	}
	readRecords := func(t *testing.T) ([]model.AttestationRecord, int, *httptest.ResponseRecorder) {
		t.Helper()
		if current := readIssue(t); current.Project != issue.Project || current.Key != issue.Key {
			t.Fatalf("the source issue moved during the outside review: %s/%s to %s/%s", issue.Project, issue.Key, current.Project, current.Key)
		}
		read := apitest.WantStatus(t, "read the issue attestations",
			source.Call(t, http.MethodGet, "/attestations", person, nil), http.StatusOK)
		listed := apitest.DecodeBody[model.IssueAttestations](t, read)
		if listed.Issue != issue.Key {
			t.Fatalf("attestation list names issue %s, want %s", listed.Issue, issue.Key)
		}
		var stored int
		if err := source.Database.Pool.QueryRow(t.Context(), `
			select count(*) from workflow_nodes
			where starts_with(id, $1 || '/') and kind in ($2, $3, $4)`,
			issue.Key, workflowstore.KindAttestation, workflowstore.KindPullRequestAttestation, workflowstore.KindAttestationRun).Scan(&stored); err != nil {
			t.Fatalf("count the issue's attestation and run rows: %v", err)
		}
		return listed.Attestations, stored, read
	}
	if !t.Run("signed report alone", func(t *testing.T) {
		if rows, stored, _ := readRecords(t); len(rows) != 0 || stored != 0 {
			t.Fatalf("signed reports alone created attestations: listed %d, stored %d nodes, want zero", len(rows), stored)
		}
	}) {
		return
	}

	keyPath := fmt.Sprintf("/%d/work/%s/%d", step.Generation, step.Task, step.Step)
	positional := "/attestations" + keyPath
	namedPath := fmt.Sprintf("/pull-request-attestations%s/%s/%d", keyPath, assignment.Repository, assignment.Number)
	target := positional
	if named {
		target = namedPath
	}
	body := map[string]any{
		"step": step.ID, "entry": checked.CheckSerial, "attempt": step.Attempt, "verdict": receipt.Verdict,
		"source_head": produced.Commit, "read_head": receipt.Commit, "report": receipt.HandoffID,
	}
	request := func(t *testing.T, version, target string, caller testserver.TourCaller, actor map[string]any, key string) *http.Request {
		t.Helper()
		path := "/api/" + version + "/issues/" + issue.Key + target
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: path}})
		return source.Request(t, route, testserver.TourRequest{As: caller, Body: apitest.WithFields(body, map[string]any{"actor": actor})}, key)
	}
	send := func(t *testing.T, version, target string, caller testserver.TourCaller, actor map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return source.Serve(request(t, version, target, caller, actor, key))
	}
	unrelatedProject := source.Project(t)
	unrelated := testserver.OutageByItsDaemon(t, source.RouteTour, unrelatedProject, nil).As
	delegated := testserver.NewBrokerCaller(t)
	const delegatedToken = "delegated-attestation"
	source.BrokerTokens.SaysRaw(delegatedToken, strings.ReplaceAll(apitest.DelegationWireAnswer(t, delegated.Jkt, producer.Token), "ACME", issue.Project))
	for _, refused := range []struct {
		name, code, actorProject string
		caller                   testserver.TourCaller
	}{
		{"outside daemon", "PROJECT_SCOPE", takerProject, taker.Daemon},
		{"person naming the issue daemon", "STEP_WRITER", issue.Project, person},
		{"personal bearer naming the issue daemon", "STEP_WRITER", issue.Project, testserver.TourBearer(source.PersonToken)},
		{"unrelated daemon", "PROJECT_SCOPE", unrelatedProject, unrelated},
		{"shared bearer", "STEP_WRITER", issue.Project, testserver.TourBearer("agent-token")},
		{"actor mismatch", "ACTOR_SESSION_MISMATCH", takerProject, source.Daemon},
		{"delegated broker token", apitest.DelegationOnlyCode, issue.Project, testserver.TourCaller{Token: delegatedToken, Broker: delegated}},
	} {
		if !t.Run(refused.name, func(t *testing.T) {
			response := send(t, version, target, refused.caller, apitest.DaemonSessionOf(refused.actorProject), uuid.NewString())
			rows, stored, _ := readRecords(t)
			if response.Code != http.StatusForbidden || len(rows) != 0 || stored != 0 {
				t.Fatalf("%s: status %d, %d listed attestations and %d stored nodes, want 403 and zero: %s",
					refused.name, response.Code, len(rows), stored, response.Body)
			}
			apitest.RequireRefused(t, response, http.StatusForbidden, refused.code)
		}) {
			return
		}
	}
	if !t.Run("late gate refuses a delegated issue daemon", func(t *testing.T) {
		req := request(t, version, target, source.Daemon, apitest.DaemonSessionOf(issue.Project), uuid.NewString())
		response := attestationAsDelegatedDaemon(t, source.RouteTour, req)
		rows, stored, _ := readRecords(t)
		if response.Code != http.StatusForbidden || len(rows) != 0 || stored != 0 {
			t.Fatalf("delegated issue daemon: status %d, %d listed attestations and %d stored nodes, want 403 and zero: %s",
				response.Code, len(rows), stored, response.Body)
		}
		apitest.RequireRefused(t, response, http.StatusForbidden, "STEP_WRITER")
	}) {
		return
	}
	if version == "v1" {
		if !t.Run("retired v1 named route", func(t *testing.T) {
			response := send(t, "v1", namedPath, source.Daemon, apitest.DaemonSessionOf(issue.Project), uuid.NewString())
			rows, stored, _ := readRecords(t)
			if response.Code != http.StatusGone || len(rows) != 0 || stored != 0 {
				t.Fatalf("retired v1 named route: status %d, %d listed attestations and %d stored nodes, want 410 and zero: %s", response.Code, len(rows), stored, response.Body)
			}
			apitest.RequireRefused(t, response, http.StatusGone, "API_V1_ENDED")
		}) {
			return
		}
	}

	requestKey := uuid.NewString()
	publish := func(t *testing.T, assertion string) (model.AttestationRecord, *httptest.ResponseRecorder) {
		t.Helper()
		response := send(t, version, target, source.Daemon, apitest.DaemonSessionOf(issue.Project), requestKey)
		rows, stored, read := readRecords(t)
		if response.Code != http.StatusOK || len(rows) != 1 || stored != 2 {
			t.Fatalf("%s: status %d, %d listed attestations and %d stored nodes, want 200, one attestation, and its two nodes: %s",
				assertion, response.Code, len(rows), stored, response.Body)
		}
		row := rows[0]
		if row.Writer.Kind != "session" || row.Writer.ID != issueDaemon || !row.Writer.Proven || row.Issue != issue.Key || row.Generation != step.Generation ||
			row.Task != "work" || row.Attester != step.Task || row.Place != step.Step || row.Step != step.ID || row.Entry != checked.CheckSerial ||
			row.Attempt != int64(step.Attempt) || row.SourceHead != produced.Commit || row.ReadHead != receipt.Commit || row.Verdict != receipt.Verdict {
			t.Fatalf("attestation fields differ from the issue daemon and recorded attempt: %+v", row)
		}
		if row.Report == nil || *row.Report != receipt.HandoffID {
			t.Fatalf("attestation report reference: got %q, want the signed review handoff %q", core.Deref(row.Report), receipt.HandoffID)
		}
		kept := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the signed report behind the attestation",
			source.Call(t, http.MethodGet, "/runs/"+receipt.Run+"/reports/"+receipt.ID, reviewer, nil), http.StatusOK))
		if kept.ID != receipt.ID || kept.HandoffID != *row.Report || !kept.ForLaunch(issue.Key, step.ID, receipt.Launch, step.Session) ||
			kept.Commit != row.ReadHead || kept.Verdict != row.Verdict || kept.PullRequest == nil ||
			kept.PullRequest.Repository != assignment.Repository || kept.PullRequest.Number != assignment.Number {
			t.Fatalf("the referenced signed report lost its assigned pull request, revision or verdict: %+v", kept)
		}
		switch {
		case !named && (row.Repo != nil || row.PullRequest != nil):
			t.Fatalf("positional attestation has a repository or pull request: %+v", row)
		case named && (row.Repo == nil || *row.Repo != kept.PullRequest.Repository):
			t.Fatalf("named attestation repository differs from the signed report: %+v", row)
		case named && (row.PullRequest == nil || *row.PullRequest != kept.PullRequest.Number):
			t.Fatalf("named attestation pull number differs from the signed report: %+v", row)
		}
		if !named {
			wire := apitest.DecodeBody[struct {
				Attestations []map[string]json.RawMessage `json:"attestations"`
			}](t, read).Attestations[0]
			if string(wire["repo"]) != "null" || string(wire["pull_request"]) != "null" {
				t.Fatalf("positional attestation must return null repo and pull_request: %s", read.Body)
			}
		}
		answer := apitest.DecodeBody[model.AttestationRecord](t, response)
		if !reflect.DeepEqual(answer, row) {
			t.Fatalf("the write answered %+v, but the read gave %+v", answer, row)
		}
		return row, response
	}
	var first model.AttestationRecord
	if !t.Run("issue daemon publication", func(t *testing.T) {
		first, _ = publish(t, "issue daemon publication")
	}) {
		return
	}
	if !t.Run("identical replay", func(t *testing.T) {
		again, response := publish(t, "identical replay")
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("identical replay changed the saved attestation: first %+v, again %+v", first, again)
		}
		if version != "v1" && response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Fatal("the replay did not return the original keyed response")
		}
	}) {
		return
	}
	correct := func(t *testing.T, key, verdict string) {
		t.Helper()
		body["verdict"] = verdict
		response := send(t, version, target, source.Daemon, apitest.DaemonSessionOf(issue.Project), key)
		rows, stored, _ := readRecords(t)
		if response.Code != http.StatusOK || len(rows) != 1 || stored != 2 {
			t.Fatalf("corrected verdict: status %d, %d listed attestations and %d stored nodes, want 200, one attestation, and its two nodes: %s",
				response.Code, len(rows), stored, response.Body)
		}
		want := first
		want.Verdict, want.WrittenAt = verdict, rows[0].WrittenAt
		if answer := apitest.DecodeBody[model.AttestationRecord](t, response); !reflect.DeepEqual(rows[0], want) || !reflect.DeepEqual(answer, want) {
			t.Fatalf("corrected verdict: response %+v, stored %+v, want %+v", answer, rows[0], want)
		}
	}
	if !t.Run("changed verdict replay", func(t *testing.T) {
		if version == "v1" {
			correct(t, requestKey, "fail")
			return
		}
		body["verdict"] = "fail"
		response := send(t, version, target, source.Daemon, apitest.DaemonSessionOf(issue.Project), requestKey)
		rows, stored, _ := readRecords(t)
		if response.Code != http.StatusUnprocessableEntity || len(rows) != 1 || stored != 2 || !reflect.DeepEqual(rows[0], first) {
			t.Fatalf("changed verdict replay: status %d, attestations %+v and %d stored nodes, want 422 and the original attestation: %s",
				response.Code, rows, stored, response.Body)
		}
		apitest.RequireRefused(t, response, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	}) {
		return
	}
	if version == "v1" {
		t.Run("legacy read then pass without a key", func(t *testing.T) {
			correct(t, "", "read")
			correct(t, "", "pass")
		})
	} else {
		t.Run("changed verdict with a new key", func(t *testing.T) {
			correct(t, uuid.NewString(), "fail")
		})
	}
}

func attestationAsDelegatedDaemon(t *testing.T, tour *testserver.RouteTour, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	caller, human, err := api.ServerOptionalActorForTest(tour.Served, request)
	if err != nil {
		t.Fatalf("resolve the issue daemon's broker credential: %v", err)
	}
	credential := *caller.Credential
	credential.Delegated, credential.ActingSession = true, caller.ID
	caller.Credential = &credential
	resolved := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: caller, Human: human})
	request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, resolved))

	mux := http.NewServeMux()
	for _, route := range tour.Table() {
		if route.Method != http.MethodPut || !route.Caller.ProvenIssueDaemon {
			continue
		}
		handler := api.ServerGateCallerRuleLateForTest(tour.Served, route, route.Handler)
		handler = api.ServerReadV2BodyForTest(tour.Served, usecases.MustV2DecoderForTest(route), handler)
		handler = api.ServerWithinProjectScopeForTest(tour.Served, route, handler)
		handler = api.ServerGateCallerRuleForTest(tour.Served, route, handler)
		handler = api.ServerGateCallerScopesForTest(tour.Served, route, handler)
		mux.HandleFunc(route.Method+" "+route.Pattern, api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, handler))
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return response
}

func TestOutsideTaskOpenRequiresRetiredPredecessorEndAfterFailedReview(t *testing.T) {
	source := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), apitest.SettlementRepo)
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	take := func(task, role string) string {
		t.Helper()
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the outside "+task, source.Call(t, http.MethodPost, "/tasks/"+task+"/take",
			taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, task), apitest.SettlementRepo, role)), http.StatusOK)).Attempt
	}
	confirm := func(attempt string, worker testserver.TourCaller) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the outside attempt", source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"readiness_revision": source.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	work := take("work", "implementer")
	worker := taker.Worker(t, "session-outside-failed-review-producer")
	binding := confirm(work, worker)
	produced := source.ReportFor(t, work, binding, worker, report.Facts{Summary: "Produced the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	review := take("review", "reviewer")
	reviewer := taker.Worker(t, "session-outside-failed-review-reviewer")
	failed := source.ReportFor(t, review, confirm(review, reviewer), reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	source.TaskWorkflowRig.TakeReturnedAs(t, taker.Daemon, "work", "session-architect", produced, []string{failed.ID})
	workflow := source.Workflow(t)
	slot := apitest.TaskSlotIn(t, workflow, "work")
	next := apitest.TaskAttemptIn(t, workflow, slot.Attempt)
	if next.ID == work || next.Previous != work || next.TeamRun != team || next.TeamIssue != taker.Issue.Key || next.FixCheck != "" {
		t.Fatalf("failed review did not create a same-grant replacement without a CI fix: %+v", next)
	}
	apitest.WantStatus(t, "retire the original outside worker while keeping the report", source.Call(t, http.MethodDelete,
		"/runs/"+work+"/launches/1?cancel=true", taker.Daemon, nil), http.StatusOK)
	requireOutsidePredecessorEnd(t, source.TaskWorkflowRig, taker.Daemon, team, "/tasks/work", next.ID, work, binding)
}

func requireOutsidePredecessorEnd(t *testing.T, source testserver.TaskWorkflowRig, daemon testserver.TourCaller, team, path, current, predecessor, binding string) {
	t.Helper()
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the replacement grant", source.Call(t, http.MethodPost,
		path+"/release/close", daemon, map[string]any{"team_run": team, "attempt": current}), http.StatusOK))
	if closed.ClosedAt == nil || len(closed.Launches) != 0 {
		t.Fatalf("the replacement did not close with an empty active census: %+v", closed)
	}
	open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
	apitest.WantStatus(t, "the held replacement cannot Open without the retired predecessor's end",
		source.Call(t, http.MethodPost, path+"/release/open", daemon, open), http.StatusConflict)
	if len(closed.RetiredWithoutEnd) != 1 || closed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: predecessor, Number: 1}) {
		t.Fatalf("the Close census did not identify the retired predecessor: %+v", closed)
	}
	endedAt := closed.ClosedAt.Add(time.Second)
	prior := apitest.TaskAttemptIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, predecessor)
	launch := prior.LatestLaunch()
	if launch == nil {
		t.Fatalf("the original attempt %s has no launch to prove stopped", predecessor)
	}
	apitest.WantStatus(t, "record the predecessor's exact execution end", source.Call(t, http.MethodPut,
		"/runs/"+predecessor+"/launches/1/execution", daemon,
		stoppedOutsideExecution(team, binding, launch.Session, endedAt)), http.StatusOK)
	apitest.WantStatus(t, "the same release Opens after the predecessor's end",
		source.Call(t, http.MethodPost, path+"/release/open", daemon, open), http.StatusOK)
}

func stoppedOutsideExecution(team, binding, session string, at time.Time) report.LaunchExecution {
	return report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at,
		ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: session, Generation: 1, At: at}}
}

func TestOutsideRetiredEndObligationStopsAtCompletedRelease(t *testing.T) {
	checkOutsideRetiredEndObligationAtCompletedRelease(t, false)
}

func TestLegacyOutsideRetiredEndObligationNeedsExactProofOrVerifiedStop(t *testing.T) {
	checkOutsideRetiredEndObligationAtCompletedRelease(t, true)
}

func checkOutsideRetiredEndObligationAtCompletedRelease(t *testing.T, legacy bool) {
	t.Helper()
	source, taker, team, take := testserver.ManualOutsideTask(t)
	attempt := take()
	worker := taker.Worker(t, "session-retired-prior-grant")
	binding := uuid.NewString()
	launchPath := "/runs/" + attempt + "/launches/1"
	apitest.WantStatus(t, "confirm the original outside grant", source.Call(t, http.MethodPut, launchPath, taker.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, attempt),
	}), http.StatusOK)
	apitest.WantStatus(t, "retire the original launch without an execution observation",
		source.Call(t, http.MethodDelete, launchPath, taker.Daemon, nil), http.StatusOK)
	const path = "/tasks/work/release/"
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the original grant", source.Call(t, http.MethodPost,
		path+"close", taker.Daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	apitest.WantStatus(t, "a person independently verifies the registered worker and daemon stopped", source.Call(t, http.MethodPost,
		path+"open", testserver.TourPerson("alice"), map[string]any{
			"team_run": team, "release_id": closed.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}, "verified_team_stop": true,
		}), http.StatusOK)
	next := take()
	workflow := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
	later := apitest.TaskAttemptIn(t, *workflow, next)
	if next == attempt || later.Previous != attempt || later.FixCheck != "" || later.TeamRun != team {
		t.Fatalf("the later grant does not retain historical ancestry and a fresh custody boundary: %+v", later)
	}
	requireOutsideCustodyPredecessor(t, source, next, "")
	if legacy {
		apitest.SeedExec(t, source.Database, "recreate a previously stored attempt without the custody marker",
			`update workflow_task_attempts set task = task - 'custody_previous' where issue_key = $1 and id = $2::uuid`, source.Issue.Key, next)
		apitest.SeedExec(t, source.Database, "recreate a completed release before Dispatch stored separate scope evidence",
			`update workflow_run_launches set scope_end = null where issue_key = $1 and run_id = $2::uuid and launch = 1`, source.Issue.Key, attempt)
		requireOutsideCustodyPredecessor(t, source, next, attempt)
	}
	again := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the later same-team grant", source.Call(t, http.MethodPost,
		path+"close", taker.Daemon, map[string]any{"team_run": team, "attempt": next}), http.StatusOK))
	if legacy {
		open := map[string]any{"team_run": team, "release_id": again.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
		apitest.WantStatus(t, "a daemon cannot infer a fresh grant from unknown legacy ancestry",
			source.Call(t, http.MethodPost, path+"open", taker.Daemon, open), http.StatusConflict)
		if len(again.Launches) != 0 || len(again.RetiredWithoutEnd) != 1 ||
			again.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: attempt, Number: 1}) {
			t.Fatalf("unknown legacy ancestry lost the possible retired predecessor: %+v", again)
		}
		open["verified_team_stop"] = true
		open["ended"] = []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}
		apitest.WantStatus(t, "an independent verification still settles the registered legacy scope",
			source.Call(t, http.MethodPost, path+"open", testserver.TourPerson("alice"), open), http.StatusOK)
		return
	}
	if len(again.Launches) != 0 || len(again.RetiredWithoutEnd) != 0 {
		t.Fatalf("a completed grant's retired launch leaked into the later grant: %+v", again)
	}
	apitest.WantStatus(t, "the later grant opens without the prior grant's execution timestamp", source.Call(t, http.MethodPost,
		path+"open", taker.Daemon, map[string]any{"team_run": team, "release_id": again.ReleaseID, "ended": []workflowstore.LaunchEnd{}}), http.StatusOK)
}

func requireOutsideCustodyPredecessor(t *testing.T, source testserver.TaskWorkflowRig, attempt, want string) {
	t.Helper()
	view := apitest.DecodeBody[struct {
		Attempts []struct {
			ID       string  `json:"id"`
			Previous *string `json:"custody_previous"`
		} `json:"attempts"`
	}](t, apitest.WantStatus(t, "read outside custody", source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	for _, row := range view.Attempts {
		if row.ID != attempt {
			continue
		}
		if row.Previous == nil || *row.Previous != want {
			t.Fatalf("attempt %s reads custody predecessor %+v, want %q", attempt, row.Previous, want)
		}
		return
	}
	t.Fatalf("attempt %s was absent from the workflow", attempt)
}

func TestPersonOpenOfRetiredOutsideLaunchRequiresExactBinding(t *testing.T) {
	for _, registered := range []bool{false, true} {
		name := "sessionless"
		if registered {
			name = "registered"
		}
		t.Run(name, func(t *testing.T) {
			source, taker, team, take := testserver.ManualOutsideTask(t)
			attempt := take()
			session := ""
			if registered {
				session = taker.Worker(t, "session-manually-stopped-retired-worker").Token
			}
			binding := uuid.NewString()
			launchPath := "/runs/" + attempt + "/launches/1"
			apitest.WantStatus(t, "confirm the launch before retiring it", source.Call(t, http.MethodPut, launchPath, taker.Daemon, map[string]any{
				"team_run": team, "session": session, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, attempt),
			}), http.StatusOK)
			apitest.WantStatus(t, "retire the launch without its exact end",
				source.Call(t, http.MethodDelete, launchPath, taker.Daemon, nil), http.StatusOK)
			const path = "/tasks/work/release/"
			closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the retired outside grant", source.Call(t,
				http.MethodPost, path+"close", taker.Daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true}
			apitest.WantStatus(t, "a verified stop still needs the retired launch's exact binding",
				source.Call(t, http.MethodPost, path+"open", testserver.TourPerson("alice"), open), http.StatusConflict)
			personalClose := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "read the exact stop proof census", source.Call(t,
				http.MethodPost, path+"close", testserver.TourPerson("alice"), map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
			if len(personalClose.StopProofLaunches) != 1 || personalClose.StopProofLaunches[0] != (workflowstore.LaunchEnd{Attempt: attempt, Number: 1, BindingID: binding}) {
				t.Fatalf("person's Close did not identify the exact retired binding: %+v", personalClose)
			}
			open["ended"] = personalClose.StopProofLaunches
			apitest.WantStatus(t, "the independently verified stop opens the same release",
				source.Call(t, http.MethodPost, path+"open", testserver.TourPerson("alice"), open), http.StatusOK)
		})
	}
}

func TestRepositoryImplementationLaunchRequiresAnAssignedChecker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pull    int
		checked bool
	}{
		{name: "repository only"},
		{name: "pull bound", pull: apitest.SettlementPull},
		{name: "assigned checker", checked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo = apitest.SettlementRepo
			source := testserver.NewTaskSettlementFixture(t)
			work := map[string]any{"id": "build", "role": "repo-builder"}
			if tc.pull != 0 {
				work["repository"], work["pull_request"] = repo, tc.pull
			}
			tasks := []map[string]any{work}
			if tc.checked {
				tasks = append(tasks, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"build"}})
			}
			source.SetPlan(t, tasks...)
			holder, planTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
			taker, workTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
			plan := testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig).PlanCustody
			if plan == nil || !plan.Ready {
				t.Fatalf("the source has no ready plan task: %+v", plan)
			}
			apitest.WantStatus(t, "take custody of the source plan", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
				apitest.OutsideTaskTakeBody(holder.Issue.Key, planTeam, plan.ReadinessRevision, repo, "planner")), http.StatusOK)
			apitest.WantStatus(t, "register the holding team's architect", holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": apitest.TourRecipient}}}), http.StatusOK)

			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "a different team takes the untyped task",
				source.Call(t, http.MethodPost, "/tasks/build/take", taker.Daemon,
					apitest.OutsideTaskTakeBody(taker.Issue.Key, workTeam, source.Revision(t, "build"), repo, "repo-builder")), http.StatusOK))
			body := report.Binding{TeamRun: workTeam, BindingID: uuid.NewString(), ReadinessRevision: source.LaunchRevision(t, grant.Attempt),
				Repository: repo, PullRequest: tc.pull, RoleType: "implementation"}
			if tc.pull != 0 {
				body.Revision = apitest.TaskWorkflowHead
			}
			path := "/runs/" + grant.Attempt + "/launches/1"
			before := source.Snapshot(t)
			bind := func() *httptest.ResponseRecorder {
				t.Helper()
				return source.Call(t, http.MethodPut, path, taker.Daemon, body)
			}
			if tc.checked {
				apitest.WantStatus(t, "confirm the implementation with a checker", bind(), http.StatusOK)
				return
			}
			for range 2 {
				answer := bind()
				apitest.RequireRefused(t, answer, http.StatusConflict, "RUN_REPORT_CONFLICT")
				if !strings.Contains(answer.Body.String(), "no task checks build") {
					t.Fatalf("the refusal did not name the task and its missing assignment: %s", answer.Body)
				}
			}
			after := source.Snapshot(t)
			if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) ||
				!reflect.DeepEqual(before.Attempts, after.Attempts) {
				t.Fatalf("the refusal changed the plan, attempts or launch bindings: before %+v, after %+v", before, after)
			}
			notices := taskNoticeDeliveries(t, source)
			if len(notices) != 1 || notices[0].Target != "session:"+apitest.TourRecipient ||
				!strings.Contains(notices[0].Body, "no task checks build") {
				t.Fatalf("wanted one notice about the missing checker to the plan holder: %+v", notices)
			}
			testserver.RelaySeededIntents(t, source.Served, source.Database, notices[0].ID)
			delivery, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), source.Database.Pool, notices[0].ID, notices[0].Target, 1)
			if err != nil || delivery.State != model.DeliveryStateSent || delivery.SessionID == nil || *delivery.SessionID != apitest.TourRecipient || delivery.EnvelopeID == nil {
				t.Fatalf("the plan holder did not receive the notice: %+v (%v)", delivery, err)
			}
		})
	}
}

func TestPlanSelectionRequiresTheHoldingTeamsCurrentArchitect(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	contributor, contributes := testserver.ActiveTaskTeam(t, source.RouteTour)
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the original source plan",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.Plan == nil || workflow.PlanCustody == nil {
		t.Fatalf("missing original plan and custody: %+v", workflow)
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the holding team takes the plan task",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.OutsideTaskTakeBody(
			holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("plan grant %+v does not identify the holding team", grant)
	}
	held := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan grant with the original plan still selected",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if held.PlanCustody == nil || held.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selected plan lost custody: %+v", held.TaskWorkflow)
	}
	apitest.WantStatus(t, "taking an existing plan does not start a second planner",
		source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", holder.Daemon, map[string]any{
			"team_run": team, "binding_id": uuid.NewString(), "readiness_revision": held.PlanCustody.ReadinessRevision,
		}), http.StatusConflict)
	apitest.WantStatus(t, "the contributor takes the source implementation task",
		source.Call(t, http.MethodPost, "/tasks/work/take", contributor.Daemon, apitest.OutsideTaskTakeBody(
			contributor.Issue.Key, contributes, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK)
	propose := func(caller testserver.TourCaller, attempt, task string, status int) {
		t.Helper()
		body := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "work", "role": "implementer"}, apitest.GraphTester(task, "work"),
		}}
		if attempt != "" {
			body["plan_attempt"] = attempt
		}
		apitest.WantStatus(t, "select plan with "+task, source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body), status)
	}
	propose(contributor.Daemon, grant.Attempt, "contributor", http.StatusForbidden)
	propose(source.Daemon, "", "source-daemon", http.StatusForbidden)
	previous := holder.Worker(t, "session-architect")
	apitest.WantStatus(t, "replace the logical architect while keeping the team's plan grant",
		holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon, map[string]any{
			"holders": []map[string]any{
				{"role": "architect", "session": previous.Token},
				{"role": "architect", "session": "session-architect-new"},
			},
		}), http.StatusOK)
	propose(previous, "", "replaced-architect", http.StatusForbidden)
	current := holder.Worker(t, "session-architect-new")
	propose(current, "", "current-architect", http.StatusOK)
	answer := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source after its current architect selects a plan",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if answer.Plan == nil || len(answer.Plan.Tasks) != 2 || answer.Plan.Tasks[1].ID != "current-architect" ||
		answer.PlanCustody == nil || answer.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selection changed custody or selected the wrong plan: %+v", answer)
	}
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "a person closes the plan after the executing daemon is gone",
		source.Call(t, http.MethodPost, "/tasks/@plan/release/close", testserver.TourPerson("alice"), map[string]any{
			"team_run": team, "attempt": grant.Attempt,
		}), http.StatusOK))
	apitest.WantStatus(t, "the plan had no planner launch still to end", source.Call(t, http.MethodPost, "/tasks/@plan/release/open", testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	propose(source.Daemon, "", "released-local-fallback", http.StatusConflict)
	opened := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the released plan task",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if opened.PlanCustody == nil || !opened.PlanCustody.Ready {
		t.Fatalf("released plan was not available for a fresh authorized take: %+v", opened.TaskWorkflow)
	}
	next := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "another team takes the released plan",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", contributor.Daemon, apitest.OutsideTaskTakeBody(
			contributor.Issue.Key, contributes, opened.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != contributes {
		t.Fatalf("handover did not create a fresh plan attempt: old %+v, new %+v", grant, next)
	}
	propose(current, "", "old-holder", http.StatusForbidden)
	propose(holder.Daemon, grant.Attempt, "old-grant", http.StatusConflict)
}

func TestSameProjectOutsideTakeRequiresTheExecutingIssue(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(source.Issue.Key)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, project, "acme/source")
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	teamIssue := testserver.CreateProjectIssue(t, source.Handler, project, "The team's admitted work", "Team scope")
	taker := testserver.TaskWorkflowRig{RouteTour: source.RouteTour, Issue: apitest.TourIssue{Key: teamIssue}, Daemon: source.Daemon}
	team := testserver.ActivateTaskTeam(t, taker)
	revision := source.Revision(t, "work")
	apitest.WantStatus(t, "the project daemon cannot use a same-project backlog issue as its own active team",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), revision)), http.StatusForbidden)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the daemon names its active same-project team issue",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon,
			apitest.OutsideTaskTakeBody(teamIssue, team, revision, "acme/source", "implementer")), http.StatusOK))
	answer := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the task's original workflow",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(answer.Attempts) != 1 || answer.Attempts[0].ID != grant.Attempt || answer.Attempts[0].TeamIssue != teamIssue ||
		answer.Attempts[0].TeamRun != team || answer.Issue != source.Issue.Key {
		t.Fatalf("take lost the source issue or execution identity: %+v", answer.TaskWorkflow)
	}
}

func TestOutsideTaskReportUsesOriginalAttemptAfterSourceParks(t *testing.T) {
	t.Parallel()
	t.Run("live team", func(t *testing.T) { checkOutsideReportAfterSourceParks(t, false) })
	t.Run("revoked team", func(t *testing.T) { checkOutsideReportAfterSourceParks(t, true) })
}

func checkOutsideReportAfterSourceParks(t *testing.T, revoke bool) {
	t.Helper()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original task",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, apitest.OutsideTaskTakeBody(
			taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	worker := taker.Worker(t, "session-foreign-reporter")
	binding := uuid.NewString()
	launch := "/runs/" + grant.Attempt + "/launches/1"
	apitest.WantStatus(t, "confirm the outside launch", source.Call(t, http.MethodPut, launch+apitest.DurableReportBind, taker.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, grant.Attempt),
	}), http.StatusOK)
	request := func(proof string) *http.Request {
		t.Helper()
		r := source.RequestFor(t, http.MethodGet, launch+"?task=work", taker.Daemon, nil)
		r.Header.Set("X-Dispatch-Task-Session", worker.Token)
		r.Header.Set("X-Dispatch-Task-Team", team)
		r.Header.Set("X-Dispatch-Task-Binding", proof)
		return r
	}
	apitest.WantStatus(t, "the daemon cannot forward a changed binding", source.Serve(request(uuid.NewString())), http.StatusForbidden)
	apitest.SetIssueStatus(t, source.Handler, source.Issue.Key, "backlog")
	apitest.WantStatus(t, "the original outside launch remains eligible while its source is parked", source.Serve(request(binding)), http.StatusOK)
	if revoke {
		takingWorkflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the taking team's native plan grant",
			taker.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if takingWorkflow.PlanCustody == nil || takingWorkflow.PlanCustody.TeamRun != team || takingWorkflow.PlanCustody.Attempt == "" {
			t.Fatalf("outside worker's original plan grant is missing: %+v", takingWorkflow.TaskWorkflow)
		}
		planAttempt := takingWorkflow.PlanCustody.Attempt
		release := apitest.DecodeBody[struct {
			ID string `json:"release_id"`
		}](t, apitest.WantStatus(t, "close only the taking team's plan", taker.Call(t, http.MethodPost, "/tasks/@plan/release/close", taker.Daemon,
			map[string]any{"team_run": team, "attempt": planAttempt}), http.StatusOK))
		apitest.WantStatus(t, "release the plan without cancelling the outside worker", taker.Call(t, http.MethodPost, "/tasks/@plan/release/open", taker.Daemon,
			map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
		apitest.WantStatus(t, "the released plan grant cannot select a plan", taker.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), taker.Daemon,
			map[string]any{"source": "default", "generation": 1, "plan_attempt": planAttempt,
				"tasks": []map[string]any{{"id": "replacement", "role": "reviewer"}}}), http.StatusConflict)
		apitest.WantStatus(t, "the old team cannot request a new start after releasing its plan", source.Call(t, http.MethodPut, launch,
			taker.Daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding,
				"readiness_revision": source.LaunchRevision(t, grant.Attempt)}), http.StatusConflict)
		apitest.WantStatus(t, "the exact worker cannot receive work after its team loses custody", source.Serve(request(binding)), http.StatusConflict)
	}

	facts := report.Facts{Summary: "Finished original work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	apitest.WantStatus(t, "a different worker cannot report for the launch", source.Submit(t, grant.Attempt, binding,
		taker.Worker(t, "session-unrelated-worker"), facts), http.StatusForbidden)

	response := source.Submit(t, grant.Attempt, binding, worker, facts)
	if revoke {
		apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Error != core.ErrReportStaleForTest.Message {
			t.Fatalf("released outside worker received %+v, want the stale team refusal", refusal)
		}
		after := source.Snapshot(t)
		if len(after.Attempts) != 1 || after.Attempts[0].ID != grant.Attempt || after.Attempts[0].Report != nil {
			t.Fatalf("the refused report changed the original attempt: %+v", after.Attempts)
		}
		return
	}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the live outside worker reports while its source stays parked", response, http.StatusOK))
	after := source.Snapshot(t)
	if receipt.Issue != source.Issue.Key || receipt.Run != grant.Attempt || receipt.Session != worker.Token ||
		receipt.Status != report.Accepted || len(after.Attempts) != 1 || after.Attempts[0].Report == nil ||
		after.Attempts[0].Report.ID != receipt.ID || after.Attempts[0].Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("outside report lost its original source or author: receipt %+v, workflow %+v", receipt, after)
	}
}

func TestATakeForAnAbsentTeamIssueRefusesItsOtherInputsFirst(t *testing.T) {
	t.Parallel()
	source, taker, team, _ := testserver.ManualOutsideTask(t)
	absent := apitest.NextIssueKey(t, source.Database, core.LegionProjectOfForTest(taker.Issue.Key))
	take := apitest.OutsideTaskTakeBody(absent, team, source.Revision(t, "work"), "acme/source", "implementer")
	for _, test := range []struct {
		name, task string
		changed    map[string]any
		status     int
		code       string
	}{
		{"malformed team run", "work", map[string]any{"team_run": "not-a-uuid"}, http.StatusBadRequest, "RUN_REPORT_INPUT"},
		{"malformed request", "work", map[string]any{"request_id": "not-a-uuid"}, http.StatusBadRequest, "RUN_REPORT_INPUT"},
		{"missing task", "absent", nil, http.StatusNotFound, "RUN_REPORT_NOT_FOUND"},
		{"malformed held attempt", "work", map[string]any{"held_attempt": "not-a-uuid"}, http.StatusBadRequest, "RUN_REPORT_INPUT"},
		{"no other fault", "work", nil, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
		{"another project's team issue", "absent", map[string]any{"team_issue": "ELSE-1", "team_run": "not-a-uuid"}, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.RequireRefused(t, source.Call(t, http.MethodPost, "/tasks/"+test.task+"/take", taker.Daemon, apitest.WithFields(take, test.changed)), test.status, test.code)
		})
	}
}

func TestATakeRefusesATeamIssueCreatedWhileItWaited(t *testing.T) {
	t.Parallel()
	source, taker, _, _ := testserver.ManualOutsideTask(t)
	project, revision := core.LegionProjectOfForTest(taker.Issue.Key), source.Revision(t, "work")
	for _, test := range []struct {
		name      string
		holdsPlan bool
		changed   map[string]any
	}{
		{"the team holds its plan", true, nil},
		{"the team holds no plan", false, nil},
		{"the team holds no plan and the source revision is stale", false, map[string]any{"readiness_revision": revision + 1}},
		{"the team holds no plan and names a held attempt", false, map[string]any{"held_attempt": uuid.NewString()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			team, unborn := uuid.NewString(), apitest.NextIssueKey(t, source.Database, project)
			take := source.RequestFor(t, http.MethodPost, "/tasks/work/take", taker.Daemon,
				apitest.WithFields(apitest.OutsideTaskTakeBody(unborn, team, revision, "acme/source", "implementer"), test.changed))
			handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(source.Served)))
			hold := apitest.HoldKeyOwner(t, source.Database, source.Issue.Key)
			defer hold.Release()
			answered := apitest.StartResultRequest(handler, take)
			if early, answeredEarly := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); answeredEarly {
				t.Fatalf("the take answered %d %s before the source issue's lock was free", early.Code, early.Body)
			}
			born := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the team's issue", apitest.DispatchRequest(t, source.Handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "The team's issue", "spec": "# Spec\n\nThe work.", "force": true}, "alice"), http.StatusCreated))
			if born.Key != unborn {
				t.Fatalf("the project's next issue is %s, want %s", born.Key, unborn)
			}
			testserver.AwaitSettled(t, source.Database, born.Document)
			rig := testserver.TaskWorkflowRig{RouteTour: source.RouteTour, Issue: born, Daemon: taker.Daemon}
			if test.holdsPlan {
				testserver.ActivateTaskTeamRun(t, rig, team)
			} else {
				testserver.ActivateTaskTeamIssue(t, rig)
			}
			slot := lockstep.HoldRow(t, source.Database, &lockstep.Hold{Name: "the team's plan slot"},
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)
				on conflict (issue_key, task_key) do update set task_id = excluded.task_id`, born.Key, workflowstore.PlanningTaskKey)
			defer slot.Release()
			hold.Release()
			refused, answeredUnqueued := storetest.WaitForQueuedBehind(t, slot.Tx, pid, answered)
			if !answeredUnqueued {
				t.Fatalf("the take queued behind %s without the owner lock of the team's issue", slot.Name)
			}
			apitest.RequireRefused(t, refused, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		})
	}
}

func TestOutsideTaskTakeChecksTheRelayedArchitectSession(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "later", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	const current = "session-replacement-architect"
	// Construct the old architect's request before replacement, but deliver it afterwards.
	body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")
	apitest.WantStatus(t, "publish the replacement architect", taker.Call(t, http.MethodPut, "/role-holder-session-set", taker.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": current}}}), http.StatusOK)
	path := "/tasks/work/take"
	apitest.WantStatus(t, "refuse the forwarded request from the replaced session", source.Call(t, http.MethodPost, path, taker.Daemon, body), http.StatusForbidden)
	if after := source.Snapshot(t); len(after.Attempts) != 0 {
		t.Fatalf("the stale request changed custody: %+v", after.Attempts)
	}
	fresh := apitest.WithFields(body, map[string]any{"architect_session": current})
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "allow the same team and original request under its current architect",
		source.Call(t, http.MethodPost, path, taker.Daemon, fresh), http.StatusOK))
	apitest.WantStatus(t, "refuse a request-ID retry forwarded by the old architect", source.Call(t, http.MethodPost, path, taker.Daemon, body), http.StatusForbidden)
	currentSnapshot := source.Snapshot(t)
	observed := apitest.WithFields(fresh, map[string]any{"held_attempt": grant.Attempt, "request_id": uuid.NewString()})
	apitest.WantStatus(t, "refuse held-grant observation by the old architect", source.Call(t, http.MethodPost, path, taker.Daemon,
		apitest.WithFields(observed, map[string]any{"architect_session": body["architect_session"]})), http.StatusForbidden)
	recovered := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the replacement observes the same held grant", source.Call(t,
		http.MethodPost, path, taker.Daemon, observed), http.StatusOK))
	if recovered != grant || source.Snapshot(t).Revision != currentSnapshot.Revision {
		t.Fatalf("observing the current grant changed custody from %+v to %+v", grant, recovered)
	}
	var observations int
	if err := source.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id = $2`, source.Issue.Key, observed["request_id"]).Scan(&observations); err != nil || observations != 0 {
		t.Fatalf("held-grant observation created %d take requests, error %v", observations, err)
	}
	tampered := apitest.WithFields(fresh, map[string]any{"dependency_inputs": []map[string]any{{"issue": taker.Issue.Key}}})
	apitest.WantStatus(t, "changed dependencies do not replay the saved take", source.Call(t, http.MethodPost,
		path, taker.Daemon, tampered), http.StatusConflict)
	exact := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the original saved request still replays", source.Call(t,
		http.MethodPost, path, taker.Daemon, fresh), http.StatusOK))
	if exact != grant {
		t.Fatalf("refusing changed dependencies altered the saved grant: original %+v, replay %+v", grant, exact)
	}
	missing := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "later"), "acme/source", "implementer")
	delete(missing, "architect_session")
	apitest.WantStatus(t, "an outside take needs a session from the authenticated daemon", source.Call(t, http.MethodPost,
		"/tasks/later/take", taker.Daemon, missing), http.StatusForbidden)
	if state := source.Snapshot(t); state.Revision != currentSnapshot.Revision || len(state.Attempts) != 1 || state.Attempts[0].ID != grant.Attempt {
		t.Fatalf("strict refusals and retries changed source revision %d or custody: %+v", state.Revision, state.Attempts)
	}
}

func TestOutsideTaskTakeCommitsNativePlanAndOriginalTaskTogether(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	takerIssue := source.RouteTour.Issue(t)
	taker := testserver.TaskWorkflowRig{RouteTour: source.RouteTour, Issue: takerIssue,
		Daemon: testserver.OutageByItsDaemon(t, source.RouteTour, core.LegionProjectOfForTest(takerIssue.Key), nil).As}
	apitest.WantStatus(t, "give the team an active issue", taker.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	apitest.WantStatus(t, "publish the team's architect without acquiring a plan", taker.Call(t, http.MethodPut, "/role-holder-session-set", taker.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-architect"}}}), http.StatusOK)
	readTeam := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the executing team's own plan", taker.Call(t, http.MethodGet,
			"/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := readTeam()
	if before.PlanCustody == nil || before.PlanCustody.Attempt != "" || !before.PlanCustody.Ready {
		t.Fatalf("the team must start with an unclaimed plan: %+v", before.PlanCustody)
	}
	run := uuid.NewString()
	revision := source.Revision(t, "work")
	body := apitest.OutsideTaskTakeBody(taker.Issue.Key, run, revision, "acme/source", "implementer")
	path := "/tasks/work/take"
	apitest.WantStatus(t, "a stale source revision refuses both grants", source.Call(t, http.MethodPost, path, taker.Daemon,
		apitest.WithFields(body, map[string]any{"readiness_revision": revision + 1})), http.StatusConflict)
	if after := readTeam(); after.Revision != before.Revision || len(after.Attempts) != len(before.Attempts) || after.PlanCustody.Attempt != "" {
		t.Fatalf("the refused take changed native custody: before %+v, after %+v", before.PlanCustody, after.PlanCustody)
	}
	if after := source.Snapshot(t); len(after.Attempts) != 0 {
		t.Fatalf("the refused take changed source custody: %+v", after.Attempts)
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "valid source take commits both grants", source.Call(t, http.MethodPost,
		path, taker.Daemon, body), http.StatusOK))
	after := readTeam()
	original := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the original source grant", source.Call(t, http.MethodGet,
		"/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.PlanCustody == nil || after.PlanCustody.Attempt == "" || after.PlanCustody.TeamRun != run ||
		len(original.Attempts) != 1 || original.Attempts[0].ID != grant.Attempt || original.Attempts[0].TeamRun != run ||
		original.Attempts[0].TeamIssue != taker.Issue.Key {
		t.Fatalf("committed grants do not link one team to the original task: native %+v, source %+v", after.PlanCustody, original.Attempts)
	}
}
