//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestExternallyMergedWorkClosesWithItsApprovedChecks(t *testing.T) {
	const (
		smoke       = "external-smoke"
		integration = "external-integration"
		afterMerge  = `when="after_merge"`
	)
	for _, tc := range []struct {
		name          string
		withholdCheck bool
		removeReview  string
	}{
		{name: "without_reviewer"},
		{name: "approved_check_missing_at_merge_commit", withholdCheck: true},
		{name: "review_withdrawn_before_merge", removeReview: "before"},
		{name: "review_retired_after_merge", removeReview: "after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := apitest.CloseTask("work", map[string]any{"merges": true})
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			tasks := []map[string]any{work}
			if tc.removeReview != "" {
				tasks = append(tasks, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			}
			rig.SetPlan(t, tasks...)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			repoID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			pull := delivery.PullRequestHead{
				Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main",
				PullRepositoryID: repoID, PullRequestID: pullID, VerifiedHeadRepository: apitest.SettlementRepo,
				State: "open", IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
				Title: f.Issue.Key + ": deliver the work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, apitest.SettlementPull),
			}
			observe := func() {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, pull); err != nil {
					t.Fatalf("observe %s#%d as %s: %v", pull.Repo, pull.Number, pull.State, err)
				}
			}
			openAt := testserver.DatabaseNow(t, f.Database.Pool)
			pull.EventAt, pull.CheckedAt = &openAt, &openAt
			observe()
			attempt := f.Take(t, "work", f.Team)
			implementer := f.Worker(t, "session-implementer")
			workReceipt := f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, implementer, apitest.TaskWorkflowHead), implementer,
				report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			workEvent := readExternalCloseEvent(t, f, report.Event, "receipt", workReceipt.ID, 0)

			var checked, reviewReceipt string
			var reviewEvent, cancelEvent externalCloseEvent
			assertReview := func(snapshot workflowstore.TaskWorkflow, standing bool) {
				t.Helper()
				review := apitest.TaskAttemptIn(t, snapshot, checked)
				reviewSlot := apitest.TaskSlotIn(t, snapshot, "review")
				workKey := apitest.TaskSlotIn(t, snapshot, "work").Key
				if review.Report == nil || review.Report.ID != reviewReceipt || review.Report.Commit != apitest.TaskWorkflowHead ||
					!slices.Contains(review.Inputs, workflowstore.AttemptInput{Attempt: attempt, Attests: true}) ||
					review.PassStands != standing || slices.Contains(review.Independent, workKey) != standing ||
					reviewSlot.Cancelled == standing {
					t.Fatalf("review = %+v, slot = %+v, want receipt %s for work attempt %s with standing=%t",
						review, reviewSlot, reviewReceipt, attempt, standing)
				}
			}
			if tc.removeReview != "" {
				checked = f.Take(t, "review", f.Team)
				reviewer := f.Worker(t, "session-reviewer")
				reviewReceipt = f.ReportReview(t, checked, f.ConfirmAt(t, checked, reviewer, apitest.TaskWorkflowHead), reviewer, "pass").ID
				reviewEvent = readExternalCloseEvent(t, f, report.Event, "receipt", reviewReceipt, 0)
				workEvent.requireBefore(t, "work report", reviewEvent, "accepted review")
				assertReview(f.Workflow(t), true)
			}
			removeReview := func() {
				t.Helper()
				lastChange := readExternalCloseEvent(t, f, report.TaskChangedEvent, "task", "review", 0)
				released := testserver.CloseReportedTask(t, f, "review", checked)
				release := readExternalCloseEvent(t, f, report.TaskChangedEvent, "task", "review", lastChange.id)
				reviewEvent.requireBefore(t, "accepted review", release, "closed reviewer launch")
				assertReview(f.Workflow(t), true)

				plan := uuid.NewString()
				apitest.WantStatus(t, "select the plan that removes its reviewer", f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon,
					map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{work}}), http.StatusOK)
				cancelEvent = readExternalCloseEvent(t, f, model.PlanRecordedEventType, "id", plan, 0)
				release.requireBefore(t, "closed reviewer launch", cancelEvent, "selected plan that removes the review")
				cancelled := f.Workflow(t)
				assertReview(cancelled, false)
				slot := apitest.TaskSlotIn(t, cancelled, "review")
				if slot.ClosedAt == nil || !slot.ClosedAt.Equal(*released.ClosedAt) ||
					!reviewEvent.at.Before(*slot.ClosedAt) || !slot.ClosedAt.Before(cancelEvent.at) {
					t.Fatalf("review %s closed at %v, want between accepted review %v and cancellation %v",
						checked, slot.ClosedAt, reviewEvent.at, cancelEvent.at)
				}
			}

			apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
			close.ApproveVerification(t, apitest.CheckStatesBlock(smoke, afterMerge, "The service starts on the merged commit.")+"\n"+
				apitest.CheckStatesBlock(integration, afterMerge, "The request succeeds on the merged commit."))
			if tc.removeReview == "before" {
				removeReview()
			}

			mergedAt := testserver.DatabaseNow(t, f.Database.Pool)
			pull.State, pull.MergeCommitSHA = "merged", apitest.MergeCommit
			pull.MergedAt, pull.EventAt, pull.CheckedAt = &mergedAt, &mergedAt, &mergedAt
			observe()
			finalized, storedMergeAt := requireExternalCloseMerge(t, f, pull, attempt, workReceipt.ID)
			workEvent.requireBefore(t, "work report", finalized, "finalization")
			if !workEvent.at.Before(storedMergeAt) {
				t.Fatalf("work report at %v must precede the stored merge at %v", workEvent.at, storedMergeAt)
			}
			if checked == "" {
				if receipts := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1`, f.Issue.Key); receipts != 1 {
					t.Fatalf("the case without a reviewer has %d task receipts, want only the work receipt", receipts)
				}
			} else {
				reviewEvent.requireBefore(t, "accepted review", finalized, "finalization")
				if !reviewEvent.at.Before(storedMergeAt) {
					t.Fatalf("accepted review at %v must precede the stored merge at %v", reviewEvent.at, storedMergeAt)
				}
				assertReview(f.Workflow(t), tc.removeReview == "after")
			}

			repoPath := "/repos/" + apitest.SettlementRepo
			f.Github.Answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull), func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, apitest.AfterMergePull(f.Issue.Key, apitest.SettlementPull, apitest.TaskWorkflowHead, pull.HeadRef, "main", apitest.MergeCommit, mergedAt.Format(time.RFC3339Nano)))
			})
			f.Github.Answer(http.MethodGet, repoPath+"/compare/main..."+apitest.MergeCommit, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]string{"status": "identical"})
			})
			f.Github.Answer(http.MethodGet, repoPath+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": apitest.MergeCommit}})
			})
			for _, commit := range []string{apitest.TaskWorkflowHead, apitest.MergeCommit} {
				f.Github.Answer(http.MethodGet, repoPath+"/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{"sha": commit})
				})
			}
			for _, comparison := range []string{"main..." + apitest.TaskWorkflowHead, apitest.TaskWorkflowHead + "..." + apitest.MergeCommit} {
				f.Github.Answer(http.MethodGet, repoPath+"/compare/"+comparison, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{"status": "diverged"})
				})
			}
			testserver.RecordAfterMerge(t, f.Handler, f.Issue.Key, smoke, "tester", "pass", apitest.MergeCommit)
			integrationCommit := apitest.MergeCommit
			if tc.withholdCheck {
				integrationCommit = apitest.TaskWorkflowHead
			}
			testserver.RecordAfterMerge(t, f.Handler, f.Issue.Key, integration, "tester", "pass", integrationCommit)
			checksStand := func() {
				t.Helper()
				read := apitest.ReadAfterMerge(t, f.Handler, f.Issue.Key)
				if got := read[smoke].PassStands; got.Answer != model.PassStandsYes || got.Commit != apitest.MergeCommit {
					t.Fatalf("%s = %+v, want a standing pass at %s", smoke, got, apitest.MergeCommit)
				}
				if got := read[integration].PassStands; (got.Answer == model.PassStandsYes) == tc.withholdCheck ||
					!tc.withholdCheck && got.Commit != apitest.MergeCommit {
					t.Fatalf("%s = %+v, want a standing pass at %s only when supplied there (withheld=%t)", integration, got, apitest.MergeCommit, tc.withholdCheck)
				}
			}
			checksStand()
			switch tc.removeReview {
			case "before":
				cancelEvent.requireBefore(t, "review cancellation", finalized, "finalization")
				if !cancelEvent.at.Before(storedMergeAt) {
					t.Fatalf("review cancellation at %v must precede the stored merge at %v", cancelEvent.at, storedMergeAt)
				}
			case "after":
				removeReview()
				finalized.requireBefore(t, "finalization", cancelEvent, "review cancellation")
				checksStand()
			}

			request := uuid.NewString()
			revision := close.Revision(t)
			answer := close.Close(t, f.Daemon, request, revision)
			wantClosedEvents := 1
			if tc.withholdCheck {
				wantClosedEvents = 0
				testserver.WantCloseRefused(t, answer, apicode.CloseCheckPending, integration)
				state := close.CloseState(t, f.Daemon)
				if len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" ||
					!slices.Equal(state.Blockers[0].Keys, []string{integration}) {
					t.Fatalf("close blockers = %+v, want only CLOSE_CHECK_PENDING for %s", state.Blockers, integration)
				}
			} else {
				testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
				mark := close.ClosedMark(t)
				if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
					t.Fatalf("issue.closed mark = %+v, want verified close for %s", mark, request)
				}
			}
			if replay := close.Close(t, f.Daemon, request, revision); !sameCloseRecord(replay, answer) {
				t.Fatalf("close replay = %d %s, want %d %s", replay.Code, replay.Body, answer.Code, answer.Body)
			}
			if records, events := close.CloseRecords(t), close.Events(t, "issue.closed"); records != 1 || events != wantClosedEvents {
				t.Fatalf("after replay: %d close requests, %d issue.closed events; want 1 request and %d events", records, events, wantClosedEvents)
			}
			if status := close.Status(t); (status == "done") != (wantClosedEvents == 1) {
				t.Fatalf("issue status = %s after %d issue.closed events", status, wantClosedEvents)
			}
		})
	}
}

type externalCloseEvent struct {
	id  int64
	seq int
	at  time.Time
}

func readExternalCloseEvent(t *testing.T, f testserver.TaskSettlementFixture, kind, field, value string, after int64) externalCloseEvent {
	t.Helper()
	var event externalCloseEvent
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select id, seq, created_at from events
		where (issue_key = $1 or payload->>'issue' = $1) and type = $2 and payload->>($3::text) = $4 and id > $5
		order by id desc limit 1`, f.Issue.Key, kind, field, value, after).Scan(&event.id, &event.seq, &event.at); err != nil {
		t.Fatalf("read %s for %s=%s on %s after event %d: %v", kind, field, value, f.Issue.Key, after, err)
	}
	return event
}

