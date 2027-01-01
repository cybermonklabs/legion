//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAHeldProductionCheckRelaunchesOnlyAfterAnOrdinaryClose tells apart a production check that is
// still owed after a close the rules allowed from a close that came too early, for the daemon's
// relaunch of the check's ended launch on the closed issue (INFRA-10393).
//
// The rules: R13 (spec#b-w-retro-merge) "A configured production check runs for each actual merge.
// It holds close." LEGION's check v-done (dispatch://INFRA-3570/artifact/verification-md#b-v-done@v160,
// serving spec#b-w-done): a configured, open production check holds a verified close, which
// closeProductionChecks (api/core/issue_close.go:529-566) enforces. R22 (spec#b-w-done):
// "Cancellation and manual close create neither delivery nor a pass." Only the verified close runs
// the close blockers; an ordinary close is a status write with no close request
// (api/core/issue_close.go:191-194), so it may leave the check open, and the check is still owed.
// launchAllowed (workflowstore/task_custody.go:317-345) and RequireCurrentTaskLaunchTeam
// (api/core/workflow_tasks.go:167-177) are where a closed issue's launch is allowed or refused.
func TestAHeldProductionCheckRelaunchesOnlyAfterAnOrdinaryClose(t *testing.T) {
	t.Parallel()

	// R22 and v-done: an ordinary close that is not a fold leaves the configured check open, and
	// the check is a supported post-close obligation. The daemon's relaunch of its ended launch
	// passes every route it calls (retire, confirm, task text, eligibility, the worker's text read,
	// the execution record), the team rule of RequireCurrentTaskLaunchTeam
	// (api/core/workflow_tasks.go:167-177) holds, and the slot offers exactly launch 2.
	t.Run("an ordinary close leaves the held check its relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.closeOrdinarily(t)
		worker := h.relaunchHeldCheck(t)
		after := h.Workflow(t)
		slot := apitest.TaskSlotIn(t, after, h.slot.ID)
		attempt := apitest.TaskAttemptIn(t, after, h.check)
		if after.Open || slot.Attempt != h.check || !slot.LaunchReady || !attempt.Current || attempt.Report != nil {
			t.Fatalf("after the relaunch, want the closed issue's slot to hold the unreported, launch-ready check: slot=%+v attempt=%+v", slot, attempt)
		}
		launches := attempt.Launches
		if len(launches) != 2 || launches[0].Number != 1 || !launches[0].Retired || launches[1].Number != 2 || launches[1].Retired ||
			launches[1].Session != worker.Token || launches[1].ExecutionModel == nil || *launches[1].ExecutionModel != heldProductionCheckModel {
			t.Fatalf("the check's launches are %+v, want launch 1 retired and exactly launch 2 bound to the new worker", launches)
		}
	})

	// The report path is unchanged (taskReportFor, api/issues/workflow_tasks.go:732): on a closed issue
	// only a held retro's report counts, so the relaunched check's verdict is kept as a historical
	// receipt (historicalTaskReport, api/issues/workflow_tasks.go:825). It records no report and no pass
	// on the attempt, so the check stays held until the daemon closes its slot.
	t.Run("the relaunched check's verdict is kept only as history", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.closeOrdinarily(t)
		worker := h.relaunchHeldCheck(t)
		facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: h.own, Verdict: "pass"}
		receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the relaunched check reports its verdict",
			h.Serve(h.ReportRequest(t, h.check, worker, report.Submission{Launch: 2, BindingID: h.relaunchBinding, Facts: facts}, uuid.NewString())),
			http.StatusOK))
		if receipt.Status != report.Historical || receipt.Run != h.check || receipt.Launch != 2 {
			t.Fatalf("the relaunched check's report answered %+v, want a historical receipt of launch 2", receipt)
		}
		after := h.Workflow(t)
		if attempt := apitest.TaskAttemptIn(t, after, h.check); attempt.Report != nil || attempt.PassStands || attempt.Decision != "" {
			t.Fatalf("a historical report gave the check a current report or decision: %+v", attempt)
		}
		if slot := apitest.TaskSlotIn(t, after, h.slot.ID); slot.Attempt != h.check || !slot.LaunchReady {
			t.Fatalf("after the historical report, want the slot to still hold the check: %+v", slot)
		}
	})

	// R22 (spec#b-w-done): a cancellation creates no delivery and no pass, and nothing launches
	// after it, as HeldRetro (workflowstore/task_generated_roles.go:250-252) refuses a retro.
	t.Run("a cancelled close refuses the relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		_, cancel, _ := cancelThroughParent(t, h.TaskWorkflowRig, "in_progress")
		// Under a parent, the issue's close reads only an approved Verification (VerificationApprovalApplies,
		// inbox/inboxsql/gates.go:44; closeCheckInputsFor, api/core/close_checks.go:215-217;
		// ReadVerifiedCloseChecks, api/core/issue_close.go:829-831). Since SAMI-1
		// the production task holds the verified close only while that Verification configures work after
		// the merge (ConfiguresPostMergeWork and closeProductionChecks, api/core/issue_close.go:518-532). With
		// the Verification approved, the architect's close with a reason meets the open check and the unpassed
		// k1, so it is a cancellation (judgeVerifiedClose, api/core/issue_close.go:241-243).
		apitest.ApproveVersion(t, h.Handler, h.verification, "alice", 1)
		cancel()
		h.requireNoRelaunch(t, h.check, "")
	})

	// A fold is a cancelled close that names the issue it folds into, and it revokes the issue's own
	// attempts (RevokedByFold, workflowstore/task_generated_roles.go:245-247). launchAllowed refuses a
	// revoked attempt (workflowstore/task_custody.go:318), and a fold is not a supported post-close
	// obligation (R22, spec#b-w-done), as HeldRetro refuses a retro after it.
	t.Run("a folded close refuses the relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.foldIntoParent(t)
		h.requireNoRelaunch(t, h.check, "")
	})

	// A reported check is not open: launchAllowed refuses a reported attempt
	// (workflowstore/task_custody.go:318), and the check's verdict is in.
	t.Run("a reported check does not relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.ReportFor(t, h.check, h.binding, h.worker, report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: h.own, Verdict: "pass"})
		h.closeOrdinarily(t)
		// Retirement answers a launch's standing report instead of retiring it unless it is forced
		// (retireReportLaunch, api/workflow_reports.go:631-645).
		h.requireNoRelaunch(t, h.check, "?cancel=true")
	})

	// A stale attempt no longer holds its slot: launchAllowed and bindTaskLaunch refuse an attempt
	// that is not current (workflowstore/task_custody.go:318, api/issues/workflow_tasks.go:326).
	t.Run("a stale attempt does not relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.openRelease(t, h.closeRelease(t))
		h.closeOrdinarily(t)
		h.requireNoRelaunch(t, h.check, "")
	})

	// Only the issue's own team keeps its production check after the close: the done issue's daemon
	// keeps the check's worker and relaunches it (INFRA-10393, option B). A team of another issue holds
	// the check as its outside task, whose daemon does not relaunch it on a closed source issue, so
	// HeldProductionCheck does not hold it and Dispatch refuses its relaunch.
	t.Run("another team's production check does not relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheckHeldBy(t, false, true)
		h.closeOrdinarily(t)
		h.requireNoRelaunch(t, h.check, "")
	})

	// R13 (spec#b-w-retro-merge): only the generated production check of a merge is the configured
	// check that is owed after the close. A plan task with the same role is not.
	t.Run("a plan tester is not the generated check", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, true)
		h.closeOrdinarily(t)
		h.requireNoRelaunch(t, h.probe, "")
	})

	// The daemon closes the check's slot (CloseTaskRelease) when the check closes, and a closed slot
	// holds no current attempt (workflowstore/task_snapshot.go:1713).
	t.Run("a closed check does not relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		h.closeRelease(t)
		h.closeOrdinarily(t)
		h.requireNoRelaunch(t, h.check, "")
	})

	// R13 (spec#b-w-retro-merge) and v-done (verification-md#b-v-done@v160): a verified close while
	// the configured production check is open came too early. Dispatch's own close refuses it
	// (closeProductionChecks, api/core/issue_close.go:529-566), so the test records it directly, and
	// no relaunch hides it.
	t.Run("a premature verified close refuses the relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		closing := h.closeRig()
		testserver.WantCloseRefused(t, closing.Close(t, closing.Daemon, uuid.NewString(), closing.Revision(t)), apicode.CloseCheckPending, h.slot.Key)
		h.closeOrdinarily(t)
		h.markVerified(t)
		h.requireNoRelaunch(t, h.check, "")
	})

	// The shape of staging run https://github.com/theorem-labs/agent-infra/actions/runs/52913129508/job/163815192531:
	// a verified close after an authored Verification check passed while the generated tester still had no
	// report. Since SAMI-1 (c7840af0) the production task holds the verified close only while the
	// Verification configures work after the merge (ConfiguresPostMergeWork and closeProductionChecks,
	// api/core/issue_close.go:518-532); while it does, Dispatch refuses that close, as "a premature verified
	// close" shows. As in the staging run, the Verification here has only a before_merge check, so it
	// configures no work after the merge: Dispatch takes the verified close, no production check is owed,
	// and HeldProductionCheck, which excludes a verified close, lets nothing relaunch the check.
	t.Run("the staging shape refuses the relaunch", func(t *testing.T) {
		t.Parallel()
		h := newHeldProductionCheck(t, false)
		closing := h.closeRig()
		staged := closing.Verification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
		apitest.ApproveVersion(t, h.Handler, staged, "alice", 2)
		// k1 names no `when`, so it is a before_merge check: its pass counts at the head of the
		// issue's merged pull request (headBases, api/core/results_head_bases.go), as
		// TestACloseIsTakenOnceEveryCheckPasses records it (api/tests/issues/close_checks_test.go).
		closing.Record(t, "k1", "pass", apitest.TaskWorkflowHead)
		closing.PassStands(t, "k1", model.PassStandsYes)
		testserver.WantClosed(t, closing.Close(t, closing.Daemon, uuid.NewString(), closing.Revision(t)), core.CloseOutcomeClosedForTest)
		h.requireNoRelaunch(t, h.check, "")
	})
}

