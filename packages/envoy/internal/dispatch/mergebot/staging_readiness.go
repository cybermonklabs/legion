package mergebot

import (
	"context"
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
	var bases map[string]string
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
		index = slices.IndexFunc(seen.evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == member.Number && a.Head == member.Head })
		if index < 0 {
			return false, true
		}
		admission := seen.evaluation.Admissions[index]
		admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission)
		if err != nil {
			return false, true
		}
		results := IssueResults{Read: true}
		if !Ready(s.Repo, pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
			return false, true
		}
		if pr.Rank.HasIssue && !b.designGateReady(ctx, s.Repo, pr.Rank.IssueKey, member) {
			return false, true
		}
		if pr.Rank.HasIssue {
			if b.Results == nil {
				return false, true
			}
			if bases == nil {
				bases = mergewindow.BaseHeads(seen.snapshot)
			}
			results, err = b.Results(githubrate.WithCaller(ctx, GitHubCaller), pr.Rank.IssueKey, member.Head, s.Repo, bases[pr.BaseRef])
			if err != nil {
				b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
				return false, true
			}
		}
		if !Ready(s.Repo, pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
			return false, true
		}
	}
	return true, true
}

func (b *Bot) designGateReady(ctx context.Context, repo, issue string, member Member) bool {
	if issue == "" {
		return false
	}
	open, published, openPresent, err := b.Stagings.DesignGate(ctx, issue)
	if err != nil {
		b.log().Warn("dispatch: merge bot: read design gate", "repo", repo, "issue", issue, "error", err)
		return false
	}
	if !published || !openPresent {
		if b.GateAbsentAllow {
			b.log().Warn("dispatch: merge bot: admit head without a published design-gate verdict",
				"repo", repo, "issue", issue, "number", member.Number, "head", member.Head)
			return true
		}
		return false
	}
	return open != nil && *open
}
