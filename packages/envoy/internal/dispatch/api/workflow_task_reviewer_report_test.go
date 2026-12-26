package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskReviewerReportDecidesAtBoundHead(t *testing.T) {
	for _, tc := range []struct {
		verdict, externalReview string
		passStands              bool
	}{
		{verdict: "pass", externalReview: "changes_requested", passStands: true},
		{verdict: "fail", externalReview: "approved"},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			join := f.take(t, "join", f.team)
			joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			attempt := f.take(t, "review", f.team)
			f.requireLaunchReady(t, attempt, true)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, attempt, reviewer, taskWorkflowHead)

			requireUndecided := func(after string) {
				t.Helper()
				workflow := f.workflow(t)
				review := taskAttemptIn(t, workflow, attempt)
				if !review.Current || review.Decision != "" || review.Report != nil || review.PassStands || len(workflow.FailureRounds) != 0 ||
					taskSlotIn(t, workflow, "join").Attempt != join {
					t.Fatalf("%s settled the reviewer or returned its input: %+v", after, workflow)
				}
			}
			for _, github := range []struct {
				state, author string
				written       bool
			}{
				{state: "commented", author: "review-app[bot]"},
				{state: tc.externalReview, author: "another-reviewer", written: true},
			} {
				payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"1","state":%q,"author":%q,"commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
					settlementRepo, settlementPull, github.state, github.author, taskWorkflowHead, taskWorkflowHead, time.Now().UTC().Format(time.RFC3339Nano))
				if wrote, err := delivery.RecordWindowEnvelope(t.Context(), f.database.Pool, []string{settlementRepo}, payload); err != nil || wrote != github.written {
					t.Fatalf("GitHub %s recorded = %t, want %t: %v", github.state, wrote, github.written, err)
				}
				requireUndecided("GitHub " + github.state)
			}

			factsAt := func(head string) report.Facts {
				return report.Facts{Summary: "Review complete", Verdict: tc.verdict, Commit: head,
					Body: fmt.Sprintf(`{"head":%q,"note":"Reviewed the joined work."}`, head)}
			}
			wantStatus(t, "refuse the reviewer report for a different head",
				f.submit(t, attempt, binding, reviewer, factsAt(lifecycleNextHead)), http.StatusConflict)
			facts := factsAt(taskWorkflowHead)
			withoutCommit := facts
			withoutCommit.Commit = ""
			wantStatus(t, "refuse a new reviewer verdict without its reviewed commit",
				f.submit(t, attempt, binding, reviewer, withoutCommit), http.StatusBadRequest)
			wantStatus(t, "refuse the joiner's report for the reviewer's launch", f.submit(t, attempt, binding, joiner, facts), http.StatusForbidden)
			for _, verdict := range []string{"", "pending"} {
				bad := facts
				bad.Verdict = verdict
				wantStatus(t, fmt.Sprintf("refuse reviewer verdict %q", verdict), f.submit(t, attempt, binding, reviewer, bad), http.StatusBadRequest)
			}
			requireUndecided("refused reports")

			receipt := f.reportFor(t, attempt, binding, reviewer, facts)
			if !receipt.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) || receipt.HandoffID == "" {
				t.Fatalf("receipt = %+v, want a review handoff for the bound reviewer launch", receipt)
			}
			workflow := f.workflow(t)
			review := taskAttemptIn(t, workflow, attempt)
			if review.Definition.Role != "reviewer" || review.Decision != tc.verdict || review.PassStands != tc.passStands || review.Report == nil ||
				review.Report.ID != receipt.ID || review.Report.Commit != taskWorkflowHead || review.Report.Verdict != tc.verdict {
				t.Fatalf("review = %+v, want the bound %s decision at %s from receipt %s", review, tc.verdict, taskWorkflowHead, receipt.ID)
			}
			input := taskSlotIn(t, workflow, "join").Attempt
			if tc.passStands {
				if input != join {
					t.Fatalf("a pass replaced the input %s with %s", join, input)
				}
			} else if input == join || !slices.Equal(taskAttemptIn(t, workflow, input).Findings, []string{receipt.ID}) {
				t.Fatalf("a fail did not return the input with its review receipt %s: %+v", receipt.ID, workflow)
			}

			path := "/api/v1/issues/" + f.issue.Key + "/handoffs/review/latest"
			handoff := decodeBody[model.Handoff](t, wantStatus(t, "read the authored reviewer handoff",
				dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
			if handoff.ID != receipt.HandoffID || handoff.Phase != "review" || handoff.Author.Kind != "session" || handoff.Author.ID != reviewer.Token || handoff.Body != facts.Body {
				t.Fatalf("handoff = %+v, want the original note from %s on receipt %s", handoff, reviewer.Token, receipt.ID)
			}
		})
	}
}