const (
	heldProductionCheckRole  = "tester"
	heldProductionCheckModel = "anthropic/claude-opus-5-5"
	heldProductionCheckText  = "Check the protected delivery."
)

// heldProductionCheck is a generated production check whose first launch is confirmed and has no
// report, built through real routes as TestGeneratedProductionChecksTheVerifiedProtectedDelivery
// builds one. The issue's own team holds its plan task, so the check's attempt names the issue as
// its team issue, and requireCurrentTaskLaunchTeam judges that team after the close. holder and
// holderTeam are the daemon and the team run that hold the check: the issue's own, or another
// issue's for an outside take.
type heldProductionCheck struct {
	testserver.TaskSettlementFixture
	own             string
	slot            workflowstore.TaskSlot
	check, binding  string
	worker          testserver.TourCaller
	probe           string
	relaunchBinding string
	holder          testserver.TourCaller
	holderTeam      string
	verification    string // the Verification artifact; version 1 has the after_merge check k1
}

func newHeldProductionCheck(t *testing.T, probe bool) *heldProductionCheck {
	t.Helper()
	return newHeldProductionCheckHeldBy(t, probe, false)
}

// newHeldProductionCheckHeldBy builds the held check; with outside, an active team of another issue
// takes the check as its outside task (apitest.OutsideTaskTakeBody), as
// TestFoldedSourceRefusesFirstLaunchOfHeldOutsideGeneratedRetro takes a generated retro.
func newHeldProductionCheckHeldBy(t *testing.T, probe, outside bool) *heldProductionCheck {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	h := &heldProductionCheck{TaskSettlementFixture: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}, own: strings.Repeat("a", 40)}
	rig.HoldSettlementRepository(t)
	testserver.ActivateTaskTeamRun(t, rig, h.Team)
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the issue's own plan grant",
		h.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" || custody.TeamRun != h.Team {
		t.Fatalf("the issue's own team holds no plan grant: %+v", custody)
	}
	tasks := []map[string]any{{"id": "input", "role": "implementer", "merges": true}}
	if probe {
		tasks = append(tasks, map[string]any{"id": "probe", "role": heldProductionCheckRole})
	}
	apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "the team's architect selects a plan with production verification",
		h.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), h.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": heldProductionCheckRole,
			"plan_attempt": custody.Attempt, "architect_session": "session-architect", "tasks": tasks,
		}), http.StatusOK))
	apitest.SeedExec(t, h.Database, "read the settlement repository's default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.WriteHead(t, h.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", h.Issue.Key)
	apitest.VerifyFixturePullRepository(t, h.Database, apitest.SettlementRepo, apitest.SettlementPull)
	// The Verification configures work after the merge, so Dispatch offers the production duty at the merge
	// (c7840af0, SAMI-1), as TestGeneratedProductionChecksTheVerifiedProtectedDelivery uploads it.
	h.verification = apitest.UploadDocument(t, h.Handler, "/api/v1/issues/"+h.Issue.Key, "verification.md", ownCheckAfterMerge).Artifact.ID
	apitest.SeedExec(t, h.Database, "credit the pull request to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	implementer := h.Worker(t, "session-held-production-input")
	input := h.Take(t, "input", h.Team)
	h.ReportFor(t, input, h.Confirm(t, input, h.Team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	if probe {
		h.probe = h.Take(t, "probe", h.Team)
		h.Confirm(t, h.probe, h.Team, h.Worker(t, "session-held-production-probe"))
	}
	apitest.WriteKnownMergeOnBase(t, h.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, h.Issue.Key, "main", h.own)
	apitest.VerifyFixturePullRepository(t, h.Database, apitest.SettlementRepo, apitest.SettlementPull)
	var slots []workflowstore.TaskSlot
	for _, slot := range h.Workflow(t).Tasks {
		if slot.Role == heldProductionCheckRole && slot.Serves != nil {
			slots = append(slots, slot)
		}
	}
	if len(slots) != 1 || !slots[0].Ready {
		t.Fatalf("the protected delivery yielded production duties %+v, want one ready duty", slots)
	}
	h.slot = slots[0]
	h.holder, h.holderTeam = h.Daemon, h.Team
	teamIssue := h.Issue.Key
	if outside {
		executing, team := testserver.ActiveTaskTeam(t, h.RouteTour)
		take := apitest.OutsideTaskTakeBody(executing.Issue.Key, team, h.slot.ReadinessRevision, apitest.SettlementRepo, h.slot.Role)
		h.check = apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "an active team of another issue takes the production check",
			h.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(h.slot.Key)+"/take", executing.Daemon, take), http.StatusOK)).Attempt
		h.holder, h.holderTeam, teamIssue = executing.Daemon, team, executing.Issue.Key
		h.worker = executing.Worker(t, "session-held-production-outside-check")
	} else {
		h.check = testserver.TakeGeneratedRolesTask(t, h.TaskSettlementFixture, h.slot)
		h.worker = h.Worker(t, "session-held-production-check")
	}
	h.binding = uuid.NewString()
	apitest.WantStatus(t, "confirm the check's first launch on the protected delivery",
		h.Call(t, http.MethodPut, heldLaunchPath(h.check, 1)+apitest.DurableReportBind, h.holder, map[string]any{
			"team_run": h.holderTeam, "session": h.worker.Token, "binding_id": h.binding,
			"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": h.own,
			"readiness_revision": h.LaunchRevision(t, h.check),
		}), http.StatusOK)
	held := h.Workflow(t)
	attempt := apitest.TaskAttemptIn(t, held, h.check)
	if !held.Open || !attempt.Current || attempt.Report != nil || attempt.TeamIssue != teamIssue || attempt.TeamRun != h.holderTeam ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Retired || !apitest.TaskSlotIn(t, held, h.slot.ID).LaunchReady {
		t.Fatalf("want the team of %s to hold the open issue's confirmed, unreported, launch-ready check: %+v", teamIssue, attempt)
	}
	return h
}

