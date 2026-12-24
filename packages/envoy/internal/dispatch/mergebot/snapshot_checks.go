package mergebot

import (
	"context"
	"github.com/sjawhar/envoy/cievidence"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type legacySnapshotChecksKey struct{}

type SnapshotChecks struct {
	Repo, Head                            string
	Event                                 bool
	Failed, Running, Successful, Statuses []string
	Unconcluded                           []string
}

func withLegacySnapshotChecks(ctx context.Context, repo string, pull mergewindow.PullRequest) context.Context {
	return context.WithValue(ctx, legacySnapshotChecksKey{}, snapshotWithRepo(repo, pull))
}

func LegacySnapshotChecks(ctx context.Context) SnapshotChecks {
	checks, _ := ctx.Value(legacySnapshotChecksKey{}).(SnapshotChecks)
	return checks
}

func SnapshotChecksOf(pr mergewindow.PullRequest) SnapshotChecks {
	checks := SnapshotChecks{Head: pr.ChecksHead, Failed: pr.FailedChecks, Successful: pr.SuccessfulChecks, Statuses: pr.StatusContexts, Event: pr.EventCIEvidence}
	if len(pr.Statuses) != 0 {
		checks.Statuses = make([]string, len(pr.Statuses))
		for i, status := range pr.Statuses {
			checks.Statuses[i] = status.Context
		}
	}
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
	return checks
}

func snapshotWithRepo(repo string, pr mergewindow.PullRequest) SnapshotChecks {
	checks := SnapshotChecksOf(pr)
	checks.Repo = repo
	return checks
}
