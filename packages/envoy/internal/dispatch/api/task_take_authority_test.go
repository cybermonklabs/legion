package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestUnplannedIssueOffersOneStablePlanTask(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	setIssueStatus(t, rig.handler, rig.issue.Key, "backlog")
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), "acme/source")
	read := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the backlogged source workflow",
			rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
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
	taker, team := activeTaskTeam(t, rig.routeTour)
	other, otherTeam := activeTaskTeam(t, rig.routeTour)
	body := outsideTaskTakeBody(taker.issue.Key, team, plan.ReadinessRevision, "acme/source", "planner")
	path := "/tasks/" + plan.Key
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the unplanned source's plan task",
		rig.call(t, http.MethodPost, path+"/take", taker.daemon, body), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("grant %+v does not name the taking team and an attempt", grant)
	}
	held := read()
	if held.Plan != nil || len(held.Tasks) != 0 || held.PlanCustody == nil || held.PlanCustody.Key != plan.Key ||
		held.PlanCustody.Attempt != grant.Attempt || len(held.Attempts) != 1 {
		t.Fatalf("take selected a plan or changed its task identity: %+v", held.TaskWorkflow)
	}
	competing := outsideTaskTakeBody(other.issue.Key, otherTeam, held.PlanCustody.ReadinessRevision, "acme/source", "planner")
	wantStatus(t, "a silent holder keeps its plan task", rig.call(t, http.MethodPost, path+"/take", other.daemon, competing), http.StatusConflict)
	if after := read(); after.PlanCustody == nil || after.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("competing take changed the plan holder: %+v", after.PlanCustody)
	}
	var status string
	var holders int
	if err := rig.database.Pool.QueryRow(t.Context(), `select i.status,
		(select count(*) from issue_role_session_holders h where h.issue_key = i.key)
		from issues i where i.key = $1`, rig.issue.Key).Scan(&status, &holders); err != nil {
		t.Fatal(err)
	}
	if status != "backlog" || holders != 0 {
		t.Fatalf("taking the plan changed source status to %q or assigned %d role holders", status, holders)
	}
}

func TestTaskTakeAndConfirmRequireCurrentSourceApproval(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
	wantStatus(t, "record the original source spec gate", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.issue.Document, "holds": true}},
	}), http.StatusOK)
	team := uuid.NewString()
	path := "/tasks/work/take"
	body := takeTaskBody(team, uuid.NewString(), rig.revision(t, "work"))
	wantStatus(t, "the pending source spec holds implementation", rig.call(t, http.MethodPost, path, rig.daemon, body), http.StatusConflict)
	if got := rig.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("pending approval created attempts: %+v", got.Attempts)
	}
	approveAdviceDocument(t, rig.handler, rig.issue.Document)
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-0123456789abcdef")
	revision := rig.launchRevision(t, attempt)
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": revision}
	reviewDocument(t, rig.handler, rig.issue.Document, "alice", "changes_requested", "The approved implementation scope must be revised.")
	if current := rig.launchRevision(t, attempt); current <= revision {
		t.Fatalf("withdrawing the source approval kept the launch readiness at %d, had %d", current, revision)
	}
	wantStatus(t, "withdrawing source approval stops the first launch",
		rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.launchRevision(t, attempt)
	wantStatus(t, "a fresh readiness revision still waits on the withdrawn approval",
		rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, confirm), http.StatusConflict)
	if got := rig.snapshot(t); len(got.Attempts) != 1 || len(got.Attempts[0].Launches) != 0 {
		t.Fatalf("a refused confirmation changed the attempt or stored a launch: %+v", got.Attempts)
	}
}

