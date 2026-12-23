package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// SnapshotChecks is a pull request's checks at ChecksHead as the window's snapshot holds them
// (mergewindow.PullRequest): the CI evidence the gate's read at that head answers each check CI
// proves from (api.GateReader.ResultsAt). The bot reads results only after Ready judged these
// same lists at the pull request's head, so the gate judges the view Ready judged. Running names
// each check with a run that is queued or in progress, and Unconcluded each other check whose run
// completed with no conclusion yet (mergewindow.CheckRun.Running), so the gate tells the two apart;
// a name Failed holds can be in Running too, where a run of it still runs beside the failure.
type SnapshotChecks struct {
	Head                        string   // ChecksHead
	Failed, Running, Successful []string // FailedChecks, RunningChecks, SuccessfulChecks
	Unconcluded                 []string
	Statuses                    []string // the contexts of Statuses
}

// SnapshotChecksOf names ChecksHead as the evidence's head, not Head: the window can hold checks of
// a head the pull request has moved past, and the gate must see that to fail closed. Of each name
// RunningChecks holds, one with a run that is queued or in progress, or with no run but a pending
// commit status, is Running, and one whose every run that has no conclusion completed is
// Unconcluded; each name with a run that is queued or in progress is Running also where
// FailedChecks holds it.
func SnapshotChecksOf(pr mergewindow.PullRequest) SnapshotChecks {
	checks := SnapshotChecks{Head: pr.ChecksHead, Failed: pr.FailedChecks, Successful: pr.SuccessfulChecks}
	running := func(name string) bool {
		return slices.ContainsFunc(pr.CheckRuns, func(run mergewindow.CheckRun) bool { return run.Name == name && run.Running })
	}
	unconcluded := func(name string) bool {
		return slices.ContainsFunc(pr.CheckRuns, func(run mergewindow.CheckRun) bool {
			return run.Name == name && !run.Running && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassNotCompleted
		})
	}
	for _, name := range pr.RunningChecks {
		if !running(name) && unconcluded(name) {
			checks.Unconcluded = append(checks.Unconcluded, name)
		} else {
			checks.Running = append(checks.Running, name)
		}
	}
	for _, name := range pr.FailedChecks {
		if running(name) && !slices.Contains(checks.Running, name) {
			checks.Running = append(checks.Running, name)
		}
	}
	for _, status := range pr.Statuses {
		checks.Statuses = append(checks.Statuses, status.Context)
	}
	return checks
}