func TestR44StoppedReviewerCannotSettleAfterResume(t *testing.T) {
	for _, tc := range []struct {
		name          string
		stopAndResume bool
	}{
		{name: "uninterrupted"},
		{name: "stopped_then_resumed", stopAndResume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			setStatus := func(status string) {
				t.Helper()
				issue := decodeBody[model.Issue](t, wantStatus(t, "set the team issue to "+status,
					dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue.Key,
						map[string]string{"status": status}, "alice"), http.StatusOK))
				if issue.Key != f.issue.Key || issue.Status != status {
					t.Fatalf("updated issue %s has status %q, want %s at %q", issue.Key, issue.Status, f.issue.Key, status)
				}
			}
			setStatus("todo")
			join := f.take(t, "join", f.team)
			f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			attempt := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, attempt, reviewer, taskWorkflowHead)
			launchPath := "/runs/" + attempt + "/launches/1?task=review"
			eligible := decodeBody[taskLaunchEligibility](t, wantStatus(t, "authorize the newly confirmed reviewer for first delivery",
				f.call(t, http.MethodGet, launchPath, reviewer, nil), http.StatusOK))
			if !eligible.Eligible {
				t.Fatalf("confirmed reviewer launch %s/1 was ineligible before any stop", attempt)
			}

			if tc.stopAndResume {
				setStatus("backlog")
				setStatus("todo")
				var transitions []bool
				if err := f.database.Pool.QueryRow(t.Context(), `
					select array(
						select e.stops_work from workflow_task_issue_lifecycle e
						join workflow_run_launches l on l.issue_key = e.issue_key
						where l.issue_key = $1 and l.run_id = $2 and l.launch = 1
							and e.id > l.team_lifecycle_event_id
						order by e.seq
					)`, f.issue.Key, attempt).Scan(&transitions); err != nil || !slices.Equal(transitions, []bool{true, false}) {
					t.Fatalf("team issue %s lifecycle after launch %s/1 = %v, want a stop followed by a resume: %v",
						f.issue.Key, attempt, transitions, err)
				}
			}

			who := decodeBody[whoamiAnswer](t, wantStatus(t, "authenticate the exact bound reviewer",
				peopleRequest(t, f.routeTour, http.MethodGet, "/api/v1/whoami", reviewer, nil), http.StatusOK))
			if who.Kind != "agent" || who.Session == nil || *who.Session != reviewer.Token {
				t.Fatalf("identity = %+v, want the original session %s", who, reviewer.Token)
			}
			workflow := f.workflow(t)
			review := taskAttemptIn(t, workflow, attempt)
			slot := taskSlotIn(t, workflow, "review")
			launch := review.LatestLaunch()
			if !workflow.Open || slot.Attempt != attempt || !slot.LaunchReady || slot.ClosedAt != nil || slot.Cancelled ||
				!review.Current || review.Decision != "" || review.Report != nil || review.PassStands ||
				launch == nil || launch.Number != 1 || launch.Session != reviewer.Token || launch.Retired || launch.EndedAt != nil ||
				launch.Placement == nil || launch.Placement.Revision != taskWorkflowHead {
				t.Fatalf("want the same current, undecided reviewer launch at %s: open=%t slot=%+v review=%+v",
					taskWorkflowHead, workflow.Open, slot, review)
			}

			facts := report.Facts{Summary: "Review pass", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
			if !tc.stopAndResume {
				receipt := f.reportFor(t, attempt, binding, reviewer, facts)
				review := taskAttemptIn(t, f.workflow(t), attempt)
				if !receipt.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) || review.Decision != "pass" ||
					review.Report == nil || review.Report.ID != receipt.ID || !review.PassStands {
					t.Fatalf("uninterrupted review = %+v, want a standing pass from the confirmed launch: %+v", review, receipt)
				}
				return
			}

			wantStatus(t, "refuse first delivery to the stopped launch after resume",
				f.call(t, http.MethodGet, launchPath, reviewer, nil), http.StatusConflict)
			response := f.submit(t, attempt, binding, reviewer, facts)
			if response.Code != http.StatusConflict {
				t.Errorf("stopped reviewer report returned %d, want %d: %s", response.Code, http.StatusConflict, response.Body.String())
			}
			review = taskAttemptIn(t, f.workflow(t), attempt)
			if review.Decision != "" || review.Report != nil || review.PassStands {
				t.Errorf("stopped reviewer changed the current decision: %+v", review)
			}
		})
	}
}