func TestOutsideTaskTakeBindsExecutingTeamAndReleasesOnlyItsAttempt(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	taker, team := activeTaskTeam(t, source.routeTour)
	other, otherTeam := activeTaskTeam(t, source.routeTour)
	revision := source.revision(t, "work")
	takeBody := outsideTaskTakeBody(taker.issue.Key, team, revision, "acme/source", "implementer")
	path := "/tasks/work"
	deny := func(name string, caller tourCaller, changed map[string]any) {
		t.Helper()
		wantStatus(t, name, source.call(t, http.MethodPost, path+"/take", caller, withFields(takeBody, changed)), http.StatusForbidden)
	}
	deny("source daemon cannot use an unrelated team's authority", source.daemon, nil)
	deny("another team run does not authorize a take", taker.daemon, map[string]any{"team_run": otherTeam})
	missingCapability := withFields(takeBody, nil)
	delete(missingCapability, "capability")
	wantStatus(t, "a missing runtime capability does not authorize a take",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, missingCapability), http.StatusForbidden)
	deny("access to a different repository does not authorize a take", taker.daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/fork", "role": "implementer",
	}})
	deny("a different runtime role does not authorize a take", taker.daemon, map[string]any{"capability": map[string]string{
		"repository": "acme/source", "role": "reviewer",
	}})
	deny("a credential without daemon scope does not authorize a take", taker.worker(t, "session-read-only"), nil)
	if got := source.snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("refused takes wrote source attempts: %+v", got.Attempts)
	}

	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original backlogged task on the executing team's capacity",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	replayed := decodeBody[taskTakeResult](t, wantStatus(t, "recover the exact outside take after a lost answer",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusOK))
	if replayed != grant {
		t.Fatalf("retry changed the grant from %+v to %+v", grant, replayed)
	}
	confirmPath := "/runs/" + grant.Attempt + "/launches/1"
	worker := taker.worker(t, "session-foreign-worker")
	confirmation := map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": source.launchRevision(t, grant.Attempt),
	}
	wantStatus(t, "the source daemon cannot confirm work for the other team",
		source.call(t, http.MethodPut, confirmPath, source.daemon, confirmation), http.StatusForbidden)
	wantStatus(t, "the taking daemon cannot confirm a checkout in another repository",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, withFields(confirmation, map[string]any{"repository": "acme/fork"})),
		http.StatusConflict)
	wantStatus(t, "the taking daemon confirms the original attempt",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, confirmation), http.StatusOK)
	wantStatus(t, "the foreign worker can receive the exact task",
		source.call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusOK)
	contender := outsideTaskTakeBody(other.issue.Key, otherTeam, source.revision(t, "work"), "acme/source", "implementer")
	wantStatus(t, "the competing eligible team cannot take from a current holder",
		source.call(t, http.MethodPost, path+"/take", other.daemon, contender), http.StatusConflict)
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "the executing daemon closes its task",
		source.call(t, http.MethodPost, path+"/release/close", taker.daemon, map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	open := map[string]any{
		"team_run": team, "release_id": release.ID,
		"ended": []map[string]any{{"attempt": grant.Attempt, "number": 1, "binding_id": confirmation["binding_id"]}},
	}
	wantStatus(t, "the executing daemon cannot open before Dispatch records the end",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, open), http.StatusConflict)
	endedAt := time.Now()
	wantStatus(t, "the executing daemon records the exact launch end",
		source.call(t, http.MethodPut, confirmPath+"/execution", taker.daemon,
			stoppedOutsideExecution(team, confirmation["binding_id"].(string), worker.Token, endedAt)), http.StatusOK)
	wantStatus(t, "the executing daemon opens after Dispatch records the end",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, open), http.StatusOK)
	wantStatus(t, "the original team can replay its completed open",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, map[string]any{
			"team_run": team, "release_id": release.ID, "ended": []map[string]any{{"attempt": grant.Attempt, "number": 1}},
		}), http.StatusOK)
	selected := "/tasks/default%2Fwork/release/"
	untaken := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "the source daemon closes the task again while nobody holds it",
		source.call(t, http.MethodPost, selected+"close", source.daemon, map[string]any{}), http.StatusOK))
	wantStatus(t, "the historical team's run cannot open later untaken custody",
		source.call(t, http.MethodPost, selected+"open", taker.daemon, map[string]any{
			"team_run": team, "release_id": untaken.ID, "ended": []any{},
		}), http.StatusConflict)
	wantStatus(t, "the foreign daemon cannot use the source-only untaken Open",
		source.call(t, http.MethodPost, selected+"open", taker.daemon, map[string]any{
			"release_id": untaken.ID, "ended": []any{},
		}), http.StatusForbidden)
	wantStatus(t, "the source daemon opens the exact untaken release",
		source.call(t, http.MethodPost, selected+"open", source.daemon, map[string]any{
			"release_id": untaken.ID, "ended": []any{},
		}), http.StatusOK)
	contender["readiness_revision"] = source.revision(t, "work")
	next := decodeBody[taskTakeResult](t, wantStatus(t, "another eligible team takes a new attempt after release",
		source.call(t, http.MethodPost, path+"/take", other.daemon, contender), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != otherTeam {
		t.Fatalf("fresh take returned %+v after releasing %+v", next, grant)
	}
	wantStatus(t, "the old take request cannot revive released authority",
		source.call(t, http.MethodPost, path+"/take", taker.daemon, takeBody), http.StatusConflict)
	wantStatus(t, "the old confirmation cannot revive released authority",
		source.call(t, http.MethodPut, confirmPath, taker.daemon, confirmation), http.StatusConflict)
	wantStatus(t, "the released worker cannot receive work after the new take",
		source.call(t, http.MethodGet, confirmPath+"?task=work", worker, nil), http.StatusConflict)
	wantStatus(t, "the previous Open cannot release the new holder",
		source.call(t, http.MethodPost, path+"/release/open", taker.daemon, open), http.StatusConflict)
	after := source.snapshot(t)
	if len(after.Tasks) != 1 || after.Tasks[0].Attempt != next.Attempt || len(after.Attempts) != 2 {
		t.Fatalf("stale writes changed custody: %+v", after)
	}
}

func TestOutsideTaskLegacyOpenRequiresTheRecordedLaunchEnd(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "other", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	taker, team := activeTaskTeam(t, source.routeTour)
	worker := taker.worker(t, "session-legacy-open-worker")
	takeAndClose := func(task, session string) (string, string, workflowstore.TaskRelease) {
		t.Helper()
		path := "/tasks/" + task
		take := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, task), "acme/source", "implementer")
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take "+task,
			source.call(t, http.MethodPost, path+"/take", taker.daemon, take), http.StatusOK))
		binding := uuid.NewString()
		wantStatus(t, "confirm "+task, source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1",
			taker.daemon, map[string]any{"team_run": team, "session": session, "binding_id": binding,
				"readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusOK)
		closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close "+task,
			source.call(t, http.MethodPost, path+"/release/close", taker.daemon,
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
	bound := withFields(legacy, map[string]any{
		"ended": []map[string]any{{"attempt": attempt, "number": 1, "binding_id": binding}},
	})
	wantStatus(t, "the exact binding alone cannot open a launch that Dispatch still records as active",
		source.call(t, http.MethodPost, openPath, taker.daemon, bound), http.StatusConflict)
	wantStatus(t, "the legacy Open needs a recorded process end",
		source.call(t, http.MethodPost, openPath, taker.daemon, legacy), http.StatusConflict)
	otherOpen := map[string]any{"team_run": team, "release_id": otherClose.ReleaseID,
		"ended": []workflowstore.LaunchEnd{{Attempt: otherAttempt, Number: 1, BindingID: otherBinding}}}
	wantStatus(t, "an unregistered launch also needs a recorded end",
		source.call(t, http.MethodPost, "/tasks/other/release/open", taker.daemon, otherOpen), http.StatusConflict)

	endedAt := otherClose.ClosedAt.Add(time.Second)
	executionPath := "/runs/" + attempt + "/launches/1/execution"
	end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &endedAt}
	wantStatus(t, "the source daemon cannot record the outside launch end",
		source.call(t, http.MethodPut, executionPath, source.daemon, end), http.StatusForbidden)
	wantStatus(t, "the confirmed worker cannot record its launch end",
		source.call(t, http.MethodPut, executionPath, worker, end), http.StatusForbidden)
	wrongBinding := uuid.NewString()
	wrongEnd := end
	wrongEnd.BindingID = wrongBinding
	wantStatus(t, "the executing daemon needs the exact binding to record an end",
		source.call(t, http.MethodPut, executionPath, taker.daemon, wrongEnd), http.StatusConflict)
	model := "anthropic/claude-opus-5-5"
	wantStatus(t, "record the first task's execution model without an end",
		source.call(t, http.MethodPut, executionPath, taker.daemon,
			report.LaunchExecution{TeamRun: team, BindingID: binding, ExecutionModel: &model}), http.StatusOK)
	wantStatus(t, "record the second held task's end", source.call(t, http.MethodPut,
		"/runs/"+otherAttempt+"/launches/1/execution", taker.daemon,
		stoppedOutsideExecution(team, otherBinding, "", endedAt)), http.StatusOK)
	wantStatus(t, "a model observation and a different launch's end cannot open the first task",
		source.call(t, http.MethodPost, openPath, taker.daemon, legacy), http.StatusConflict)

	wantStatus(t, "record the exact launch end through the executing daemon",
		source.call(t, http.MethodPut, executionPath, taker.daemon, stoppedOutsideExecution(team, binding, worker.Token, endedAt)), http.StatusOK)
	wantStatus(t, "retry the same end after losing the response",
		source.call(t, http.MethodPut, executionPath, taker.daemon, end), http.StatusOK)
	changedAt := endedAt.Add(time.Second)
	changedEnd := end
	changedEnd.EndedAt = &changedAt
	wantStatus(t, "a retry cannot replace the stored end time",
		source.call(t, http.MethodPut, executionPath, taker.daemon, changedEnd), http.StatusConflict)
	wantStatus(t, "the exact recorded end cannot replace a wrong supplied binding",
		source.call(t, http.MethodPost, openPath, taker.daemon, withFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": attempt, "number": 1, "binding_id": wrongBinding}},
		})), http.StatusConflict)
	wantStatus(t, "a recorded end for a different attempt cannot open this task",
		source.call(t, http.MethodPost, openPath, taker.daemon, withFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": otherAttempt, "number": 1}},
		})), http.StatusConflict)
	wantStatus(t, "a different launch number cannot open this task",
		source.call(t, http.MethodPost, openPath, taker.daemon, withFields(legacy, map[string]any{
			"ended": []map[string]any{{"attempt": attempt, "number": 2}},
		})), http.StatusConflict)
	wantStatus(t, "an exact end cannot open a different close",
		source.call(t, http.MethodPost, openPath, taker.daemon,
			withFields(legacy, map[string]any{"release_id": otherClose.ReleaseID})), http.StatusConflict)
	wantStatus(t, "the legacy Open succeeds after the exact launch end is recorded",
		source.call(t, http.MethodPost, openPath, taker.daemon, legacy), http.StatusOK)

	workflow := readDependencyWorkflow(t, source).TaskWorkflow
	if work := taskSlotIn(t, *workflow, "work"); work.ClosedAt != nil || work.Attempt != "" || work.ReleaseID != closed.ReleaseID {
		t.Fatalf("legacy Open did not clear its exact release: %+v", work)
	}
	if other := taskSlotIn(t, *workflow, "other"); other.ClosedAt == nil || other.Attempt != otherAttempt || other.ReleaseID != otherClose.ReleaseID {
		t.Fatalf("legacy Open changed the other task's held release: %+v", other)
	}
	wantStatus(t, "the daemon can Open the unregistered launch after its exact end",
		source.call(t, http.MethodPost, "/tasks/other/release/open", taker.daemon, otherOpen), http.StatusOK)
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
			source := newTaskWorkflowRig(t)
			source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
			setIssueStatus(t, source.handler, source.issue.Key, "backlog")
			taker, team := activeTaskTeam(t, source.routeTour)
			worker := taker.worker(t, "session-retired-open-worker")
			const taskPath = "/tasks/work"
			grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the outside task", source.call(t, http.MethodPost, taskPath+"/take",
				taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
			binding := uuid.NewString()
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			wantStatus(t, "confirm the worker's launch", source.call(t, http.MethodPut, launchPath, taker.daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, grant.Attempt),
			}), http.StatusOK)
			retire := func() {
				t.Helper()
				wantStatus(t, "retire the launch without recording an execution end",
					source.call(t, http.MethodDelete, launchPath, taker.daemon, nil), http.StatusOK)
			}
			if test.retireBeforeClose {
				retire()
			}
			closeBody := map[string]any{"team_run": team, "attempt": grant.Attempt, "release_id": uuid.NewString()}
			close := func() workflowstore.TaskRelease {
				t.Helper()
				return decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "read the standing Close", source.call(t, http.MethodPost,
					taskPath+"/release/close", taker.daemon, closeBody), http.StatusOK))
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
			wantStatus(t, "ordinary retirement alone cannot Open the outside grant",
				source.call(t, http.MethodPost, taskPath+"/release/open", taker.daemon, open), http.StatusConflict)
			held := taskSlotIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, "work")
			if held.Attempt != grant.Attempt || held.ClosedAt == nil || held.ReleaseID != closed.ReleaseID {
				t.Fatalf("refused Open changed the held release: %+v", held)
			}
			replayed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "replay Close after retirement", source.call(t, http.MethodPost,
				taskPath+"/release/close", taker.daemon, closeBody), http.StatusOK))
			if replayed.ReleaseID != closed.ReleaseID || replayed.ClosedAt == nil || !replayed.ClosedAt.Equal(*closed.ClosedAt) ||
				len(replayed.Launches) != 0 || len(replayed.RetiredWithoutEnd) != 1 ||
				replayed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
				t.Fatalf("Close replay lost the standing release or its retired launch: %+v", replayed)
			}
			endedAt := closed.ClosedAt.Add(time.Second)
			end := report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &endedAt}
			_, otherTeam := activeTaskTeam(t, source.routeTour)
			revision := source.snapshot(t).Revision
			executionPath := launchPath + "/execution"
			wantStatus(t, "the source daemon cannot write a retired outside launch's end",
				source.call(t, http.MethodPut, executionPath, source.daemon, end), http.StatusForbidden)
			wrongTeam := end
			wrongTeam.TeamRun = otherTeam
			wantStatus(t, "the executing daemon cannot write the end for a different team run",
				source.call(t, http.MethodPut, executionPath, taker.daemon, wrongTeam), http.StatusConflict)
			wrongBinding := end
			wrongBinding.BindingID = uuid.NewString()
			wantStatus(t, "the executing daemon cannot write the end for a different binding",
				source.call(t, http.MethodPut, executionPath, taker.daemon, wrongBinding), http.StatusConflict)
			if got := source.snapshot(t).Revision; got != revision {
				t.Fatalf("refused execution observations changed the source revision: %d to %d", revision, got)
			}
			wantStatus(t, "record the exact retired outside launch's end",
				source.call(t, http.MethodPut, executionPath, taker.daemon, end), http.StatusOK)
			afterEnd := readDependencyWorkflow(t, source).TaskWorkflow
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
			wantStatus(t, "replay the same end after losing the response",
				source.call(t, http.MethodPut, executionPath, taker.daemon, end), http.StatusOK)
			if got := source.snapshot(t).Revision; got != afterEnd.Revision {
				t.Fatalf("execution observation replay changed the source revision: %d to %d", afterEnd.Revision, got)
			}
			response := wantStatus(t, "replay Close with only the old execution timestamp",
				source.call(t, http.MethodPost, taskPath+"/release/close", taker.daemon, closeBody), http.StatusOK)
			wire := decodeBody[map[string]json.RawMessage](t, response)
			// The daemon decodes this wire key independently of the producer type.
			if string(wire["scope_end_census"]) != "true" {
				t.Fatalf("Close did not certify its scope-end census on the wire: %s", wire["scope_end_census"])
			}
			replayed = decodeBody[workflowstore.TaskRelease](t, response)
			if len(replayed.Launches) != 0 || len(replayed.RetiredWithoutEnd) != 1 ||
				replayed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
				t.Fatalf("Close omitted the retired launch with a date but no scope proof: %+v", replayed)
			}
			wantStatus(t, "an execution timestamp alone cannot certify the retired task scope",
				source.call(t, http.MethodPost, taskPath+"/release/open", taker.daemon, open), http.StatusConflict)
			proofAt := endedAt.Add(time.Second)
			proofAt = proofAt.UTC().Truncate(time.Microsecond)
			proof := report.LaunchExecution{TeamRun: team, BindingID: binding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: worker.Token, Generation: 1, At: proofAt}}
			wrong := *proof.ScopeEnd
			wrong.Session = taker.worker(t, "other-scope-session").Token
			mismatched := proof
			mismatched.ScopeEnd = &wrong
			wantStatus(t, "a scope observation for another session is refused",
				source.call(t, http.MethodPut, executionPath, taker.daemon, mismatched), http.StatusConflict)
			for range 2 {
				receipt := decodeBody[report.LaunchExecutionReceipt](t, wantStatus(t, "record or replay exact scope end separately from execution",
					source.call(t, http.MethodPut, executionPath, taker.daemon, proof), http.StatusOK))
				if receipt.ScopeEnd == nil || receipt.ScopeEnd.Kind != proof.ScopeEnd.Kind || receipt.ScopeEnd.Session != worker.Token ||
					receipt.ScopeEnd.Generation != proof.ScopeEnd.Generation || !receipt.ScopeEnd.At.Equal(proofAt) {
					t.Fatalf("receipt did not bind the exact scope end: %+v", receipt.ScopeEnd)
				}
			}
			wrong.Session, wrong.Generation = worker.Token, 2
			wantStatus(t, "a retry cannot replace the original generation's scope end",
				source.call(t, http.MethodPut, executionPath, taker.daemon, mismatched), http.StatusConflict)
			view := *readDependencyWorkflow(t, source).TaskWorkflow
			original := taskAttemptIn(t, view, grant.Attempt)
			launch := original.LatestLaunch()
			if launch == nil || launch.EndedAt == nil || !launch.EndedAt.Equal(endedAt) ||
				launch.ScopeEndedAt == nil || !launch.ScopeEndedAt.Equal(proofAt) {
				t.Fatalf("upgrading scope proof must retain the original execution timestamp: %+v", launch)
			}
			wantStatus(t, "Open the same release after recording the retired launch end",
				source.call(t, http.MethodPost, taskPath+"/release/open", taker.daemon, open), http.StatusOK)
			openedRevision := source.snapshot(t).Revision
			wantStatus(t, "replay the same Open after losing the response",
				source.call(t, http.MethodPost, taskPath+"/release/open", taker.daemon, open), http.StatusOK)
			if got := source.snapshot(t).Revision; got != openedRevision {
				t.Fatalf("replaying Open changed the source revision: %d to %d", openedRevision, got)
			}
			opened := taskSlotIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, "work")
			if opened.Attempt != "" || opened.ClosedAt != nil || opened.ReleaseID != closed.ReleaseID {
				t.Fatalf("Open did not settle the exact release: %+v", opened)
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
			source := newTaskSettlementFixture(t, joinedTask())
			setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), settlementRepo)
			taker, team := activeTaskTeam(t, source.routeTour)
			const path = "/tasks/join/release/"
			grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the outside join", source.call(t, http.MethodPost,
				"/tasks/join/take", taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "join"), settlementRepo, "joiner")), http.StatusOK))
			worker := taker.worker(t, "session-outside-repair-joiner")
			binding := uuid.NewString()
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			wantStatus(t, "confirm the original outside join", source.call(t, http.MethodPut, launchPath+durableReportBind, taker.daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
				"repository": settlementRepo, "pull_request": settlementPull, "revision": taskWorkflowHead,
				"readiness_revision": source.launchRevision(t, grant.Attempt),
			}), http.StatusOK)
			source.reportFor(t, grant.Attempt, binding, worker,
				report.Facts{Summary: "Joined the work", Verdict: "pass", Commit: taskWorkflowHead})
			source.publishAt(t, taskWorkflowHead, nil, failedBuild())
			workflow := source.workflow(t)
			slot := taskSlotIn(t, workflow, "join")
			fix := taskAttemptIn(t, workflow, slot.Attempt)
			if len(workflow.CIFailures) != 1 || workflow.CIFailures[0].Fix != fix.ID || fix.Previous != grant.Attempt ||
				fix.TeamIssue != taker.issue.Key || fix.TeamRun != team || fix.FixCheck != "build" || len(fix.Launches) != 0 {
				t.Fatalf("CI did not replace the original attempt under its held outside grant: %+v, failures %+v", fix, workflow.CIFailures)
			}
			requireOutsideCustodyPredecessor(t, source.taskWorkflowRig, fix.ID, grant.Attempt)
			retire := func() {
				t.Helper()
				wantStatus(t, "retire the predecessor launch while keeping its report",
					source.call(t, http.MethodDelete, launchPath+"?cancel=true", taker.daemon, nil), http.StatusOK)
				previous := taskAttemptIn(t, source.workflow(t), grant.Attempt)
				launch := previous.LatestLaunch()
				if launch == nil || !launch.Retired || launch.EndResult != "" || launch.EndedAt != nil {
					t.Fatalf("retirement changed the predecessor's exact end evidence: %+v", launch)
				}
			}
			closeBody := map[string]any{"team_run": team, "attempt": fix.ID, "release_id": uuid.NewString()}
			close := func() workflowstore.TaskRelease {
				t.Helper()
				return decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the held CI repair",
					source.call(t, http.MethodPost, path+"close", taker.daemon, closeBody), http.StatusOK))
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
			wantStatus(t, "a retired predecessor with no recorded end cannot release its CI replacement",
				source.call(t, http.MethodPost, path+"open", taker.daemon, open), http.StatusConflict)
			held := taskSlotIn(t, source.workflow(t), "join")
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
				wantStatus(t, "record or replay the predecessor's exact end",
					source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon, end), http.StatusOK)
			}
			changed := endedAt.Add(time.Second)
			end.EndedAt = &changed
			wantStatus(t, "changing the predecessor's recorded end is refused",
				source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon, end), http.StatusConflict)
			for range 2 {
				wantStatus(t, "open or replay the repair's exact release",
					source.call(t, http.MethodPost, path+"open", taker.daemon, open), http.StatusOK)
			}
			released := taskSlotIn(t, source.workflow(t), "join")
			if released.Attempt != "" || released.ClosedAt != nil || released.ReleaseID != closed.ReleaseID {
				t.Fatalf("the exact recorded end did not settle the repair's release: %+v", released)
			}
		})
	}
}

