package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type legacySnapshotChecksKey struct{}

type SnapshotChecks struct {
	Repo, Head                            string
	Event                                 bool
	Failed, Running, Successful, Statuses []string
}

func withLegacySnapshotChecks(ctx context.Context, repo string, pull mergewindow.PullRequest) context.Context {
	return context.WithValue(ctx, legacySnapshotChecksKey{}, snapshotChecks(repo, pull))
}

func snapshotChecks(repo string, pull mergewindow.PullRequest) SnapshotChecks {
	return SnapshotChecks{Repo: repo, Head: pull.ChecksHead,
		Failed: pull.FailedChecks, Running: pull.RunningChecks, Successful: pull.SuccessfulChecks, Statuses: pull.StatusContexts, Event: pull.EventCIEvidence}
}

func LegacySnapshotChecks(ctx context.Context) SnapshotChecks {
	checks, _ := ctx.Value(legacySnapshotChecksKey{}).(SnapshotChecks)
	return checks
}
