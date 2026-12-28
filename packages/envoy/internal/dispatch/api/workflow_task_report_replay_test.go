package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTaskReportRetirementPreservesSubmissionIdentityAndDisposition(t *testing.T) {
	for _, disposition := range []string{report.Applied, report.Historical} {
		t.Run(disposition, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask())
			attempt := f.take(t, "join", f.team)
			worker := f.worker(t, "session-joiner")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			path := "/runs/" + attempt
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			facts := report.Facts{Summary: "Joined work", Commit: taskWorkflowHead, Verdict: "pass",
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull, RepositoryID: repositoryID, PullID: pullID}}
			if disposition == report.Historical {
				wantStatus(t, "retire the launch before its report arrives",
					f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
				wantStatus(t, "a late correction needs an actual returned predecessor",
					f.call(t, http.MethodPut, path+"/report", worker, map[string]any{
						"launch": 1, "binding_id": binding, "after_receipt": uuid.NewString(),
						"summary": facts.Summary, "commit": facts.Commit, "verdict": facts.Verdict, "pull_request": facts.PullRequest,
					}), http.StatusConflict)
			}
			original := decodeBody[report.Receipt](t, wantStatus(t, "submit the original report",
				f.submit(t, attempt, binding, worker, facts), http.StatusOK))
			if original.ID == "" || !reflect.DeepEqual(facts, original.Facts) {
				t.Fatalf("original receipt did not retain its exact report facts: %+v", original)
			}
			if disposition == report.Applied {
				wantStatus(t, "apply the accepted receipt", f.call(t, http.MethodPut,
					path+"/report-applications/"+original.ID, f.daemon, nil), http.StatusOK)
				wantStatus(t, "retire the launch with its applied report",
					f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
			}
			repeated := decodeBody[report.Receipt](t, wantStatus(t, "retry the same submission after retirement",
				f.submit(t, attempt, binding, worker, facts), http.StatusOK))
			if repeated.ID != original.ID || repeated.Status != disposition || !reflect.DeepEqual(facts, repeated.Facts) {
				t.Fatalf("retry returned %+v, want receipt %s in state %s with its exact facts", repeated, original.ID, disposition)
			}
			changed := facts
			changed.PullRequest = &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull + 1}
			wantStatus(t, "the same submission cannot change its result pull request",
				f.submit(t, attempt, binding, worker, changed), http.StatusConflict)
			wantStatus(t, "a correction cannot name a receipt that was never returned",
				f.call(t, http.MethodPut, path+"/report", worker, map[string]any{
					"launch": 1, "binding_id": binding, "after_receipt": original.ID,
					"summary": facts.Summary, "commit": facts.Commit, "verdict": facts.Verdict, "pull_request": facts.PullRequest,
				}), http.StatusConflict)
			var stored int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
				f.issue.Key, attempt).Scan(&stored); err != nil || stored != 1 {
				t.Fatalf("there are %d receipts after retries, want the original only: %v", stored, err)
			}
		})
	}
}

