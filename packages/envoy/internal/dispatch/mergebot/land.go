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

var errLandingWaits = errors.New("the landing waits for the next step")

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string) error {
	if pr.Number == 0 {
		return fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	if pr.Head != member.Head {
		return fmt.Errorf("member #%d head changed", member.Number)
	}
	r, err := b.readStagedMember(ctx, s.Repo, &seen, pr, member, base)
	switch {
	case err == errPeerReadPending:
		return err
	case err == errNoWindowAdmission:
		return fmt.Errorf("member #%d has no current window admission", member.Number)
	case err != nil:
		return fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	case !r.Ready && r.Reason == LeftOutFactNotRead && r.Fact != LeftOutFactIssueResults:
		return fmt.Errorf("member #%d: %s: %w", member.Number, readinessFact(r), errLandingWaits)
	case !r.Ready:
		return fmt.Errorf("member #%d is not ready: %s", member.Number, readinessFact(r))
	}
	return nil
}

// captureLandingGuard reads revisions before the direct gates. Recheck them at each
// send: the window lease does not stop GitHub or Dispatch intake from changing them.
func (l *landing) captureLandingGuard(ctx context.Context, seen *evaluated, rest []Member, prs map[int]mergewindow.PullRequest, bases map[string]string) (func(context.Context) error, error) {
	repo := l.s.Repo
	numbers := make([]int, len(rest))
	var issues []string
	for i, member := range rest {
		numbers[i] = member.Number
		if rank := prs[member.Number].Rank; rank.HasIssue && !slices.Contains(issues, rank.IssueKey) {
			issues = append(issues, rank.IssueKey)
		}
	}
	revisions, err := l.store.IssueRevisions(ctx, repo, issues)
	if err != nil {
		return nil, err
	}
	if len(revisions) != len(issues) {
		return nil, errLandingWaits
	}
	observed := func(ctx context.Context, sending bool) error {
		current, err := l.store.LandingObservations(ctx, repo, numbers)
		if err != nil {
			return err
		}
		for _, member := range rest {
			pr := prs[member.Number]
			facts, found := current[member.Number]
			if !found || facts.GitHub == nil || !pr.Rank.Known || pr.ClaimIssueMissing || facts.IssueKey != landingIssueKey(pr.Rank) ||
				facts.HeadRef != pr.StoredHeadRef || facts.GitHub.Head != pr.Head || facts.GitHub.BaseRef != pr.BaseRef {
				return errLandingWaits
			}
			pr.GitHubReadiness = facts.GitHub
			if sending && !mergewindow.GitHubAdmission(pr, bases[pr.BaseRef], CheckProducer(), mergewindow.RequireHeadCIOK).Ready {
				return errLandingWaits
			}
		}
		return ctx.Err()
	}
	// Do not record a settled refusal against an issue no longer claimed by this head.
	if err := observed(ctx, false); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if l.b.readinessRemaining(repo, seen) <= 0 {
			return errLandingWaits
		}
		input, err := l.b.Stagings.StagingWindowInput(ctx, repo)
		if err != nil {
			return err
		}
		if input != seen.evaluation.InputFingerprint {
			return errLandingWaits
		}
		if len(issues) != 0 {
			got, err := l.store.IssueRevisions(ctx, repo, issues)
			if err != nil {
				return err
			}
			if !maps.Equal(got, revisions) {
				return errLandingWaits
			}
		}
		return observed(ctx, true)
	}, nil
}

func landingIssueKey(rank mergewindow.DeliveryRank) string {
	if rank.HasIssue {
		return rank.IssueKey
	}
	return ""
}
