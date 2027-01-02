//go:build testhooks

package legion_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTaskReportRetirementPreservesSubmissionIdentityAndDisposition(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{report.Applied, report.Historical} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
			attempt := f.Take(t, "join", f.Team)
			worker := f.Worker(t, "session-joiner")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			path := "/runs/" + attempt
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			facts := report.Facts{Summary: "Joined work", Commit: apitest.TaskWorkflowHead, Verdict: "pass",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID}}
			if disposition == report.Historical {
				apitest.WantStatus(t, "retire the launch before its report arrives",
					f.Call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
				apitest.WantStatus(t, "a late correction needs an actual returned predecessor",
					f.Serve(f.ReportRequest(t, attempt, worker, report.Submission{
						Launch: 1, BindingID: binding, AfterReceipt: uuid.NewString(), Facts: facts,
					}, uuid.NewString())), http.StatusConflict)
			}
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
			key := uuid.NewString()
			first := apitest.WantStatus(t, "submit the original report",
				f.Serve(f.ReportRequest(t, attempt, worker, submission, key)), http.StatusOK)
			original := apitest.DecodeBody[report.Receipt](t, first)
			if original.ID == "" || !reflect.DeepEqual(facts, original.Facts) {
				t.Fatalf("original receipt did not retain its exact report facts: %+v", original)
			}
			if disposition == report.Applied {
				apitest.WantStatus(t, "apply the accepted receipt", f.Call(t, http.MethodPut,
					path+"/report-applications/"+original.ID, f.Daemon, nil), http.StatusOK)
				apitest.WantStatus(t, "retire the launch with its applied report",
					f.Call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
			}
			replayedAnswer := apitest.WantStatus(t, "retry the identical keyed submission after retirement",
				f.Serve(f.ReportRequest(t, attempt, worker, submission, key)), http.StatusOK)
			if !apitest.Replayed(replayedAnswer) || replayedAnswer.Body.String() != first.Body.String() {
				t.Fatalf("keyed replay returned %s, want the original %s", replayedAnswer.Body.String(), first.Body.String())
			}
			freshKey := uuid.NewString()
			fresh := apitest.WantStatus(t, "repeat the same submission under a fresh key",
				f.Serve(f.ReportRequest(t, attempt, worker, submission, freshKey)), http.StatusOK)
			if fresh.Body.String() != first.Body.String() {
				t.Fatalf("repeat under a fresh key returned %s, want the original %s", fresh.Body.String(), first.Body.String())
			}
			expired, err := f.Database.Pool.Exec(t.Context(), `
				update request_keys set created_at = now() - interval '25 hours'
				where idempotency_key in ($1, $2)
			`, key, freshKey)
			if err != nil || expired.RowsAffected() != 2 {
				t.Fatalf("expire the task report's original and fresh keys: %v (%d rows)", err, expired.RowsAffected())
			}
			if err := platform.SweepRequestKeysForTest(t.Context(), f.Database.Pool); err != nil {
				t.Fatalf("sweep the task report's expired keys: %v", err)
			}
			if got := apitest.CountRows(t, f.Database, `select count(*) from request_keys where idempotency_key in ($1, $2)`, key, freshKey); got != 0 {
				t.Fatalf("ordinary sweep left %d task report request keys, want 0", got)
			}
			for _, retryKey := range []string{key, freshKey} {
				answer := apitest.WantStatus(t, "retry the task report after its key was swept",
					f.Serve(f.ReportRequest(t, attempt, worker, submission, retryKey)), http.StatusOK)
				if !apitest.Replayed(answer) || answer.Body.String() != first.Body.String() {
					t.Fatalf("swept task report replay returned %s, replayed %t, want %s",
						answer.Body.String(), apitest.Replayed(answer), first.Body.String())
				}
			}
			exact := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the exact receipt's current disposition",
				f.Call(t, http.MethodGet, path+"/reports/"+original.ID, worker, nil), http.StatusOK))
			if exact.ID != original.ID || exact.Status != disposition || !reflect.DeepEqual(facts, exact.Facts) {
				t.Fatalf("exact read returned %+v, want receipt %s in state %s with its exact facts", exact, original.ID, disposition)
			}
			changed := facts
			changed.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull + 1}
			apitest.WantStatus(t, "the same submission cannot change its result pull request",
				f.Submit(t, attempt, binding, worker, changed), http.StatusConflict)
			apitest.WantStatus(t, "a correction cannot name a receipt that was never returned",
				f.Serve(f.ReportRequest(t, attempt, worker, report.Submission{
					Launch: 1, BindingID: binding, AfterReceipt: original.ID, Facts: facts,
				}, uuid.NewString())), http.StatusConflict)
			var stored int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
				f.Issue.Key, attempt).Scan(&stored); err != nil || stored != 1 {
				t.Fatalf("there are %d receipts after retries, want the original only: %v", stored, err)
			}
		})
	}
}

