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

func (b *Bot) stagingReadyAtConclusion(ctx context.Context, s Staging) (ready, judged bool) {
	_, ready, judged, _ = b.notReadyAtConclusion(ctx, s, 0)
	return ready, judged
}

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

func (b *Bot) notReadyAtConclusion(ctx context.Context, s Staging, run int64) (notReady []StagingLeft, ready, judged, pending bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() ||
		seen.evaluation.InputFingerprint == "" || !b.readinessCurrent(s.Repo, &seen) {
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
	peerWait, ownWait := false, false
	for _, member := range s.Members {
		var pr mergewindow.PullRequest
		leaves := func(fact string) {
			left := stagingLeft(s, member, LeftNotReady, run, fact)
			left.IssueKey = departureIssue(member, pr.Head, pr.Rank)
			notReady = append(notReady, left)
		}
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(candidate mergewindow.PullRequest) bool { return candidate.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			leaves("absent from the merge window's read")
			continue
		}
		pr = seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			leaves("head not read")
			continue
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		r, err := b.readStagedMember(ctx, s.Repo, &seen, pr, member, bases[pr.BaseRef])
		switch {
		case err == errPeerReadPending:
			peerWait = true
		case err == errNoWindowAdmission:
			leaves(err.Error())
		case err != nil:
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			leaves("issue facts unreadable")
		case awaitsMergeabilityRead(r):
			ownWait = true
		case !r.Ready:
			leaves(readinessFact(r))
		}
	}
	if !b.readinessCurrent(s.Repo, &seen) {
		return nil, false, false, false
	}
	waits := peerWait || ownWait
	return notReady, !waits && len(notReady) == 0, !waits || len(notReady) > 0, peerWait && len(notReady) == 0
}

func awaitsMergeabilityRead(r Readiness) bool {
	return r.Reason == LeftOutFactNotRead && (r.Fact == mergewindow.UnreadMergeability || r.Fact == mergewindow.UnreadState)
}

func readinessFact(r Readiness) string {
	switch {
	case r.Check != "":
		return string(r.Reason) + ": " + r.Check
	case r.Fact != "":
		return string(r.Reason) + ": " + r.Fact
	}
	return string(r.Reason)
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

func (b *Bot) readStagedMember(ctx context.Context, repo string, seen *evaluated, pr mergewindow.PullRequest, member Member, base string) (Readiness, error) {
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	peerPending := (!found || admission.Kind == mergewindow.NotJudged) && windowReadPending(seen.evaluation, member, b.now)
	var gate *mergewindow.Admission
	if found && !peerPending {
		gate = &admission
	}
	r := readyBeforeIssue(pr, gate, seen.snapshot.DefaultBranch, base)
	awaits := awaitsMergeabilityRead(r)
	if awaits && r.Fact == mergewindow.UnreadMergeability {
		if known := readyBeforeIssue(assumedMergeable(pr), gate, seen.snapshot.DefaultBranch, base); !known.Ready && known.Reason != LeftOutFactNotRead {
			return known, nil
		}
	}
	switch {
	case !r.Ready && !awaits:
		return r, nil
	case !awaits && !found && !peerPending:
		return Readiness{}, errNoWindowAdmission
	}
	results, err := b.readIssue(ctx, repo, pr, member.Head, base)
	if awaits {
		if err == nil {
			if issue := refusedOnMissingCIRecord(readyWithIssue(pr.Rank.HasIssue, results)); !issue.Ready && issue.Reason != LeftOutFactNotRead {
				return issue, nil
			}
		}
		return r, nil
	}
	if err != nil {
		return Readiness{}, err
	}
	issue := refusedOnMissingCIRecord(readyWithIssue(pr.Rank.HasIssue, results))
	if issue.Ready && peerPending {
		return Readiness{}, errPeerReadPending
	}
	return issue, nil
}

func assumedMergeable(pr mergewindow.PullRequest) mergewindow.PullRequest {
	o := *pr.GitHubReadiness
	o.Conflict = mergewindow.MergeableYes
	pr.GitHubReadiness = &o
	return pr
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
func (b *Bot) readIssue(ctx context.Context, repo string, pr mergewindow.PullRequest, head, base string) (IssueResults, error) {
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
	results, err := b.Results(withLegacySnapshotChecks(githubrate.WithCaller(ctx, GitHubCaller), repo, pr), pr.Rank.IssueKey, head, repo, base, pr.Number)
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
