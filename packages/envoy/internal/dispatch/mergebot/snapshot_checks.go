package mergebot

import "github.com/sjawhar/envoy/internal/dispatch/mergewindow"

type SnapshotChecks struct {
	Head                        string
	Failed, Running, Successful []string
	Passed                      []string
	SkippedRunIDs               map[string]uint64
	Statuses                    []string
}

func SnapshotChecksOf(pr mergewindow.PullRequest) SnapshotChecks {
	return SnapshotChecks{Head: pr.ChecksHead, Failed: pr.FailedChecks, Running: pr.RunningChecks, Successful: pr.SuccessfulChecks,
		Passed: pr.PassedChecks, SkippedRunIDs: pr.SkippedRunIDs, Statuses: pr.StatusContexts}
}