func TestTaskPlanReviewReportRequiresItsBoundCommit(t *testing.T) {
	for _, roleType := range []string{"review", "reviewing"} {
		t.Run(roleType, func(t *testing.T) {
			f := newTaskSettlementFixture(t, map[string]any{"id": "audit", "role": "auditor", "type": roleType})
			attempt := f.take(t, "audit", f.team)
			f.requireLaunchReady(t, attempt, true)
			worker := f.worker(t, "session-auditor")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)

			facts := report.Facts{Summary: "Audited the checked revision", Verdict: "pass"}
			wantStatus(t, "refuse a configured reviewer's report without the reviewed commit",
				f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
			facts.Commit = lifecycleNextHead
			wantStatus(t, "refuse a configured reviewer's report for a different head",
				f.submit(t, attempt, binding, worker, facts), http.StatusConflict)
			facts.Commit = taskWorkflowHead
			receipt := f.reportFor(t, attempt, binding, worker, facts)
			audit := taskAttemptIn(t, f.workflow(t), attempt)
			if audit.Definition.Role != "auditor" || audit.Definition.Type != roleType || audit.Decision != "pass" ||
				audit.Report == nil || audit.Report.ID != receipt.ID || audit.Report.Commit != taskWorkflowHead {
				t.Fatalf("audit = %+v, want the configured reviewer's pass at %s from receipt %s", audit, taskWorkflowHead, receipt.ID)
			}
		})
	}
}

func TestTaskReviewerReportReplaysImportedReceiptWithoutCommit(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	worker := rig.worker(t, "session-imported-reviewer")
	importID, planID, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	facts := report.Facts{Summary: "Previously accepted review", Verdict: "pass"}
	old := report.Receipt{ID: uuid.NewString(), Issue: rig.issue.Key, Run: attempt, Launch: 1,
		Session: worker.Token, Status: report.Applied, Facts: facts}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "review", "role": "reviewer"}}},
		"attempts": []map[string]any{{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true,
			"report": old, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"placement": report.Placement{Workspace: "issue", PlaceKey: "default/review", Revision: taskWorkflowHead}}}}},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	replayed := decodeBody[report.Receipt](t, wantStatus(t, "retry the previously accepted review without adding a commit",
		rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
	workflow := rig.snapshot(t)
	if replayed.ID != old.ID || replayed.Status != old.Status || replayed.Commit != "" ||
		len(workflow.Attempts) != 1 || workflow.Attempts[0].Decision != "pass" || workflow.Attempts[0].Report == nil ||
		workflow.Attempts[0].Report.ID != old.ID {
		t.Fatalf("retry = %+v, attempts = %+v, want original applied receipt %s without a commit", replayed, workflow.Attempts, old.ID)
	}
}
