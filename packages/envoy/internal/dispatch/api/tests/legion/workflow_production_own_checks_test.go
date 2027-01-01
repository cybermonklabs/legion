//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	ownCheckBeforeMerge = ":::check{#k1 when=\"before_merge\"}\nThe command exits successfully.\n:::\n"
	ownCheckAfterMerge  = ":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"
)

// TestAGeneratedProductionTaskIsReadyOnlyForConfiguredPostMergeWork holds the generated
// production task of a protected delivery to its issue's own Verification: the task is offered
// and taken only while the checks verified close requires list an after_merge or default_branch
// check that names no ci_check. A standing pass of that check does not change the answer, and a
// check only in a draft that waits for approval is no such check: the task is not ready and holds
// no close. The store's own readiness of the task is the control: it is ready in every case, so a
// refused take is the Verification's answer and not a stale revision.
func TestAGeneratedProductionTaskIsReadyOnlyForConfiguredPostMergeWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verification, pass string
		draft, ready             bool
	}{
		{name: "an issue with no Verification"},
		{name: "a Verification with only a check before the merge", verification: ownCheckBeforeMerge},
		{name: "a Verification with only a check proved by CI", verification: apitest.CiCheckBlock("c1", `when="before_merge" `+apitest.CiCheckKept)},
		{name: "an after_merge check only in a draft that waits for approval", verification: ownCheckAfterMerge, draft: true},
		{name: "a default_branch check", verification: apitest.CloseDocumentCheck, ready: true},
		{name: "a default_branch check with a standing pass", verification: apitest.CloseDocumentCheck, pass: "d1", ready: true},
		{name: "an after_merge check", verification: ownCheckAfterMerge, ready: true},
		{name: "an after_merge check with a standing pass", verification: ownCheckAfterMerge, pass: "k1", ready: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merge := strings.Repeat("a", 40)
			verification := tc.verification
			if tc.draft {
				verification = ""
			}
			f := deliverProductionInput(t, verification)
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if tc.draft {
				// The project requires approval of the Verification: version 1, with no check after the
				// merge, is approved, and version 2, which adds the after_merge check, is a draft.
				apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
				close.ApproveVerification(t, "The delivery needs no check after the merge.\n")
				apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", tc.verification)
			}
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			if tc.pass != "" {
				passAfterMerge(t, f, tc.pass, merge)
			}
			stored := productionTaskOf(t, f)
			offered := offeredProductionTasks(t, f)
			take := f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(stored.Key)+"/take", f.Daemon,
				apitest.TakeTaskBody(f.Team, uuid.NewString(), stored.ReadinessRevision))
			if tc.ready {
				if len(offered) != 1 || !offered[0].Ready {
					t.Fatalf("configured post-merge work offered production tasks %+v, want one ready task", offered)
				}
				apitest.WantStatus(t, "take the production task that has a check to run", take, http.StatusOK)
				return
			}
			if len(offered) != 0 {
				t.Fatalf("a production task with no check to run was offered: %+v", offered)
			}
			apitest.WantStatus(t, "refuse the production task that has no check to run", take, http.StatusConflict)
			if !strings.Contains(take.Body.String(), "no check to run") {
				t.Fatalf("the refused take does not give its reason: %s", take.Body)
			}
			if after := productionTaskOf(t, f); after.Attempt != "" {
				t.Fatalf("the refused take left an attempt: %+v", after)
			}
			if tc.draft {
				testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
			}
		})
	}
}

func TestATakeOfAProductionTaskNamesItsUnloadableVerification(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge).Artifact.ID
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("a", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	stored := productionTaskOf(t, f)
	testserver.AwaitSettled(t, f.Database, verification)
	testserver.MakeDocumentUnloadable(t, testserver.RepairFixture{Handler: f.Handler, Database: f.Database, Documents: f.Docs}, verification)

	take := f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(stored.Key)+"/take", f.Daemon,
		apitest.TakeTaskBody(f.Team, uuid.NewString(), stored.ReadinessRevision))
	if code, _ := testserver.RefusalOf(t, take); take.Code != http.StatusConflict || code != "DOCUMENT_UNLOADABLE" {
		t.Fatalf("take a production task of an unloadable verification document: status=%d body=%s, want 409 DOCUMENT_UNLOADABLE", take.Code, take.Body)
	}
}

