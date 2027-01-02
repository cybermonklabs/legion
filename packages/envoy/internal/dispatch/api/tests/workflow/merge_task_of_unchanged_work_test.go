//go:build testhooks

package workflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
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
		map[string]any{"id": "review-a", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "m", "role": "joiner", "merges": true, "needs": []string{"a"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"m"}},
		map[string]any{"id": "w1", "role": "implementer", "needs": []string{"a"}},
		map[string]any{"id": "w2", "role": "implementer", "needs": []string{"m"}})

	pass := func(task, summary string) string {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		worker := f.Worker(t, "session-unchanged-"+task)
		f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, apitest.TaskWorkflowHead), worker,
			report.Facts{Summary: summary, Commit: apitest.TaskWorkflowHead, Body: "{}"})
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
	reviewTaskResult(t, f, "review-a", apitest.TaskWorkflowHead)
	view := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, view, unchanged); !got.PassStands || got.Delivered || got.Report == nil || got.Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("a's result does not stand undelivered at the unchanged base: %+v", got)
	}
	startsOn(view, "w1", "a", unchanged)
	if slot := apitest.TaskSlotIn(t, f.Workflow(t), "m"); !slot.Ready {
		t.Fatalf("m, which joins a, did not become ready on a's result: %+v", slot)
	}

	nothing := pass("m", "The work of a has no change, so nothing needs merging.")
	reviewTaskResult(t, f, "review", apitest.TaskWorkflowHead)
	view = f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, view, nothing); !got.PassStands || got.Delivered || got.Report == nil ||
		got.Report.Commit != apitest.TaskWorkflowHead || got.Report.PullRequest != nil {
		t.Fatalf("m's result does not stand at the unchanged base with no pull request: %+v", got)
	}
	merger := mergerServing(t, f, "m")
	if merger.Ready || merger.LaunchReady || merger.Attempt != "" {
		t.Errorf("generated merger is available though m recorded that nothing needs merging: %+v", merger)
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

func TestAnUnchangedJoinerCannotCloseOverAChangedInput(t *testing.T) {
	t.Parallel()
	f := reportUnmergedChange(t, false,
		map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{"work"}},
		map[string]any{"id": "separate", "role": "implementer", "merges": true})
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-unchanged-joiner")
	f.ReportFor(t, join, f.ConfirmRevision(t, join, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "The base needs no change", Commit: apitest.TaskWorkflowHead, Body: "{}"})

	const repo, pull, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.HeadCommit
	apitest.WriteHead(t, f.Database, repo, pull, head, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
	separate, finish := f.StartOn(t, "separate", repo, pull, head)
	finish()
	apitest.WriteKnownMergeOnBase(t, f.Database, repo, pull, head, f.Issue.Key, "main", apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
	if view := f.Workflow(t); !apitest.TaskAttemptIn(t, view, separate).Delivered {
		t.Fatal("the separate task's protected merge did not deliver")
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
		apicode.CloseDeliveryMissing, "Its tasks work ")
}

func TestAChangedJoinerDoesNotNeedToCarryAnUnchangedInputBase(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com"}, args...)...)
		cmd.Dir = worktree
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet", "--initial-branch=main")
	git("commit", "--quiet", "--allow-empty", "-m", "Common base")
	fork := git("rev-parse", "HEAD")
	git("switch", "--quiet", "-c", "join")
	if err := os.WriteFile(filepath.Join(worktree, "change"), []byte("joined\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "change")
	git("commit", "--quiet", "-m", "Join the change")
	head := git("rev-parse", "HEAD")
	git("switch", "--quiet", "main")
	git("commit", "--quiet", "--allow-empty", "-m", "Advance the default branch")
	base := git("rev-parse", "HEAD")
	if ancestor := git("merge-base", base, head); ancestor != fork {
		t.Fatalf("merge base = %s, want %s", ancestor, fork)
	}
	f := newTaskResultAtProtectedBase(t, base,
		map[string]any{"id": "input", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{"input"}},
		map[string]any{"id": "review-input", "role": "reviewer", "attests": []string{"input"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	input := f.Take(t, "input", f.Team)
	writer := f.Worker(t, "session-unchanged-input")
	f.ReportFor(t, input, f.ConfirmRevision(t, input, writer, base), writer,
		report.Facts{Summary: "The main branch needs no change", Commit: base, Body: "{}"})
	reviewTaskResult(t, f, "review-input", base)

	const repo, pull = apitest.SettlementRepo, apitest.SettlementPull
	apitest.WriteHead(t, f.Database, repo, pull, head, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
	join, finish := f.StartOn(t, "join", repo, pull, head)
	finish()
	reviewTaskResult(t, f, "review", head)
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := workflow.MergeEvidence(t.Context(), nil, head, repo, base, pull)
	if err != nil || evidence.Producer == nil || evidence.Producer.ID != join || !evidence.Accepted || len(evidence.Missing) != 0 {
		t.Fatalf("the merge gate held the reviewed join: %+v, %v", evidence, err)
	}
	merger := mergerServing(t, f, "join")
	if !merger.Ready {
		t.Fatalf("the merger waits for the unchanged input's base: %+v", merger)
	}
	testserver.TakeGeneratedRolesTask(t, f, merger)
	apitest.WriteKnownMergeOnBase(t, f.Database, repo, pull, head, f.Issue.Key, "main", apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
	if result := apitest.TaskAttemptIn(t, f.Workflow(t), join); !result.Delivered {
		t.Fatalf("the join's protected merge did not deliver: %+v", result)
	}
}

func reviewTaskResult(t *testing.T, f testserver.TaskSettlementFixture, task, head string) {
	t.Helper()
	attempt := f.Take(t, task, f.Team)
	reviewer := f.Worker(t, "session-independent-"+task)
	f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, reviewer, head), reviewer,
		report.Facts{Summary: "Independent review passed", Verdict: "pass", Commit: head, Body: "{}"})
	if review := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !review.PassStands || len(review.Independent) != 1 {
		t.Fatalf("the independent review did not stand: %+v", review)
	}
}

func mergerServing(t *testing.T, f testserver.TaskSettlementFixture, task string) workflowstore.TaskSlot {
	t.Helper()
	view, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	key := apitest.TaskSlotIn(t, *view, task).Key
	for _, slot := range view.Tasks {
		if slot.Role == "merger" && slot.Serves != nil && *slot.Serves == key {
			return slot
		}
	}
	t.Fatalf("no generated merger serves %s", task)
	return workflowstore.TaskSlot{}
}

func reportUnmergedChange(t *testing.T, merges bool, others ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	f := newTaskResultAtProtectedBase(t, apitest.TaskWorkflowHead,
		append([]map[string]any{{"id": "work", "role": "implementer", "merges": merges}}, others...)...)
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

func newTaskResultAtProtectedBase(t *testing.T, base string, tasks ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	apitest.SeedExec(t, rig.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, base)
	rig.SetPlan(t, tasks...)
	return testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
}
