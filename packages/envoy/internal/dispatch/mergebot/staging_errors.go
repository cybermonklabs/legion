package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const StagingStallAfter = 30 * time.Minute

// StagingWaitMark is how often, at most, the bot records a wait at a completed run's conclusion for
// a fact the merge window still owes (StagingStore.RecordStagingWait). The run's verdict budget
// counts from the latest such record, so after the wait a failed read still has StagingStallAfter
// less this mark and one staging step before the staging stalls.
const StagingWaitMark = StagingStallAfter / 10

// stagingVerdictClock is when the verdict budget of push's completed run starts: its first
// completion observation, or the bot's latest recorded wait at its conclusion for the merge window
// where that is later, so no part of the wait counts against the members.
func stagingVerdictClock(push StagingPush) time.Time {
	if push.WaitedAt.After(push.CompletedAt) {
		return push.WaitedAt
	}
	return push.CompletedAt
}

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
	if !push.CompletedAt.IsZero() && now.Sub(stagingVerdictClock(push)) >= StagingStallAfter {
		return "the completed staging run had no verdict within 30 minutes of its completion observation or its last wait for the merge window"
	}
	return ""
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
