package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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

func TestTaskReviewerReportsWhileImplementationResumes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict string
	}{
		{name: "with_verdict", verdict: "fail"},
		{name: "without_verdict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			original := f.take(t, "join", f.team)
			implementer := f.reportJoin(t, original, taskWorkflowHead, taskWorkflowHead)
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)

			payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","review_id":"6509632844","state":"changes_requested","author":"another-reviewer","commit_id":%q,"head_sha":%q,"submitted_at":%q}`,
				settlementRepo, settlementPull, taskWorkflowHead, taskWorkflowHead, time.Now().UTC().Format(time.RFC3339Nano))
			if wrote, err := delivery.RecordWindowEnvelope(t.Context(), f.database.Pool, []string{settlementRepo}, payload); err != nil || !wrote {
				t.Fatalf("record the GitHub request for changes: wrote=%t, %v", wrote, err)
			}
			afterReview := f.workflow(t)
			if got := taskAttemptIn(t, afterReview, review); !got.Current || got.Report != nil || taskSlotIn(t, afterReview, "join").Attempt != original {
				t.Fatalf("the GitHub review changed task custody before the Dispatch report: %+v", afterReview)
			}

			f.publishAt(t, taskWorkflowHead, nil, failedBuild())
			returned := f.workflow(t)
			if len(returned.CIFailures) != 1 || len(returned.FailureRounds) != 1 || !slices.Contains(returned.FailureRounds[0].Members, review) {
				t.Fatalf("the implementation fix did not leave the original review owed: %+v", returned)
			}
			fix := returned.CIFailures[0].Fix
			if fix == original || taskSlotIn(t, returned, "join").Attempt != fix {
				t.Fatalf("the implementation task did not move to its new attempt %s: %+v", fix, returned)
			}
			fixBinding := f.confirmAt(t, fix, implementer, taskWorkflowHead)
			facts := report.Facts{Summary: "Changes requested", Verdict: "fail", Commit: taskWorkflowHead,
				Body: fmt.Sprintf(`{"head":%q,"note":"The empty list is not covered."}`, taskWorkflowHead)}
			wantStatus(t, "the reviewer cannot report for the implementation launch",
				f.submit(t, fix, fixBinding, reviewer, facts), http.StatusForbidden)

			facts.Verdict = tc.verdict
			if tc.verdict == "" {
				result := wantStatus(t, "a reviewer report requires a verdict",
					f.submit(t, review, binding, reviewer, facts), http.StatusBadRequest)
				if body := result.Body.String(); !strings.Contains(body, "RUN_REPORT_INPUT") || !strings.Contains(body, "requires its verdict") {
					t.Fatalf("report without a verdict gave %s, want the reason it needs a verdict", body)
				}
			} else {
				receipt := f.reportFor(t, review, binding, reviewer, facts)
				if !receipt.ForLaunch(f.issue.Key, review, 1, reviewer.Token) || !receipt.Facts.SameAs(facts) || receipt.HandoffID == "" {
					t.Fatalf("report with a verdict lost the original review custody or facts: %+v", receipt)
				}
				recorded := taskAttemptIn(t, f.workflow(t), review)
				if recorded.Report == nil || recorded.Report.ID != receipt.ID || recorded.Decision != "fail" {
					t.Fatalf("review attempt = %+v, want the failed decision from receipt %s", recorded, receipt.ID)
				}
			}
			after := f.workflow(t)
			implementation := taskAttemptIn(t, after, fix)
			latest := implementation.LatestLaunch()
			launch, err := workflowstore.ReadRunLaunch(t.Context(), f.database.Pool, f.issue.Key, fix, 1)
			if err != nil {
				t.Fatalf("read the implementation worker's launch proof: %v", err)
			}
			if taskSlotIn(t, after, "join").Attempt != fix || implementation.Report != nil || implementation.Decision != "" ||
				latest == nil || latest.Number != launch.Number || launch.BindingID != fixBinding || launch.Session != implementer.Token || launch.Retired {
				t.Fatalf("the reviewer changed the active implementation attempt: %+v", implementation)
			}
			if tc.verdict == "" {
				if got := taskAttemptIn(t, after, review); got.Report != nil || got.Decision != "" {
					t.Fatalf("a report without a verdict changed the original review: %+v", got)
				}
			}
		})
	}
}

