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

func stagingVerdictClock(push StagingPush) time.Time {
	if push.WaitedAt.After(push.CompletedAt) {
		return push.WaitedAt
	}
	return push.CompletedAt
}

// StagingChecksUnreadBound is how long the bot waits for the merge window to read a staged
// member's checks at its head, from the end of the staging's run, at the run's conclusion and at
// its landing alike. Past it each member whose checks the window still has not read leaves as not
// ready, with no failure and no cooldown, and the others go on. The wait exists to save a finished
// run, and after 30 minutes it has cost the others as much as a new run without that member; the
// window proves a head again in 10 to 15 minutes as a rule.
const StagingChecksUnreadBound = 30 * time.Minute

func stagingRunEnd(s Staging) time.Time {
	if n := len(s.Pushes); n > 0 && !s.Pushes[n-1].CompletedAt.IsZero() {
		return s.Pushes[n-1].CompletedAt
	}
	return s.TestedAt
}

func checksUnreadWaitOver(s Staging, now time.Time) bool {
	end := stagingRunEnd(s)
	return end.IsZero() || now.Sub(end) >= StagingChecksUnreadBound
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
