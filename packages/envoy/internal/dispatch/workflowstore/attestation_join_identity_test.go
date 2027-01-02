package workflowstore

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestObservedJoinedPullRequiresBothRecordedProviderIDs(t *testing.T) {
	t.Parallel()
	const (
		repo = "acme/widgets"
		head = "0123456789abcdef0123456789abcdef01234567"
	)
	var workflow TaskWorkflow
	workflow.addPull(TaskPull{Repository: repo, Number: 70, HeadRepository: repo, Head: head, State: "open"},
		taskPullState{repositoryID: 101, pullRequestID: 201, latest: true})
	workflow.addPull(TaskPull{Repository: repo, Number: 70, HeadRepository: repo, Head: head, State: "open"},
		taskPullState{repositoryID: 102, pullRequestID: 202, latest: true})
	workflow.PullRequests = workflow.PullRequests[1:]

	for _, tc := range []struct {
		name                 string
		repositoryID, pullID int64
		matches              bool
	}{
		{name: "neither ID"},
		{name: "repository ID only", repositoryID: 102},
		{name: "pull ID only", pullID: 202},
		{name: "the former identity", repositoryID: 101, pullID: 201},
		{name: "the exact identity", repositoryID: 102, pullID: 202, matches: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := report.ResultPullRequest{Repository: repo, Number: 70, RepositoryID: tc.repositoryID, PullID: tc.pullID}
			got := workflow.ObservedJoinedPull(&recorded)
			if (got != nil) != tc.matches {
				t.Fatalf("recorded IDs %d/%d at %s#%d resolved to %+v, want matching pull = %t",
					tc.repositoryID, tc.pullID, repo, recorded.Number, got, tc.matches)
			}
		})
	}
}
