package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type legacySnapshotChecksKey struct{}

type SnapshotChecks struct {
	Repo, Head                          string
	Event                               bool
	Failed, Passed, Running, Successful []string
	Statuses                            []string
	SkippedRunIDs                       map[string]uint64
}

func withLegacySnapshotChecks(ctx context.Context, repo string, pull mergewindow.PullRequest) context.Context {
	return context.WithValue(ctx, legacySnapshotChecksKey{}, SnapshotChecks{Repo: repo, Head: pull.ChecksHead, Event: pull.EventCIEvidence,
		Failed: pull.FailedChecks, Passed: pull.PassedChecks, Running: pull.RunningChecks, Successful: pull.SuccessfulChecks,
		Statuses: pull.StatusContexts, SkippedRunIDs: pull.SkippedRunIDs})
}

func LegacySnapshotChecks(ctx context.Context) SnapshotChecks {
	checks, _ := ctx.Value(legacySnapshotChecksKey{}).(SnapshotChecks)
	return checks
}
