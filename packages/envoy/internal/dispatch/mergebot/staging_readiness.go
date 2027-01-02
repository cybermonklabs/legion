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

func departureIssue(member Member, head string, rank mergewindow.DeliveryRank) string {
	if claimMatchesStagedHead(member, head, rank) {
		return landingIssueKey(rank)
	}
	return member.Rank.IssueKey
}

func claimMatchesStagedHead(member Member, head string, rank mergewindow.DeliveryRank) bool {
	return head != "" && head == member.Head && rank.Known
}

func (b *Bot) evaluatedDepartureIssue(repo string, member Member, head string) string {
	for _, pr := range b.latest[repo].snapshot.PullRequests {
		if pr.Number == member.Number && pr.Head == head {
			return departureIssue(member, head, pr.Rank)
		}
	}
	return member.Rank.IssueKey
}

func (b *Bot) recordWaitAtConclusion(ctx context.Context, s Staging, push StagingPush, dbNow time.Time) {
	if !push.WaitedAt.IsZero() && dbNow.Sub(stagingVerdictClock(push)) < StagingWaitMark {
		return
	}
	if _, err := b.Stagings.RecordStagingWait(ctx, s.Repo, s.ID, push.N, push.Run); err != nil {
		b.log().WarnContext(ctx, "dispatch: merge bot: could not record a staging's wait for the merge window",
			"repo", s.Repo, "staging", s.ID, "push", push.N, "run", push.Run, "error", err)
	}
}

func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64, dbNow time.Time) (notReady []StagingLeft, ready, judged, pending bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() ||
		seen.evaluation.InputFingerprint == "" || !seen.readinessCurrent() {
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
		var pr mergewindow.PullRequest
		leaves := func(fact string, named []int) {
			left := stagingLeft(s, member, LeftNotReady, run, fact, named)
			left.IssueKey = departureIssue(member, pr.Head, pr.Rank)
			notReady = append(notReady, left)
		}
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(candidate mergewindow.PullRequest) bool { return candidate.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			leaves("absent from the merge window's read", []int{})
			continue
		}
		pr = seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			leaves("head not read", []int{})
			continue
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		r, _, err := b.readStagedMember(ctx, s, &seen, pr, member, bases[pr.BaseRef], dbNow)
		switch {
		case errors.Is(err, errPeerReadPending):
			wait = true
		case err == errNoWindowAdmission:
			leaves(err.Error(), []int{})
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves("issue facts unreadable", []int{})
		case !r.Ready:
			fact, named := readinessFact(r)
			leaves(fact, named)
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

func checksUnread(pr mergewindow.PullRequest, s mergewindow.Snapshot, base string) bool {
	r := readyBeforeIssue(pr, nil, s.DefaultBranch, base, s.Producer.DispatchApp)
	return r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactChecks
}

func windowHolds(e mergewindow.Evaluation, member Member) bool {
	admission, found := memberAdmission(e, member.Number, member.Head)
	return found && admission.Kind == mergewindow.Held
}

func (b *Bot) readStagedMember(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, base string, now time.Time) (Readiness, []GroupTargetCheck, error) {
	s := &seen.snapshot
	if checksUnread(pr, *s, base) && !windowHolds(seen.evaluation, member) {
		if checksUnreadWaitOver(staging, now) {
			return notRead(LeftOutFactChecks), nil, nil
		}
		results, err := b.readIssueResults(ctx, staging.Repo, s.EventCIEvidence, pr, member.Head, base, staging.Tester)
		if err != nil {
			b.log().WarnContext(ctx, "dispatch: merge bot: read the issue of a member whose checks the merge window has not read",
				"repo", staging.Repo, "number", member.Number, "head", member.Head, "error", err)
		} else if r, failed := failedIssueFact(pr.Rank.HasIssue, results); failed {
			return r, nil, nil
		}
		return Readiness{}, nil, errPeerReadPending
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	peerPending := (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now)
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	if r := readyBeforeIssue(pr, gate, s.DefaultBranch, base, s.Producer.DispatchApp); !r.Ready {
		return r, nil, nil
	}
	if !found && !peerPending {
		return Readiness{}, nil, errNoWindowAdmission
	}
	results, err := b.readIssueForTester(ctx, staging.Repo, s.EventCIEvidence, pr, member.Head, base, staging.Tester, nil)
	if err != nil {
		return Readiness{}, nil, err
	}
	r := refusedOnMissingCIRecord(readyWithIssue(pr, results))
	if r.Ready && peerPending {
		return Readiness{}, nil, errPeerReadPending
	}
	return r, results.GroupTargets, nil
}

func failedIssueFact(claimed bool, results IssueResults) (Readiness, bool) {
	if !results.Read && len(results.ReadFailed) > 0 {
		results.Read = true
		results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(check string) bool { return slices.Contains(results.ReadFailed, check) })
	}
	r := issueReadiness(claimed, results)
	switch r.Reason {
	case LeftOutDesignGateNotOpen:
		return r, true
	case LeftOutIssueAcceptanceNotPassed:
		return r, results.StaleHead == nil
	case LeftOutIssueResultsNotPassed:
		return r, results.StaleHead == nil && slices.ContainsFunc(results.Failing, func(check string) bool {
			return !slices.Contains(results.NoBranchNoResult, check) && !slices.Contains(results.RestOnCI, check)
		})
	}
	return r, false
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
	results, err := b.readIssueResults(ctx, repo, event, pr, head, base, tester)
	if err != nil {
		return results, err
	}
	results.CI = b.ownCIFor(ctx, repo, pr, head, results, kept)
	return results, nil
}

func (b *Bot) ownCIFor(ctx context.Context, repo string, pr mergewindow.PullRequest, head string, results IssueResults, kept *OwnCI) *OwnCI {
	if b.OwnCI == nil || !issueReadiness(pr.Rank.HasIssue, results).Ready {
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

func (b *Bot) readIssueResults(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base, tester string) (IssueResults, error) {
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
	if err != nil {
		return results, err
	}
	if results.StaleHead != nil || len(results.UnreadableCIRepo) > 0 {
		attrs := []any{"repo", repo, "number", pr.Number, "issue", pr.Rank.IssueKey, "head", head}
		if results.StaleHead != nil {
			attrs = append(attrs, "stored_head", results.StaleHead.Stored, "asked_head", results.StaleHead.Asked)
		}
		for _, check := range results.UnreadableCIRepo {
			attrs = append(attrs, "unreadable_ci_repo", check.Check+"="+check.Value)
		}
		b.log().Warn("dispatch: merge bot: the issue's results fail checks no result can pass", attrs...)
	}
	if tester == TesterBuild && len(results.GroupTargets) > 0 {
		results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(id string) bool {
			return slices.ContainsFunc(results.GroupTargets, func(check GroupTargetCheck) bool { return check.ID == id })
		})
	}
	return results, nil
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
	taskForm, ready, err := b.Stagings.TaskDesignReady(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design readiness of %s: %w", issue, err)
	}
	if taskForm {
		return ready, nil
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the design gate of %s: %w", issue, err)
	}
	return published && openPresent && open != nil && *open, nil
}