// TestATakenProductionTaskWhoseCheckWasRemovedHoldsNoClose takes the generated production task
// while the Verification lists an after-merge check, then removes that check in each way the checks
// verified close counts can change: a new live text, a newly approved version, and the project's
// criteria gate turned on with no approved version. A take reads the Verification once and holds no
// lock against these writes, so each of them can land just after a take read the check. The granted
// task then holds no close, because the close reads the same checks again. A project write leaves the
// issue's revision as it was, so in the gate case the close is the daemon's repeat of its refused
// request.
func TestATakenProductionTaskWhoseCheckWasRemovedHoldsNoClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		approved, gateLater bool
	}{
		{name: "a new live text removes the check"},
		{name: "a newly approved version removes the check", approved: true},
		{name: "the criteria gate turns on with no approved version", gateLater: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merge := strings.Repeat("a", 40)
			f := deliverProductionInput(t, "")
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			var verification string
			if tc.approved {
				apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
				verification = close.Verification(t, apitest.CloseDocumentCheck)
				apitest.ApproveVersion(t, f.Handler, verification, "alice", 1)
			} else {
				listAfterMergeCheck(t, f)
			}
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			passAfterMerge(t, f, "d1", merge)
			offered := offeredProductionTasks(t, f)
			if len(offered) != 1 || !offered[0].Ready {
				t.Fatalf("configured post-merge work offered production tasks %+v, want one ready task", offered)
			}
			key := offered[0].Key
			testserver.TakeGeneratedRolesTask(t, f, offered[0])
			request, revision := uuid.NewString(), close.Revision(t)
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, request, revision), apicode.CloseCheckPending, key)
			switch {
			case tc.approved:
				close.Verification(t, "The production tasks already taken check the delivery.\n")
				// Until it is approved the new version is a draft, and the approved version still lists
				// the check.
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, key)
				apitest.ApproveVersion(t, f.Handler, verification, "alice", 2)
			case tc.gateLater:
				apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
			default:
				dropAfterMergeCheck(t, f)
			}
			if after := productionTaskOf(t, f); after.Attempt == "" {
				t.Fatalf("the taken production task lost its attempt: %+v", after)
			}
			if tc.gateLater {
				// With the gate on and no approved version, verified close counts no check of the
				// Verification, so the production task has no check to run. The project write leaves
				// the issue's revision as it was, so the daemon's next pass sends the refused request
				// again, and that repeat closes the issue.
				if moved := close.Revision(t); moved != revision {
					t.Fatalf("the gated steps write moved the issue from revision %d to %d", revision, moved)
				}
				closed := close.Close(t, close.Daemon, request, revision)
				testserver.WantClosed(t, closed, core.CloseOutcomeClosedForTest)
				if again := close.Close(t, close.Daemon, request, revision); again.Code != closed.Code || again.Body.String() != closed.Body.String() {
					t.Fatalf("the repeat after the close answered %d %s, want the close %s", again.Code, again.Body, closed.Body)
				}
			} else {
				testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
			}
			if closed := close.Events(t, "issue.closed"); closed != 1 {
				t.Fatalf("the issue closed %d times, want once", closed)
			}
		})
	}
}

