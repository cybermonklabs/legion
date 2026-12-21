package mergebot

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// landingMemberReady reads member of the landing of s again right before its unit merges, in the
// latest window read seen: at its tested head, admitted by the window or a person's order, and
// ready on its issue's facts. errLandingWaits marks a fact the bot could not read, which is no fact
// against the member.
func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member) error {
	idx := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == member.Number })
	if idx < 0 {
		return fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	pr := seen.snapshot.PullRequests[idx]
	if pr.Head != member.Head {
		return fmt.Errorf("member #%d head changed", member.Number)
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	if !found {
		return fmt.Errorf("member #%d has no current window admission", member.Number)
	}
	// An order lifts only the window's hold, so a member the window does not hold reads none. An
	// unread order is no fact against the member: the landing waits for the next step.
	if admission.Kind == mergewindow.Held {
		var err error
		if admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission); err != nil {
			return fmt.Errorf("member #%d person order is unreadable: %w: %w", member.Number, errLandingWaits, err)
		}
	}
	base := mergewindow.BaseHeads(seen.snapshot)[pr.BaseRef]
	if r := Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.DefaultBranch, base); !r.Ready {
		if r.Reason == LeftOutFactNotRead {
			return fmt.Errorf("member #%d: %s: %w", member.Number, readinessFact(r), errLandingWaits)
		}
		return fmt.Errorf("member #%d is not ready: %s", member.Number, readinessFact(r))
	}
	results, err := b.readIssue(ctx, s.Repo, pr, member.Head, base, seen.snapshot.RequiredChecks)
	if err != nil {
		return fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	}
	if r := Ready(pr, admission, results, seen.snapshot.DefaultBranch, base); !r.Ready {
		return fmt.Errorf("member #%d is not ready: %s", member.Number, r.Reason)
	}
	return nil
}
