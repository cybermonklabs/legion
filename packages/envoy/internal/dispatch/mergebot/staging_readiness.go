package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// waitAtConclusion is staging s's wait at the conclusion of push's completed run for a fact the
// merge window still owes, such as a member's checks that it has not read at its head, or an
// evaluation of the window's current input that the window has not published. It records the wait
// at its first step and then at most every StagingWaitMark, and the run's verdict budget counts
// again from that record (stagingVerdictClock): no part of the wait counts against the members,
// and a read that fails after the wait still has its budget. It returns errPeerReadPending.
func (b *Bot) waitAtConclusion(ctx context.Context, s Staging, push StagingPush, dbNow time.Time) error {
	if !push.WaitedAt.IsZero() && dbNow.Sub(stagingVerdictClock(push)) < StagingWaitMark {
		return errPeerReadPending
	}
	if _, err := b.Stagings.RecordStagingWait(ctx, s.Repo, s.ID, push.N, push.Run); err != nil {
		b.log().WarnContext(ctx, "dispatch: merge bot: could not record a staging's wait for the merge window",
			"repo", s.Repo, "staging", s.ID, "push", push.N, "run", push.Run, "error", err)
	}
	return errPeerReadPending
}

// notReadyAtConclusion judges each member of staging s at the conclusion of its run. A member
// whose checks the window has not read at its head waits (errChecksUnread) until unreadOver; then
// it leaves as not ready on those checks (stagingChecksUnreadBound).
func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64, unreadOver bool) (notReady []StagingLeft, ready, judged, pending bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() || seen.evaluation.InputFingerprint == "" {
		return nil, false, false, false
	}
	input, err := b.Stagings.StagingWindowInput(ctx, s.Repo)
	if err != nil {
		return nil, false, true, false
	}
	if input != seen.evaluation.InputFingerprint {
		return nil, false, false, false
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	wait := false
	for _, member := range s.Members {
		leaves := func(issue, fact string, named []int) {
			left := stagingLeft(s, member, LeftNotReady, run, fact, named)
			if issue != "" {
				left.IssueKey = issue
			}
			notReady = append(notReady, left)
		}
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			leaves("", "absent from the merge window's read", []int{})
			continue
		}
		pr := seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			leaves(pr.Rank.IssueKey, "head not read", []int{})
			continue
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		r, _, err := b.readStagedMember(ctx, s, &seen, pr, member, bases)
		switch {
		case unreadOver && errors.Is(err, errChecksUnread):
			fact, named := readinessFact(notRead(LeftOutFactChecks))
			leaves(pr.Rank.IssueKey, fact, named)
		case errors.Is(err, errPeerReadPending):
			wait = true
		case err == errNoWindowAdmission:
			leaves(pr.Rank.IssueKey, err.Error(), []int{})
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves(pr.Rank.IssueKey, "issue facts unreadable", []int{})
		case !r.Ready:
			fact, named := readinessFact(r)
			leaves(pr.Rank.IssueKey, fact, named)
		}
	}
	return notReady, !wait && len(notReady) == 0, !wait || len(notReady) > 0, wait && len(notReady) == 0
}

func readinessFact(r Readiness) (fact string, named []int) {
	switch {
	case r.Check != "":
		fact = string(r.Reason) + ": " + r.Check
	case r.Fact != "":
		fact = string(r.Reason) + ": " + r.Fact
	default:
		fact = string(r.Reason)
	}
	if r.Copied {
		return fact, nil
	}
	return fact, []int{}
}

func memberAdmission(e mergewindow.Evaluation, number int, head string) (mergewindow.Admission, bool) {
	if i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number && a.Head == head }); i >= 0 {
		return e.Admissions[i], true
	}
	for _, h := range e.Heads {
		if h.Head != head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == number && v.Kind == mergewindow.Held {
				return mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Held, Reason: v.Line}, true
			}
		}
	}
	return mergewindow.Admission{}, false
}

var errNoWindowAdmission = errors.New("no merge window admission at this head")

