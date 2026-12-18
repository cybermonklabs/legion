package mergebot

import "github.com/sjawhar/envoy/internal/dispatch/mergewindow"

// SnapshotChecks is a pull request's checks at ChecksHead as the window's snapshot holds them
// (mergewindow.PullRequest): the CI evidence the gate's read at that head answers each check CI
// proves from (api.GateReader.ResultsAt). The bot reads results only after Ready judged these
// same lists at the pull request's head, so the gate judges the view Ready judged.
type SnapshotChecks struct {
	Head                        string   // ChecksHead
	Failed, Running, Successful []string // FailedChecks, RunningChecks, SuccessfulChecks
	Statuses                    []string // StatusContexts
}

// SnapshotChecksOf is pr's checks at its ChecksHead.
func SnapshotChecksOf(pr mergewindow.PullRequest) SnapshotChecks {
	return SnapshotChecks{Head: pr.ChecksHead, Failed: pr.FailedChecks, Running: pr.RunningChecks, Successful: pr.SuccessfulChecks,
		Statuses: pr.StatusContexts}
}
