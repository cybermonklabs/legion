//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestLastTaskCancellationOfARunningPlanSelectedBeforeTheUpgrade proves the cancellation of the last task of a
// running plan that the release before the upgrade selected (R20). That release registered its positional plan
// of the owner's one authored task and started the task's implementer step, and the one-time conversion carried
// the step into the task workflow as the task's original attempt. After the upgrade the daemon's equivalent new
// selection is refused while the plan keeps running, and its worker reports unmerged work. A removal without a
// disposition, a cancellation without an archive or with a tag that cannot reach the reported revision, and the
// same cancellation from an architect who does not hold the plan are each refused and leave the selection, the
// slot, the attempt, its launch, report and step record, and the approved check as they were. The holder's
// cancellation with its reason, exact remote tag and task selects version 2 with no tasks, records the reason and
// archive on the original slot, and keeps the original attempt, launch, report, step record and tagged revision.
// An exact replay answers the same, a later relay of version 1 answers the selected version 2, the close stays
// refused for the pending check, and none of these writes delivers, passes, or starts anything.
func TestLastTaskCancellationOfARunningPlanSelectedBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	const repo = apitest.DispositionRepo
	const holder, reason = "session-architect", "The guard is no longer needed."
	rig := testserver.NewTaskWorkflowRig(t)
	issue, project := rig.Issue.Key, core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)

	const base = "0b5e000000000000000000000000000000000001"
	const head = "7e5d000000000000000000000000000000000002"
	const sibling = "51b1000000000000000000000000000000000003"
	const archived = "a4c1000000000000000000000000000000000004"
	const siblingTag, archiveTag = "sibling-revision", "retained-guard"
	for tag, reach := range map[string]struct{ tip, mergeBase string }{
		siblingTag: {sibling, base},
		archiveTag: {archived, head},
	} {
		testserver.ServeDispositionArchive(t, rig, tag, reach.tip)
		rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+head+"..."+reach.tip, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, reach.mergeBase)
		})
	}

	doc := testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", ":::plan_task{#work role=\"implementer\"}\nImplement the guard.\n:::\n")
	testserver.UploadIssueDocument(t, rig.Handler, issue, "plan.md", "No task is left.\n")
	testserver.AwaitSettled(t, rig.Database, doc.ID)

	legacyPlan := uuid.NewString()
	apitest.WantStatus(t, "the release before the upgrade registers its positional plan of the owner's document",
		rig.Call(t, http.MethodPut, "/plans/"+legacyPlan, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "steps": []string{"implementer"}}},
		}), http.StatusOK)
	attempt := apitest.StartRun(t, rig.Handler, project, issue, "work", "implementer", 1, 1, apitest.At(10))
	if started := apitest.StepsOf(t, rig.Handler, issue); len(started) != 1 || started[0].ID != attempt || started[0].Step != 1 ||
		started[0].EndedAt != nil {
		t.Fatalf("the release before the upgrade recorded steps %+v, want its running implementer step %s at place 1", started, attempt)
	}

	plan, importID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	worker, binding := rig.Worker(t, "session-implementer"), uuid.NewString()
	authored := map[string]any{"id": "work", "block_id": doc.RefKey + "#work@1", "role": "implementer"}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": plan, "source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
			"tasks": []any{authored}},
		"attempts": []map[string]any{{"id": attempt, "task": "work", "team_run": team, "current": true,
			"legacy_task": "work", "legacy_place": 1,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "agent_key": worker.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": issue, "repository": repo, "revision": head}}}}},
	}), importID, plan, 1)
	testserver.ActivateTaskTeamRun(t, rig, team)

	read := func(what string) legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, what,
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	upgraded := read("read the plan the upgrade carried")
	custody := upgraded.PlanCustody
	slot := apitest.TaskSlotIn(t, *upgraded.TaskWorkflow, "work")
	running := apitest.TaskAttemptIn(t, *upgraded.TaskWorkflow, attempt)
	if upgraded.Plan == nil || upgraded.Plan.ID != plan || upgraded.Plan.Version == nil || *upgraded.Plan.Version != 1 ||
		len(upgraded.Plan.Tasks) != 1 || upgraded.Plan.Tasks[0].ID != "work" || custody == nil || custody.Attempt == "" ||
		slot.Attempt != attempt || !running.Current || running.Report != nil || len(running.Launches) != 1 ||
		running.Launches[0].Session != worker.Token || running.Launches[0].Placement == nil || running.Launches[0].Placement.Revision != head {
		t.Fatalf("the upgrade did not keep version 1 running under the original step %s: plan %+v, holder %+v, slot %+v, attempt %+v",
			attempt, upgraded.Plan, custody, slot, running)
	}

	put := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, body)
	}
	versionOne := map[string]any{"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": []any{authored}}
	fresh := uuid.NewString()
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/plans/"+fresh, rig.Daemon, versionOne),
		http.StatusForbidden, apicode.RunReportForbidden.Name())
	if after := read("read after the refused new selection"); !reflect.DeepEqual(after.Plan, upgraded.Plan) ||
		!reflect.DeepEqual(after.Tasks, upgraded.Tasks) || !reflect.DeepEqual(after.Attempts, upgraded.Attempts) {
		t.Fatalf("the refused new selection changed the running plan: plan %+v, slots %+v, attempts %+v", after.Plan, after.Tasks, after.Attempts)
	}

	receipt := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.ReportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Prepared the guard", Body: "{}", Commit: head, Verdict: "pass",
	})
	const checkID = "verify-guard"
	closeRig := testserver.CloseRig{RouteTour: rig.RouteTour, Project: project, Issue: issue, Daemon: rig.Daemon}
	closeRig.ApproveVerification(t, apitest.CheckStatesBlock(checkID, apitest.CiCheckOrdinary, "The command exits successfully."))

	before := read("read the reported work of the running plan")
	checkBefore := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, issue), checkID)
	original := apitest.TaskAttemptIn(t, *before.TaskWorkflow, attempt)
	if original.Report == nil || original.Report.ID != receipt.ID || original.Report.Commit != head || original.Delivered ||
		len(original.Launches) != 1 || original.Launches[0].Session != worker.Token {
		t.Fatalf("the original attempt %s did not report the unmerged revision %s from its one launch: %+v", attempt, head, original)
	}
	steps := apitest.StepsOf(t, rig.Handler, issue)
	if len(steps) != 1 || steps[0].ID != attempt || steps[0].Result != "passed" {
		t.Fatalf("the report did not end the step %s of the release before the upgrade as passed: %+v", attempt, steps)
	}
	planEvents := func() int {
		t.Helper()
		testserver.AwaitBackgroundWrites(t, rig.Served)
		return len(apitest.PlanEventsOf(t, rig.Database, issue))
	}
	launchesOf := func() []string {
		t.Helper()
		rows, err := rig.Database.Pool.Query(t.Context(), `select run_id::text || '/' || launch::text
			from workflow_run_launches where issue_key = $1 order by 1`, issue)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	attemptCount := func() int {
		t.Helper()
		var n int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1`, issue).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	eventsBefore := planEvents()
	launchesBefore, attemptsBefore := launchesOf(), attemptCount()
	if !reflect.DeepEqual(launchesBefore, []string{attempt + "/1"}) {
		t.Fatalf("the running plan holds launches %v, want only the original launch %s/1", launchesBefore, attempt)
	}
	requireUnchanged := func(what string) {
		t.Helper()
		after := read("read after " + what)
		if !reflect.DeepEqual(after.Plan, before.Plan) || !reflect.DeepEqual(after.Tasks, before.Tasks) ||
			!reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.Checks, before.Checks) ||
			!reflect.DeepEqual(after.PullRequests, before.PullRequests) || !reflect.DeepEqual(after.PlanCustody, before.PlanCustody) {
			t.Fatalf("%s changed the selection, slots, attempts, checks or deliveries: plan %+v, slots %+v, attempts %+v",
				what, after.Plan, after.Tasks, after.Attempts)
		}
		if check := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, issue), checkID); !reflect.DeepEqual(check, checkBefore) {
			t.Fatalf("%s changed the approved check: before %+v, after %+v", what, checkBefore, check)
		}
		if events, launches, attempts := planEvents(), len(launchesOf()), attemptCount(); events != eventsBefore ||
			launches != len(launchesBefore) || attempts != attemptsBefore {
			t.Fatalf("%s wrote a plan event or started work: events %d, launches %d, attempts %d, want %d, %d, %d",
				what, events, launches, attempts, eventsBefore, len(launchesBefore), attemptsBefore)
		}
		if got := apitest.StepsOf(t, rig.Handler, issue); !reflect.DeepEqual(got, steps) {
			t.Fatalf("%s changed the step record of the release before the upgrade: got %+v, want %+v", what, got, steps)
		}
	}

	relay := func(session string, version int, tasks []any) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
			"plan_attempt": custody.Attempt, "architect_session": session, "tasks": tasks}
	}
	undisposed := put(relay(holder, 2, []any{}))
	apitest.RequireRefused(t, undisposed, http.StatusBadRequest, apicode.PlanInput.Name())
	if _, detail := testserver.RefusalOf(t, undisposed); !strings.Contains(detail, "a positional plan cannot replace the selected task workflow of "+issue) {
		t.Fatalf("the removal without a disposition was refused for another reason: %s", undisposed.Body)
	}
	requireUnchanged("the removal without a disposition")
	amendment := apitest.WithFields(relay(holder, 2, []any{}), map[string]any{
		"cancellations": []report.PlanTaskCancellation{{Task: "work", Reason: reason}},
	})
	apitest.RequireRefused(t, put(amendment), http.StatusBadRequest, apicode.PlanInput.Name(), "needs its verified remote archive")
	requireUnchanged("the cancellation without an archive")
	archive := workflowstore.TaskArchive{Task: slot.Key, Repository: repo, Tag: siblingTag, Commit: head}
	wrong := put(apitest.WithFields(amendment, map[string]any{"archives": []workflowstore.TaskArchive{archive}}))
	apitest.RequireRefused(t, wrong, http.StatusBadRequest, apicode.PlanInput.Name())
	if _, detail := testserver.RefusalOf(t, wrong); !strings.Contains(detail, "does not reach task") {
		t.Fatalf("the sibling tag was refused for another reason: %s", wrong.Body)
	}
	requireUnchanged("the cancellation with the sibling tag")
	archive.Tag = archiveTag
	amendment["archives"] = []workflowstore.TaskArchive{archive}
	apitest.RequireRefused(t, put(apitest.WithFields(amendment, map[string]any{"architect_session": "session-other-architect"})),
		http.StatusForbidden, apicode.RunReportForbidden.Name())
	requireUnchanged("the cancellation by an architect who does not hold the plan")

	first := apitest.WantStatus(t, "the plan holder cancels the last task of the plan selected before the upgrade", put(amendment), http.StatusOK)
	checkCancelled := func(pass string) {
		t.Helper()
		after := read("read " + pass)
		cancelled := apitest.TaskSlotIn(t, *after.TaskWorkflow, "work")
		if after.Plan == nil || after.Plan.ID != plan || after.Plan.ArtifactID == nil || *after.Plan.ArtifactID != doc.ID ||
			after.Plan.Version == nil || *after.Plan.Version != 2 || after.Plan.Tasks == nil || len(after.Plan.Tasks) != 0 {
			t.Fatalf("%s, want plan %s at version 2 with no tasks, got %+v", pass, plan, after.Plan)
		}
		if cancelled.Key != slot.Key || cancelled.Attempt != attempt || !cancelled.Cancelled || cancelled.CancelReason == nil ||
			*cancelled.CancelReason != reason || cancelled.Archive == nil || *cancelled.Archive != archive {
			t.Fatalf("%s, want the original slot %s to keep the attempt %s from before the upgrade with its reason and archive, got %+v",
				pass, slot.Key, attempt, cancelled)
		}
		retained := apitest.TaskAttemptIn(t, *after.TaskWorkflow, attempt)
		if len(after.Attempts) != len(before.Attempts) || retained.Current || retained.Delivered || retained.PassStands ||
			!reflect.DeepEqual(retained.Report, original.Report) || !reflect.DeepEqual(retained.Launches, original.Launches) {
			t.Fatalf("%s, the attempt from before the upgrade lost its launch or report, or gained a delivery or pass: before %+v, after %+v",
				pass, original, retained)
		}
		if check := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, issue), checkID); !after.Open ||
			!reflect.DeepEqual(check, checkBefore) || !reflect.DeepEqual(after.Checks, before.Checks) ||
			!reflect.DeepEqual(after.PullRequests, before.PullRequests) {
			t.Fatalf("%s, want the issue open with its approved check and no delivery: open %t, check %+v, pulls %+v",
				pass, after.Open, check, after.PullRequests)
		}
		if events, launches, attempts := planEvents(), launchesOf(), attemptCount(); events != eventsBefore+1 ||
			!reflect.DeepEqual(launches, launchesBefore) || attempts != attemptsBefore ||
			!reflect.DeepEqual(apitest.StepsOf(t, rig.Handler, issue), steps) {
			t.Fatalf("%s, want one plan event, the original launch alone and no new attempt: events %d, launches %v, attempts %d",
				pass, events, launches, attempts)
		}
	}
	checkCancelled("after the cancellation")
	replay := apitest.WantStatus(t, "the plan holder replays the cancellation", put(amendment), http.StatusOK)
	if replay.Body.String() != first.Body.String() {
		t.Fatalf("the exact replay answered %s, want the first answer %s", replay.Body, first.Body)
	}
	checkCancelled("after the exact replay")
	stale := apitest.DecodeBody[struct{ Version int }](t, apitest.WantStatus(t, "relay the earlier version",
		put(apitest.WithFields(versionOne, map[string]any{"plan_attempt": custody.Attempt, "architect_session": holder})), http.StatusOK))
	if stale.Version != 2 {
		t.Fatalf("the earlier version answered %+v, want the selected version 2", stale)
	}
	testserver.WantCloseRefused(t, closeRig.Close(t, rig.Daemon, uuid.NewString(), closeRig.Revision(t)), apicode.CloseCheckPending, checkID)
	checkCancelled("after the earlier version and the refused close")
}