// TestAGatedStepsWriteDuringAVerifiedCloseHoldsTheProductionTask clears the project's gated steps
// while a verified close waits for the project's owner lock: after the close compared its check
// inputs and before it writes. With the criteria gate on and no approved Verification the close
// counted no check, so the generated production task held nothing. With the gate off the live
// default_branch check counts: it has no result, and the production task has no report, so the
// close is refused for both and the issue stays open.
func TestAGatedStepsWriteDuringAVerifiedCloseHoldsTheProductionTask(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	listAfterMergeCheck(t, f)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("a", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	key := productionTaskOf(t, f).Key
	if offered := offeredProductionTasks(t, f); len(offered) != 0 {
		t.Fatalf("with the gate on and no approved Verification the workflow offered production tasks %+v, want none", offered)
	}
	if state := close.CloseState(t, close.Daemon); len(state.Blockers) != 0 {
		t.Fatalf("with the gate on and no approved Verification the close has blockers %+v, want none", state.Blockers)
	}
	response := close.CloseAcrossGatedStepsWrite(t, close.Daemon, uuid.NewString(), close.Revision(t), []string{})
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "d1", key)
	if closed, status := close.Events(t, "issue.closed"), close.Status(t); closed != 0 || status == "done" {
		t.Fatalf("the close across the gated steps write left %d issue.closed events and status %s, want none and the issue open", closed, status)
	}
}

// TestACheckAddedAfterARefusedProductionTakeHoldsTheCloseOnlyForItsOfferedTask adds an after-merge
// check to the Verification after a take of the generated production task was refused for having
// no check to run, as an edit that lands while a take reads the old Verification would. Nothing
// waits on a task that is never taken: the next workflow read offers the task, a take is granted,
// and until the task reports at the delivered merge the close is held for that task alone.
func TestACheckAddedAfterARefusedProductionTakeHoldsTheCloseOnlyForItsOfferedTask(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, "")
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	stored := productionTaskOf(t, f)
	if offered := offeredProductionTasks(t, f); len(offered) != 0 {
		t.Fatalf("a production task with no check to run was offered: %+v", offered)
	}
	refused := f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(stored.Key)+"/take", f.Daemon,
		apitest.TakeTaskBody(f.Team, uuid.NewString(), stored.ReadinessRevision))
	apitest.WantStatus(t, "refuse the production task before its check is added", refused, http.StatusConflict)
	if !strings.Contains(refused.Body.String(), "no check to run") {
		t.Fatalf("the refused take does not give its reason: %s", refused.Body)
	}

	listAfterMergeCheck(t, f)
	passAfterMerge(t, f, "d1", merge)
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	heldOnlyByTheTask := func(stage string) {
		t.Helper()
		testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, stored.Key)
		state := close.CloseState(t, close.Daemon)
		if close.Events(t, "issue.closed") != 0 || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
			!slices.Equal(state.Blockers[0].Keys, []string{stored.Key}) {
			t.Fatalf("%s the close has blockers %+v, want only %s pending", stage, state.Blockers, stored.Key)
		}
	}
	offered := offeredProductionTasks(t, f)
	if len(offered) != 1 || !offered[0].Ready {
		t.Fatalf("after the check was added the workflow offered production tasks %+v, want one ready task", offered)
	}
	heldOnlyByTheTask("before the take,")
	if offered = offeredProductionTasks(t, f); len(offered) != 1 {
		t.Fatalf("the refused close changed the offered production tasks to %+v", offered)
	}
	attempt := testserver.TakeGeneratedRolesTask(t, f, offered[0])
	heldOnlyByTheTask("after the take and before its report,")
	tester := f.Worker(t, "session-production-tester")
	f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, tester, merge), tester, report.Facts{
		Summary: "Check of the protected delivery", Body: "{}", Commit: merge, Verdict: "pass",
	})
	testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
	if closed := close.Events(t, "issue.closed"); closed != 1 {
		t.Fatalf("the issue closed %d times, want once", closed)
	}
}

