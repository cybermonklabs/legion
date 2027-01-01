package workflowstore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// joinedDeliveryWorkflow is a merged protected pull request whose top task joins the work of an
// undelivered base task: the top attempt reports the pull request by name, and the base attempt
// reports its passed commit from a launch on the same repository.
func joinedDeliveryWorkflow(reportedRepo, currentRepo string, topCommit, head string) (*TaskWorkflow, *TaskPull) {
	const number = 17
	const merge = "3333333333333333333333333333333333333333"
	const base = "4444444444444444444444444444444444444444"
	const baseCommit = "5555555555555555555555555555555555555555"
	baseTask := PlanTask{ID: "base", Role: "implementer"}
	topTask := PlanTask{ID: "top", Role: "implementer", Needs: &[]string{"base"}}
	baseKey, topKey := baseTask.TaskKey(), topTask.TaskKey()
	pull := TaskPull{Repository: currentRepo, Number: number, Head: head, Merge: merge, State: "merged", Protected: true}
	facts := taskPullState{repositoryID: 501, pullRequestID: 9001}
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: "base", Key: baseKey}, {ID: "top", Key: topKey}},
			Attempts: []TaskAttempt{
				{ID: "base-run", Task: "base", TaskKey: baseKey, Definition: report.AttemptPlanTask(baseTask), PassStands: true,
					Report: &report.Receipt{ID: "base-receipt", Launch: 1, Session: "base-session", Facts: report.Facts{Verdict: "pass", Commit: baseCommit}},
					Launches: []AttemptLaunch{{Number: 1, Session: "base-session", ReviewBase: base,
						Placement: &report.Placement{Repository: reportedRepo, Revision: baseCommit}}}},
				{ID: "top-run", Task: "top", TaskKey: topKey, Definition: report.AttemptPlanTask(topTask), PassStands: true, Delivered: true,
					Inputs: []AttemptInput{{Attempt: "base-run"}},
					Report: &report.Receipt{ID: "top-receipt", Launch: 1, Session: "top-session", Facts: report.Facts{Verdict: "pass", Commit: topCommit,
						PullRequest: &report.ResultPullRequest{Repository: reportedRepo, Number: number}}}},
			},
			PullRequests: []TaskPull{pull},
		},
		Plan:      &Plan{Tasks: []PlanTask{baseTask, topTask}},
		byTaskKey: map[string]taskSlotState{baseKey: {index: 0}, topKey: {index: 1}},
		bySlug:    map[string]int{"base": 0, "top": 1},
		byAttempt: map[string]taskAttemptState{"base-run": {index: 0},
			"top-run": {index: 1, pullRepositoryID: 501, pullRequestID: 9001, identityChecked: true}},
		pullState: map[taskPullID]taskPullState{{currentRepo, number}: facts},
	}
	if reportedRepo != currentRepo {
		// The issue's other attributed occurrence of the same pull request: its name before the
		// repository was renamed, with the same immutable ids.
		old := pull
		old.Repository = reportedRepo
		w.otherPullObservations = append(w.otherPullObservations, old)
		w.pullState[taskPullID{reportedRepo, number}] = facts
	}
	return w, &w.PullRequests[0]
}

func TestJoinedDeliveryReadsItsPullRequestByIdentityAfterARename(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	w, pull := joinedDeliveryWorkflow("example-org/old-name", "example-org/new-name", head, head)
	top := w.Attempt("top-run")
	if got := w.DeliveryPull(top); got != pull {
		t.Fatalf("DeliveryPull(top) = %+v, want the renamed pull request %+v", got, pull)
	}
	if got := w.ReportedPull(top); got != nil {
		t.Fatalf("ReportedPull(top) = %+v, want nil: the report names the repository before its rename", got)
	}
	w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
		carriedReceipts: []string{"base-receipt"}, provedReceipts: []string{"base-receipt"}}

	w.holdJoinedDeliveries()

	if !top.Delivered {
		t.Fatalf("the renamed pull request carries the base report, but the joined delivery was held")
	}
}

func TestQualifiedCodeUsesTheSameRenamedDeliveryAsVerifiedClose(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	const merge = "3333333333333333333333333333333333333333"
	const repository = "example-org/new-name"
	w, pull := joinedDeliveryWorkflow("example-org/old-name", repository, head, head)
	top := w.Attempt("top-run")
	w.setSlotResultAttempt(w.Slot(top.TaskKey), top.ID)
	w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
		carriedReceipts: []string{"base-receipt"}, provedReceipts: []string{"base-receipt"}}
	w.holdJoinedDeliveries()
	if !top.Delivered || w.DeliveryPull(top) != pull {
		t.Fatal("the retained joined result must have an exact protected delivery under the new repository name")
	}
	reader := newDependencyResultsReader(nil)
	reader.workflows[w.Issue] = w
	got, err := reader.taskResult(t.Context(), w.Issue, top.TaskKey, true)
	if err != nil || got == nil || got.Repository != repository || got.Revision != merge || got.Attempt != top.ID {
		t.Fatalf("qualified code input = %+v, %v; want %s at %s from %s", got, err, repository, merge, top.ID)
	}
}

