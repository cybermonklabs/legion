package workflowstore

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestCurrentGitHubReadinessControlsTheReviewSuccessor(t *testing.T) {
	const repo = "example-org/source"
	const head = "2222222222222222222222222222222222222222"
	const old = "1111111111111111111111111111111111111111"
	review := PlanTask{ID: "review", Role: "reviewer"}
	successor := PlanTask{ID: "accept", Role: "architect", Needs: &[]string{"review"}}
	reviewKey, acceptKey := review.TaskKey(), successor.TaskKey()
	accepted := &report.Receipt{Facts: report.Facts{Verdict: "pass", Commit: head}}
	w := TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: "review", Key: reviewKey}, {ID: "accept", Key: acceptKey}},
			Attempts: []TaskAttempt{{ID: "review-run", Task: "review", TaskKey: reviewKey, Definition: report.AttemptPlanTask(review), Report: accepted, Decision: "pass", PassStands: true,
				Launches: []AttemptLaunch{{Number: 1, Placement: &report.Placement{Repository: repo, PullRequest: 17, Revision: head}}}},
				{ID: "accept-run", Task: "accept", TaskKey: acceptKey, Definition: report.AttemptPlanTask(successor), Current: true, Inputs: []AttemptInput{{Attempt: "review-run"}}}},
		},
		Plan:      &Plan{Tasks: []PlanTask{review, successor}},
		byTaskKey: map[string]taskSlotState{reviewKey: {index: 0, resultAttempt: "review-run"}, acceptKey: {index: 1}},
		bySlug:    map[string]int{"review": 0, "accept": 1},
		byAttempt: map[string]taskAttemptState{"review-run": {index: 0}, "accept-run": {index: 1}},
	}
	for _, tc := range []struct {
		name  string
		read  *report.GitHubReadiness
		other *TaskPull
		want  bool
	}{
		{"unconfigured repository", nil, nil, true},
		{"current denial", &report.GitHubReadiness{Head: head, State: "NO"}, nil, false},
		{"old approval", &report.GitHubReadiness{Head: old, State: "YES"}, nil, false},
		{"unread", &report.GitHubReadiness{State: "UNKNOWN"}, nil, false},
		{"current approval", &report.GitHubReadiness{Head: head, State: "YES"}, nil, true},
		{
			name: "another pull request at the same head cannot hold the successor",
			read: &report.GitHubReadiness{Head: head, State: "YES"},
			other: &TaskPull{Repository: repo, Number: 16, Head: head, State: "open",
				GitHubReadiness: &report.GitHubReadiness{Head: head, State: "NO"}},
			want: true,
		},
		{
			name: "another pull request at the same head cannot deliver the review",
			read: &report.GitHubReadiness{Head: head, State: "NO"},
			other: &TaskPull{Repository: repo, Number: 16, Head: head, State: "merged", Protected: true,
				Merge: old, GitHubReadiness: &report.GitHubReadiness{Head: head, State: "YES"}},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reviewPull := TaskPull{Repository: repo, Number: 17, Head: head, State: "open", GitHubReadiness: tc.read}
			w.PullRequests = []TaskPull{reviewPull}
			if tc.other != nil {
				w.PullRequests = []TaskPull{*tc.other, reviewPull}
			}
			_, ready := w.CurrentInputs(successor)
			launchable := w.LaunchAllowed(w.Attempt("accept-run"))
			if ready != tc.want || launchable != tc.want {
				t.Errorf("successor eligible=%t launchable=%t, want both %t", ready, launchable, tc.want)
			}
			if a := w.Attempt("review-run"); a.Report != accepted || a.Decision != "pass" || !a.PassStands {
				t.Errorf("the GitHub observation changed the accepted review: %+v", a)
			}
		})
	}
}