// TestAnExactRetryOfAnOutsideProductionTakeReturnsItsGrant takes the generated production task
// for an outside team while the Verification lists an after-merge check, removes the check, and
// repeats the same take: only a new grant needs a check to run, so the retry returns the saved
// grant.
func TestAnExactRetryOfAnOutsideProductionTakeReturnsItsGrant(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, apitest.CloseDocumentCheck)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	stored := productionTaskOf(t, f)
	executing, team := testserver.ActiveTaskTeam(t, f.RouteTour)
	path := "/tasks/" + url.PathEscape(stored.Key) + "/take"
	take := apitest.OutsideTaskTakeBody(executing.Issue.Key, team, stored.ReadinessRevision, apitest.SettlementRepo, "tester")
	grant := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "the outside team takes the production task of an unpassed check",
		f.Call(t, http.MethodPost, path, executing.Daemon, take), http.StatusOK))
	dropAfterMergeCheck(t, f)
	retry := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "repeat the take after the check was removed",
		f.Call(t, http.MethodPost, path, executing.Daemon, take), http.StatusOK))
	if retry != grant {
		t.Fatalf("the exact retry returned %+v, want the saved grant %+v", retry, grant)
	}
}

// TestAVerifiedCloseWaitsForNoProductionTaskWithNoCheckToRun closes an issue whose protected
// delivery has a generated production task and whose Verification configures no work after the
// merge: the task is never offered, so it holds no close.
func TestAVerifiedCloseWaitsForNoProductionTaskWithNoCheckToRun(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("a", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if offered := offeredProductionTasks(t, f); len(offered) != 0 {
		t.Fatalf("a production task with no check to run was offered: %+v", offered)
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
}

func deliverProductionInput(t *testing.T, verification string) testserver.TaskSettlementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	apitest.WantStatus(t, "register the plan with production verification",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": "tester",
			"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
		}), http.StatusOK)
	apitest.SeedExec(t, f.Database, "record the default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "complete the pull request's attribution", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	implementer := f.Worker(t, "session-production-own-checks")
	input := f.Take(t, "input", f.Team)
	f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	if verification != "" {
		apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", verification)
	}
	return f
}

func productionTaskOf(t *testing.T, f testserver.TaskSettlementFixture) workflowstore.TaskSlot {
	t.Helper()
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || stored.Plan == nil {
		t.Fatalf("read the stored workflow of %s: %v", f.Issue.Key, err)
	}
	key := workflowstore.GeneratedProductionTaskKey(stored.Plan.Generation, "default/input")
	slot := stored.Slot(key)
	if slot == nil || (!slot.Ready && slot.Attempt == "") {
		t.Fatalf("the store holds no ready production task %s for the protected delivery: %+v", key, slot)
	}
	return *slot
}

// offeredProductionTasks reads the issue's workflow and returns each offer of the generated
// production task of its protected delivery.
func offeredProductionTasks(t *testing.T, f testserver.TaskSettlementFixture) []workflowstore.TaskSlot {
	t.Helper()
	key := productionTaskOf(t, f).Key
	var offered []workflowstore.TaskSlot
	for _, slot := range f.Workflow(t).Tasks {
		if slot.Key == key {
			offered = append(offered, slot)
		}
	}
	return offered
}

func passAfterMerge(t *testing.T, f testserver.TaskSettlementFixture, check, commit string) {
	t.Helper()
	recordPassAt(t, f, check, commit, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
	})
	if read := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), check); read.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("the pass of %s at %s does not stand: %+v", check, commit, read.PassStands)
	}
}

func recordPassAt(t *testing.T, f testserver.TaskSettlementFixture, check, commit string, compare http.HandlerFunc) {
	t.Helper()
	repository := "/repos/" + apitest.SettlementRepo
	answer := func(path string, body any) {
		f.Github.Answer(http.MethodGet, repository+path, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, body)
		})
	}
	answer("/commits/"+commit, map[string]any{"sha": commit})
	answer("/commits/"+commit+"/pulls", []any{})
	f.Github.Answer(http.MethodGet, repository+"/compare/main..."+commit, compare)
	recorded := testserver.RecordResult(t, f.Handler, f.Issue.Key, apitest.ResultBody(check, "pass", commit, map[string]any{"role": ""}))
	apitest.WantStatus(t, "record the pass of "+check+" at the protected merge", recorded, http.StatusCreated)
}

func listAfterMergeCheck(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", apitest.CloseDocumentCheck)
}

func dropAfterMergeCheck(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", "The production tasks already taken check the delivery.\n")
}
