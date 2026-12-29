package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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
		decision                report.TaskDecision
		passStands              bool
	}{
		{verdict: "pass", externalReview: "changes_requested", decision: report.TaskPass, passStands: true},
		{verdict: "fail", externalReview: "approved", decision: report.TaskFail},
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
			assertRankRouteRefusal(t, f.submit(t, attempt, binding, reviewer, factsAt(lifecycleNextHead)),
				http.StatusBadRequest, "RUN_REPORT_INPUT")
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
			if review.Definition.Role != "reviewer" || review.Decision != tc.decision || review.PassStands != tc.passStands || review.Report == nil ||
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

func TestTaskReviewerReportRequiresNamedFailedInputs(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}})
	implementer := f.worker(t, "session-implementer")
	left := f.take(t, "left", f.team)
	f.reportFor(t, left, f.confirmRevision(t, left, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Left input", Commit: taskWorkflowHead, Body: "{}"})
	right := f.take(t, "right", f.team)
	f.reportFor(t, right, f.confirmRevision(t, right, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Right input", Commit: taskWorkflowHead, Body: "{}"})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	binding := f.confirmRevision(t, review, reviewer, taskWorkflowHead)

	before := f.workflow(t)
	attempt := taskAttemptIn(t, before, review)
	launch := attempt.LatestLaunch()
	if launch == nil || launch.Placement == nil || launch.Placement.PullRequest != 0 || launch.Placement.Revision != taskWorkflowHead {
		t.Fatalf("the reviewer was not bound to the two contributions at revision %s: %+v", taskWorkflowHead, launch)
	}
	if !attempt.Current || attempt.Report != nil || len(attempt.Inputs) != 2 ||
		!slices.Contains(attempt.Inputs, workflowstore.AttemptInput{Attempt: left, Attests: true}) ||
		!slices.Contains(attempt.Inputs, workflowstore.AttemptInput{Attempt: right, Attests: true}) ||
		!taskAttemptIn(t, before, left).PassStands || !taskAttemptIn(t, before, right).PassStands {
		t.Fatalf("fixture needs an undecided review attesting both passing inputs: %+v", before)
	}

	facts := report.Facts{Summary: "The left contribution needs work", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"}
	refusal := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, wantStatus(t, "refuse the failed review without named inputs",
		f.submit(t, review, binding, reviewer, facts), http.StatusBadRequest))
	if refusal.Code != "RUN_REPORT_INPUT" || refusal.Error != "the failing task must name the attested tasks it failed" {
		t.Fatalf("unexpected refusal: %+v", refusal)
	}
	badTarget := facts
	badTarget.FailedTasks = []string{"review"}
	requireRefused(t, f.submit(t, review, binding, reviewer, badTarget), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if after := f.workflow(t); !reflect.DeepEqual(after.TaskWorkflow, before.TaskWorkflow) {
		t.Fatalf("the refused report changed the task workflow: before %+v, after %+v", before.TaskWorkflow, after.TaskWorkflow)
	}
	reportStored := func() bool {
		t.Helper()
		var stored bool
		if err := f.database.Pool.QueryRow(t.Context(), `select exists (
			select 1 from workflow_run_reports where issue_key = $1 and run_id = $2::uuid
		)`, f.issue.Key, review).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	if reportStored() {
		t.Fatal("the refused report was persisted")
	}

	facts.FailedTasks = []string{"left"}
	receipt := f.reportFor(t, review, binding, reviewer, facts)
	if !reportStored() {
		t.Fatalf("the accepted report %s was not persisted", receipt.ID)
	}
	after := f.workflow(t)
	next := taskAttemptIn(t, after, taskSlotIn(t, after, "left").Attempt)
	if next.Previous != left || !slices.Equal(next.Findings, []string{receipt.ID}) ||
		taskSlotIn(t, after, "right").Attempt != right || !taskAttemptIn(t, after, right).PassStands {
		t.Fatalf("the named failure did not reopen only the left input with report %s: %+v", receipt.ID, after)
	}
}

func TestAssignedReviewerReportKeepsItsLaunchSubject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replace bool
		retire  bool
	}{
		{name: "head_moved"},
		{name: "pull_replaced", replace: true},
		{name: "retired_after_replacement", replace: true, retire: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const repo, original, replacement, branch = settlementRepo, 73, 74, "deps/x"
			f := taskSettlementFixture{taskWorkflowRig: newTaskWorkflowRig(t), team: uuid.NewString()}
			f.serveRepositoryRead(repo)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			serveOriginalPull(t, f.taskWorkflowRig, http.StatusOK, repo)
			f.setPlan(t, map[string]any{"id": "review", "role": "reviewer", "pull_request": original})

			attempt := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-assigned-reviewer")
			path := "/runs/" + attempt
			binding := report.Binding{
				TeamRun: f.team, Session: reviewer.Token, BindingID: uuid.NewString(),
				Revision: taskWorkflowHead, ReadinessRevision: f.launchRevision(t, attempt),
			}
			confirmation := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the assigned review",
				f.call(t, http.MethodPut, path+"/launches/1"+durableReportBind, f.daemon, binding), http.StatusOK))
			repoID, pullID := testPullIDs(repo, original)
			placement := confirmation.Placement
			if placement == nil || placement.Repository != repo || placement.PullRequest != original ||
				placement.Revision != taskWorkflowHead || placement.RepositoryID != repoID || placement.PullID != pullID ||
				confirmation.PrecedingReview != nil {
				t.Fatalf("first review confirmed placement %+v with preceding report %+v, want %s#%d at %s and no preceding report",
					placement, confirmation.PrecedingReview, repo, original, taskWorkflowHead)
			}

			observe := func(number int, head, state string) {
				t.Helper()
				writeHead(t, f.database, repo, number, head, state, f.issue.Key)
				verifyFixturePullRepository(t, f.database, repo, number)
				seedExec(t, f.database, "attribute the observed pull on the original branch", `
					update pull_request_heads set head_ref = $3, attribution_complete = true
					where repo = $1 and number = $2`, repo, number, branch)
				got, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, repo, number)
				if err != nil || got.Head != head || got.State != state || got.Branch != branch || got.Issue != f.issue.Key || !got.AttributionComplete {
					t.Fatalf("observation of %s#%d = %+v, error %v, want %s at %s on %s", repo, number, got, err, state, head, branch)
				}
			}
			if tc.replace {
				observe(original, taskWorkflowHead, "closed")
				observe(replacement, lifecycleNextHead, "open")
			} else {
				observe(original, lifecycleNextHead, "open")
			}

			facts := report.Facts{Summary: "Reviewed the assigned revision", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
			wrong := facts
			wrong.Commit = lifecycleNextHead
			assertRankRouteRefusal(t, f.submit(t, attempt, binding.BindingID, reviewer, wrong), http.StatusBadRequest, "RUN_REPORT_INPUT")
			submissionStatus, storedStatus, applicationStatus := report.Accepted, report.Applied, http.StatusOK
			if tc.retire {
				wantStatus(t, "retire the original reviewer before it reports",
					f.call(t, http.MethodDelete, path+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
				facts.Verdict = "fail"
				submissionStatus, storedStatus, applicationStatus = report.Historical, report.Historical, http.StatusConflict
			}

			receipt := decodeBody[report.Receipt](t, wantStatus(t, "keep the review of the original revision",
				f.submit(t, attempt, binding.BindingID, reviewer, facts), http.StatusOK))
			if receipt.ID == "" || receipt.Status != submissionStatus || !receipt.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) ||
				!receipt.Facts.SameAs(facts) {
				t.Fatalf("submission returned %+v, want %s receipt for the original reviewer at %s", receipt, submissionStatus, taskWorkflowHead)
			}
			wantStatus(t, "apply the review receipt only if accepted",
				f.call(t, http.MethodPut, path+"/report-applications/"+receipt.ID, f.daemon, nil), applicationStatus)
			stored := decodeBody[report.Receipt](t, wantStatus(t, "read the exact review receipt",
				f.call(t, http.MethodGet, path+"/reports/"+receipt.ID, reviewer, nil), http.StatusOK))
			if stored.ID != receipt.ID || stored.Status != storedStatus || !stored.ForLaunch(f.issue.Key, attempt, 1, reviewer.Token) ||
				!stored.Facts.SameAs(facts) {
				t.Fatalf("stored review = %+v, want %s receipt %s at %s", stored, storedStatus, receipt.ID, taskWorkflowHead)
			}

			workflow := f.workflow(t)
			review := taskAttemptIn(t, workflow, attempt)
			if launch := review.LatestLaunch(); launch == nil || launch.Number != 1 || launch.Retired != tc.retire ||
				launch.Placement == nil || *launch.Placement != *placement {
				t.Fatalf("review launch changed after the pull moved: %+v, want the original placement %+v", launch, placement)
			}
			if review.PassStands || len(workflow.FailureRounds) != 0 || len(workflow.Defects) != 0 {
				t.Fatalf("the review of %s changed current work: attempt=%+v rounds=%+v defects=%+v",
					taskWorkflowHead, review, workflow.FailureRounds, workflow.Defects)
			}
			if tc.retire {
				if review.Report != nil || review.Decision != "" {
					t.Fatalf("historical receipt %s entered the current workflow: %+v", receipt.ID, review)
				}
				return
			}
			if review.Report == nil || review.Report.ID != receipt.ID || review.Decision != report.TaskWaiting {
				t.Fatalf("current review = %+v, want receipt %s waiting on the reviewed subject", review, receipt.ID)
			}
			if checks := review.ReviewChecks; len(checks) != 1 || checks[0].Repository != repo ||
				checks[0].Number != original || checks[0].Head != taskWorkflowHead || checks[0].Reason != "pull_not_current" {
				t.Fatalf("review checks = %+v, want %s#%d at %s to show that the reviewed subject is no longer current",
					checks, repo, original, taskWorkflowHead)
			}
			var storedRepoID, storedPullID int64
			err := f.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
				from workflow_run_reports where issue_key = $1 and id = $2`, f.issue.Key, receipt.ID).Scan(&storedRepoID, &storedPullID)
			if err != nil || storedRepoID != repoID || storedPullID != pullID {
				t.Fatalf("receipt %s bound GitHub IDs (%d, %d), error %v, want the original (%d, %d)",
					receipt.ID, storedRepoID, storedPullID, err, repoID, pullID)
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
			// A current checker that names another commit is an input error (taskReportDecision).
			requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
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

func TestOrdinaryReviewerStillRequiresItsCommitWithACustomType(t *testing.T) {
	t.Parallel()
	attempt := &workflowstore.TaskAttempt{
		TaskKey:    "audit",
		Definition: report.AttemptPlanTask{Role: "reviewer", Type: "production"},
	}
	placement := &report.Placement{Revision: taskWorkflowHead}
	_, _, _, err := taskReportDecision(&workflowstore.TaskWorkflow{}, attempt, placement, report.Facts{Verdict: "pass"}, true, true)
	if err == nil || !strings.Contains(err.Error(), "a review task requires the commit it reviewed") {
		t.Fatalf("ordinary reviewer report without its commit: %v", err)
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
	requireImportedTaskReportReplay(t, rig, binding, worker, old)
	workflow := rig.snapshot(t)
	if len(workflow.Attempts) != 1 || workflow.Attempts[0].Decision != "pass" || workflow.Attempts[0].Report == nil ||
		workflow.Attempts[0].Report.ID != old.ID {
		t.Fatalf("attempts = %+v, want the imported pass from receipt %s", workflow.Attempts, old.ID)
	}
}

func requireImportedTaskReportReplay(t *testing.T, rig taskWorkflowRig, binding string, worker tourCaller, old report.Receipt) {
	t.Helper()
	key := uuid.NewString()
	submission := report.Submission{Launch: old.Launch, BindingID: binding, Facts: old.Facts}
	send := func() *httptest.ResponseRecorder {
		return rig.serve(rig.reportRequest(t, old.Run, worker, submission, key))
	}
	first := wantStatus(t, "acknowledge the imported report on its original launch", send(), http.StatusOK)
	receipt := decodeBody[report.Receipt](t, first)
	if receipt.ID != old.ID || receipt.Status != report.Accepted || !receipt.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!receipt.Facts.SameAs(old.Facts) {
		t.Fatalf("submission receipt = %+v, want acceptance of the imported report %+v", receipt, old)
	}
	replay := wantStatus(t, "retry the same keyed acknowledgement", send(), http.StatusOK)
	if !replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay = %s, want the first acceptance %s", replay.Body, first.Body)
	}
	current := decodeBody[report.Receipt](t, wantStatus(t, "read the imported receipt's current disposition",
		rig.call(t, http.MethodGet, "/runs/"+old.Run+"/reports/"+old.ID, worker, nil), http.StatusOK))
	if current.ID != old.ID || current.Status != old.Status || !current.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) ||
		!current.Facts.SameAs(old.Facts) {
		t.Fatalf("current receipt = %+v, want the imported receipt %+v", current, old)
	}
}

func TestImportedSideReviewFinishesWithoutDecidingEitherPull(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo, sideHead = "acme/widgets", "2222222222222222222222222222222222222222"
	worker, sideWorker := rig.worker(t, "session-retained-reviewer"), rig.worker(t, "session-side-reviewer")
	importID, planID, attempt, binding, sideAttempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	placement := func(pull int, head string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: "default/review", Repository: repo, PullRequest: pull, Revision: head}
	}
	body := map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "review", "role": "reviewer"}, {"id": "side", "role": "reviewer"},
		}},
		"attempts": []map[string]any{
			{"id": attempt, "task": "review", "team_run": uuid.NewString(), "current": true, "legacy_task": "default", "legacy_place": 4,
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding, "placement": placement(42, taskWorkflowHead)}}},
			{"id": sideAttempt, "task": "side", "team_run": uuid.NewString(), "current": true,
				"launches": []map[string]any{{"number": 1, "session": sideWorker.Token, "binding_id": uuid.NewString(), "placement": placement(77, sideHead)}}},
		},
	}
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, body), importID, planID, 1)
	facts := report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: sideHead,
		Body:        `{"head":"2222222222222222222222222222222222222222","review":"Reviewed #77."}`,
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: 77}}
	wantStatus(t, "a worker cannot attach a side review to the original launch", rig.submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
	submit := func(key string) *report.Receipt {
		response := rig.serve(rig.reportRequest(t, attempt, rig.daemon,
			report.Submission{Launch: 1, BindingID: binding, Session: worker.Token, Facts: facts}, key))
		receipt := decodeBody[report.Receipt](t, wantStatus(t, "retain the original review at its assigned pull", response, http.StatusOK))
		if !receipt.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) || receipt.Status != report.Historical || !receipt.Facts.SameAs(facts) {
			t.Fatalf("side review receipt = %+v, want the original launch and historical work on #77", receipt)
		}
		return &receipt
	}
	key := uuid.NewString()
	first := submit(key)
	for _, retryKey := range []string{key, uuid.NewString()} {
		if replay := submit(retryKey); first.ID != replay.ID {
			t.Fatalf("review report ids = %s and %s, want one original receipt", first.ID, replay.ID)
		}
	}
	var retired bool
	var reports int
	if err := rig.database.Pool.QueryRow(t.Context(), `select retired,
		(select count(*) from workflow_run_reports where issue_key=$1 and run_id=$2::uuid)
		from workflow_run_launches where issue_key=$1 and run_id=$2::uuid and launch=1`,
		rig.issue.Key, attempt).Scan(&retired, &reports); err != nil || !retired || reports != 1 {
		t.Fatalf("original reviewer launch retired=%t, reports=%d, error=%v", retired, reports, err)
	}
	for _, row := range rig.snapshot(t).Attempts {
		if (row.ID == attempt || row.ID == sideAttempt) && (row.Decision != "" || row.Report != nil) {
			t.Fatalf("the side report changed workflow decision for attempt %s: %+v", row.ID, row)
		}
	}
}