func TestImportedCheckoutMismatchCannotDecideTheRetainedReview(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const fencedNumber = 3
	old := rig.worker(t, "session-incompatible-reviewer")
	fresh := rig.worker(t, "session-compatible-reviewer")
	producer := rig.worker(t, "session-imported-implementer")
	importID, planID, team, work, review, fencedBinding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "implementation", "role": "implementer", "type": "implementation"},
			{"id": "review", "role": "reviewer", "type": "review", "attests": []string{"implementation"}},
		}},
		"attempts": []map[string]any{
			{"id": work, "task": "implementation", "team_run": team, "current": true, "decision": "pass",
				"launches": []map[string]any{{"number": 1, "session": producer.Token, "binding_id": uuid.NewString(),
					"placement": report.Placement{Workspace: "issue", PlaceKey: "default/implementation", Revision: taskWorkflowHead}}},
				"report": report.Receipt{ID: uuid.NewString(), Issue: rig.issue.Key, Run: work, Launch: 1, Session: producer.Token,
					Status: report.Applied, Facts: report.Facts{Summary: "Implemented", Commit: taskWorkflowHead}}},
			{"id": review, "task": "review", "team_run": team, "current": true,
				"inputs": []map[string]any{{"attempt": work, "attests": true}},
				"launches": []map[string]any{{"number": fencedNumber, "session": old.Token, "binding_id": fencedBinding,
					"retired": true, "result": report.CheckoutMismatch,
					"placement": report.Placement{Workspace: "issue", PlaceKey: "default/review", Revision: lifecycleNextHead}}}},
		},
	}
	receipt := decodeBody[workflowstore.TaskWorkflowImportReceipt](t, wantStatus(t, "import the exact fenced launch",
		rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), http.StatusOK))
	if receipt.ID != importID || receipt.Plan != planID {
		t.Fatalf("import receipt = %+v, want %s and %s", receipt, importID, planID)
	}
	readWorkflow := func() workflowstore.TaskWorkflow {
		t.Helper()
		return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the retained attempt and launches",
			rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	before := readWorkflow()
	placed := taskAttemptIn(t, before, review)
	oldLaunch := placed.LatestLaunch()
	if !placed.Current || !slices.Equal(placed.Inputs, []workflowstore.AttemptInput{{Attempt: work, Attests: true}}) || oldLaunch == nil ||
		!oldLaunch.Retired || oldLaunch.Placement == nil || oldLaunch.Placement.Revision != lifecycleNextHead {
		t.Fatalf("import lost the real fenced checkout or its retained graph: %+v", placed)
	}
	if oldLaunch.EndResult != report.CheckoutMismatch {
		t.Errorf("import stored launch result %q, want %q", oldLaunch.EndResult, report.CheckoutMismatch)
	}

	submit := func(worker tourCaller, number uint64, binding, head, verdict string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPut, "/runs/"+review+"/report", worker, report.Submission{
			Launch: number, BindingID: binding, Facts: report.Facts{Summary: "Review completed", Verdict: verdict, Commit: head, Body: "{}"},
		})
	}
	honest := submit(old, fencedNumber, fencedBinding, lifecycleNextHead, "fail")
	claimed := submit(old, fencedNumber, fencedBinding, taskWorkflowHead, "pass")
	if honest.Code != http.StatusConflict || claimed.Code != http.StatusConflict {
		t.Errorf("the fenced binding accepted an old-session report: actual B = %d %s, claimed A = %d %s",
			honest.Code, honest.Body, claimed.Code, claimed.Body)
	}
	after := readWorkflow()
	if got := taskAttemptIn(t, after, review); got.Report != nil || got.Decision != "" ||
		taskSlotIn(t, after, "implementation").Attempt != work || len(after.FailureRounds) != 0 || len(after.Defects) != 0 {
		t.Fatalf("the incompatible reviewer decided the retained graph: %+v", after)
	}

	binding := uuid.NewString()
	path := fmt.Sprintf("/runs/%s/launches/%d", review, fencedNumber+1)
	request := report.Binding{TeamRun: team, BindingID: binding, Session: old.Token, Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, review)}
	wantStatus(t, "the old session cannot bind the compatible checkout", rig.call(t, http.MethodPut, path, rig.daemon, request), http.StatusConflict)
	request.Session = fresh.Token
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "a fresh reviewer binds the actual retained input", rig.call(t, http.MethodPut, path, rig.daemon, request), http.StatusOK))
	if confirmed.Placement == nil || confirmed.Placement.Revision != taskWorkflowHead {
		t.Fatalf("replacement confirmation = %+v, want %s", confirmed, taskWorkflowHead)
	}
	wantStatus(t, "the old session cannot submit to the replacement binding",
		submit(old, fencedNumber+1, binding, taskWorkflowHead, "pass"), http.StatusForbidden)
	result := decodeBody[report.Receipt](t, wantStatus(t, "the fresh reviewer decides its compatible checkout",
		submit(fresh, fencedNumber+1, binding, taskWorkflowHead, "pass"), http.StatusOK))
	final := readWorkflow()
	if !result.ForLaunch(rig.issue.Key, review, fencedNumber+1, fresh.Token) || result.Status != report.Accepted ||
		taskAttemptIn(t, final, review).Decision != "pass" || taskSlotIn(t, final, "implementation").Attempt != work {
		t.Fatalf("the genuine replacement did not decide only its own review: receipt %+v, workflow %+v", result, final)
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