func TestOutsideTaskOpenRequiresRetiredPredecessorEndAfterFailedReview(t *testing.T) {
	source := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), settlementRepo)
	taker, team := activeTaskTeam(t, source.routeTour)
	take := func(task, role string) string {
		t.Helper()
		return decodeBody[taskTakeResult](t, wantStatus(t, "take the outside "+task, source.call(t, http.MethodPost, "/tasks/"+task+"/take",
			taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, task), settlementRepo, role)), http.StatusOK)).Attempt
	}
	confirm := func(attempt string, worker tourCaller) string {
		t.Helper()
		binding := uuid.NewString()
		wantStatus(t, "confirm the outside attempt", source.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, taker.daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"readiness_revision": source.launchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	work := take("work", "implementer")
	worker := taker.worker(t, "session-outside-failed-review-producer")
	binding := confirm(work, worker)
	source.reportFor(t, work, binding, worker, report.Facts{Summary: "Produced the input", Commit: taskWorkflowHead, Body: "{}"})
	review := take("review", "reviewer")
	reviewer := taker.worker(t, "session-outside-failed-review-reviewer")
	source.reportFor(t, review, confirm(review, reviewer), reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"})
	workflow := source.workflow(t)
	slot := taskSlotIn(t, workflow, "work")
	next := taskAttemptIn(t, workflow, slot.Attempt)
	if next.ID == work || next.Previous != work || next.TeamRun != team || next.TeamIssue != taker.issue.Key || next.FixCheck != "" {
		t.Fatalf("failed review did not create a same-grant replacement without a CI fix: %+v", next)
	}
	wantStatus(t, "retire the original outside worker while keeping the report", source.call(t, http.MethodDelete,
		"/runs/"+work+"/launches/1?cancel=true", taker.daemon, nil), http.StatusOK)
	requireOutsidePredecessorEnd(t, source.taskWorkflowRig, taker.daemon, team, "/tasks/work", next.ID, work, binding)
}

func requireOutsidePredecessorEnd(t *testing.T, source taskWorkflowRig, daemon tourCaller, team, path, current, predecessor, binding string) {
	t.Helper()
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the replacement grant", source.call(t, http.MethodPost,
		path+"/release/close", daemon, map[string]any{"team_run": team, "attempt": current}), http.StatusOK))
	if closed.ClosedAt == nil || len(closed.Launches) != 0 {
		t.Fatalf("the replacement did not close with an empty active census: %+v", closed)
	}
	open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
	wantStatus(t, "the held replacement cannot Open without the retired predecessor's end",
		source.call(t, http.MethodPost, path+"/release/open", daemon, open), http.StatusConflict)
	if len(closed.RetiredWithoutEnd) != 1 || closed.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: predecessor, Number: 1}) {
		t.Fatalf("the Close census did not identify the retired predecessor: %+v", closed)
	}
	endedAt := closed.ClosedAt.Add(time.Second)
	prior := taskAttemptIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, predecessor)
	launch := prior.LatestLaunch()
	if launch == nil {
		t.Fatalf("the original attempt %s has no launch to prove stopped", predecessor)
	}
	wantStatus(t, "record the predecessor's exact execution end", source.call(t, http.MethodPut,
		"/runs/"+predecessor+"/launches/1/execution", daemon,
		stoppedOutsideExecution(team, binding, launch.Session, endedAt)), http.StatusOK)
	wantStatus(t, "the same release Opens after the predecessor's end",
		source.call(t, http.MethodPost, path+"/release/open", daemon, open), http.StatusOK)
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
	source, taker, team, take := manualOutsideTask(t)
	attempt := take()
	worker := taker.worker(t, "session-retired-prior-grant")
	binding := uuid.NewString()
	launchPath := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "confirm the original outside grant", source.call(t, http.MethodPut, launchPath, taker.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, attempt),
	}), http.StatusOK)
	wantStatus(t, "retire the original launch without an execution observation",
		source.call(t, http.MethodDelete, launchPath, taker.daemon, nil), http.StatusOK)
	const path = "/tasks/work/release/"
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the original grant", source.call(t, http.MethodPost,
		path+"close", taker.daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
	wantStatus(t, "a person independently verifies the registered worker and daemon stopped", source.call(t, http.MethodPost,
		path+"open", tourPerson("alice"), map[string]any{
			"team_run": team, "release_id": closed.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}, "verified_team_stop": true,
		}), http.StatusOK)
	next := take()
	workflow := readDependencyWorkflow(t, source).TaskWorkflow
	later := taskAttemptIn(t, *workflow, next)
	if next == attempt || later.Previous != attempt || later.FixCheck != "" || later.TeamRun != team {
		t.Fatalf("the later grant does not retain historical ancestry and a fresh custody boundary: %+v", later)
	}
	requireOutsideCustodyPredecessor(t, source, next, "")
	if legacy {
		seedExec(t, source.database, "recreate a previously stored attempt without the custody marker",
			`update workflow_task_attempts set task = task - 'custody_previous' where issue_key = $1 and id = $2::uuid`, source.issue.Key, next)
		seedExec(t, source.database, "recreate a completed release before Dispatch stored separate scope evidence",
			`update workflow_run_launches set scope_end = null where issue_key = $1 and run_id = $2::uuid and launch = 1`, source.issue.Key, attempt)
		requireOutsideCustodyPredecessor(t, source, next, attempt)
	}
	again := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the later same-team grant", source.call(t, http.MethodPost,
		path+"close", taker.daemon, map[string]any{"team_run": team, "attempt": next}), http.StatusOK))
	if legacy {
		open := map[string]any{"team_run": team, "release_id": again.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
		wantStatus(t, "a daemon cannot infer a fresh grant from unknown legacy ancestry",
			source.call(t, http.MethodPost, path+"open", taker.daemon, open), http.StatusConflict)
		if len(again.Launches) != 0 || len(again.RetiredWithoutEnd) != 1 ||
			again.RetiredWithoutEnd[0] != (workflowstore.LaunchEnd{Attempt: attempt, Number: 1}) {
			t.Fatalf("unknown legacy ancestry lost the possible retired predecessor: %+v", again)
		}
		open["verified_team_stop"] = true
		open["ended"] = []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}
		wantStatus(t, "an independent verification still settles the registered legacy scope",
			source.call(t, http.MethodPost, path+"open", tourPerson("alice"), open), http.StatusOK)
		return
	}
	if len(again.Launches) != 0 || len(again.RetiredWithoutEnd) != 0 {
		t.Fatalf("a completed grant's retired launch leaked into the later grant: %+v", again)
	}
	wantStatus(t, "the later grant opens without the prior grant's execution timestamp", source.call(t, http.MethodPost,
		path+"open", taker.daemon, map[string]any{"team_run": team, "release_id": again.ReleaseID, "ended": []workflowstore.LaunchEnd{}}), http.StatusOK)
}