// errChecksUnread is a staged member whose checks the window has not read at its head, as after a
// loss of CI messages, when the window reads the checks of every open head as unread until
// Dispatch has proved each head's commit again. The bot waits for that read, as for any pending
// fact of the window: it keeps the member, the staging and its run, and counts no part of the wait,
// up to stagingChecksUnreadBound from the end of the run.
var errChecksUnread = fmt.Errorf("the merge window has not read the checks at this head: %w", errPeerReadPending)

// checksUnread reports whether the first fact that keeps pr from being ready at s, the window's
// admission aside, is its checks, unread at its head.
func checksUnread(pr mergewindow.PullRequest, s mergewindow.Snapshot) bool {
	r := readyAtSnapshot(pr, nil, IssueResults{Read: true}, s)
	return r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactChecks
}

// readStagedMember reads member's readiness at the window's latest read. A member whose checks
// the window has not read at its head has its issue read first: a fact of its issue that was read
// and fails (failedIssueFact) is its answer, since no read of the checks can make it ready;
// otherwise it waits (errChecksUnread). Its own ci is one of those checks, so the bot judges it
// with them.
func (b *Bot) readStagedMember(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, bases map[string]string) (Readiness, []GroupTargetCheck, error) {
	s := &seen.snapshot
	if bases == nil && pr.Rank.HasIssue {
		bases = mergewindow.BaseHeads(*s)
	}
	if checksUnread(pr, *s) {
		results, err := b.readIssueFacts(ctx, staging.Repo, s.EventCIEvidence, pr, member.Head, bases[pr.BaseRef], staging.Tester)
		if err != nil {
			b.log().WarnContext(ctx, "dispatch: merge bot: read the issue of a member whose checks the merge window has not read",
				"repo", staging.Repo, "number", member.Number, "head", member.Head, "error", err)
			return Readiness{}, nil, errChecksUnread
		}
		if r, failed := failedIssueFact(results); failed {
			return r, nil, nil
		}
		return Readiness{}, nil, errChecksUnread
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	gate := &admission
	if (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now) {
		gate = nil
	} else if !found {
		return Readiness{}, nil, errNoWindowAdmission
	}
	if r := readyAtSnapshot(pr, gate, IssueResults{Read: true}, *s); !r.Ready {
		return r, nil, nil
	}
	results, err := b.readIssueForTester(ctx, staging.Repo, s.EventCIEvidence, pr, member.Head, bases[pr.BaseRef], staging.Tester, nil)
	if err != nil {
		return Readiness{}, nil, err
	}
	r := readyAtSnapshot(pr, gate, results, *s)
	if r.Ready && gate == nil {
		return Readiness{}, nil, errPeerReadPending
	}
	return r, results.GroupTargets, nil
}

// failedIssueFact is the fact of an issue's results that was read and fails while the window has
// not read the checks at the pull request's head: a design gate that is not open, an acceptance
// that has not passed, or a before_merge check that has not passed where no applicable check rests
// on CI. A check that rests on CI can read as failed or unread for the same lost CI messages as
// the checks, and an issue the bot could not read is no failure, so the bot waits for those with
// the checks (errChecksUnread).
func failedIssueFact(results IssueResults) (Readiness, bool) {
	switch {
	case results.DesignGateNotOpen:
		return Readiness{Reason: LeftOutDesignGateNotOpen}, true
	case !results.Read:
		return Readiness{}, false
	case results.AcceptanceRequired && !results.AcceptancePassed:
		return Readiness{Reason: LeftOutIssueAcceptanceNotPassed}, true
	case results.DependsOnCI:
		return Readiness{}, false
	}
	r := issueReadiness(results)
	return r, !r.Ready
}

func windowReadPending(e mergewindow.Evaluation, member Member, now func() time.Time) bool {
	for _, h := range e.Heads {
		if h.Head == member.Head {
			return slices.ContainsFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
				return v.Number == member.Number && v.Kind == mergewindow.NotJudged &&
					(v.ConflictReadPending || !v.PeerReadUntil.IsZero() && now().Before(v.PeerReadUntil))
			})
		}
	}
	return false
}