func TestLosingSameLaunchReportReturnsExactConflict(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-reporting-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	facts := report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	first := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the worker's report",
		rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if first.Status != report.Accepted || !first.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) {
		t.Fatalf("first report = %+v, want an accepted receipt for the bound launch", first)
	}

	facts.Summary = "Reported different work for the same launch"
	loser := report.Submission{Launch: 1, BindingID: binding, Session: worker.Token, Facts: facts}
	request := rig.ReportRequest(t, attempt, rig.Daemon, loser, uuid.NewString())
	refused := apitest.WantStatus(t, "refuse the daemon forwarding different facts for the same launch",
		rig.Serve(request), http.StatusConflict)

	// The launcher's runner.forward saves the daemon's reply verbatim, and report senders
	// match this conflict's code and exact error text to tell a lost correction from a refusal.
	type problem struct{ Code, Error string }
	want := problem{Code: "RUN_REPORT_CONFLICT", Error: "this submission already holds different report facts"}
	if got := apitest.DecodeBody[problem](t, refused); got != want {
		t.Fatalf("same-launch report conflict = %+v in %s, want %+v", got, refused.Body, want)
	}
}

func TestTaskDowngradeCannotReturnAnAcceptedReceipt(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
	attempt := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	facts := report.Facts{Summary: "Joined work", Commit: apitest.TaskWorkflowHead}
	accepted := f.ReportFor(t, attempt, binding, worker, facts)
	path := "/runs/" + attempt + "/launches/1"
	apitest.RequireRefused(t, f.Call(t, http.MethodDelete, path+"?downgrade=true&obsolete_receipt="+accepted.ID, f.Daemon, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "retire without returning the receipt", f.Call(t, http.MethodDelete, path+"?cancel=true", f.Daemon, nil), http.StatusOK)
	apitest.RequireRefused(t, f.Call(t, http.MethodDelete, path+"?downgrade=true", f.Daemon, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	replayed := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay sees the original accepted receipt",
		f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if replayed.ID != accepted.ID || replayed.Status != "accepted" {
		t.Fatalf("downgrade changed the task receipt: %+v", replayed)
	}
}

func TestHistoricalTaskHandoffRefusesAskBlocks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-old-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	facts := report.Facts{Summary: "Finished before stop", Commit: apitest.TaskWorkflowHead}
	blocked := facts
	blocked.Body = `{"proof":[":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"]}`
	apitest.RequireRefused(t, rig.Submit(t, attempt, binding, worker, blocked), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	apitest.WantStatus(t, "close the launch's task", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
		map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
	apitest.RequireRefused(t, rig.Submit(t, attempt, binding, worker, blocked), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	facts.Body = `{"summary":"No ask block"}`
	got := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain an allowed historical body", rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if got.Status != "historical" || got.Body != facts.Body {
		t.Fatalf("permitted late handoff was not retained exactly: %+v", got)
	}
}

func TestLatestTaskReceiptPrefersAcceptedEvidenceToNewerHistory(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
	attempt := f.Take(t, "join", f.Team)
	first, second := f.Worker(t, "session-first-worker"), f.Worker(t, "session-second-worker")
	path := "/runs/" + attempt
	firstBinding := f.ConfirmAt(t, attempt, first, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "retire the unreported first launch", f.Call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
	secondBinding := uuid.NewString()
	apitest.WantStatus(t, "confirm another launch of the same attempt", f.Call(t, http.MethodPut, path+"/launches/2"+apitest.DurableReportBind, f.Daemon, report.Binding{
		TeamRun: f.Team, Session: second.Token, BindingID: secondBinding, ReadinessRevision: f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record live evidence", f.Serve(f.ReportRequest(t, attempt, second,
		report.Submission{Launch: 2, BindingID: secondBinding, Facts: report.Facts{Summary: "Live evidence", Commit: apitest.TaskWorkflowHead}}, uuid.NewString())), http.StatusOK))
	history := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain older launch's late evidence", f.Submit(t, attempt, firstBinding, first,
		report.Facts{Summary: "Late evidence", Commit: apitest.TaskWorkflowHead}), http.StatusOK))
	latest := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "prefer standing evidence", f.Call(t, http.MethodGet, path+"/report", f.Daemon, nil), http.StatusOK))
	exact := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "address history by its own receipt", f.Call(t, http.MethodGet, path+"/reports/"+history.ID, first, nil), http.StatusOK))
	if accepted.ID == "" || history.ID == "" || accepted.Status != "accepted" || history.Status != "historical" ||
		latest.ID != accepted.ID || latest.Launch != 2 || latest.Summary != "Live evidence" ||
		exact.ID != history.ID || exact.Launch != 1 || exact.Summary != "Late evidence" {
		t.Fatalf("receipt reads lost their distinct evidence: latest=%+v exact=%+v", latest, exact)
	}
}