func requireOutsideCustodyPredecessor(t *testing.T, source taskWorkflowRig, attempt, want string) {
	t.Helper()
	view := decodeBody[struct {
		Attempts []struct {
			ID       string  `json:"id"`
			Previous *string `json:"custody_previous"`
		} `json:"attempts"`
	}](t, wantStatus(t, "read outside custody", source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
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
			source, taker, team, take := manualOutsideTask(t)
			attempt := take()
			session := ""
			if registered {
				session = taker.worker(t, "session-manually-stopped-retired-worker").Token
			}
			binding := uuid.NewString()
			launchPath := "/runs/" + attempt + "/launches/1"
			wantStatus(t, "confirm the launch before retiring it", source.call(t, http.MethodPut, launchPath, taker.daemon, map[string]any{
				"team_run": team, "session": session, "binding_id": binding, "readiness_revision": source.launchRevision(t, attempt),
			}), http.StatusOK)
			wantStatus(t, "retire the launch without its exact end",
				source.call(t, http.MethodDelete, launchPath, taker.daemon, nil), http.StatusOK)
			const path = "/tasks/work/release/"
			closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the retired outside grant", source.call(t,
				http.MethodPost, path+"close", taker.daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
			open := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true}
			wantStatus(t, "a verified stop still needs the retired launch's exact binding",
				source.call(t, http.MethodPost, path+"open", tourPerson("alice"), open), http.StatusConflict)
			personalClose := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "read the exact stop proof census", source.call(t,
				http.MethodPost, path+"close", tourPerson("alice"), map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK))
			if len(personalClose.StopProofLaunches) != 1 || personalClose.StopProofLaunches[0] != (workflowstore.LaunchEnd{Attempt: attempt, Number: 1, BindingID: binding}) {
				t.Fatalf("person's Close did not identify the exact retired binding: %+v", personalClose)
			}
			open["ended"] = personalClose.StopProofLaunches
			wantStatus(t, "the independently verified stop opens the same release",
				source.call(t, http.MethodPost, path+"open", tourPerson("alice"), open), http.StatusOK)
		})
	}
}

