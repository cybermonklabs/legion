package mergewindow

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type rankEligibility uint8

const (
	rankExcluded rankEligibility = iota
	rankEligible
	rankCarryUnread
)

// olderReviewOnly neither infers absence from an unread review nor treats a trusted check as a review.
func (w *window) olderReviewOnly(p PullRequest) bool {
	return !w.checkMode && p.Head != "" && len(p.Approvals) > 0 && !slices.Contains(p.Unread, UnreadReviews) &&
		!slices.ContainsFunc(p.Approvals, func(a Approval) bool { return a.Commit == p.Head })
}

func (w *window) approvalRank(p PullRequest, readiness Readiness) rankEligibility {
	switch {
	case queuedAndRead(p):
		return rankEligible
	case p.IssueBacklog:
		return rankExcluded
	case readiness.Unread != "" || !w.olderReviewOnly(p):
		return rankEligible
	}
	result, _ := reviewCarry(&p, w.s.approvalCarry)
	return result
}

// reviewCarry needs one verified review. An unread comparison matters only if no review carries.
func reviewCarry(p *PullRequest, answers map[conflicts.ForwardMergePair]rankEligibility) (rankEligibility, conflicts.ForwardMergePair) {
	result := rankExcluded
	for _, a := range p.Approvals {
		pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
		switch answers[pair] {
		case rankEligible:
			return rankEligible, pair
		case rankCarryUnread:
			result = rankCarryUnread
		}
	}
	return result, conflicts.ForwardMergePair{}
}

// readApprovalCarry asks the same worker that decides whether a workflow pass carries. The
// worker's base is the recorded default-branch head, not a stack's lower layer. Cache answers
// only for this base and pairs still in the snapshot; a read error does not decide the pair.
func (e *Evaluator) readApprovalCarry(ctx context.Context, repo, token string, w *window) (map[conflicts.ForwardMergePair]rankEligibility, bool) {
	if w.checkMode || w.s.Unread != "" || w.s.BaseSHA == "" || len(w.prs) < 2 {
		return nil, true
	}
	memo := e.memo(repo, w.s.BaseSHA)
	var answers map[conflicts.ForwardMergePair]rankEligibility
	var needed []conflicts.ForwardMergePair
	var candidates []int
	for i, p := range w.prs {
		if !w.readiness[i].Ready || p.IssueBacklog || w.queued(i) || !w.mayLandOnDefault(i) || !w.olderReviewOnly(p) {
			continue
		}
		if answers == nil {
			answers = make(map[conflicts.ForwardMergePair]rankEligibility)
		}
		if result, pair := reviewCarry(&p, memo.approvalCarry); result == rankEligible {
			answers[pair] = rankEligible
			continue
		}
		candidates = append(candidates, i)
		for _, a := range p.Approvals {
			pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
			if _, exists := answers[pair]; exists {
				continue
			}
			if result, ok := memo.approvalCarry[pair]; ok && result != rankCarryUnread {
				answers[pair] = result
			} else {
				answers[pair] = rankCarryUnread
				needed = append(needed, pair)
			}
		}
	}
	memo.approvalCarry = answers
	if len(needed) == 0 {
		return answers, true
	}
	if e.Worker == nil || token == "" {
		return answers, false
	}
	res, err := e.Worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: w.s.BaseSHA, Pairs: needed})
	if err != nil {
		e.log().Warn("dispatch: merge window: read approval carry", "repository", repo, "error", err)
	}
	for i, answer := range res.Answers {
		switch {
		case i >= len(needed) || answer.Pair != needed[i] || answer.Error != "":
			continue
		case answer.BaseMergesOnly || !answer.DecidesBaseMergesOnly() && answer.ForwardMergeOnly:
			answers[answer.Pair] = rankEligible
		case !answer.DecidesBaseMergesOnly():
			// An older worker can prove a clean merge, but cannot reject other base-only merges.
			continue
		default:
			answers[answer.Pair] = rankExcluded
		}
	}
	return answers, !slices.ContainsFunc(candidates, func(i int) bool {
		result, _ := reviewCarry(&w.prs[i], answers)
		return result == rankCarryUnread
	})
}
