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

// testLimit is the time from which the bot ends the started test of s's last push as lost after a
// pass that failed, and whether that push has one, before the build journal is read. It is counted
// from the push's stored send. A GitHub run that the bot has not observed complete, bound or not, has
// StagingStallAfter to bind and StagingRunWait to end. A build has, for the plan Job and then for the
// part Jobs, the admission limit, the deadline and two end graces, and then StagingStallAfter for the
// verdict, from the bot's limits or, where it has no build tester, the default ones; and at least
// StagingStallAfter after the last good read of any bot (StagingPush.BuildReadAt), so a bot whose
// reads fail does not end a build that another bot reads.
func (b *Bot) testLimit(s Staging) (time.Time, bool) {
	if s.SHA == "" || len(s.Pushes) == 0 {
		return time.Time{}, false
	}
	push := s.Pushes[len(s.Pushes)-1]
	if push.SentAt.IsZero() {
		return time.Time{}, false
	}
	if s.Tester != TesterBuild {
		return push.SentAt.Add(StagingStallAfter + StagingRunWait), push.CompletedAt.IsZero()
	}
	settings := b.buildSettings()
	limit := push.SentAt.Add(2*(settings.AdmitLimit+settings.Deadline+2*settings.EndGrace) + StagingStallAfter)
	if read := push.BuildReadAt.Add(StagingStallAfter); read.After(limit) {
		limit = read
	}
	return limit, true
}

func (b *Bot) buildSettings() BuildSettings {
	if b.BuildTester != nil {
		return b.BuildTester.Settings.WithDefaults()
	}
	return BuildSettings{}.WithDefaults()
}

// jobsTestLimit is the time from which no Job of run can still run by its own limits: its admission,
// or where the journal holds none its creation (or its intent) and its admission limit, then its
// deadline and its end grace, and StagingStallAfter more for the verdict. A Job counts with the
// limits its intent recorded (BuildJobLimits), and with fallback where it recorded none. A deleted
// Job does not count.
func jobsTestLimit(run buildRunState, fallback BuildSettings) time.Time {
	var limit time.Time
	for _, name := range run.order {
		j := run.jobs[name]
		if j.deleted {
			continue
		}
		limits := BuildJobLimits{AdmitLimit: fallback.AdmitLimit, Deadline: fallback.Deadline, EndGrace: fallback.EndGrace}
		if j.limits != nil {
			limits = *j.limits
		}
		var end time.Time
		switch {
		case j.admitted:
			end = j.admittedAt.Add(limits.Deadline + limits.EndGrace)
		case j.created:
			end = j.createdAt.Add(limits.AdmitLimit + limits.Deadline + limits.EndGrace)
		default:
			end = j.intentAt.Add(limits.AdmitLimit + limits.Deadline + limits.EndGrace)
		}
		if end = end.Add(StagingStallAfter); end.After(limit) {
			limit = end
		}
	}
	return limit
}

// UnendedBuild is what the store writes for a build that has no result at its test limit
// (StagingStore.ObserveUnendedTest): Result, the result of none appended to the push's journal where
// it holds no result, and KeepAfter, from which a result the journal holds keeps the run, as a bot
// with a build tester acts on it at its next pass.
type UnendedBuild struct {
	Result    BuildEvent
	KeepAfter time.Time
}

// loseUnendedTest ends the started test of s's last push, which has no result at its test limit, as
// lost work with no result, and the push runs again, up to CancelLimit runs. The bot then reads the
// lost run no more. A build first waits for each Job of its journal to reach its own end
// (jobsTestLimit). The store refuses the loss where the push's run completed, or where the push's
// journal holds a result written within StagingStallAfter: a bot with a build tester acts on it. It
// loses a run whose result no bot acted on within StagingStallAfter, and keeps that result as the
// push's. A bot with no build tester deletes no Job: each stops at its own deadline
// (activeDeadlineSeconds) once it runs. A bot whose journal read fails counts the limit from the send
// and the reads alone, and deletes no Job.
func (b *Bot) loseUnendedTest(ctx context.Context, s Staging, dbNow time.Time) (bool, error) {
	push := s.Pushes[len(s.Pushes)-1]
	work, reason := UnendedRunWork, PushOutsideCancel
	var build *UnendedBuild
	var run buildRunState
	jobsRead := false
	if s.Tester == TesterBuild {
		work, reason = BuildServiceWork, PushRunsAgain
		events, err := b.buildEvents(ctx, s, push.N)
		if err != nil {
			b.log().Warn("dispatch: merge bot: could not read the build journal of a started test at its limit",
				"repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		} else {
			run, jobsRead = foldBuildEvents(events), true
			if dbNow.Before(jobsTestLimit(run, b.buildSettings())) {
				return false, nil
			}
		}
		build = &UnendedBuild{
			Result:    BuildEvent{Kind: BuildResult, Result: "none", Reason: unendedBuildReason, At: dbNow},
			KeepAfter: dbNow.Add(-StagingStallAfter),
		}
	}
	ok, err := b.Stagings.ObserveUnendedTest(ctx, s.Repo, s.ID, push.N, push.Run, work, reason, build)
	if err != nil || !ok {
		return false, err
	}
	b.log().Warn("dispatch: merge bot: started staging test had no result within its limit",
		"repo", s.Repo, "staging", s.ID, "push", push.N, "run", push.Run, "tester", s.Tester)
	if jobsRead && b.BuildTester != nil {
		b.BuildTester.abandonUnended(ctx, s, push.N, run)
	}
	return b.runAgainAfterLoss(ctx, s, push, []string{work}, []int{}, reason)
}

func (b *Bot) buildEvents(ctx context.Context, s Staging, push int) ([]BuildEvent, error) {
	if b.BuildTester != nil {
		return b.BuildTester.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
	}
	if journal, ok := b.Stagings.(BuildJournal); ok {
		return journal.BuildEvents(ctx, s.Repo, s.ID, push)
	}
	return nil, errors.New("the bot has no build tester and its staging store keeps no build journal")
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
