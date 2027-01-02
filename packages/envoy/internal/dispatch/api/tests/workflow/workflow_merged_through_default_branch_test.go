//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing holds a merged-through input
// while no record names its repository's default branch. The merge window has no row for the
// repository and repository_default_branches has none, so the joiner's merge into main is not a
// proven protected delivery and the verified close is refused for missing delivery. With a
// repository_default_branches row that names main, the input is delivered at the joiner's merge
// and only its Verification check holds the close.
func TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing(t *testing.T) {
	const joiner = apitest.SettlementPull + 100
	intermediate, joined := strings.Repeat("c", 40), strings.Repeat("d", 40)
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	apitest.WantStatus(t, "register the merging task", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
	}), http.StatusOK)
	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
		t.Fatal(err)
	}
	implementer := f.Worker(t, "session-merged-through-input")
	input := f.Take(t, "input", f.Team)
	f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})

	// GitHub's facts: the input lands on main at the head of the joiner it merged through, and the
	// joiner merges into main at its own merge commit. Then the merge window forgets the
	// repository, so only a repository_default_branches row could name its default branch.
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", intermediate)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "", "main", joined)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if _, err := f.Database.Pool.Exec(t.Context(), `delete from merge_window_repositories where repo = $1`, apitest.SettlementRepo); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, f.Database, "forget the default branch read at repository setup",
		`delete from repository_default_branches where repo = $1`, apitest.SettlementRepo)
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)

	stored := func() *workflowstore.TaskWorkflow {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
		if err != nil {
			t.Fatalf("read the input's delivery evidence: %v", err)
		}
		if workflow.Pull(apitest.SettlementRepo, apitest.SettlementPull) == nil {
			t.Fatal("the workflow did not read the input pull request")
		}
		return workflow
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}

	held := stored()
	if got := held.DeliveryMerge(held.Pull(apitest.SettlementRepo, apitest.SettlementPull)); got != "" {
		t.Fatalf("with no default branch row the input's delivery merge = %q, want none", got)
	}
	if row := apitest.TaskAttemptIn(t, *held, input); row.Delivered {
		t.Fatalf("with no default branch row the merged-through input counts as delivered: %+v", row)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseDeliveryMissing, "input")
	if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("an unproven delivery let the issue close: %+v", state)
	}

	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, apitest.SettlementRepo); err != nil {
		t.Fatal(err)
	}
	delivered := stored()
	if got := delivered.DeliveryMerge(delivered.Pull(apitest.SettlementRepo, apitest.SettlementPull)); got != joined {
		t.Fatalf("with the default branch row the input's delivery merge = %q, want the joiner's merge %q", got, joined)
	}
	source := apitest.TaskAttemptIn(t, *delivered, input)
	if !source.Delivered {
		t.Fatalf("with the default branch row the merged-through input is not delivered: %+v", source)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
	if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("verified close accepted a delivery with no Verification result: %+v", state)
	}
	passAfterMerge(t, f, "k1", joined)
	requireVerifiedCloseOnce(t, close)
}

func TestFinishingAChangeWithNoMergeTaskDeliversNothingAndCloseNamesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	apitest.WantStatus(t, "register the change, its review and no merge task", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": false},
			{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}},
	}), http.StatusOK)
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	implementer := f.Worker(t, "session-unmerged-change")
	work := f.Take(t, "work", f.Team)
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	reviewer := f.Worker(t, "session-unmerged-change-review")
	review := f.Take(t, "review", f.Team)
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	stored := func() *workflowstore.TaskWorkflow {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		return workflow
	}
	finished := stored()
	if checked := apitest.TaskAttemptIn(t, *finished, review); !checked.PassStands {
		t.Fatalf("premise: the review's pass does not stand: %+v", checked)
	}
	if pull := finished.DeliveryPull(finished.Attempt(work)); pull == nil || pull.State != "open" ||
		finished.DeliveryMerge(pull) != "" {
		t.Fatalf("the finished change has no open pull request without a protected merge: %+v", pull)
	}
	if got := apitest.TaskAttemptIn(t, *finished, work); got.Report == nil || got.Delivered {
		t.Fatalf("the finished change with no merge task reads %+v, want its report kept and no delivery", got)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.ClosePullRequestOpen, apitest.SettlementRepo)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "closed", f.Issue.Key)
	if got := apitest.TaskAttemptIn(t, *stored(), work); got.Delivered {
		t.Fatalf("closing the change's pull request without a merge delivered it: %+v", got)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
		apicode.CloseDeliveryMissing, "no pull request of it merged into its repository's default branch with a merge commit")
	state := close.CloseState(t, close.Daemon)
	if state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
		close.Events(t, "issue.closed") != 0 {
		t.Fatalf("the finished change did not stay open solely for delivery: %+v", state)
	}
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("c", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if got := apitest.TaskAttemptIn(t, *stored(), work); !got.Delivered {
		t.Fatalf("the protected merge of the change's pull request did not deliver it: %+v", got)
	}
	requireVerifiedCloseOnce(t, close)
}

