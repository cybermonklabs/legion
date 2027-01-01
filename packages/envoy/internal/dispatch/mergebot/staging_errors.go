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

// buildStallReason is why a staging tested on the build service ends stalled after a pass that
// failed: its push is sent and no bot's read of its build gave no error (StagingPush.BuildReadAt)
// for StagingStallAfter since the send or the last such read. A read of one bot counts for every
// bot, so a bot whose reads all fail does not end a build that another bot reads. The store ends
// the staging only while the push's journal holds no start of a Job (BuildStartKinds): a started
// build that no bot can read is not ended here.
func buildStallReason(s Staging, now time.Time) string {
	if s.Tester != TesterBuild || s.SHA == "" || len(s.Pushes) == 0 {
		return ""
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.SentAt.IsZero() {
		return ""
	}
	read := push.SentAt
	if push.BuildReadAt.After(read) {
		read = push.BuildReadAt
	}
	if now.Sub(read) < StagingStallAfter {
		return ""
	}
	return "no bot read the staging's build within 30 minutes of its push's send or of its last read"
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
