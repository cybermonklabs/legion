//go:build testhooks

package legion_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// TestADryRunOfAnAgentsCloseToDonePredictsTheUnreportedProductionTask holds a dry run of a status
// write to done to the answer of the write itself (INFRA-10393). The issue's delivery merged, the
// Verification's after_merge check k1 has a standing pass at the merge, and the generated production
// task has no report at that merge. An agent's write to done is refused 409 ISSUE_CHECKS_NOT_PASSING
// naming the task and its report at the merge, and so is the agent's dry run on each route that takes
// one. A person's dry run on the same routes passes: the refusal is for a writer that is not a person.
// After the dry runs the issue is still open.
func TestADryRunOfAnAgentsCloseToDonePredictsTheUnreportedProductionTask(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f).Key
	asAgent := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		body["actor"] = map[string]any{"kind": "session", "id": "session-0123456789abcdef"}
		return apitest.SessionRequest(t, f.Handler, method, path, body)
	}
	for _, route := range []struct{ name, method, path, field string }{
		{"POST status-change", http.MethodPost, apitest.LegionStatusChangePath(f.Issue.Key), "status"},
		{"PUT state", http.MethodPut, apitest.IssueStatePath(f.Issue.Key), "state"},
		{"PATCH v2", http.MethodPatch, "/api/v2/issues/" + f.Issue.Key, "status"},
	} {
		dry := asAgent(route.method, route.path, map[string]any{route.field: "done", "dry_run": true})
		t.Logf("%s: the agent's dry run answered %d %s", route.name, dry.Code, dry.Body)
		apitest.CloseCheckRefusal(t, dry, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", task, "report at the merge")
		person := apitest.DispatchRequest(t, f.Handler, route.method, route.path, map[string]any{route.field: "done", "dry_run": true}, "alice")
		apitest.RequireTaken(t, route.name+": a person's dry run of the close", person, http.StatusOK)
	}
	var status string
	var closed bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select status, closed_at is not null from issues where key = $1`, f.Issue.Key).Scan(&status, &closed); err != nil {
		t.Fatalf("read %s's status: %v", f.Issue.Key, err)
	}
	if closed || status == "done" {
		t.Fatalf("after the dry runs %s is %q, closed %t; want it open", f.Issue.Key, status, closed)
	}
	written := asAgent(http.MethodPatch, "/api/v1/issues/"+f.Issue.Key, map[string]any{"status": "done"})
	t.Logf("the agent's write answered %d %s", written.Code, written.Body)
	apitest.CloseCheckRefusal(t, written, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", task, "report at the merge")
}

// TestAnAgentsCloseWithChildrenIsRefusedBeforeItClosesAny holds a real status change that also closes
// children to the refusal of the named issue (INFRA-10393). The steps of a status change commit one by
// one, descendants first, so a refusal the named issue meets only at its own step would leave its
// children closed. The agent's close of the issue with its open child is refused 409
// ISSUE_CHECKS_NOT_PASSING naming the production task, and the child is still open.
func TestAnAgentsCloseWithChildrenIsRefusedBeforeItClosesAny(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f).Key
	child := apitest.CreateChildIssue(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), f.Issue.Key, "Part of the work.").Key
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPost, apitest.LegionStatusChangePath(f.Issue.Key), map[string]any{
		"status": "done", "include_children": true, "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("the agent's close of %s with its child %s answered %d %s", f.Issue.Key, child, closed.Code, closed.Body)
	apitest.CloseCheckRefusal(t, closed, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", task, "report at the merge")
	for _, key := range []string{child, f.Issue.Key} {
		var status string
		var isClosed bool
		if err := f.Database.Pool.QueryRow(t.Context(), `select status, closed_at is not null from issues where key = $1`, key).Scan(&status, &isClosed); err != nil {
			t.Fatalf("read %s's status: %v", key, err)
		}
		if isClosed || status == "done" {
			t.Errorf("after the refused close %s is %q, closed %t; want it open", key, status, isClosed)
		}
	}
}

// TestAnAgentsCloseIsNotHeldByAProductionTaskWhoseVerificationWaitsForApproval holds the refusal to
// the production checks the verified close and the production task read (INFRA-10393). The project's
// Verification needs approval and has none, and its draft lists the after_merge check k1. The verified
// close and the production task read no checks of such a Verification (checkkit.RequiredCheckBlocksOf),
// so the task has no check to run and its report cannot come. An agent's status write to done is not
// refused for that task: it closes the issue.
func TestAnAgentsCloseIsNotHeldByAProductionTaskWhoseVerificationWaitsForApproval(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, "")
	apitest.WantStatus(t, "make the project's Verification need approval", apitest.DispatchRequest(t, f.Handler, http.MethodPut,
		"/api/v1/projects/"+core.LegionProjectOfForTest(f.Issue.Key)+"/gated-steps", map[string]any{"steps": []string{model.GatedStepSpec}}, "alice"), http.StatusOK)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f).Key
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue.Key, map[string]any{
		"status": "done", "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("the agent's write to done with the production task %s unreported and the Verification waiting for approval answered %d %s",
		task, closed.Code, closed.Body)
	apitest.RequireTaken(t, "an agent's close while the Verification waits for approval", closed, http.StatusOK)
	var status string
	if err := f.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, f.Issue.Key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", f.Issue.Key, err)
	}
	if status != "done" {
		t.Errorf("after the agent's close %s is %q; want done", f.Issue.Key, status)
	}
}

// TestAnAgentsCloseWithNoMergedHeadAttributedIsNotHeldByAProductionTaskWhoseVerificationWaitsForApproval
// is the approval test above with no merged head attributed to the issue (INFRA-10393): the delivered
// pull request's head row names no issue, while the workflow keeps the merge that the input task
// reported. The ordinary close then reads no check of the Verification, so the refusal reads it as the
// production task does (checkkit.RequiredCheckBlocksOf): it waits for approval, the unreported task has
// no check to run, and an agent's status write to done closes the issue.
func TestAnAgentsCloseWithNoMergedHeadAttributedIsNotHeldByAProductionTaskWhoseVerificationWaitsForApproval(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, "")
	apitest.WantStatus(t, "make the project's Verification need approval", apitest.DispatchRequest(t, f.Handler, http.MethodPut,
		"/api/v1/projects/"+core.LegionProjectOfForTest(f.Issue.Key)+"/gated-steps", map[string]any{"steps": []string{model.GatedStepSpec}}, "alice"), http.StatusOK)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f)
	detachMergedHead(t, f, task.Key, merge)
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue.Key, map[string]any{
		"status": "done", "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("with no merged head attributed, the agent's write to done with the production task %s unreported and the Verification "+
		"waiting for approval answered %d %s", task.Key, closed.Code, closed.Body)
	apitest.RequireTaken(t, "an agent's close with no merged head attributed while the Verification waits for approval", closed, http.StatusOK)
	var status string
	if err := f.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, f.Issue.Key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", f.Issue.Key, err)
	}
	if status != "done" {
		t.Errorf("after the agent's close %s is %q; want done", f.Issue.Key, status)
	}
}

// TestAnAgentsCloseWithNoMergedHeadAttributedIsNotHeldByAProductionTaskWhoseCheckNowRunsBeforeTheMerge
// holds the refusal with no merged head attributed to the timing of the Verification's checks, not
// their number (INFRA-10393). The production task was generated for the after_merge check k1, and the
// Verification's live text then makes k1 a before_merge check. The Verification still lists a check,
// but no work after the merge (checkkit.ConfiguresPostMergeWork), so the unreported task has nothing
// to run and an agent's status write to done closes the issue.
func TestAnAgentsCloseWithNoMergedHeadAttributedIsNotHeldByAProductionTaskWhoseCheckNowRunsBeforeTheMerge(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckBeforeMerge)
	detachMergedHead(t, f, task.Key, merge)
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue.Key, map[string]any{
		"status": "done", "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("with no merged head attributed, the agent's write to done with the production task %s unreported and k1 now a "+
		"before_merge check answered %d %s", task.Key, closed.Code, closed.Body)
	apitest.RequireTaken(t, "an agent's close with no merged head attributed while the Verification lists only a before_merge check", closed, http.StatusOK)
	var status string
	if err := f.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, f.Issue.Key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", f.Issue.Key, err)
	}
	if status != "done" {
		t.Errorf("after the agent's close %s is %q; want done", f.Issue.Key, status)
	}
}

// TestAnAgentsCloseWithNoMergedHeadAttributedIsRefusedBeforeAnyStepOnEveryRoute is the dry-run and
// children tests above with no merged head attributed to the issue (INFRA-10393). Each route's dry run
// of an agent's close to done answers the refusal that names the unreported production task, and a
// person's dry run is taken. A real status change that also closes a child is refused before it
// closes the child.
func TestAnAgentsCloseWithNoMergedHeadAttributedIsRefusedBeforeAnyStepOnEveryRoute(t *testing.T) {
	t.Parallel()
	merge := strings.Repeat("a", 40)
	f := deliverProductionInput(t, ownCheckAfterMerge)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	passAfterMerge(t, f, "k1", merge)
	task := productionTaskOf(t, f).Key
	detachMergedHead(t, f, task, merge)
	for _, route := range []struct{ name, method, path, field string }{
		{"POST status-change", http.MethodPost, apitest.LegionStatusChangePath(f.Issue.Key), "status"},
		{"PUT state", http.MethodPut, apitest.IssueStatePath(f.Issue.Key), "state"},
		{"PATCH v2", http.MethodPatch, "/api/v2/issues/" + f.Issue.Key, "status"},
	} {
		dry := apitest.SessionRequest(t, f.Handler, route.method, route.path, map[string]any{
			route.field: "done", "dry_run": true, "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
		})
		t.Logf("with no merged head attributed, %s: the agent's dry run answered %d %s", route.name, dry.Code, dry.Body)
		apitest.CloseCheckRefusal(t, dry, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", task, "report at the merge")
		person := apitest.DispatchRequest(t, f.Handler, route.method, route.path, map[string]any{route.field: "done", "dry_run": true}, "alice")
		apitest.RequireTaken(t, route.name+": a person's dry run of the close", person, http.StatusOK)
	}
	child := apitest.CreateChildIssue(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), f.Issue.Key, "Part of the work.").Key
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPost, apitest.LegionStatusChangePath(f.Issue.Key), map[string]any{
		"status": "done", "include_children": true, "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("with no merged head attributed, the agent's close of %s with its child %s answered %d %s", f.Issue.Key, child, closed.Code, closed.Body)
	apitest.CloseCheckRefusal(t, closed, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", task, "report at the merge")
	for _, key := range []string{child, f.Issue.Key} {
		var status string
		var isClosed bool
		if err := f.Database.Pool.QueryRow(t.Context(), `select status, closed_at is not null from issues where key = $1`, key).Scan(&status, &isClosed); err != nil {
			t.Fatalf("read %s's status: %v", key, err)
		}
		if isClosed || status == "done" {
			t.Errorf("after the refused close %s is %q, closed %t; want it open", key, status, isClosed)
		}
	}
}

// TestAnAgentsCloseOfAnIssueWithNoTaskAttemptReadsNoWorkflow holds the refusal's workflow read to an
// issue that holds a task attempt (INFRA-10393). A production check holds a close only through the
// result attempt of the task it checks, so an issue with no task attempt holds none, and most agent
// closes are of such issues with no merged head. This issue's parent chain passes the cap, so a read
// of its repository fails (refs.ErrIssueRepoTooDeep), as the workflow read's does: an agent's status
// write to done closes the issue only where the refusal reads no workflow.
func TestAnAgentsCloseOfAnIssueWithNoTaskAttemptReadsNoWorkflow(t *testing.T) {
	t.Parallel()
	const first, ancestors = 1000, refs.IssueDepthCap + 1
	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "give the issue a parent chain past the cap", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select $1 || '-' || n, $1, n, 'Ancestor ' || n, case when n > $2 then $1 || '-' || (n - 1) end,
			'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series($2::int, $2::int + $3::int - 1) n order by n`, project, first, ancestors)
	apitest.SeedExec(t, rig.Database, "put the issue under the chain", `update issues set parent_key = $2 where key = $1`,
		rig.Issue.Key, fmt.Sprintf("%s-%d", project, first+ancestors-1))
	if _, err := refs.IssueRepository(t.Context(), rig.Database.Pool, rig.Issue.Key); !errors.Is(err, refs.ErrIssueRepoTooDeep) {
		t.Fatalf("setup: the repository of %s with %d ancestors is read with %v, want %v", rig.Issue.Key, ancestors, err, refs.ErrIssueRepoTooDeep)
	}
	if held, err := workflowstore.IssueHasTaskAttempts(t.Context(), rig.Database.Pool, rig.Issue.Key); err != nil || held {
		t.Fatalf("setup: %s holds a task attempt: %t (%v), want none", rig.Issue.Key, held, err)
	}
	closed := apitest.SessionRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue.Key, map[string]any{
		"status": "done", "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
	t.Logf("the agent's write to done of %s, which holds no task attempt and whose parent chain passes the cap, answered %d %s",
		rig.Issue.Key, closed.Code, closed.Body)
	apitest.RequireTaken(t, "an agent's close of an issue with no task attempt", closed, http.StatusOK)
	var status string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, rig.Issue.Key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", rig.Issue.Key, err)
	}
	if status != "done" {
		t.Errorf("after the agent's close %s is %q; want done", rig.Issue.Key, status)
	}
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

// detachMergedHead takes the issue off the delivered pull request's head row, as a head row can lose
// its issue while the input task still reports the pull (delivery RecordObservedTaskPullHead). It
// checks that no head stays attributed to the issue while the workflow keeps the input's delivered
// merge and the production task check, not cancelled.
func detachMergedHead(t *testing.T, f testserver.TaskSettlementFixture, check, merge string) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "take the issue off the merged head", `update pull_request_heads set issue_key = null
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	var attributed int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where issue_key = $1`, f.Issue.Key).Scan(&attributed); err != nil || attributed != 0 {
		t.Fatalf("setup: %d heads stay attributed to %s (%v), want none", attributed, f.Issue.Key, err)
	}
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || stored.Plan == nil {
		t.Fatalf("setup: read the stored workflow of %s: %v", f.Issue.Key, err)
	}
	input, held := stored.Slot("default/input"), stored.Slot(check)
	if input == nil || held == nil || held.Cancelled || stored.TaskCloseMerge(input) != merge {
		t.Fatalf("setup: with no merged head attributed the workflow holds the input %+v and the production task %+v; want the input's "+
			"delivered merge %s and the task not cancelled", input, held, merge)
	}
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
