package mergebot

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// MemberReviews is GitHub's answer about one pull request: its head, the approvals of the reviewers who
// can write to the repository, and whether one of these reviewers requests changes.
type MemberReviews struct {
	Head             string
	Approvals        []mergewindow.Approval
	ChangesRequested bool
}

// ApprovalReader asks GitHub for the reviews of the pull requests numbers of repo as they stand now. A
// pull request that GitHub does not answer for whole is left out.
type ApprovalReader func(ctx context.Context, repo string, numbers []int) (map[int]MemberReviews, error)

func (b *Bot) startApproved(ctx context.Context, staging Staging, drops []StagingDrop) (bool, error) {
	seen, held := b.latest[staging.Repo]
	if held {
		staging.ChecksApprove = seen.snapshot.ApprovalCheck.CheckMode(seen.snapshot.RequiredChecks)
		staging.ReviewsApprove = !staging.ChecksApprove
	}
	if b.Approvals == nil || staging.ChecksApprove {
		return b.Stagings.StartStaging(ctx, staging, drops)
	}
	numbers := make([]int, len(staging.Members))
	for i, m := range staging.Members {
		numbers[i] = m.Number
	}
	latest, err := b.Store.LatestJudgement(ctx, staging.Repo)
	if err != nil {
		return false, err
	}
	var judged map[int][]mergewindow.Approval
	if held && seen.evaluation.Judgement == latest {
		judged = make(map[int][]mergewindow.Approval, len(numbers))
		for _, pr := range seen.snapshot.PullRequests {
			judged[pr.Number] = pr.Approvals
		}
	} else {
		staging.StoredApprovals = true
		if judged, err = b.Stagings.StoredApprovals(ctx, staging.Repo, numbers); err != nil {
			return false, err
		}
	}
	if err := b.Stagings.TryStartStaging(ctx, staging, drops); err != nil {
		return false, err
	}
	now, err := b.Approvals(ctx, staging.Repo, numbers)
	if err != nil {
		return false, fmt.Errorf("ask GitHub for the members' approvals: %w", err)
	}
	var lost []int
	whole := true
	for _, m := range staging.Members {
		switch reviews, answered := now[m.Number]; {
		case !answered || reviews.Head != m.Head:
			whole = false
		case !reviews.hold(judged[m.Number]):
			lost = append(lost, m.Number)
			b.log().Info("dispatch: merge bot: GitHub no longer counts an approval of a member, so the window reads it again before a staging starts",
				"repo", staging.Repo, "number", m.Number, "group", staging.Group)
		}
	}
	switch {
	case len(lost) > 0:
		return false, b.Stagings.DoubtApprovals(ctx, staging.Repo, lost)
	case !whole:
		return false, RefusedApprovalUnanswered
	}
	return b.Stagings.StartStaging(ctx, staging, drops)
}

func (r MemberReviews) hold(judged []mergewindow.Approval) bool {
	return !r.ChangesRequested && !slices.ContainsFunc(judged, func(j mergewindow.Approval) bool {
		return !slices.ContainsFunc(r.Approvals, func(a mergewindow.Approval) bool {
			return strings.EqualFold(a.Reviewer, j.Reviewer) && (a.ReviewID == j.ReviewID || !a.At.Before(j.At))
		})
	})
}
