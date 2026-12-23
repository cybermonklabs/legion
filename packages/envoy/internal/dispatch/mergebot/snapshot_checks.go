package mergebot

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type SnapshotChecks struct {
	Head                        string
	Failed, Running, Successful []string
	Unconcluded                 []string
	Statuses                    []string
}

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