func (b *Bot) readIssue(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
	tester, err := b.newStagingTester()
	if err != nil {
		return IssueResults{}, err
	}
	return b.readIssueForTester(ctx, repo, event, pr, head, base, tester, nil)
}

func (b *Bot) readIssueForTester(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base, tester string, kept *OwnCI) (IssueResults, error) {
	results, err := b.readIssueFacts(ctx, repo, event, pr, head, base, tester)
	if err != nil {
		return results, err
	}
	results.CI = b.ownCIFor(ctx, repo, pr, head, results, kept)
	return results, nil
}

// readIssueFacts reads the facts of pr's issue at head for a staging under tester, its own ci
// aside: a Build Service staging's own run proves the issue's checks that it tested
// (GroupTargets), so those are no failing checks of it.
func (b *Bot) readIssueFacts(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base, tester string) (IssueResults, error) {
	results, err := b.readIssueResults(ctx, repo, event, pr, head, base)
	if err != nil {
		return results, err
	}
	if tester == TesterBuild && len(results.GroupTargets) > 0 {
		results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(id string) bool {
			return slices.ContainsFunc(results.GroupTargets, func(check GroupTargetCheck) bool { return check.ID == id })
		})
	}
	return results, nil
}

func (b *Bot) ownCIFor(ctx context.Context, repo string, pr mergewindow.PullRequest, head string, results IssueResults, kept *OwnCI) *OwnCI {
	if b.OwnCI == nil || !issueReadiness(results).Ready {
		return nil
	}
	if kept != nil {
		return kept
	}
	return b.readOwnCI(ctx, repo, pr, head)
}

// readOwnCI reads the fact on the pull request's own ci at head, whatever its issue's readiness.
func (b *Bot) readOwnCI(ctx context.Context, repo string, pr mergewindow.PullRequest, head string) *OwnCI {
	return new(b.OwnCI(githubrate.WithCaller(ctx, GitHubCaller), repo, pr.Number, head, pr.BaseRef))
}

func (b *Bot) readIssueResults(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
	if !pr.Rank.HasIssue {
		return IssueResults{Read: true}, nil
	}
	mode := b.Modes.Of(repo)
	if mode == ModeStage || finishesLanding(mode) {
		open, err := b.designGateReady(ctx, pr.Rank.IssueKey, repo, pr.Number, pr.StoredHeadRef)
		if err != nil {
			return IssueResults{}, err
		}
		if !open {
			return IssueResults{DesignGateNotOpen: true}, nil
		}
	}
	if b.Results == nil {
		return IssueResults{}, errors.New("the bot has no issue results reader")
	}
	ctx = withWindowCIServing(githubrate.WithCaller(ctx, GitHubCaller), event)
	if pr.ChecksHead == head && len(pr.FailedChecks) > 0 {
		ctx = WithWindowCheckFailures(ctx, repo, head, pr.FailedChecks)
	}
	results, err := b.Results(ctx, pr.Rank.IssueKey, head, repo, base, pr.Number)
	if err == nil && (results.StaleHead != nil || len(results.UnreadableCIRepo) > 0) {
		attrs := []any{"repo", repo, "number", pr.Number, "issue", pr.Rank.IssueKey, "head", head}
		if results.StaleHead != nil {
			attrs = append(attrs, "stored_head", results.StaleHead.Stored, "asked_head", results.StaleHead.Asked)
		}
		for _, check := range results.UnreadableCIRepo {
			attrs = append(attrs, "unreadable_ci_repo", check.Check+"="+check.Value)
		}
		b.log().Warn("dispatch: merge bot: the issue's results fail checks no result can pass", attrs...)
	}
	return results, err
}

func (b *Bot) designGateReady(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error) {
	if issue == "" {
		return false, nil
	}
	legion, err := b.Stagings.IsLegionPR(ctx, issue, repo, number, headBranch)
	if err != nil {
		return false, fmt.Errorf("classify %s#%d for its design gate: %w", repo, number, err)
	}
	if !legion {
		return true, nil
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design gate of %s: %w", issue, err)
	}
	return published && openPresent && open != nil && *open, nil
}