func TestTaskDowngradeCannotReturnAnAcceptedReceipt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	attempt := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	facts := report.Facts{Summary: "Joined work", Commit: taskWorkflowHead}
	accepted := f.reportFor(t, attempt, binding, worker, facts)
	path := "/runs/" + attempt + "/launches/1"
	requireRefused(t, f.call(t, http.MethodDelete, path+"?downgrade=true&obsolete_receipt="+accepted.ID, f.daemon, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	wantStatus(t, "retire without returning the receipt", f.call(t, http.MethodDelete, path+"?cancel=true", f.daemon, nil), http.StatusOK)
	requireRefused(t, f.call(t, http.MethodDelete, path+"?downgrade=true", f.daemon, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	replayed := decodeBody[report.Receipt](t, wantStatus(t, "replay sees the original accepted receipt",
		f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if replayed.ID != accepted.ID || replayed.Status != "accepted" {
		t.Fatalf("downgrade changed the task receipt: %+v", replayed)
	}
}

func TestHistoricalTaskHandoffRefusesAskBlocks(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-old-worker")
	binding := rig.confirm(t, attempt, team, worker)
	facts := report.Facts{Summary: "Finished before stop", Commit: taskWorkflowHead}
	blocked := facts
	blocked.Body = `{"proof":[":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"]}`
	requireRefused(t, rig.submit(t, attempt, binding, worker, blocked), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	wantStatus(t, "close the launch's task", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
	requireRefused(t, rig.submit(t, attempt, binding, worker, blocked), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	facts.Body = `{"summary":"No ask block"}`
	got := decodeBody[report.Receipt](t, wantStatus(t, "retain an allowed historical body", rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if got.Status != "historical" || got.Body != facts.Body {
		t.Fatalf("permitted late handoff was not retained exactly: %+v", got)
	}
}

func TestLatestTaskReceiptPrefersAcceptedEvidenceToNewerHistory(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	attempt := f.take(t, "join", f.team)
	first, second := f.worker(t, "session-first-worker"), f.worker(t, "session-second-worker")
	path := "/runs/" + attempt
	firstBinding := f.confirmAt(t, attempt, first, taskWorkflowHead)
	wantStatus(t, "retire the unreported first launch", f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
	secondBinding := uuid.NewString()
	wantStatus(t, "confirm another launch of the same attempt", f.call(t, http.MethodPut, path+"/launches/2", f.daemon, report.Binding{
		TeamRun: f.team, Session: second.Token, BindingID: secondBinding, ReadinessRevision: f.launchRevision(t, attempt),
	}), http.StatusOK)
	accepted := decodeBody[report.Receipt](t, wantStatus(t, "record live evidence", f.call(t, http.MethodPut, path+"/report", second,
		report.Submission{Launch: 2, BindingID: secondBinding, Facts: report.Facts{Summary: "Live evidence", Commit: taskWorkflowHead}}), http.StatusOK))
	history := decodeBody[report.Receipt](t, wantStatus(t, "retain older launch's late evidence", f.submit(t, attempt, firstBinding, first,
		report.Facts{Summary: "Late evidence", Commit: taskWorkflowHead}), http.StatusOK))
	latest := decodeBody[report.Receipt](t, wantStatus(t, "prefer standing evidence", f.call(t, http.MethodGet, path+"/report", f.daemon, nil), http.StatusOK))
	exact := decodeBody[report.Receipt](t, wantStatus(t, "address history by its own receipt", f.call(t, http.MethodGet, path+"/reports/"+history.ID, first, nil), http.StatusOK))
	if accepted.ID == "" || history.ID == "" || accepted.Status != "accepted" || history.Status != "historical" ||
		latest.ID != accepted.ID || latest.Launch != 2 || latest.Summary != "Live evidence" ||
		exact.ID != history.ID || exact.Launch != 1 || exact.Summary != "Late evidence" {
		t.Fatalf("receipt reads lost their distinct evidence: latest=%+v exact=%+v", latest, exact)
	}
}

func TestCurrentTaskCheckingByTypeOrAttestationRefusesWrongCommitAsInput(t *testing.T) {
	for _, task := range []map[string]any{
		{"id": "check", "role": "quality", "type": "reviewing"},
		{"id": "check", "role": "quality", "attests": []string{"join"}},
	} {
		f := newTaskSettlementFixture(t, joinedTask(), task)
		join := f.take(t, "join", f.team)
		f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
		attempt := f.take(t, "check", f.team)
		worker := f.worker(t, "session-checker")
		binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
		facts := report.Facts{Summary: "Checked the bound revision", Verdict: "pass", Commit: lifecycleNextHead}
		requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
		facts.Commit = taskWorkflowHead
		if receipt := f.reportFor(t, attempt, binding, worker, facts); receipt.Commit != taskWorkflowHead {
			t.Fatalf("the corrected verdict did not keep the bound revision: %+v", receipt)
		}
	}
}

func TestCurrentAcceptanceWrongCommitIsInputButLateWrongCommitIsStale(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "accept", "role": "acceptance"})
	worker := f.worker(t, "session-architect")
	publication := roleHolderPublication(f.issue, []issueRoleHolderSetEntry{{Role: "architect", Session: worker.Token}})
	wantStatus(t, "assign the architect as the proven daemon",
		f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon, publication.Body), http.StatusOK)
	attempt := f.take(t, "accept", f.team)
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	facts := report.Facts{Summary: "Accepted the bound revision", Verdict: "pass", Commit: lifecycleNextHead}
	requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	closeReportedTask(t, f, "accept", attempt)
	requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	facts.Commit = taskWorkflowHead
	history := decodeBody[report.Receipt](t, wantStatus(t, "keep exact late acceptance without granting a pass",
		f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if history.Status != "historical" || history.Commit != taskWorkflowHead {
		t.Fatalf("late acceptance was not retained as exact history: %+v", history)
	}
}
