package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const StagingStallAfter = 30 * time.Minute

// StagingRunLimit is how long the bot waits for the listed checks of a sent staging push while its
// GitHub run still runs: 6 hours, when GitHub stops a job on its own runners. A check that has not
// ended by then has no result, and the bot tests the same commit again, at most twice (spec, what
// must pass on a test branch). The build service's Jobs have limits of their own.
const StagingRunLimit = 6 * time.Hour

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
	// A GitHub tester's push whose run is still unbound stalls StagingStallAfter past the start
	// grace: the grace and both waits for a listed check (CheckWait, each under half of
	// StagingStallAfter) end first, and then the run has no result and the commit is tested again
	// (spec R21). The stall ends a staging whose push cannot get even that far.
	if s.Tester != TesterBuild && !push.SentAt.IsZero() && push.Run == 0 && now.Sub(push.SentAt) >= StagingRunGrace+StagingStallAfter {
		return fmt.Sprintf("the staging push's run was not found within %d minutes of its send", (StagingRunGrace+StagingStallAfter)/time.Minute)
	}
	if !push.CompletedAt.IsZero() && now.Sub(push.CompletedAt) >= StagingStallAfter {
		return "the completed staging run had no verdict within 30 minutes of its completion observation"
	}
	return ""
}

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