func TestExpectedTaskCloseMergeRequiresPullIdentity(t *testing.T) {
	t.Parallel()
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
	top := w.Attempt("top-run")
	slot := w.Slot(top.TaskKey)
	w.setSlotResultAttempt(slot, top.ID)
	top.Delivered = false
	if got := w.ExpectedTaskCloseMerge(slot); got != pull.Merge || got == "" {
		t.Fatalf("the selected report has an anchored delivery merge %q, got %q", pull.Merge, got)
	}

	w.byAttempt[top.ID] = taskAttemptState{index: 1}
	if reported, delivery := w.ReportedPull(top), w.DeliveryPull(top); reported != pull || delivery != nil {
		t.Fatalf("the unanchored report must name the pull without establishing delivery: reported %+v, delivery %+v", reported, delivery)
	}
	if got := w.ExpectedTaskCloseMerge(slot); got != "" {
		t.Fatalf("the unanchored report supplied an unexpected delivery merge %q", got)
	}
}

func TestInclusionOnlyJoinedDeliveryAsksForItsInputsPostMergeProof(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const reported = "6666666666666666666666666666666666666666"
	w, pull := joinedDeliveryWorkflow(repo, repo, reported, head)
	top := w.Attempt("top-run")
	key := w.mergeInclusionOf(top, pull)
	if !key.CanCompare() {
		t.Fatalf("mergeInclusionOf(top) = %+v, want a comparable inclusion key", key)
	}
	w.mergeInclusions = map[MergeInclusion]bool{key: true}

	w.holdJoinedDeliveries()

	if top.Delivered {
		t.Fatalf("no evidence shows the merged pull request holds the base report, but the joined delivery was not held")
	}
	want := []JoinedInputProof{{Receipt: "base-receipt", Commit: "5555555555555555555555555555555555555555",
		Base: "4444444444444444444444444444444444444444"}}
	if got := w.UnheldJoinedInputs(top, pull); !slices.Equal(got, want) {
		t.Fatalf("UnheldJoinedInputs(top) = %+v, want %+v: the merge inclusion proof delivers the top report", got, want)
	}
}

func TestRetainedProductionTaskUsesItsSavedDefinition(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const key = "generated/production/1/default/top"
	const untaken = "generated/production/1/default/base"
	w, pull := joinedDeliveryWorkflow(repo, repo, head, head)
	w.Plan.Generation = 1
	w.Tasks[1].Attempt = "top-run"
	w.byTaskKey[key] = taskSlotState{index: len(w.Tasks)}
	w.Tasks = append(w.Tasks, TaskSlot{Key: key, ID: key, Attempt: "taken"})
	w.byTaskKey[untaken] = taskSlotState{index: len(w.Tasks)}
	w.Tasks = append(w.Tasks, TaskSlot{Key: untaken, ID: untaken})
	w.addAttempt(TaskAttempt{ID: "taken", Task: key, TaskKey: key, Current: true,
		Definition: report.AttemptPlanTask{ID: key, BlockID: key, Role: "tester", Type: "production",
			Agent: "test-worker", Repository: repo, PullRequest: pull.Number}})
	held := w.Attempt("taken")
	held.Inputs = []AttemptInput{{Attempt: "top-run"}}

	slot := w.Slot(key)
	w.deriveGeneratedTaskSlot(slot)
	if slot.Role != "tester" || !slot.LaunchReady || slot.Ready {
		t.Fatalf("taken task must stay launchable under its saved role, without a new offer: %+v", *slot)
	}
	if _, merge, legacy := w.ProductionMerge(held); !legacy || merge != pull.Merge {
		t.Fatalf("retained attempt's merge = %q, legacy = %t, want %q", merge, legacy, pull.Merge)
	}
	w.deriveGeneratedTaskSlot(w.Slot(untaken))
	if slots := w.VisibleTaskSlots(false); slices.ContainsFunc(slots, func(slot TaskSlot) bool {
		return slot.Key == untaken
	}) {
		t.Fatalf("untaken production task remains visible: %+v", slots)
	}

	held.Report = &report.Receipt{ID: "saved-report", Facts: report.Facts{Commit: pull.Merge}}
	slot.Attempt = ""
	w.setSlotResultAttempt(slot, held.ID)
	w.deriveGeneratedTaskSlot(slot)
	if slots := w.VisibleTaskSlots(false); !slices.ContainsFunc(slots, func(slot TaskSlot) bool {
		return slot.Key == key && slot.Role == "tester" && !slot.Ready
	}) {
		t.Fatalf("released production result disappeared: %+v", slots)
	}
}

