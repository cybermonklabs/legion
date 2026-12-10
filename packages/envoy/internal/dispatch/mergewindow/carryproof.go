package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ConflictMerge is the GitHub accounts of a conflict merge's author and committer.
type ConflictMerge = conflictMerge

// CarryLookups is what a carry proof reads. Each reports whether it holds an answer;
// an item with no answer is an unread fact, never a clean one. A nil lookup holds no answers.
// ProveCarry may call a lookup more than once with the same argument; lookups must be idempotent
// and cheap, and a caller whose lookup does I/O memoises it.
type CarryLookups struct {
	// Answer is the worker's forward-merge answer for pair, asked at the head of a base branch.
	Answer func(base string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool)
	// Account is the GitHub accounts of the conflict merge commit.
	Account func(commit string) (ConflictMerge, bool)
}

// CarryQuestion is one immutable forward-merge question at a pull request's own base.
type CarryQuestion = carryKey

// CarryQuestions is the ordered, deduplicated question set the live evaluator selects before
// consulting its memo when s.BaseSHA is known. Unread history, an empty s.BaseSHA, an unknown
// layer base, check mode, a known refusal and a read queue place add no questions.
func CarryQuestions(s Snapshot) []CarryQuestion {
	if s.ApprovalCheck.CheckMode(s.RequiredChecks) || s.BaseSHA == "" {
		return nil
	}
	return carryQuestions(s, baseHeads(s))
}

func carryQuestions(s Snapshot, heads map[string]string) (keys []carryKey) {
	for _, p := range s.PullRequests {
		if !needsCarry(p) {
			continue
		}
		base, known := heads[p.BaseRef]
		if !known {
			continue
		}
		for _, pair := range approvalPairs(p, base) {
			if key := (carryKey{Base: base, Pair: pair}); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys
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
		if !known && s.BaseSHA != "" {
			proveBaseUnknown(p)
			continue
		}
		answers := map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
		if l.Answer != nil && known {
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
				// The live evaluator keeps an answer only with no error and a conflict merge list:
				// an older worker omits the list, and an answer without it proves nothing.
				if answer, ok := l.Answer(base, pair); ok && answer.Error == "" && answer.ConflictMerges != nil {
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
