//go:build testhooks

package workflow_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAMergeTaskOfUnchangedWorkHoldsNeitherConsumer: producer a reports that its work needs no
// change, and merge task m, which names a, records that nothing needs merging. Worker w1 names a
// and worker w2 names m. Each starts on the result it names, with no pull request and no protected
// write anywhere, and no generated merger of m becomes ready.
func TestAMergeTaskOfUnchangedWorkHoldsNeitherConsumer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	rig.SetPlan(t,
		map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "m", "role": "joiner", "merges": true, "needs": []string{"a"}},
		map[string]any{"id": "w1", "role": "implementer", "needs": []string{"a"}},
		map[string]any{"id": "w2", "role": "implementer", "needs": []string{"m"}})

	pass := func(task, summary string) string {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		worker := f.Worker(t, "session-unchanged-"+task)
		f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker, report.Facts{Summary: summary, Commit: apitest.TaskWorkflowHead, Body: "{}"})
		return attempt
	}
	startsOn := func(view workflowstore.TaskWorkflow, dependent, named, input string) {
		t.Helper()
		if slot := apitest.TaskSlotIn(t, view, dependent); !slot.Ready {
			t.Errorf("%s, which names %s, did not become ready on %s's result without a change: %+v", dependent, named, named, slot)
			return
		}
		started := f.Take(t, dependent, f.Team)
		inputs := apitest.TaskAttemptIn(t, f.Workflow(t), started).Inputs
		if len(inputs) != 1 || inputs[0].Attempt != input {
			t.Errorf("%s started on inputs %+v, want only %s's result %s", dependent, inputs, named, input)
		}
	}

	unchanged := pass("a", "The notes needed no change.")
	view := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, view, unchanged); !got.PassStands || got.Delivered || got.Report == nil || got.Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("a's result does not stand undelivered at the unchanged base: %+v", got)
	}
	startsOn(view, "w1", "a", unchanged)
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "m"); !slot.Ready {
		t.Fatalf("m, which joins a, did not become ready on a's result: %+v", slot)
	}

	nothing := pass("m", "The work of a has no change, so nothing needs merging.")
	view = f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, view, nothing); !got.PassStands || got.Delivered || got.Report == nil ||
		got.Report.Commit != apitest.TaskWorkflowHead || got.Report.PullRequest != nil {
		t.Fatalf("m's result does not stand at the unchanged base with no pull request: %+v", got)
	}
	merging := apitest.TaskSlotIn(t, view, "m")
	for _, slot := range view.Tasks {
		if strings.HasPrefix(slot.Key, "generated/") && strings.HasSuffix(slot.Key, "/"+merging.Key) && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
			t.Errorf("%s is ready, though m recorded that nothing needs merging: %+v", slot.Key, slot)
		}
	}
	startsOn(view, "w2", "m", nothing)
	if len(view.PullRequests) != 0 {
		t.Errorf("the issue records pull requests %+v, want none: no task has a change", view.PullRequests)
	}
}

func TestAMergingResultBeyondTheLaunchBaseHoldsItsConsumer(t *testing.T) {
	t.Parallel()
	f := reportUnmergedChange(t, true,
		map[string]any{"id": "consumer", "role": "implementer", "needs": []string{"work"}})
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "consumer"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("consumer is ready on an undelivered commit: %+v", slot)
	}
}

func TestAMergingResultBeyondTheLaunchBasePreventsVerifiedClose(t *testing.T) {
	t.Parallel()
	f := reportUnmergedChange(t, true)
	close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
		apicode.CloseDeliveryMissing, "Its tasks work ")
	if state := close.CloseState(t, close.Daemon); state.State != "open" {
		t.Fatalf("issue state after refused close = %s, want open", state.State)
	}
}

func TestAnUnchangedMergeDoesNotCoverAnUnmergedContribution(t *testing.T) {
	t.Parallel()
	f := reportUnmergedChange(t, false, map[string]any{"id": "unchanged", "role": "writer", "merges": true})
	attempt := f.Take(t, "unchanged", f.Team)
	worker := f.Worker(t, "session-unchanged-writer")
	binding := f.Confirm(t, attempt, f.Team, worker)
	f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "The notes needed no change."})
	slot := apitest.TaskSlotIn(t, f.Workflow(t), "unchanged")
	if slot.DeliveryReady == nil || !*slot.DeliveryReady {
		t.Fatalf("unchanged task should have settled its own delivery: %+v", slot)
	}

	close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseDeliveryMissing)
}

func reportUnmergedChange(t *testing.T, merges bool, others ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, apitest.TaskWorkflowHead)
	f.SetPlan(t, append([]map[string]any{{"id": "work", "role": "implementer", "merges": merges}}, others...)...)
	const changed = apitest.NewHeadCommit
	attempt := f.Take(t, "work", f.Team)
	worker := f.Worker(t, "session-unmerged-change")
	binding := f.ConfirmRevision(t, attempt, worker, changed)
	f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Changed the work", Commit: changed, Body: "{}"})
	view := f.Workflow(t)
	got := apitest.TaskAttemptIn(t, view, attempt)
	if !got.PassStands || got.Delivered || got.Report == nil || got.Report.Commit != changed ||
		workflowstore.ResultPullRequest(&got) != nil || len(view.PullRequests) != 0 {
		t.Fatalf("want a standing result at the changed commit without a pull request: %+v", got)
	}
	return f
}
