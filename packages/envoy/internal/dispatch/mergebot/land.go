package mergebot

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// landingMemberReady reads member of the landing of s again right before its unit merges, in the
// latest window read seen: at its tested head, admitted by the window or a person's order, and
// ready on its issue's facts. The answer includes the checks the staging must also prove.
// errLandingWaits marks an unread fact, which is no fact against the member.
func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, pr mergewindow.PullRequest, base string) (IssueResults, error) {
	if pr.Number == 0 {
		return IssueResults{}, fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	if pr.Head != member.Head {
		return IssueResults{}, fmt.Errorf("member #%d head changed", member.Number)
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	if !found {
		// Diagnose a known refusal even when the window left the member off
		// the group list. Only a real admission can permit landing.
		admission.Kind = mergewindow.Free
	}
	// An order lifts only the window's hold, so a member the window does not hold reads none. An
	// unread order is no fact against the member: the landing waits for the next step.
	if admission.Kind == mergewindow.Held {
		var err error
		if admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission); err != nil {
			return IssueResults{}, fmt.Errorf("member #%d person order is unreadable: %w: %w", member.Number, errLandingWaits, err)
		}
	}
	if r := readyBeforeIssue(pr, admission, seen.snapshot.DefaultBranch, base); !r.Ready {
		if r.Reason == LeftOutFactNotRead {
			return IssueResults{}, fmt.Errorf("member #%d: %s: %w", member.Number, readinessFact(r), errLandingWaits)
		}
		return IssueResults{}, fmt.Errorf("member #%d is not ready: %s", member.Number, readinessFact(r))
	}
	if !found {
		return IssueResults{}, fmt.Errorf("member #%d has no current window admission", member.Number)
	}
	results, err := b.readIssue(ctx, s.Repo, pr, member.Head, base)
	if err != nil {
		return IssueResults{}, fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	}
	if r := readyWithIssue(pr.Rank.HasIssue, results); !r.Ready {
		return IssueResults{}, fmt.Errorf("member #%d is not ready: %s", member.Number, r.Reason)
	}
	return results, nil
}

// captureLandingGuard establishes the evidence the next unit may use. Every
// write must still see it: the window lease does not stop Dispatch intake.
func (l *landing) captureLandingGuard(ctx context.Context, seen *evaluated, rest []Member, prs map[int]mergewindow.PullRequest, bases map[string]string) (func(context.Context, []landingTargetProof) error, error) {
	repo := l.s.Repo
	numbers := make([]int, len(rest))
	var issues []string
	for i, member := range rest {
		numbers[i] = member.Number
		if rank := prs[member.Number].Rank; rank.HasIssue && !slices.Contains(issues, rank.IssueKey) {
			issues = append(issues, rank.IssueKey)
		}
	}
	// Read revisions before the direct Dispatch gates. A change during those
	// reads, or while a grant or an earlier post waits, invalidates their answers.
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
	// A changed or unread claim cannot produce a settled failure based on the
	// snapshot's old issue either. Check it before running those issue gates.
	if err := observed(ctx, false); err != nil {
		return nil, err
	}
	return func(ctx context.Context, targets []landingTargetProof) error {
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
		if err := observed(ctx, true); err != nil {
			return err
		}
		if len(targets) != 0 {
			_, run := stagingPushPosition(l.s.Pushes)
			for _, target := range targets {
				failed, complete, err := l.store.GroupTargetFailures(ctx, repo, l.s.SHA, run, *target.member, target.checks)
				if err != nil {
					return err
				}
				if !complete || len(failed) != 0 {
					return errLandingWaits
				}
			}
		}
		return ctx.Err()
	}, nil
}

func landingIssueKey(rank mergewindow.DeliveryRank) string {
	if rank.HasIssue {
		return rank.IssueKey
	}
	return ""
}
