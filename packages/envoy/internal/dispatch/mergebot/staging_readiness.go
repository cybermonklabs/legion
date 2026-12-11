package mergebot

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Only still-current staged heads need a new readiness decision. A moved head
// keeps the staging's existing result rule; tree checks reject inactive heads.
func (b *Bot) stagingReadyAtConclusion(ctx context.Context, s Staging) bool {
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.Judgement <= 0 || seen.evaluation.PassAt.IsZero() {
		return false
	}
	latest, err := b.Store.LatestJudgement(ctx, s.Repo)
	if err != nil || latest != seen.evaluation.Judgement {
		return false
	}
	var bases map[string]string
	for _, member := range s.Members {
		index := slices.IndexFunc(seen.snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == member.Number })
		if index < 0 {
			return false
		}
		pr := seen.snapshot.PullRequests[index]
		if pr.Head == "" {
			return false
		}
		if pr.Head != member.Head {
			continue
		}
		index = slices.IndexFunc(seen.evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == member.Number && a.Head == member.Head })
		if index < 0 {
			return false
		}
		admission := seen.evaluation.Admissions[index]
		results := IssueResults{Read: true}
		if !Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.ApprovalCheck).Ready {
			return false
		}
		if pr.Rank.HasIssue {
			if b.Results == nil {
				return false
			}
			if bases == nil {
				bases = mergewindow.BaseHeads(seen.snapshot)
			}
			results, err = b.Results(githubrate.WithCaller(ctx, GitHubCaller), pr.Rank.IssueKey, member.Head, s.Repo, bases[pr.BaseRef])
			if err != nil {
				b.log().Warn("dispatch: merge bot: read readiness at staging conclusion", "repo", s.Repo, "number", member.Number, "head", member.Head, "error", err)
				return false
			}
		}
		if !Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.ApprovalCheck).Ready {
			return false
		}
	}
	return true
}
