package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ConflictMerge is the GitHub accounts of a conflict merge's author and committer.
type ConflictMerge = conflictMerge

// CarryLookups is what a carry proof reads. Each reports whether it holds an answer;
// an item with no answer is an unread fact, never a clean one. A nil lookup holds no answers.
type CarryLookups struct {
	// Answer is the worker's forward-merge answer for pair, asked at the head of a base branch.
	Answer func(base string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool)
	// Account is the GitHub accounts of the conflict merge commit.
	Account func(commit string) (ConflictMerge, bool)
}

// ProveCarry is s with the Proof of each approval the window proves, derived exactly as the
// live evaluator derives it. It reads only through l, does no I/O and keeps s intact by cloning
// its pull requests and the standing approvals whose proofs it derives.
func ProveCarry(s Snapshot, l CarryLookups) Snapshot {
	s.PullRequests = slices.Clone(s.PullRequests)
	review := !s.ApprovalCheck.CheckMode(s.RequiredChecks)
	heads := baseHeads(s)
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if !review || !needsCarry(*p) {
			continue
		}
		p.Approvals = slices.Clone(p.Approvals)
		base, known := heads[p.BaseRef]
		if unknown := !known && s.BaseSHA != ""; unknown {
			proveBaseUnknown(p)
			continue
		}
		answers := map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
		if l.Answer != nil {
			pairs := approvalPairs(*p, base)
			// With unread history, proveApprovals still reads standing suffixes. The live
			// evaluator can hold one that another pull request at the same head asked for.
			if p.ApprovalReads == nil || p.FirstApproved == "" {
				for _, a := range p.Approvals {
					pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
					if a.Commit != p.Head && !slices.Contains(pairs, pair) {
						pairs = append(pairs, pair)
					}
				}
			}
			for _, pair := range pairs {
				if answer, ok := l.Answer(base, pair); ok {
					answers[pair] = answer
				}
			}
		}
		merges, exact := approvalMerges(*p, base, answers)
		accounts := map[string]conflictMerge{}
		if l.Account != nil {
			for _, sha := range merges {
				if account, ok := l.Account(sha); ok {
					accounts[sha] = account
				}
			}
		}
		proveApprovals(p, merges, exact, answers, accounts)
	}
	return s
}
