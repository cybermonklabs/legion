package mergebot

import (
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Only still-current staged heads need a new readiness decision. A moved head
// keeps the staging's existing result rule; tree checks reject inactive heads.
// In stage mode GitHub's queue still takes and lands members independently;
// those movements do not discard this staging's historical verdict.
func (b *Bot) stagingReadyAtConclusion(ctx context.Context, s Staging) (ready, judged bool) {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() || seen.evaluation.InputFingerprint == "" {
		return false, false
	}
	input, err := b.Stagings.StagingWindowInput(ctx, s.Repo)
	if err != nil {
		return false, true
	}
	if input != seen.evaluation.InputFingerprint {
		return false, false
	}
	bases := mergewindow.BaseHeads(seen.snapshot)
	for _, member := range s.Members {
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == member.Number })
		if index < 0 {
			if b.Modes.Of(s.Repo) == ModeStage {
				continue
			}
			return false, true
		}
		pr := seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			return false, true
		}
		if pr.Head != member.Head {
			continue
		}
		if b.Modes.Of(s.Repo) == ModeStage && pr.Queued && pr.QueueHead == member.Head {
			continue
		}
		admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
		if !found {
			return false, true
		}
		// An order lifts only the window's hold, so a member the window does not hold reads none. An
		// unread order is no fact against the member: the staging waits for the next step.
		if admission.Kind == mergewindow.Held {
			if admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission); err != nil {
				b.log().Warn("dispatch: merge bot: read person orders at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
				return false, false
			}
		}
		if !Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
			return false, true
		}
		results, err := b.readIssue(ctx, s.Repo, pr, member.Head, bases[pr.BaseRef], seen.snapshot.RequiredChecks)
		if err != nil {
			b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
			return false, true
		}
		if !Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
			return false, true
		}
	}
	return true, true
}

// readIssue reads what Ready needs of pr's Dispatch issue at head, against base, the judged head
// of its base branch. In stage and land mode it reads the issue's design gate first while required,
// the base ruleset's required checks, does not name Legion verification: that check carries the
// gate once the ruleset requires it, and the bot then holds no gate of its own. Print mode reads
// no design gate.
func (b *Bot) readIssue(ctx context.Context, repo string, pr mergewindow.PullRequest, head, base string, required []string) (IssueResults, error) {
	if !pr.Rank.HasIssue {
		return IssueResults{Read: true}, nil
	}
	if mode := b.Modes.Of(repo); (mode == ModeStage || mode == ModeLand) && !slices.Contains(required, LegionVerificationCheck) &&
		!b.designGateReady(ctx, repo, pr.Rank.IssueKey) {
		return IssueResults{DesignGateNotOpen: true}, nil
	}
	if b.Results == nil {
		return IssueResults{}, errors.New("the bot has no issue results reader")
	}
	return b.Results(githubrate.WithCaller(ctx, GitHubCaller), pr.Rank.IssueKey, head, repo, base, pr.Number)
}

// designGateReady is whether issue's design gate reads open in the verdict its Legion daemon
// published. An unreadable gate fact is not open: a failed read, no publication, a publication
// from a daemon older than the verdict, and an unknown verdict.
func (b *Bot) designGateReady(ctx context.Context, repo, issue string) bool {
	if issue == "" {
		return false
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read design gate", "repo", repo, "issue", issue, "error", err)
		return false
	}
	return published && openPresent && open != nil && *open
}
