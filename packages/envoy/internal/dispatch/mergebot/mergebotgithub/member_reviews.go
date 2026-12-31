package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// MemberReviews implements mergebot.ApprovalReader.
func (r Reads) MemberReviews(ctx context.Context, repo string, numbers []int) (map[int]mergebot.MemberReviews, error) {
	ctx, _, _, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	opinions, err := delivery.ReadOpinions(ctx, r.client, repo, numbers)
	if err != nil {
		return nil, err
	}
	reviews := make(map[int]mergebot.MemberReviews, len(opinions))
	for number, read := range opinions {
		now := mergebot.MemberReviews{Head: read.Head}
		for _, o := range read.Opinions {
			switch o.State {
			case "APPROVED":
				now.Approvals = append(now.Approvals, mergewindow.Approval{Reviewer: o.Reviewer, Commit: o.CommitSHA, ReviewID: o.ReviewID, At: o.SubmittedAt})
			case "CHANGES_REQUESTED":
				now.ChangesRequested = true
			}
		}
		reviews[number] = now
	}
	return reviews, nil
}
