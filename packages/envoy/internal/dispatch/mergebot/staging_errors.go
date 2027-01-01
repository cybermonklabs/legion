package mergebot

import (
	"context"
	"errors"
	"fmt"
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

func stagingStallReason(s Staging, now time.Time) string {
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
	if s.Tester != TesterBuild && !push.SentAt.IsZero() && push.Run == 0 && now.Sub(push.SentAt) >= StagingStallAfter {
		return "the staging push's run was not found within 30 minutes of its send"
	}
	if !push.CompletedAt.IsZero() && now.Sub(push.CompletedAt) >= StagingStallAfter {
		return "the completed staging run had no verdict within 30 minutes of its completion observation"
	}
	return ""
}

type buildFailing struct {
	run         string
	since, last time.Time
}

func (b *Bot) buildStallReason(ctx context.Context, s Staging, now time.Time, failure error) string {
	if failure == nil || s.Tester != TesterBuild || len(s.Pushes) == 0 || s.Pushes[len(s.Pushes)-1].SentAt.IsZero() {
		delete(b.buildFailing, s.Repo)
		return ""
	}
	push := s.Pushes[len(s.Pushes)-1].N
	run := buildRunKey(s.Repo, s.ID, push)
	failing := b.buildFailing[s.Repo]
	if failing.run != run || now.Sub(failing.last) > 5*b.intervals().Staging {
		failing = buildFailing{run: run, since: now}
	}
	failing.last = now
	if b.buildFailing == nil {
		b.buildFailing = map[string]buildFailing{}
	}
	b.buildFailing[s.Repo] = failing
	if now.Sub(failing.since) < StagingStallAfter {
		return ""
	}
	if b.BuildTester == nil || len(b.BuildTester.Workers) == 0 {
		return "the bot could read no build result for 30 minutes: it has no build tester, or its build tester has no worker reader"
	}
	events, err := b.BuildTester.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
	if err != nil || foldBuildEvents(events).started() {
		return ""
	}
	return "every pass of the build tester failed for 30 minutes, and no build of the push was seen to start"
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
