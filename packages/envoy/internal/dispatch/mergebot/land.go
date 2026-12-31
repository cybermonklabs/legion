package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errPeerReadPending = errors.New("the window is waiting for facts that decide admission")

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string) (checks []GroupTargetCheck, named []int, err error) {
	if pr.Head != member.Head {
		return nil, []int{}, fmt.Errorf("member #%d head changed", member.Number)
	}
	r, checks, err := b.readStagedMember(ctx, s, &seen, pr, member, base)
	switch {
	case err == errPeerReadPending:
		return nil, nil, memberWait(member, waitEndsOnceGitHubAnswers, fmt.Sprintf("the merge window still reads whether #%d conflicts with another pull request", member.Number), nil)
	case err == errNoWindowAdmission:
		return nil, []int{}, fmt.Errorf("member #%d has no current window admission", member.Number)
	case err != nil:
		return nil, nil, fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	case !r.Ready && r.Fact == LeftOutFactMergeable && pr.GitHubReadiness.ConflictUnanswered:
		return nil, []int{}, fmt.Errorf("member #%d is not ready: GitHub gave no conflict answer for %d minutes",
			member.Number, int(mergewindow.ConflictAnswerLimit.Minutes()))
	case !r.Ready && r.Reason == LeftOutFactNotRead && r.Fact != LeftOutFactIssueResults:
		fact, others := readinessFact(r)
		wait := memberWait(member, waitEndsOnceGitHubAnswers, fmt.Sprintf("member #%d is not ready: %s", member.Number, fact), nil)
		wait.named = others
		return nil, others, wait
	case !r.Ready:
		fact, others := readinessFact(r)
		return nil, others, fmt.Errorf("member #%d is not ready: %s", member.Number, fact)
	}
	return checks, nil, nil
}

func (l *landing) captureLandingGuard(ctx context.Context, seen *evaluated, rest []Member, prs map[int]mergewindow.PullRequest) (func(context.Context) error, error) {
	repo := l.s.Repo
	numbers := make([]int, len(rest))
	var issues, heads []string
	for i, member := range rest {
		numbers[i] = member.Number
		rank := prs[member.Number].Rank
		if !rank.HasIssue {
			continue
		}
		heads = append(heads, member.Head)
		if !slices.Contains(issues, rank.IssueKey) {
			issues = append(issues, rank.IssueKey)
		}
	}
	revisions, err := l.store.IssueRevisions(ctx, repo, issues)
	if err != nil {
		return nil, err
	}
	for _, member := range rest {
		if rank := prs[member.Number].Rank; rank.HasIssue {
			if _, found := revisions[rank.IssueKey]; !found {
				return nil, memberWait(member, waitEndsAtLimit, fmt.Sprintf("Dispatch does not hold the issue of #%d", member.Number), nil)
			}
		}
	}
	records, err := l.store.CIRecordRevisions(ctx, repo, heads)
	if err != nil {
		return nil, err
	}
	observed := func(ctx context.Context) error {
		current, err := l.store.LandingObservations(ctx, repo, numbers)
		if err != nil {
			return err
		}
		for _, member := range rest {
			pr := prs[member.Number]
			facts, found := current[member.Number]
			waits := func(end waitEnd, reason string) error {
				return memberWait(member, end, fmt.Sprintf(reason, member.Number), nil)
			}
			switch {
			case !found || facts.GitHub == nil:
				return waits(waitEndsOnceGitHubAnswers, "Dispatch holds no GitHub facts of #%d")
			case !pr.Rank.Known:
				return waits(waitEndsAtLimit, "the delivery rank of #%d is not read")
			case pr.ClaimIssueMissing:
				return waits(waitEndsAtLimit, "Dispatch does not hold the issue that #%d claims")
			case facts.IssueKey != landingIssueKey(pr.Rank) || facts.HeadRef != pr.StoredHeadRef || facts.GitHub.Head != pr.Head ||
				facts.GitHub.BaseRef != pr.BaseRef || !mergewindow.SameGitHubEvidence(facts.GitHub, pr.GitHubReadiness):
				return waits(waitEndsAtLimit, "the facts of #%d changed again after each judgment of the merge window")
			}
		}
		return ctx.Err()
	}
	if err := observed(ctx); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if !seen.readinessCurrent() {
			return windowFactsUnread()
		}
		input, err := l.b.Stagings.StagingWindowInput(ctx, repo)
		if err != nil {
			return err
		}
		if input != seen.evaluation.InputFingerprint {
			return windowInputChanged()
		}
		// The rules GitHub applies now, read again at each guard after the merge call's grant,
		// before each post and before the merge: a change since the judgment, or a read that fails,
		// stops the post or the merge until the window judges again.
		if l.b.Modes.Of(repo) == ModeLand && !l.b.landingRulesCurrent(ctx, repo, *seen) {
			return &landWait{reason: "the rules of the default branch are not read, or they are not the ones that the merge window judged with"}
		}
		if err := observed(ctx); err != nil {
			return err
		}
		if len(issues) != 0 {
			got, err := l.store.IssueRevisions(ctx, repo, issues)
			if err != nil {
				return err
			}
			if !maps.Equal(got, revisions) {
				return windowInputChanged()
			}
		}
		if len(heads) != 0 {
			got, err := l.store.CIRecordRevisions(ctx, repo, heads)
			if err != nil {
				return err
			}
			if !maps.Equal(got, records) {
				return windowInputChanged()
			}
		}
		return observed(ctx)
	}, nil
}

func landingIssueKey(rank mergewindow.DeliveryRank) string {
	if rank.HasIssue {
		return rank.IssueKey
	}
	return ""
}
