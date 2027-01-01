package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const StagingStallAfter = 30 * time.Minute

func stagingPushPosition(pushes []StagingPush) (int, int64) {
	if len(pushes) == 0 {
		return 0, 0
	}
	p := pushes[len(pushes)-1]
	return p.N, p.Run
}

func stagingStallReason(s Staging, now time.Time, testStarted func() bool) string {
	if s.SHA == "" || len(s.Pushes) == 0 {
		if now.Sub(s.StartedAt) >= StagingStallAfter {
			return "the initial build and push did not finish within 30 minutes"
		}
		return ""
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.SentAt.IsZero() {
		start := s.StartedAt
		if push.N > 1 {
			start = push.IntendedAt
		}
		if now.Sub(start) >= StagingStallAfter {
			return "the staging push did not finish within its 30-minute send budget"
		}
	}
	if !push.SentAt.IsZero() && push.Run == 0 && now.Sub(push.SentAt) >= StagingStallAfter && !testStarted() {
		return "the staging push's test did not start within 30 minutes of its send"
	}
	if !push.CompletedAt.IsZero() && now.Sub(push.CompletedAt) >= StagingStallAfter {
		return "the completed staging run had no verdict within 30 minutes of its completion observation"
	}
	return ""
}

func (b *Bot) testStarted(ctx context.Context, s Staging) bool {
	push := s.Pushes[len(s.Pushes)-1]
	if s.Tester != TesterBuild {
		return push.Run != 0
	}
	if b.BuildTester == nil || b.BuildTester.Journal == nil {
		return false
	}
	events, err := b.BuildTester.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	return err == nil && slices.ContainsFunc(events, func(e BuildEvent) bool { return e.Kind == BuildJobIntent })
}

func (b *Bot) stagingWorkerError(ctx context.Context, s Staging, err error) (bool, error) {
	var stale *conflicts.StaleStackError
	if !errors.As(err, &stale) {
		return false, err
	}
	m, ok := memberNumber(s.Members, stale.Number)
	if !ok {
		return false, fmt.Errorf("stale_stack names non-member #%d: %w", stale.Number, err)
	}
	n, run := stagingPushPosition(s.Pushes)
	return b.endStaging(ctx, s, n, run, StagingLeaves, []StagingLeft{stagingLeft(s, m, LeftStaleStack, run, "", []int{})}, nil)
}
