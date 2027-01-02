//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func TestBoundMergerDefectRequiresItsOwnDeliveryAndIsRecordedOnce(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": true},
		map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "b", "role": "implementer", "merges": true},
		map[string]any{"id": "b-review", "role": "reviewer", "attests": []string{"b"}})
	architect := f.Worker(t, "session-defect-architect")
	apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	a := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull, merge: apitest.MergeCommit}
	b := nextChangeWork{head: apitest.LifecycleNextHead, pull: apitest.SettlementPull + 1, merge: strings.Repeat("f", 40)}
	openNextChangePulls(t, f, a, b)
	prepare := func(w nextChangeWork, task string) (string, string, string, testserver.TourCaller, testserver.TourCaller) {
		t.Helper()
		run, binding, worker := w.launch(t, f, task, "session-"+task)
		f.ReportFor(t, run, binding, worker, w.published("Ready to merge"))
		review, reviewBinding, reviewer := w.launch(t, f, task+"-review", "session-"+task+"-review")
		f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Reviewed", Verdict: "pass", Commit: w.head, Body: "{}"})
		merger := testserver.TakeGeneratedRolesTask(t, f, nextChangeMergerOf(t, f.Workflow(t), task))
		mergerWorker := f.Worker(t, "session-"+task+"-merger")
		return run, merger, w.confirm(t, f, merger, mergerWorker, w.head), mergerWorker, reviewer
	}
	aRun, aMerger, aOldBinding, aWorker, reviewer := prepare(a, "a")
	bRun, bMerger, bBinding, bWorker, _ := prepare(b, "b")
	apitest.WantStatus(t, "retire launch one before the merge",
		f.Call(t, http.MethodDelete, "/runs/"+aMerger+"/launches/1", f.Daemon, nil), http.StatusOK)
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind the same merger session to launch two", f.Call(t, http.MethodPut,
		"/runs/"+aMerger+"/launches/2"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: aWorker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
			Revision: a.head, PullRequest: a.pull, ReadinessRevision: f.LaunchRevision(t, aMerger),
		}), http.StatusOK)

	facts := report.Facts{Summary: "Empty input loses its error.", Verdict: "fail", Commit: a.head, FailedTasks: []string{"a"}}
	input := report.Submission{Launch: 2, BindingID: binding, Facts: facts}
	send := func(run string, worker testserver.TourCaller, input report.Submission, key string) *httptest.ResponseRecorder {
		t.Helper()
		return f.Serve(f.ReportRequest(t, run, worker, input, key))
	}
	refuse := func(label, run string, worker testserver.TourCaller, rejected report.Submission, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.WantStatus(t, label, send(run, worker, rejected, uuid.NewString()), status)
		if defects := f.Workflow(t).Defects; len(defects) != 0 {
			t.Fatalf("%s left defects: %+v", label, defects)
		}
		if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.Issue.Key, run); count != 0 {
			t.Fatalf("%s left %d report receipts", label, count)
		}
		return response
	}
	early := refuse("refuse a defect before the merge", aMerger, aWorker, input, http.StatusConflict)
	if !strings.Contains(early.Body.String(), "For a defect in the delivery, wait until Dispatch records the merge, then send the defect report again.") {
		t.Fatalf("the early defect refusal did not tell the merger when to send it again: %s", early.Body)
	}
	a.merged(t, f)
	b.merged(t, f)
	before := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, before, aRun).Delivered || !apitest.TaskAttemptIn(t, before, bRun).Delivered {
		t.Fatal("fixture requires two independent protected deliveries")
	}
	refuse("refuse another session for the merger's launch", aMerger, architect, input, http.StatusForbidden)
	refuse("refuse the assigned reviewer in place of the merger", aMerger, reviewer, input, http.StatusForbidden)
	badBinding := input
	badBinding.BindingID = bBinding
	refuse("refuse a different binding for the current launch", aMerger, aWorker, badBinding, http.StatusConflict)
	old := input
	old.Launch, old.BindingID = 1, aOldBinding
	refuse("refuse the retired merger launch even from its own session", aMerger, aWorker, old, http.StatusConflict)
	other := report.Submission{Launch: 1, BindingID: bBinding, Facts: facts}
	other.Commit = b.head
	refuse("refuse a merger of another delivery naming task a", bMerger, bWorker, other, http.StatusBadRequest)
	badHead := input
	badHead.Commit = b.head
	refuse("refuse a merger's report of another delivered head", aMerger, aWorker, badHead, http.StatusBadRequest)

	apitest.SeedExec(t, f.Database, "remove the protected flag from A's finalization",
		`update events set payload = jsonb_set(payload, '{protected}', 'false')
		where issue_key = $1 and type = 'pull_request.finalized' and payload->>'head' = $2`, f.Issue.Key, a.head)
	refuse("refuse a merger defect with no matching protected finalization", aMerger, aWorker, input, http.StatusConflict)
	apitest.SeedExec(t, f.Database, "restore A's protected finalization",
		`update events set payload = jsonb_set(payload, '{protected}', 'true')
		where issue_key = $1 and type = 'pull_request.finalized' and payload->>'head' = $2`, f.Issue.Key, a.head)

	key := uuid.NewString()
	first := apitest.WantStatus(t, "accept the assigned merger's report after delivery", send(aMerger, aWorker, input, key), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, first)
	defect := report.TaskDefect{Attempt: aRun, Receipt: receipt.ID}
	if receipt.Status != report.Accepted || !receipt.ForLaunch(f.Issue.Key, aMerger, 2, aWorker.Token) ||
		!slices.Equal(f.Workflow(t).Defects, []report.TaskDefect{defect}) {
		t.Fatalf("the accepted report left no exact defect at the first read: %+v", receipt)
	}
	for _, replayKey := range []string{key, uuid.NewString()} {
		replayed := apitest.WantStatus(t, "replay the identical merger defect report", send(aMerger, aWorker, input, replayKey), http.StatusOK)
		if first.Body.String() != replayed.Body.String() {
			t.Fatalf("replay returned a different merger defect receipt: %s, first %s", replayed.Body, first.Body)
		}
	}
	changed := input
	changed.Summary = "A different finding."
	apitest.WantStatus(t, "refuse reusing the request key with changed facts",
		send(aMerger, aWorker, changed, key), http.StatusUnprocessableEntity)
	apitest.WantStatus(t, "refuse changed facts under the same merger report identity",
		send(aMerger, aWorker, changed, uuid.NewString()), http.StatusConflict)
	after := f.Workflow(t)
	if !slices.Equal(after.Defects, []report.TaskDefect{defect}) {
		t.Fatalf("replaying or changing the report changed the one defect: %+v", after.Defects)
	}
	if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, f.Issue.Key, aMerger); count != 1 {
		t.Fatalf("replaying or changing the report left %d merger receipts, want one", count)
	}
	requireArchitectDefectNotices(t, f, architect, map[report.TaskDefect][]string{defect: {"`a`", a.merge}})
	if len(after.Attempts) != len(before.Attempts) || len(after.FailureRounds) != 0 ||
		apitest.TaskSlotIn(t, after, "a").Attempt != aRun || !apitest.TaskAttemptIn(t, after, aRun).Delivered {
		t.Fatalf("the merger's defect returned delivered work: attempts %d before and %d after, rounds %+v",
			len(before.Attempts), len(after.Attempts), after.FailureRounds)
	}
}
