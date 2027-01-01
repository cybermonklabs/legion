package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const StagingStallAfter = 30 * time.Minute

// StagingRunWait is how long the bot waits for the end of a GitHub staging run that it bound: GitHub
// stops a job on its own runners after 6 hours.
const StagingRunWait = 6 * time.Hour

// UnendedRunWork is the lost work of a started GitHub staging run that had no result at its test
// limit.
const UnendedRunWork = "workflow (no result within its limit)"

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

// testLimit is the time at which the bot ends the started test of s's last push as lost, and whether
// that push has one. It is counted only from the push's stored send. A bound GitHub run that GitHub
// has not ended has StagingStallAfter to bind and StagingRunWait to end. A build has, for the plan
// Job and then for the part Jobs, the admission limit, the deadline and two end graces, and then
// StagingStallAfter for the verdict. A bot with no build tester counts that limit from the default
// limits: the build may have started on a bot that had one, and then no bot reads it to its end.
func (b *Bot) testLimit(s Staging) (time.Time, bool) {
	if s.SHA == "" || len(s.Pushes) == 0 {
		return time.Time{}, false
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.SentAt.IsZero() {
		return time.Time{}, false
	}
	if s.Tester != TesterBuild {
		return push.SentAt.Add(StagingStallAfter + StagingRunWait), push.Run != 0 && push.CompletedAt.IsZero()
	}
	settings := BuildSettings{}.WithDefaults()
	if b.BuildTester != nil {
		settings = b.BuildTester.Settings.WithDefaults()
	}
	return push.SentAt.Add(2*(settings.AdmitLimit+settings.Deadline+2*settings.EndGrace) + StagingStallAfter), true
}

// loseUnendedTest ends the started test of s's last push, which has no result at its test limit, as
// lost work with no result, and the push runs again, up to CancelLimit runs. The bot then reads the
// lost run no more. A bot with no build tester records the lost build's result in the journal of its
// store and deletes no Job: each stops at its own deadline (activeDeadlineSeconds).
func (b *Bot) loseUnendedTest(ctx context.Context, s Staging, dbNow time.Time) (bool, error) {
	push := s.Pushes[len(s.Pushes)-1]
	b.log().Warn("dispatch: merge bot: started staging test had no result within its limit",
		"repo", s.Repo, "staging", s.ID, "push", push.N, "run", push.Run, "tester", s.Tester)
	if s.Tester != TesterBuild {
		return b.cancelStaging(ctx, s, push, []string{UnendedRunWork}, []int{}, PushOutsideCancel)
	}
	if b.BuildTester != nil {
		if err := b.BuildTester.loseUnended(ctx, s, push, dbNow); err != nil {
			return false, err
		}
	} else if journal, ok := b.Stagings.(BuildJournal); ok {
		if err := recordUnendedBuild(ctx, journal, s, push, dbNow); err != nil {
			return false, err
		}
	}
	return b.cancelStaging(ctx, s, push, []string{BuildServiceWork}, []int{}, PushRunsAgain)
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
