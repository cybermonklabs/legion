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

// admissionWait is how long a staged member at its unchanged head may lack a merge window
// admission after its staging's run completed (StagingPush.CompletedAt, by the database's
// clock) before it leaves, where the window's verdict names no reason to leave it out
// (awaitsAdmission): the window's bound on a missing fact (mergewindow.GitHubReadBound,
// 15 minutes), after which the window's own check says "Not judged". Each pass in that time
// judges the member again. It ends 15 minutes before the stall bound counted from the same
// completion (StagingStallAfter), so a member that no pass admits leaves not_ready and the
// staging does not stall.
const admissionWait = mergewindow.GitHubReadBound

// awaitsAdmission is whether a later window pass may admit member at its unchanged head, where
// the window's evaluation has no admission for it there and pr is its pull request as the window
// read it: pr is not in the merge queue at that head, and the window gives it no verdict there or
// one that names no reason to leave it out (Free, or Not judged for a fact not read). A place in
// the merge queue names one, as does any other verdict, such as a conflict with the default
// branch or a wait for the queue cap or a layer below it; the member then leaves at once.
func awaitsAdmission(e mergewindow.Evaluation, pr mergewindow.PullRequest, member Member) bool {
	if pr.Queued && (pr.QueueHead == "" || pr.QueueHead == member.Head) {
		return false
	}
	for _, h := range e.Heads {
		if h.Head != member.Head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == member.Number {
				return v.Kind == mergewindow.Free || v.Kind == mergewindow.NotJudged
			}
		}
	}
	return true
}

// notReadyAtConclusion judges a staging's members at the conclusion of push's run, at now by
// the database's clock. pending is a judgement that waits for the window: a peer read within its
// bound, or a member at its unchanged head with no admission there that awaits one
// (awaitsAdmission), within admissionWait.
func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, push StagingPush, now time.Time) (notReady []StagingLeft, ready, judged, pending bool) {
	run := push.Run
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
		r, _, err := b.readStagedMember(ctx, s, &seen, pr, member, bases[pr.BaseRef])
		switch {
		case err == errPeerReadPending:
			wait = true
		case err == errNoWindowAdmission && awaitsAdmission(seen.evaluation, pr, member) && now.Before(push.CompletedAt.Add(admissionWait)):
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

func (b *Bot) readStagedMember(ctx context.Context, staging Staging, seen *evaluated, pr mergewindow.PullRequest, member Member, base string) (Readiness, []GroupTargetCheck, error) {
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	peerPending := (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now)
	ended := false
	if !found && !peerPending {
		admission, found = peerReadEnded(seen.evaluation, member, b.now)
		ended = found
	}
	if !found && !peerPending && pr.Queued && !mergewindow.QueuePlaceUnread(pr) {
		// A read place in the merge queue at its head (the callers read pr at member.Head) is why
		// the window leaves the member out, whatever other fact of it is not read: it has no
		// admission, and it does not wait for one (awaitsAdmission).
		return Readiness{}, nil, errNoWindowAdmission
	}
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	s := &seen.snapshot
	if r := readyBeforeIssue(pr, gate, s.DefaultBranch, base, s.Producer.DispatchApp); !r.Ready {
		if ended && r.Reason == LeftOutNotJudged && admission.Reason != "" {
			// The departure names the window's Not judged line, which can name any pull request.
			r.Fact, r.Copied = admission.Reason, true
		}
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

// peerReadEnded is the window's Not judged verdict of member at its head whose wait for another
// pull request's facts passed its bound (PullRequestVerdict.PeerReadUntil), as an admission: the
// window already waited its bound on that missing fact, so the member is not ready now, and its
// departure names the verdict and its line (readStagedMember), not a missing admission.
func peerReadEnded(e mergewindow.Evaluation, member Member, now func() time.Time) (mergewindow.Admission, bool) {
	for _, h := range e.Heads {
		if h.Head != member.Head {
			continue
		}
		for _, v := range h.PullRequests {
			if v.Number == member.Number && v.Kind == mergewindow.NotJudged && !v.ConflictReadPending &&
				!v.PeerReadUntil.IsZero() && !now().Before(v.PeerReadUntil) {
				return mergewindow.Admission{Number: member.Number, Head: member.Head, Kind: mergewindow.NotJudged, Reason: v.Line}, true
			}
		}
	}
	return mergewindow.Admission{}, false
}

func (b *Bot) readIssue(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
	tester, err := b.newStagingTester()
	if err != nil {
		return IssueResults{}, err
	}
	return b.readIssueForTester(ctx, repo, event, pr, head, base, tester, nil)
}

func (b *Bot) readIssueForTester(ctx context.Context, repo string, event bool, pr mergewindow.PullRequest, head, base, tester string, kept *OwnCI) (IssueResults, error) {
	results, err := b.readIssueResults(ctx, repo, event, pr, head, base)
	if err != nil {
		return results, err
	}
	if tester == TesterBuild && len(results.GroupTargets) > 0 {
		results.Failing = slices.DeleteFunc(slices.Clone(results.Failing), func(id string) bool {
			return slices.ContainsFunc(results.GroupTargets, func(check GroupTargetCheck) bool { return check.ID == id })
		})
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