func heldLaunchPath(attempt string, number int) string {
	return fmt.Sprintf("/runs/%s/launches/%d", attempt, number)
}

func (h *heldProductionCheck) closeRig() testserver.CloseRig {
	return testserver.CloseRig{RouteTour: h.RouteTour, Project: core.LegionProjectOfForTest(h.Issue.Key), Issue: h.Issue.Key, Daemon: h.Daemon}
}

// closeOrdinarily closes the issue with a person's status write and no close request, an ordinary
// close (api/core/issue_close.go:191-194). SAMI-1 (c7840af0) makes the setup upload a Verification,
// and a status write to done of an issue with a merged pull request needs each check of that
// Verification to pass (closeChecksRefusal, api/core/close_checks.go:428-466, since 9cdcbdc1,
// INFRA-4843). So k1 first passes at the merge, as passAfterMerge records it in
// TestGeneratedProductionChecksTheVerifiedProtectedDelivery. The production task stays open: its report
// is not k1's result.
func (h *heldProductionCheck) closeOrdinarily(t *testing.T) {
	t.Helper()
	passAfterMerge(t, h.TaskSettlementFixture, "k1", h.own)
	person := testserver.TourPerson("alice")
	apitest.WantStatus(t, "a person closes the issue ordinarily", h.Call(t, http.MethodPatch, "", person, map[string]any{"status": "done"}), http.StatusOK)
	state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close", h.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseOrdinary || state.FoldedInto != "" {
		t.Fatalf("the close is %+v, want an ordinary close that is not a fold", state)
	}
}