func activeTaskTeam(t *testing.T, tour *routeTour) (taskWorkflowRig, string) {
	t.Helper()
	issue := tour.issue(t)
	daemon := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As
	rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: daemon}
	return rig, activateTaskTeam(t, rig)
}

func activateTaskTeam(t *testing.T, rig taskWorkflowRig) string {
	t.Helper()
	team := uuid.NewString()
	activateTaskTeamRun(t, rig, team)
	return team
}

func activateTaskTeamIssue(t *testing.T, rig taskWorkflowRig) {
	t.Helper()
	wantStatus(t, "start the team's own issue", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	wantStatus(t, "publish the team's current architect", rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
	}), http.StatusOK)
}

func activateTaskTeamRun(t *testing.T, rig taskWorkflowRig, team string) {
	t.Helper()
	activateTaskTeamIssue(t, rig)
	state := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the owning team's plan task",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if state.PlanCustody == nil || !state.PlanCustody.Ready {
		t.Fatalf("the active team's plan is missing or unready: %+v", state.PlanCustody)
	}
	wantStatus(t, "bind the team's run to its own plan task", rig.call(t, http.MethodPost, "/tasks/@plan/take", rig.daemon,
		takeTaskBody(team, uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK)
}

func outsideTaskTakeBody(issue, team string, revision int64, repo, role string) map[string]any {
	return withFields(takeTaskBody(team, uuid.NewString(), revision), map[string]any{
		"team_issue": issue, "architect_session": "session-architect", "capability": map[string]string{"repository": repo, "role": role},
	})
}

func TestPlanSelectionRequiresTheHoldingTeamsCurrentArchitect(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	holder, team := activeTaskTeam(t, source.routeTour)
	contributor, contributes := activeTaskTeam(t, source.routeTour)
	workflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the original source plan",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if workflow.Plan == nil || workflow.PlanCustody == nil {
		t.Fatalf("missing original plan and custody: %+v", workflow)
	}
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the holding team takes the plan task",
		source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon, outsideTaskTakeBody(
			holder.issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("plan grant %+v does not identify the holding team", grant)
	}
	held := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the plan grant with the original plan still selected",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if held.PlanCustody == nil || held.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selected plan lost custody: %+v", held.TaskWorkflow)
	}
	wantStatus(t, "taking an existing plan does not start a second planner",
		source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", holder.daemon, map[string]any{
			"team_run": team, "binding_id": uuid.NewString(), "readiness_revision": held.PlanCustody.ReadinessRevision,
		}), http.StatusConflict)
	wantStatus(t, "the contributor takes the source implementation task",
		source.call(t, http.MethodPost, "/tasks/work/take", contributor.daemon, outsideTaskTakeBody(
			contributor.issue.Key, contributes, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK)
	propose := func(caller tourCaller, attempt, task string, status int) {
		t.Helper()
		body := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "work", "role": "implementer"}, {"id": task, "role": "tester"},
		}}
		if attempt != "" {
			body["plan_attempt"] = attempt
		}
		wantStatus(t, "select plan with "+task, source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body), status)
	}
	propose(contributor.daemon, grant.Attempt, "contributor", http.StatusForbidden)
	propose(source.daemon, "", "source-daemon", http.StatusForbidden)
	previous := holder.worker(t, "session-architect")
	wantStatus(t, "replace the logical architect while keeping the team's plan grant",
		holder.call(t, http.MethodPut, "/role-holder-session-set", holder.daemon, map[string]any{
			"holders": []map[string]any{
				{"role": "architect", "session": previous.Token},
				{"role": "architect", "session": "session-architect-new"},
			},
		}), http.StatusOK)
	propose(previous, "", "replaced-architect", http.StatusForbidden)
	current := holder.worker(t, "session-architect-new")
	propose(current, "", "current-architect", http.StatusOK)
	answer := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source after its current architect selects a plan",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if answer.Plan == nil || len(answer.Plan.Tasks) != 2 || answer.Plan.Tasks[1].ID != "current-architect" ||
		answer.PlanCustody == nil || answer.PlanCustody.Attempt != grant.Attempt {
		t.Fatalf("selection changed custody or selected the wrong plan: %+v", answer)
	}
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "a person closes the plan after the executing daemon is gone",
		source.call(t, http.MethodPost, "/tasks/@plan/release/close", tourPerson("alice"), map[string]any{
			"team_run": team, "attempt": grant.Attempt,
		}), http.StatusOK))
	wantStatus(t, "the plan had no planner launch still to end", source.call(t, http.MethodPost, "/tasks/@plan/release/open", tourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	propose(source.daemon, "", "released-local-fallback", http.StatusConflict)
	opened := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the released plan task",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if opened.PlanCustody == nil || !opened.PlanCustody.Ready {
		t.Fatalf("released plan was not available for a fresh authorized take: %+v", opened.TaskWorkflow)
	}
	next := decodeBody[taskTakeResult](t, wantStatus(t, "another team takes the released plan",
		source.call(t, http.MethodPost, "/tasks/@plan/take", contributor.daemon, outsideTaskTakeBody(
			contributor.issue.Key, contributes, opened.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if next.Attempt == "" || next.Attempt == grant.Attempt || next.TeamRun != contributes {
		t.Fatalf("handover did not create a fresh plan attempt: old %+v, new %+v", grant, next)
	}
	propose(current, "", "old-holder", http.StatusForbidden)
	propose(holder.daemon, grant.Attempt, "old-grant", http.StatusConflict)
}

func TestSameProjectOutsideTakeRequiresTheExecutingIssue(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	project := legionProjectOf(source.issue.Key)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, project, "acme/source")
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	teamIssue := createProjectIssue(t, source.handler, project, "The team's admitted work", "Team scope")
	taker := taskWorkflowRig{routeTour: source.routeTour, issue: tourIssue{Key: teamIssue}, daemon: source.daemon}
	team := activateTaskTeam(t, taker)
	revision := source.revision(t, "work")
	wantStatus(t, "the project daemon cannot use a same-project backlog issue as its own active team",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, takeTaskBody(team, uuid.NewString(), revision)), http.StatusForbidden)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the daemon names its active same-project team issue",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon,
			outsideTaskTakeBody(teamIssue, team, revision, "acme/source", "implementer")), http.StatusOK))
	answer := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the task's original workflow",
		source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if len(answer.Attempts) != 1 || answer.Attempts[0].ID != grant.Attempt || answer.Attempts[0].TeamIssue != teamIssue ||
		answer.Attempts[0].TeamRun != team || answer.Issue != source.issue.Key {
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
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original task",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon, outsideTaskTakeBody(
			taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	worker := taker.worker(t, "session-foreign-reporter")
	binding := uuid.NewString()
	launch := "/runs/" + grant.Attempt + "/launches/1"
	wantStatus(t, "confirm the outside launch", source.call(t, http.MethodPut, launch+durableReportBind, taker.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, grant.Attempt),
	}), http.StatusOK)
	request := func(proof string) *http.Request {
		t.Helper()
		r := source.requestFor(t, http.MethodGet, launch+"?task=work", taker.daemon, nil)
		r.Header.Set("X-Dispatch-Task-Session", worker.Token)
		r.Header.Set("X-Dispatch-Task-Team", team)
		r.Header.Set("X-Dispatch-Task-Binding", proof)
		return r
	}
	wantStatus(t, "the daemon cannot forward a changed binding", source.serve(request(uuid.NewString())), http.StatusForbidden)
	setIssueStatus(t, source.handler, source.issue.Key, "backlog")
	wantStatus(t, "the original outside launch remains eligible while its source is parked", source.serve(request(binding)), http.StatusOK)
	if revoke {
		takingWorkflow := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the taking team's native plan grant",
			taker.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
		if takingWorkflow.PlanCustody == nil || takingWorkflow.PlanCustody.TeamRun != team || takingWorkflow.PlanCustody.Attempt == "" {
			t.Fatalf("outside worker's original plan grant is missing: %+v", takingWorkflow.TaskWorkflow)
		}
		planAttempt := takingWorkflow.PlanCustody.Attempt
		release := decodeBody[struct {
			ID string `json:"release_id"`
		}](t, wantStatus(t, "close only the taking team's plan", taker.call(t, http.MethodPost, "/tasks/@plan/release/close", taker.daemon,
			map[string]any{"team_run": team, "attempt": planAttempt}), http.StatusOK))
		wantStatus(t, "release the plan without cancelling the outside worker", taker.call(t, http.MethodPost, "/tasks/@plan/release/open", taker.daemon,
			map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
		wantStatus(t, "the released plan grant cannot select a plan", taker.call(t, http.MethodPut, "/plans/"+uuid.NewString(), taker.daemon,
			map[string]any{"source": "default", "generation": 1, "plan_attempt": planAttempt,
				"tasks": []map[string]any{{"id": "replacement", "role": "reviewer"}}}), http.StatusConflict)
		wantStatus(t, "the old team cannot request a new start after releasing its plan", source.call(t, http.MethodPut, launch,
			taker.daemon, map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding,
				"readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusConflict)
		wantStatus(t, "the exact worker cannot receive work after its team loses custody", source.serve(request(binding)), http.StatusConflict)
	}

	facts := report.Facts{Summary: "Finished original work", Commit: taskWorkflowHead, Body: "{}"}
	wantStatus(t, "a different worker cannot report for the launch", source.submit(t, grant.Attempt, binding,
		taker.worker(t, "session-unrelated-worker"), facts), http.StatusForbidden)

	response := source.submit(t, grant.Attempt, binding, worker, facts)
	if revoke {
		requireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		if refusal := decodeBody[errorBody](t, response); refusal.Error != errReportStale.message {
			t.Fatalf("released outside worker received %+v, want the stale team refusal", refusal)
		}
		after := source.snapshot(t)
		if len(after.Attempts) != 1 || after.Attempts[0].ID != grant.Attempt || after.Attempts[0].Report != nil {
			t.Fatalf("the refused report changed the original attempt: %+v", after.Attempts)
		}
		return
	}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "the live outside worker reports while its source stays parked", response, http.StatusOK))
	after := source.snapshot(t)
	if receipt.Issue != source.issue.Key || receipt.Run != grant.Attempt || receipt.Session != worker.Token ||
		receipt.Status != report.Accepted || len(after.Attempts) != 1 || after.Attempts[0].Report == nil ||
		after.Attempts[0].Report.ID != receipt.ID || after.Attempts[0].Report.Commit != taskWorkflowHead {
		t.Fatalf("outside report lost its original source or author: receipt %+v, workflow %+v", receipt, after)
	}
}

func TestATakeForAnAbsentTeamIssueRefusesItsOtherInputsFirst(t *testing.T) {
	t.Parallel()
	source, taker, team, _ := manualOutsideTask(t)
	absent := nextIssueKey(t, source.database, legionProjectOf(taker.issue.Key))
	take := outsideTaskTakeBody(absent, team, source.revision(t, "work"), "acme/source", "implementer")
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
			requireRefused(t, source.call(t, http.MethodPost, "/tasks/"+test.task+"/take", taker.daemon, withFields(take, test.changed)), test.status, test.code)
		})
	}
}