func TestAttestedCommitWithoutAMergeTaskStaysOffTheDefaultBranch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	rig.SetPlan(t, work, review)
	origin := mergewindowtest.NewOrigin(t)
	checkout := origin.Clone(t)
	base := origin.SHA("main")
	origin.Git(t, checkout, "push", "--quiet", "origin", base+":refs/heads/main")
	head := origin.Commit(t, checkout, base, "Implement the change", map[string]string{"work.txt": "ready for review\n"})
	origin.Git(t, checkout, "push", "--quiet", "origin", head+":refs/heads/work")
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, base)
	writer := f.Worker(t, "session-writer")
	produced := f.Take(t, "work", f.Team)
	written := f.ReportFor(t, produced, f.ConfirmRevision(t, produced, writer, head), writer, report.Facts{
		Summary: "Published the work branch", Commit: head, Body: "{}",
	})
	checker := f.Worker(t, "session-checker")
	checked := f.Take(t, "review", f.Team)
	passed := f.ReportFor(t, checked, f.ConfirmRevision(t, checked, checker, head), checker, report.Facts{
		Summary: "Reviewed the work branch", Verdict: "pass", Commit: head, Body: "{}",
	})
	workflow := f.Workflow(t)
	producer := apitest.TaskAttemptIn(t, workflow, produced)
	if producer.Report == nil || producer.Report.ID != written.ID || producer.Report.Commit != head ||
		producer.Delivered || producer.Report.PullRequest != nil || len(workflow.PullRequests) != 0 {
		t.Fatalf("the finished work should keep its report without a pull request or delivery: %+v, pulls=%+v", producer, workflow.PullRequests)
	}
	if check := apitest.TaskAttemptIn(t, workflow, checked); !check.PassStands ||
		!slices.Equal(check.Independent, []string{producer.TaskKey}) {
		t.Fatalf("the finished work lacks its independent pass: %+v", check)
	}
	for _, slot := range workflow.Tasks {
		if slot.Role == "merge" || slot.Role == "merger" {
			t.Fatalf("the plan without a delivery task gained a merge task: %+v", slot)
		}
	}
	if got := origin.Git(t, origin.Repository(), "rev-parse", "refs/heads/work"); got != head {
		t.Fatalf("the work branch has %s, want the reported commit %s", got, head)
	}
	if got := origin.Git(t, origin.Repository(), "rev-parse", "refs/heads/main"); got != base {
		t.Fatalf("the default branch moved from %s to %s for an unmerged task", base, got)
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
		apicode.CloseDeliveryMissing, "no pull request of it merged into its repository's default branch with a merge commit")
	if state := close.CloseState(t, close.Daemon); state.State != "open" || len(state.Blockers) != 1 ||
		state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("the finished work should stay open solely for missing delivery: %+v", state)
	}

	rig.SetPlan(t, work, review, map[string]any{"id": "extra-review", "role": "reviewer", "attests": []string{"work"}})
	amended := f.Workflow(t)
	if slot := apitest.TaskSlotIn(t, amended, "extra-review"); !slot.Ready {
		t.Fatalf("the additional checker did not become ready for the finished work: %+v", slot)
	}
	reviewed := apitest.TaskAttemptIn(t, amended, checked)
	if reviewed.Report == nil || reviewed.Report.ID != passed.ID || reviewed.Report.Commit != head || !reviewed.PassStands ||
		!slices.Equal(reviewed.Independent, []string{producer.TaskKey}) {
		t.Fatalf("adding a checker replaced the original independent result %s: %+v", passed.ID, reviewed)
	}
	if work := apitest.TaskAttemptIn(t, amended, produced); work.Report == nil || work.Report.ID != written.ID {
		t.Fatalf("adding a checker replaced the producer's receipt %s: %+v", written.ID, work)
	}
}

func TestCloseNamesTheUnverifiedInputOfAJoinedDelivery(t *testing.T) {
	t.Parallel()
	const included, missing, innerInput = "included-work", "missing-work", "inner-work"
	const head, innerPull = apitest.TaskWorkflowHead, apitest.SettlementPull + 1
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": included, "role": "implementer", "merges": false},
		map[string]any{"id": missing, "role": "implementer", "merges": false},
		map[string]any{"id": innerInput, "role": "implementer", "merges": false},
		map[string]any{"id": "inner-join", "role": "joiner", "needs": []string{innerInput}, "merges": false},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{included, missing, "inner-join"}, "merges": true})
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	for _, input := range []struct{ name, commit string }{
		{included, head},
		{missing, apitest.LifecycleNextHead},
		{innerInput, strings.Repeat("d", 40)},
	} {
		attempt := f.Take(t, input.name, f.Team)
		worker := f.Worker(t, "session-"+input.name)
		binding := f.ConfirmRevision(t, attempt, worker, input.commit)
		f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Input ready", Commit: input.commit, Body: "{}"})
	}
	f.ServeTaskPullIdentity(apitest.SettlementRepo, innerPull)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, innerPull, head, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, innerPull)
	inner, passInner := f.StartOn(t, "inner-join", apitest.SettlementRepo, innerPull, head)
	passInner()
	join, pass := f.StartOn(t, "join", apitest.SettlementRepo, apitest.SettlementPull, head)
	pass()
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, f.Issue.Key, "main", strings.Repeat("c", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, innerPull, head, f.Issue.Key, "main", strings.Repeat("e", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, innerPull)

	snapshot, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{join, inner} {
		attempt := snapshot.Attempt(id)
		if attempt == nil {
			t.Fatalf("the workflow does not hold attempt %s", id)
		}
		if pull := snapshot.DeliveryPull(attempt); pull == nil || !pull.Protected {
			t.Fatalf("attempt %s has no protected merge in the test: %+v", id, pull)
		}
		if attempt.Delivered {
			t.Fatalf("attempt %s delivered work with an unverified input", id)
		}
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	refused := testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
		apicode.CloseDeliveryMissing, "join", missing)
	if strings.Count(refused.Reason, missing) != 1 || strings.Contains(refused.Reason, included) ||
		strings.Contains(refused.Reason, innerInput) {
		t.Fatalf("the refusal must name only %s once: %s", missing, refused.Reason)
	}
}