func TestACarryRecordedWhileACheckWaitedProvesNoJoinedInputAfterTheMerge(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const reported = "6666666666666666666666666666666666666666"
	for _, tc := range []struct {
		name          string
		proved        []string
		wantDelivered bool
		wantProofs    []JoinedInputProof
	}{
		{name: "carry with a joined approval", proved: []string{"base-receipt", "top-receipt"}, wantDelivered: true},
		{name: "carry while a check waited",
			wantProofs: []JoinedInputProof{{Receipt: "base-receipt", Commit: "5555555555555555555555555555555555555555",
				Base: "4444444444444444444444444444444444444444"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, reported, head)
			top := w.Attempt("top-run")
			w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
				carriedReceipts: []string{"base-receipt", "top-receipt"}, provedReceipts: tc.proved}

			w.holdJoinedDeliveries()

			if top.Delivered != tc.wantDelivered {
				t.Fatalf("delivered = %t, want %t: the merged pull request carries both reports at %s", top.Delivered, tc.wantDelivered, head)
			}
			if got := w.UnheldJoinedInputs(top, pull); !slices.Equal(got, tc.wantProofs) {
				t.Fatalf("UnheldJoinedInputs(top) = %+v, want %+v: the carry of the top report holds the merged head", got, tc.wantProofs)
			}
		})
	}
}

// TestExpectedTaskCloseMergeNamesTheMergeOfAReviewBeforeItsInputCounts has a review that merged an existing pull
// request and needs work that merged on its own. The plan gave the work another agent since, so the review counts as
// delivered only once the work's own delivery is recorded, which a verified close does after it read the checks.
func TestExpectedTaskCloseMergeNamesTheMergeOfAReviewBeforeItsInputCounts(t *testing.T) {
	const repository, number = "example-org/example", 17
	const head = "2222222222222222222222222222222222222222"
	const merge = "3333333333333333333333333333333333333333"
	merges := true
	work := PlanTask{ID: "work", Role: "implementer", Merges: &merges}
	review := PlanTask{ID: "review", Role: "reviewer", Needs: &[]string{"work"}, Repository: repository, PullRequest: number, Merges: &merges}
	replanned := work
	replanned.Agent = "another"
	w := &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: work.ID, Key: work.TaskKey(), Attempt: "work-run"}, {ID: review.ID, Key: review.TaskKey(), Attempt: "review-run"}},
			Attempts: []TaskAttempt{
				{ID: "work-run", Task: work.ID, TaskKey: work.TaskKey(), Definition: report.AttemptPlanTask(work),
					Report: &report.Receipt{ID: "work-receipt", Facts: report.Facts{Verdict: "pass"}}},
				{ID: "review-run", Task: review.ID, TaskKey: review.TaskKey(), Definition: report.AttemptPlanTask(review), PassStands: true,
					Inputs: []AttemptInput{{Attempt: "work-run"}},
					Report: &report.Receipt{ID: "review-receipt", Issue: "EXAMPLE-1", Run: "review-run", Launch: 1, Session: "review-session",
						Facts: report.Facts{Verdict: "pass", Commit: head}},
					Launches: []AttemptLaunch{{Number: 1, Session: "review-session",
						Placement: &report.Placement{Repository: repository, PullRequest: number, Revision: head}}}},
			},
			PullRequests: []TaskPull{{Repository: repository, Number: number, Head: head, Merge: merge, State: "merged", Protected: true}},
		},
		Plan:      &Plan{Tasks: []PlanTask{replanned, review}},
		byTaskKey: map[string]taskSlotState{work.TaskKey(): {index: 0}, review.TaskKey(): {index: 1}},
		bySlug:    map[string]int{work.ID: 0, review.ID: 1},
		byAttempt: map[string]taskAttemptState{"work-run": {index: 0}, "review-run": {index: 1}},
	}
	slot, attempt := w.Slot(review.TaskKey()), w.Attempt("review-run")
	if basis, got := w.checkedPullDeliveryBasis(attempt), w.TaskCloseMerge(slot); len(basis) != 0 || got != "" {
		t.Fatalf("before the work's delivery is recorded the review counts by %d attempts at merge %q, want none", len(basis), got)
	}
	if got := w.ExpectedTaskCloseMerge(slot); got != merge {
		t.Errorf("the merge that a close can come to judge is %q, want %q", got, merge)
	}

	w.Attempt("work-run").Delivered = true
	attempt.Delivered = len(w.checkedPullDeliveryBasis(attempt)) != 0

	if got := w.TaskCloseMerge(slot); got != merge {
		t.Errorf("with the work's delivery recorded the review's merge is %q, want %q", got, merge)
	}
}