func TestATakeRefusesATeamIssueCreatedWhileItWaited(t *testing.T) {
	t.Parallel()
	source, taker, _, _ := manualOutsideTask(t)
	project, revision := legionProjectOf(taker.issue.Key), source.revision(t, "work")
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
			team, unborn := uuid.NewString(), nextIssueKey(t, source.database, project)
			take := source.requestFor(t, http.MethodPost, "/tasks/work/take", taker.daemon,
				withFields(outsideTaskTakeBody(unborn, team, revision, "acme/source", "implementer"), test.changed))
			handler, pid := oneConnectionHandler(t, source.served.deps)
			hold := holdKeyOwner(t, source.database, source.issue.Key)
			defer hold.Release()
			answered := startResultRequest(handler, take)
			if early, answeredEarly := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered); answeredEarly {
				t.Fatalf("the take answered %d %s before the source issue's lock was free", early.Code, early.Body)
			}
			born := decodeBody[tourIssue](t, wantStatus(t, "create the team's issue", dispatchRequest(t, source.handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": project, "title": "The team's issue", "spec": "# Spec\n\nThe work.", "force": true}, "alice"), http.StatusCreated))
			if born.Key != unborn {
				t.Fatalf("the project's next issue is %s, want %s", born.Key, unborn)
			}
			awaitSettled(t, source.database, born.Document)
			rig := taskWorkflowRig{routeTour: source.routeTour, issue: born, daemon: taker.daemon}
			if test.holdsPlan {
				activateTaskTeamRun(t, rig, team)
			} else {
				activateTaskTeamIssue(t, rig)
			}
			slot := lockstep.HoldRow(t, source.database, &lockstep.Hold{Name: "the team's plan slot"},
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)
				on conflict (issue_key, task_key) do update set task_id = excluded.task_id`, born.Key, workflowstore.PlanningTaskKey)
			defer slot.Release()
			hold.Release()
			refused, answeredUnqueued := storetest.WaitForQueuedBehind(t, slot.Tx, pid, answered)
			if !answeredUnqueued {
				t.Fatalf("the take queued behind %s without the owner lock of the team's issue", slot.Name)
			}
			requireRefused(t, refused, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		})
	}
}

func TestOutsideTaskTakeChecksTheRelayedArchitectSession(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "later", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	const current = "session-replacement-architect"
	// Construct the old architect's request before replacement, but deliver it afterwards.
	body := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")
	wantStatus(t, "publish the replacement architect", taker.call(t, http.MethodPut, "/role-holder-session-set", taker.daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": current}}}), http.StatusOK)
	path := "/tasks/work/take"
	wantStatus(t, "refuse the forwarded request from the replaced session", source.call(t, http.MethodPost, path, taker.daemon, body), http.StatusForbidden)
	if after := source.snapshot(t); len(after.Attempts) != 0 {
		t.Fatalf("the stale request changed custody: %+v", after.Attempts)
	}
	fresh := withFields(body, map[string]any{"architect_session": current})
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "allow the same team and original request under its current architect",
		source.call(t, http.MethodPost, path, taker.daemon, fresh), http.StatusOK))
	wantStatus(t, "refuse a request-ID retry forwarded by the old architect", source.call(t, http.MethodPost, path, taker.daemon, body), http.StatusForbidden)
	currentSnapshot := source.snapshot(t)
	observed := withFields(fresh, map[string]any{"held_attempt": grant.Attempt, "request_id": uuid.NewString()})
	wantStatus(t, "refuse held-grant observation by the old architect", source.call(t, http.MethodPost, path, taker.daemon,
		withFields(observed, map[string]any{"architect_session": body["architect_session"]})), http.StatusForbidden)
	recovered := decodeBody[taskTakeResult](t, wantStatus(t, "the replacement observes the same held grant", source.call(t,
		http.MethodPost, path, taker.daemon, observed), http.StatusOK))
	if recovered != grant || source.snapshot(t).Revision != currentSnapshot.Revision {
		t.Fatalf("observing the current grant changed custody from %+v to %+v", grant, recovered)
	}
	var observations int
	if err := source.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id = $2`, source.issue.Key, observed["request_id"]).Scan(&observations); err != nil || observations != 0 {
		t.Fatalf("held-grant observation created %d take requests, error %v", observations, err)
	}
	tampered := withFields(fresh, map[string]any{"dependency_inputs": []map[string]any{{"issue": taker.issue.Key}}})
	wantStatus(t, "changed dependencies do not replay the saved take", source.call(t, http.MethodPost,
		path, taker.daemon, tampered), http.StatusConflict)
	exact := decodeBody[taskTakeResult](t, wantStatus(t, "the original saved request still replays", source.call(t,
		http.MethodPost, path, taker.daemon, fresh), http.StatusOK))
	if exact != grant {
		t.Fatalf("refusing changed dependencies altered the saved grant: original %+v, replay %+v", grant, exact)
	}
	missing := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "later"), "acme/source", "implementer")
	delete(missing, "architect_session")
	wantStatus(t, "an outside take needs a session from the authenticated daemon", source.call(t, http.MethodPost,
		"/tasks/later/take", taker.daemon, missing), http.StatusForbidden)
	if state := source.snapshot(t); state.Revision != currentSnapshot.Revision || len(state.Attempts) != 1 || state.Attempts[0].ID != grant.Attempt {
		t.Fatalf("strict refusals and retries changed source revision %d or custody: %+v", state.Revision, state.Attempts)
	}
}

