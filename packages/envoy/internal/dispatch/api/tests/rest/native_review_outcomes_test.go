//go:build testhooks

package rest_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestNativeApprovalStandingOnAMergedHeadEndsTheReviewRound(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	producer := f.Take(t, "join", f.Team)
	f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-merged-head-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)

	before := f.Workflow(t)
	merged := apitest.TaskAttemptIn(t, before, producer)
	if open := apitest.TaskAttemptIn(t, before, review); !merged.Delivered || merged.Report == nil ||
		!open.Current || open.Report != nil || apitest.TaskSlotIn(t, before, "accept").Ready {
		t.Fatalf("fixture needs merged work under an open review, with acceptance not yet ready: %+v", before)
	}

	approval := f.ReportFor(t, review, binding, reviewer, report.Facts{
		Summary: "Approved the merged head", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	after := f.Workflow(t)
	decided := apitest.TaskAttemptIn(t, after, review)
	if decided.Report == nil || decided.Report.ID != approval.ID || decided.Report.Commit != apitest.TaskWorkflowHead ||
		decided.Decision != "pass" || !decided.PassStands || apitest.TaskSlotIn(t, after, "review").Attempt != review {
		t.Fatalf("the approval standing on the merged head did not end the review round: %+v", decided)
	}
	if accept := apitest.TaskSlotIn(t, after, "accept"); accept.Role != "acceptance" || !accept.Ready || accept.Attempt != "" {
		t.Fatalf("the review round ended without moving the issue to its acceptance: %+v", accept)
	}
	if len(after.Defects) != 0 {
		t.Fatalf("an approval recorded defects: %+v", after.Defects)
	}
	apitest.RequireNativeMergeKept(t, "the approval", after, producer, merged.Report.ID)
}

func TestNativeRejectionOfMergedWorkRecordsOneDefectAndNeverReopensIt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	producer := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, producer, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-independent-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	dependent := f.Take(t, "dependent", f.Team)
	dependentWorker := f.Worker(t, "session-dependent-reviewer")
	dependentBinding := f.ConfirmAt(t, dependent, dependentWorker, apitest.TaskWorkflowHead)
	testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)

	before := f.Workflow(t)
	merged := apitest.TaskAttemptIn(t, before, producer)
	if !merged.Delivered || merged.Report == nil || len(before.Defects) != 0 ||
		!slices.Equal(apitest.TaskAttemptIn(t, before, review).Inputs, []workflowstore.AttemptInput{{Attempt: producer, Attests: true}}) ||
		!slices.Equal(apitest.TaskAttemptIn(t, before, dependent).Inputs, []workflowstore.AttemptInput{{Attempt: producer}}) {
		t.Fatalf("fixture needs merged work, a reviewer that attests it and a reviewer that only needs it: %+v", before)
	}
	producerReceipt := merged.Report.ID
	requireDefects := func(stage string, want []workflowstore.TaskDefect) workflowstore.TaskWorkflow {
		t.Helper()
		w := f.Workflow(t)
		var rows int64
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_defects where issue_key = $1`,
			f.Issue.Key).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.Defects, want) || rows != int64(len(want)) {
			t.Fatalf("%s: defects %+v in %d rows, want exactly %+v", stage, w.Defects, rows, want)
		}
		apitest.RequireNativeMergeKept(t, stage, w, producer, producerReceipt)
		return w
	}

	rejection := report.Facts{Summary: "Review found a defect in the merged work", Verdict: "fail",
		Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{"join"}}
	notAttested := rejection
	notAttested.FailedTasks = []string{"dependent"}
	apitest.AssertRankRouteRefusal(t, f.Submit(t, review, binding, reviewer, notAttested), http.StatusBadRequest, "RUN_REPORT_INPUT")
	otherHead := rejection
	otherHead.Commit = apitest.LifecycleNextHead
	apitest.AssertRankRouteRefusal(t, f.Submit(t, review, binding, reviewer, otherHead), http.StatusBadRequest, "RUN_REPORT_INPUT")
	withoutCommit := rejection
	withoutCommit.Commit = ""
	apitest.AssertRankRouteRefusal(t, f.Submit(t, review, binding, reviewer, withoutCommit), http.StatusBadRequest, "RUN_REPORT_INPUT")
	apitest.WantStatus(t, "refuse the author's rejection through the reviewer's launch",
		f.Submit(t, review, binding, joiner, rejection), http.StatusForbidden)
	requireDefects("the refused rejections", nil)

	receipt := f.ReportFor(t, review, binding, reviewer, rejection)
	want := []workflowstore.TaskDefect{{Attempt: producer, Receipt: receipt.ID}}
	after := requireDefects("the independent rejection", want)
	if decided := apitest.TaskAttemptIn(t, after, review); decided.Report == nil || decided.Report.ID != receipt.ID ||
		decided.Decision != "pass" || !decided.PassStands {
		t.Fatalf("a rejection of only merged work must proceed as after a pass: %+v", decided)
	}

	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "repeat the identical rejection",
		f.Submit(t, review, binding, reviewer, rejection), http.StatusOK))
	repeated := requireDefects("the identical repeat", want)
	if replay.ID != receipt.ID || !reflect.DeepEqual(repeated.Attempts, after.Attempts) ||
		!reflect.DeepEqual(repeated.FailureRounds, after.FailureRounds) {
		t.Fatalf("the identical repeat recorded something new: receipt %+v, want %s; before %+v, after %+v",
			replay, receipt.ID, after, repeated)
	}
	changed := rejection
	changed.Summary = "Another account of the same rejection"
	apitest.AssertRankRouteRefusal(t, f.Submit(t, review, binding, reviewer, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireDefects("a changed repeat", want)

	apitest.AssertRankRouteRefusal(t, f.Submit(t, dependent, dependentBinding, dependentWorker, rejection),
		http.StatusBadRequest, "RUN_REPORT_INPUT")
	requireDefects("the dependent's rejection naming the merged work", want)
	own := f.ReportFor(t, dependent, dependentBinding, dependentWorker, report.Facts{
		Summary: "The dependent review failed its own task", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	if final := requireDefects("the dependent's own failure", want); apitest.TaskAttemptIn(t, final, dependent).Report == nil ||
		apitest.TaskAttemptIn(t, final, dependent).Report.ID != own.ID {
		t.Fatalf("the dependent's own failure lost its receipt %s: %+v", own.ID, final)
	}
}
