package mergebot

import "github.com/sjawhar/envoy/internal/dispatch/mergewindow"

type SnapshotChecks struct {
	Head                        string
	Failed, Running, Successful []string
	Statuses                    []string
}

func SnapshotChecksOf(pr mergewindow.PullRequest) SnapshotChecks {
	return SnapshotChecks{Head: pr.ChecksHead, Failed: pr.FailedChecks, Running: pr.RunningChecks, Successful: pr.SuccessfulChecks,
		Statuses: pr.StatusContexts}
}