func TestOutsideTaskTakeCommitsNativePlanAndOriginalTaskTogether(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	takerIssue := source.routeTour.issue(t)
	taker := taskWorkflowRig{routeTour: source.routeTour, issue: takerIssue,
		daemon: outageByItsDaemon(t, source.routeTour, legionProjectOf(takerIssue.Key), nil).As}
	wantStatus(t, "give the team an active issue", taker.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	wantStatus(t, "publish the team's architect without acquiring a plan", taker.call(t, http.MethodPut, "/role-holder-session-set", taker.daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-architect"}}}), http.StatusOK)
	readTeam := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the executing team's own plan", taker.call(t, http.MethodGet,
			"/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	before := readTeam()
	if before.PlanCustody == nil || before.PlanCustody.Attempt != "" || !before.PlanCustody.Ready {
		t.Fatalf("the team must start with an unclaimed plan: %+v", before.PlanCustody)
	}
	run := uuid.NewString()
	revision := source.revision(t, "work")
	body := outsideTaskTakeBody(taker.issue.Key, run, revision, "acme/source", "implementer")
	path := "/tasks/work/take"
	wantStatus(t, "a stale source revision refuses both grants", source.call(t, http.MethodPost, path, taker.daemon,
		withFields(body, map[string]any{"readiness_revision": revision + 1})), http.StatusConflict)
	if after := readTeam(); after.Revision != before.Revision || len(after.Attempts) != len(before.Attempts) || after.PlanCustody.Attempt != "" {
		t.Fatalf("the refused take changed native custody: before %+v, after %+v", before.PlanCustody, after.PlanCustody)
	}
	if after := source.snapshot(t); len(after.Attempts) != 0 {
		t.Fatalf("the refused take changed source custody: %+v", after.Attempts)
	}
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "valid source take commits both grants", source.call(t, http.MethodPost,
		path, taker.daemon, body), http.StatusOK))
	after := readTeam()
	original := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the original source grant", source.call(t, http.MethodGet,
		"/workflow", tourPerson("alice"), nil), http.StatusOK))
	if after.PlanCustody == nil || after.PlanCustody.Attempt == "" || after.PlanCustody.TeamRun != run ||
		len(original.Attempts) != 1 || original.Attempts[0].ID != grant.Attempt || original.Attempts[0].TeamRun != run ||
		original.Attempts[0].TeamIssue != taker.issue.Key {
		t.Fatalf("committed grants do not link one team to the original task: native %+v, source %+v", after.PlanCustody, original.Attempts)
	}
}