func TestCurrentTaskCheckingByTypeOrAttestationRefusesWrongCommitAsInput(t *testing.T) {
	t.Parallel()
	for _, task := range []map[string]any{
		{"id": "check", "role": "quality", "type": "reviewing"},
		{"id": "check", "role": "quality", "attests": []string{"join"}},
	} {
		f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), task)
		join := f.Take(t, "join", f.Team)
		f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
		attempt := f.Take(t, "check", f.Team)
		worker := f.Worker(t, "session-checker")
		binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
		facts := report.Facts{Summary: "Checked the bound revision", Verdict: "pass", Commit: apitest.LifecycleNextHead}
		apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
		facts.Commit = apitest.TaskWorkflowHead
		if receipt := f.ReportFor(t, attempt, binding, worker, facts); receipt.Commit != apitest.TaskWorkflowHead {
			t.Fatalf("the corrected verdict did not keep the bound revision: %+v", receipt)
		}
	}
}

func TestCurrentAcceptanceWrongCommitIsInputButLateWrongCommitIsStale(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "accept", "role": "acceptance"})
	worker := f.Worker(t, "session-architect")
	publication := testserver.RoleHolderPublication(t, f.RouteTour, f.Issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: worker.Token}})
	apitest.WantStatus(t, "assign the architect as the proven daemon",
		f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon, publication.Body), http.StatusOK)
	attempt := f.Take(t, "accept", f.Team)
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	facts := report.Facts{Summary: "Accepted the bound revision", Verdict: "pass", Commit: apitest.LifecycleNextHead}
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	testserver.CloseReportedTask(t, f, "accept", attempt)
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	facts.Commit = apitest.TaskWorkflowHead
	history := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep exact late acceptance without granting a pass",
		f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
	if history.Status != "historical" || history.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("late acceptance was not retained as exact history: %+v", history)
	}
}

// A nested issue Q that runs its own architect holds its acceptance task for that architect alone:
// the architect of another issue, such as Q's parent, cannot launch Q's acceptance, and Q's own
// architect then launches it and its pass stands.
func TestAnAcceptanceTaskLaunchesOnlyUnderItsIssuesOwnArchitect(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "accept", "role": "acceptance"})
	own := f.Worker(t, "session-child-architect")
	parent := f.Worker(t, "session-parent-architect")
	publication := testserver.RoleHolderPublication(t, f.RouteTour, f.Issue, []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: own.Token}})
	apitest.WantStatus(t, "assign the issue's own architect as the proven daemon",
		f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon, publication.Body), http.StatusOK)
	attempt := f.Take(t, "accept", f.Team)

	refused, _ := f.LaunchAt(t, attempt, parent, apitest.TaskWorkflowHead)
	type refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if got := apitest.DecodeBody[refusal](t, refused); refused.Code != http.StatusForbidden ||
		got != (refusal{Code: "RUN_REPORT_FORBIDDEN", Error: "this task belongs to the issue's assigned architect"}) {
		t.Fatalf("the parent's architect launching the child's acceptance answered HTTP %d %+v, want 403 RUN_REPORT_FORBIDDEN naming the issue's assigned architect",
			refused.Code, got)
	}
	if launched := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); launched.Report != nil || launched.PassStands {
		t.Fatalf("the refused launch changed the acceptance attempt: %+v", launched)
	}

	binding := f.ConfirmAt(t, attempt, own, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "the issue's own architect reports its acceptance",
		f.Submit(t, attempt, binding, own, report.Facts{Summary: "Accepted the bound revision", Verdict: "pass", Commit: apitest.TaskWorkflowHead}),
		http.StatusOK)
	if accepted := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !accepted.PassStands || accepted.Report == nil || accepted.Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("the own architect's acceptance does not stand at the bound head: %+v", accepted)
	}
}