// foldIntoParent folds the issue into a new Legion parent through the parent's proven architect, as
// TestFoldedIssueKeepsConfirmedGeneratedRetroReportOnlyAsHistory folds its child.
func (h *heldProductionCheck) foldIntoParent(t *testing.T) {
	t.Helper()
	person := testserver.TourPerson("alice")
	parent := h.TaskWorkflowRig
	parent.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the Legion parent",
		apitest.DispatchRequest(t, h.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(h.Issue.Key), "title": "The parent takes over the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	// The issue carries legion (ActivateTaskTeamIssue), so while it is a root only its architect's
	// proven session can move it to testing (authorizeRootDisplayStatus,
	// api/core/issue_status_rights.go). The person attaches it first, as cancelThroughParent does,
	// and then moves the child to verification.
	apitest.WantStatus(t, "attach the issue to its parent", h.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
	apitest.WantStatus(t, "move the child to verification", h.Call(t, http.MethodPatch, "", person,
		map[string]any{"status": "testing"}), http.StatusOK)
	architect := h.Worker(t, "session-held-production-fold-architect")
	apitest.WantStatus(t, "the daemon publishes the parent's proven architect", parent.Call(t, http.MethodPut, "/role-holder-session-set", h.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	apitest.WantStatus(t, "the parent's architect folds the issue", h.Call(t, http.MethodPatch, "", architect, map[string]any{
		"status": "done", "folded_into": parent.Issue.Key, "fold_reason": "The parent takes over the work.",
		"expected_sequence": apitest.IssueLastSeq(t, h.Database, h.Issue.Key),
	}), http.StatusOK)
	state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close", h.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseCancelled || state.FoldedInto != parent.Issue.Key {
		t.Fatalf("the close is %+v, want a fold into %s", state, parent.Issue.Key)
	}
	if slot := apitest.TaskSlotIn(t, h.Workflow(t), h.slot.ID); slot.Attempt != h.check || !slot.ReleaseRequired {
		t.Fatalf("the fold did not revoke the check that its slot holds: %+v", slot)
	}
}

// markVerified records the issue's last close as a verified close, the way the plan readers' control
// marks a close (api/tests/asks/plan_dependency_graph_test.go:730-741).
func (h *heldProductionCheck) markVerified(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, h.Database, "record the close as verified", `
		update events set payload = jsonb_set(jsonb_set(payload, '{close,disposition}', to_jsonb($2::text)), '{close,request_id}', to_jsonb($3::text))
		where id = (select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1)`,
		h.Issue.Key, model.IssueCloseVerified, uuid.NewString())
	var disposition string
	if err := h.Database.Pool.QueryRow(t.Context(), `select payload #>> '{close,disposition}' from events
		where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, h.Issue.Key).Scan(&disposition); err != nil || disposition != model.IssueCloseVerified {
		t.Fatalf("the recorded close is %q (%v), want verified", disposition, err)
	}
}

func (h *heldProductionCheck) closeRelease(t *testing.T) workflowstore.TaskRelease {
	t.Helper()
	release := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the daemon closes the check's release",
		h.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(h.slot.Key)+"/release/close", h.Daemon,
			map[string]any{"team_run": h.Team, "attempt": h.check}), http.StatusOK))
	if release.ClosedAt == nil || release.ReleaseID == "" {
		t.Fatalf("the release close answered %+v, want a closed release", release)
	}
	return release
}

func (h *heldProductionCheck) openRelease(t *testing.T, release workflowstore.TaskRelease) {
	t.Helper()
	apitest.WantStatus(t, "the daemon opens the check's slot after its launch ended", h.Call(t, http.MethodPost,
		"/tasks/"+url.PathEscape(h.slot.Key)+"/release/open", h.Daemon, map[string]any{
			"team_run": h.Team, "release_id": release.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: h.check, Number: 1, BindingID: h.binding}},
		}), http.StatusOK)
}

func (h *heldProductionCheck) retire(t *testing.T, attempt string, number int, query string) {
	t.Helper()
	apitest.WantStatus(t, "the daemon retires the ended launch", h.Call(t, http.MethodDelete, heldLaunchPath(attempt, number)+query, h.holder, nil), http.StatusOK)
}

func (h *heldProductionCheck) confirmSecond(t *testing.T, attempt, binding string, revision int64, more map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := apitest.WithFields(map[string]any{"team_run": h.holderTeam, "binding_id": binding, "readiness_revision": revision}, more)
	return h.Call(t, http.MethodPut, heldLaunchPath(attempt, 2)+apitest.DurableReportBind, h.holder, body)
}

func (h *heldProductionCheck) planID(t *testing.T) string {
	t.Helper()
	return apitest.DecodeBody[struct {
		Plan struct {
			ID string `json:"id"`
		} `json:"plan"`
	}](t, apitest.WantStatus(t, "read the selected plan", h.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).Plan.ID
}

// relaunchHeldCheck makes the daemon's relaunch of the check's ended launch, route by route in the
// daemon's order: retire launch 1 (task_launch_checkout.go:21-30), confirm launch 2, bind its task
// text (task_launch.go:149-168), then the new process's registration: its session, the eligibility
// read, the worker's read of its text, and the execution record. It answers the new worker.
func (h *heldProductionCheck) relaunchHeldCheck(t *testing.T) testserver.TourCaller {
	t.Helper()
	h.retire(t, h.check, 1, "")
	h.relaunchBinding = uuid.NewString()
	confirm := func(what string, more map[string]any) report.Confirmation {
		t.Helper()
		response := h.confirmSecond(t, h.check, h.relaunchBinding, h.LaunchRevision(t, h.check), more)
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[report.Confirmation](t, response)
	}
	first := confirm("the daemon confirms launch 2 of the held check", nil)
	if pin := first.Placement; pin == nil || pin.Revision != h.own || pin.PullRequest != apitest.SettlementPull || !strings.EqualFold(pin.Repository, apitest.SettlementRepo) {
		t.Fatalf("launch 2 is placed at %+v, want the protected delivery %s", first.Placement, h.own)
	}
	text := confirm("the daemon binds launch 2's task text", map[string]any{"task_text": map[string]any{
		"text": heldProductionCheckText, "plan_id": h.planID(t), "review_base": first.ReviewBase,
	}})
	if text.TaskText == nil || text.TaskText.BoundAt == nil {
		t.Fatalf("launch 2 has no saved task text: %+v", text.TaskText)
	}
	worker := h.Worker(t, "session-held-production-relaunch")
	confirm("the new process binds its session to launch 2", map[string]any{"session": worker.Token})
	request := h.RequestFor(t, http.MethodGet, heldLaunchPath(h.check, 2)+"?task="+url.QueryEscape(h.slot.Key), h.Daemon, nil)
	request.Header.Set("X-Dispatch-Task-Session", worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", h.Team)
	request.Header.Set("X-Dispatch-Task-Binding", h.relaunchBinding)
	if eligibility := apitest.DecodeBody[report.TaskLaunchEligibility](t, apitest.WantStatus(t, "the daemon checks launch 2 for its new process",
		h.Serve(request), http.StatusOK)); !eligibility.Eligible {
		t.Fatalf("launch 2 is not eligible: %+v", eligibility)
	}
	read := apitest.DecodeBody[report.SavedTaskText](t, apitest.WantStatus(t, "the new worker reads its task text",
		h.Call(t, http.MethodPost, heldLaunchPath(h.check, 2)+"/task-text", worker, nil), http.StatusOK))
	if read.Text != heldProductionCheckText {
		t.Fatalf("the new worker read %+v, want its saved task text", read)
	}
	apitest.WantStatus(t, "the daemon records launch 2's execution", h.Call(t, http.MethodPut, heldLaunchPath(h.check, 2)+"/execution", h.Daemon,
		map[string]any{"team_run": h.Team, "binding_id": h.relaunchBinding, "execution_model": heldProductionCheckModel}), http.StatusOK)
	return worker
}

// requireNoRelaunch retires launch 1 of attempt as the daemon's relaunch does first, then shows that
// launch 2 is refused at the slot's current readiness revision, that no slot offers the attempt a
// launch, and that no launch 2 exists.
func (h *heldProductionCheck) requireNoRelaunch(t *testing.T, attempt, retireQuery string) {
	t.Helper()
	key := apitest.TaskAttemptIn(t, h.Workflow(t), attempt).TaskKey
	h.retire(t, attempt, 1, retireQuery)
	var revision int64
	if err := h.Database.Pool.QueryRow(t.Context(), `select readiness_revision from workflow_task_slots where issue_key = $1 and task_key = $2`,
		h.Issue.Key, key).Scan(&revision); err != nil {
		t.Fatalf("read the readiness revision of %s: %v", key, err)
	}
	response := h.confirmSecond(t, attempt, uuid.NewString(), revision, nil)
	if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != "RUN_REPORT_CONFLICT" {
		t.Fatalf("launch 2 of %s answered %d %s, want 409 RUN_REPORT_CONFLICT", attempt, response.Code, response.Body.String())
	}
	after := h.Workflow(t)
	for _, slot := range after.Tasks {
		if slot.Key == key && slot.LaunchReady {
			t.Fatalf("the slot offers a launch after the refusal: %+v", slot)
		}
	}
	for _, launch := range apitest.TaskAttemptIn(t, after, attempt).Launches {
		if launch.Number != 1 {
			t.Fatalf("the refused relaunch left launch %+v", launch)
		}
	}
}