func (event externalCloseEvent) requireBefore(t *testing.T, name string, later externalCloseEvent, laterName string) {
	t.Helper()
	t.Logf("%s event id=%d seq=%d at %v; %s event id=%d seq=%d at %v",
		name, event.id, event.seq, event.at, laterName, later.id, later.seq, later.at)
	if event.id >= later.id || !event.at.Before(later.at) ||
		event.seq > 0 && later.seq > 0 && event.seq >= later.seq {
		t.Fatalf("%s must precede %s in the stored event order and by timestamp", name, laterName)
	}
}

func requireExternalCloseMerge(t *testing.T, f testserver.TaskSettlementFixture, pull delivery.PullRequestHead, attempt, receipt string) (externalCloseEvent, time.Time) {
	t.Helper()
	head, err := workflowstore.ReadTaskPullHead(t.Context(), f.Database.Pool, pull.Repo, pull.Number)
	if err != nil || head.RepositoryID != pull.PullRepositoryID || head.PullRequestID != pull.PullRequestID ||
		head.Issue != f.Issue.Key || head.Head != apitest.TaskWorkflowHead || head.State != "merged" ||
		head.InRepository == nil || !*head.InRepository || !head.AttributionComplete {
		t.Fatalf("stored merged pull = %+v, want repository %d and pull %d on %s with its exact verified head: %v",
			head, pull.PullRepositoryID, pull.PullRequestID, f.Issue.Key, err)
	}
	var event externalCloseEvent
	var payload model.PullRequestFinalizedEventPayload
	var mergedAt time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select e.id, e.seq, e.created_at, e.payload, h.merged_at
		from events e join pull_request_heads h on h.issue_key = e.issue_key and h.repo = $3 and h.number = $4
		where e.issue_key = $1 and e.type = $2`, f.Issue.Key, delivery.FinalizedEventType, pull.Repo, pull.Number).
		Scan(&event.id, &event.seq, &event.at, &payload, &mergedAt); err != nil {
		t.Fatalf("read the protected finalization of %s#%d: %v", pull.Repo, pull.Number, err)
	}
	want := model.PullRequestFinalizedEventPayload{
		Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Head: apitest.TaskWorkflowHead, Merge: apitest.MergeCommit,
		State: "merged", Base: "main", Protected: true,
	}
	if payload != want || !mergedAt.Equal(*pull.MergedAt) || !mergedAt.Before(event.at) ||
		f.EventCount(t, f.Issue.Key, delivery.FinalizedEventType) != 1 {
		t.Fatalf("finalization = %+v at %v, merge recorded at %v, want one %+v after the merge at %v",
			payload, event.at, mergedAt, want, pull.MergedAt)
	}
	var repositoryID, pullID int64
	var commit string
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select pull_repository_id, pull_request_id, commit_id from workflow_run_reports
		where issue_key = $1 and run_id = $2 and id = $3`, f.Issue.Key, attempt, receipt).Scan(&repositoryID, &pullID, &commit); err != nil ||
		repositoryID != head.RepositoryID || pullID != head.PullRequestID || commit != apitest.TaskWorkflowHead {
		t.Fatalf("work receipt %s binds pull %d/%d at %s, want %d/%d at %s: %v",
			receipt, repositoryID, pullID, commit, head.RepositoryID, head.PullRequestID, apitest.TaskWorkflowHead, err)
	}
	snapshot := heldTaskWorkflow(t, testserver.NewTourContract(t), f.TaskWorkflowRig)
	work := apitest.TaskAttemptIn(t, snapshot, attempt)
	merged := snapshot.ReportedPull(&work)
	if !work.Delivered || work.Report == nil || work.Report.ID != receipt || merged == nil ||
		merged.Repository != want.Repository || merged.Number != want.Number || merged.Head != want.Head ||
		merged.Base != want.Base || merged.Merge != want.Merge || merged.State != want.State || !merged.Protected {
		t.Fatalf("workflow work = %+v, pull = %+v; want %s delivered by %+v", work, merged, attempt, want)
	}
	if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads where issue_key = $1`, f.Issue.Key); got != 0 {
		t.Fatalf("the external merge has %d gate-carried receipts, want 0", got)
	}
	t.Logf("repository id=%d pull id=%d merged at %v; finalization event id=%d seq=%d at %v: %+v",
		head.RepositoryID, head.PullRequestID, mergedAt, event.id, event.seq, event.at, payload)
	return event, mergedAt
}

func heldTaskWorkflow(t *testing.T, contract *testserver.TourContract, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	response := apitest.WantStatus(t, "read the issue's task workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
	contract.Hold(t, rig.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow"), response)
	return *apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, response).TaskWorkflow
}
