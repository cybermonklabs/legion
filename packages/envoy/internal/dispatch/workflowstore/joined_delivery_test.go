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
		carriedReceipts: []string{"base-receipt"}}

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
		carriedReceipts: []string{"base-receipt"}}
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

func TestACarryRecordedWhileACheckWaitedProvesNoJoinedInputAfterTheMerge(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const reported = "6666666666666666666666666666666666666666"
	for _, tc := range []struct {
		name          string
		unproved      []string
		wantDelivered bool
		wantProofs    []JoinedInputProof
	}{
		{name: "carry with a joined approval", wantDelivered: true},
		{name: "carry while a check waited", unproved: []string{"base-receipt", "top-receipt"},
			wantProofs: []JoinedInputProof{{Receipt: "base-receipt", Commit: "5555555555555555555555555555555555555555",
				Base: "4444444444444444444444444444444444444444"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pull := joinedDeliveryWorkflow(repo, repo, reported, head)
			top := w.Attempt("top-run")
			w.pullState[taskPullID{pull.Repository, pull.Number}] = taskPullState{repositoryID: 501, pullRequestID: 9001,
				carriedReceipts: []string{"base-receipt", "top-receipt"}, unprovedReceipts: tc.unproved}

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
