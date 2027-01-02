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
	if s.Tester != TesterBuild && !push.SentAt.IsZero() && push.Run == 0 && now.Sub(push.SentAt) >= StagingStallAfter {
		return "the staging push's run was not found within 30 minutes of its send"
	}
	if !push.CompletedAt.IsZero() && now.Sub(stagingVerdictClock(push)) >= StagingStallAfter {
		return "the completed staging run had no verdict within 30 minutes of its completion observation or its last wait for the merge window"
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

func (s BuildSettings) jobLimits() BuildJobLimits {
	return BuildJobLimits{AdmitLimit: s.AdmitLimit, Deadline: s.Deadline, EndGrace: s.EndGrace}
}

func (b *Bot) unrecordedJobLimits() BuildJobLimits {
	limits := BuildSettings{}.WithDefaults().jobLimits()
	if b.BuildTester == nil {
		return limits
	}
	own := b.BuildTester.Settings.WithDefaults().jobLimits()
	return BuildJobLimits{AdmitLimit: max(limits.AdmitLimit, own.AdmitLimit), Deadline: max(limits.Deadline, own.Deadline),
		EndGrace: max(limits.EndGrace, own.EndGrace)}
}

func jobsTestLimit(run buildRunState, unrecorded BuildJobLimits) time.Time {
	var limit time.Time
	for _, name := range run.order {
		j := run.jobs[name]
		if j.deleted {
			continue
		}
		limits := unrecorded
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

// UnendedBuild is what a bot gives the store to lose a build that has no result at its test limit
// (StagingStore.ObserveUnendedTest): Result, the result of none that the store appends to the push's
// journal where the journal holds no result, and Unrecorded, the limits of a Job whose intent
// recorded none (BuildJobLimits), from a release before the intents recorded them. A bot counts
// such a Job at the longer of its own limits and the defaults; a bot with no build tester knows no
// limits of its own and counts the defaults, so it can lose, at the defaults' limit, such a Job
// that a release before ran with longer limits.
type UnendedBuild struct {
	Result     BuildEvent
	Unrecorded BuildJobLimits
}

// Due answers whether a build whose push's journal holds events is lost at now. Each Job of the
// journal has reached its own end, 30 minutes (StagingStallAfter) after its admission and its
// deadline and end grace, or after its creation, or its intent, and its admission limit, deadline and
// end grace, by the limits its intent recorded or Unrecorded; a deleted Job does not count. And
// the journal's first result, where it holds one, was written, by the database's clock
// (BuildEvent.RecordedAt), StagingStallAfter or more before now: a bot with a build tester acts on
// such a result at its next pass. held answers
// whether the journal holds that result, which then stays the push's result in place of Result.
func (u UnendedBuild) Due(events []BuildEvent, now time.Time) (due, held bool) {
	if now.Before(jobsTestLimit(foldBuildEvents(events), u.Unrecorded)) {
		return false, false
	}
	for _, e := range events {
		if e.Kind == BuildResult {
			return !now.Before(e.RecordedAt.Add(StagingStallAfter)), true
		}
	}
	return true, false
}

func (b *Bot) loseUnendedTest(ctx context.Context, s Staging, dbNow time.Time) (bool, error) {
	push := s.Pushes[len(s.Pushes)-1]
	work, reason := UnendedRunWork, PushOutsideCancel
	var build *UnendedBuild
	var run buildRunState
	jobsRead := false
	if s.Tester == TesterBuild {
		work, reason = BuildServiceWork, PushRunsAgain
		build = &UnendedBuild{
			Result:     BuildEvent{Kind: BuildResult, Result: "none", Reason: unendedBuildReason, At: dbNow},
			Unrecorded: b.unrecordedJobLimits(),
		}
		events, err := b.buildEvents(ctx, s, push.N)
		if err != nil {
			b.log().Warn("dispatch: merge bot: could not read the build journal of a started test at its limit",
				"repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		} else {
			if due, _ := build.Due(events, dbNow); !due {
				return false, nil
			}
			run, jobsRead = foldBuildEvents(events), true
		}
	}
	ok, err := b.Stagings.ObserveUnendedTest(ctx, s.Repo, s.ID, push.N, push.Run, work, reason, build)
	if err != nil || !ok {
		return false, err
	}
	b.log().Warn("dispatch: merge bot: started staging test had no result within its limit",
		"repo", s.Repo, "staging", s.ID, "push", push.N, "run", push.Run, "tester", s.Tester)
	if build != nil && b.BuildTester != nil {
		if events, err := b.buildEvents(ctx, s, push.N); err == nil {
			run, jobsRead = foldBuildEvents(events), true
		}
		if jobsRead {
			b.BuildTester.abandonUnended(ctx, s, push.N, run)
		}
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
