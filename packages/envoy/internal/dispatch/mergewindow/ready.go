package mergewindow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// QueuePlaceUnread is whether pr's queue place was not read at Head: it may be in the merge queue
// though no read says so. The loader marks UnreadQueue while a queued row's queue_head differs
// from Head; a QueueHead that is not "" and differs from Head is unread on its own too, so a
// snapshot that carries it without that mark is still unread.
func QueuePlaceUnread(pr PullRequest) bool {
	return queuePlaceUnread(&pr)
}

// queuePlaceUnread is QueuePlaceUnread read through a pointer, so the window's predicates, which
// run for each pair of pull requests, copy no PullRequest to ask it.
func queuePlaceUnread(pr *PullRequest) bool {
	return slices.Contains(pr.Unread, UnreadQueue) || pr.QueueHead != "" && pr.QueueHead != pr.Head
}

func queuedAndRead(pr *PullRequest) bool {
	return pr.Queued && !queuePlaceUnread(pr)
}

func (pr PullRequest) unreadAs(fact, text string) Readiness {
	return Readiness{Unread: text, Fact: fact, Cause: pr.UnreadCauses[fact]}
}

// gitConflictAt is pr's git answer where it holds where the caller judges pr, at base, the head of
// pr's base branch as the caller reads it (BaseHeads); else nil. The answer must be given at pr's
// head. For a pull request into the branch the answer merged it with, the answer must be given at
// base with no layer below; for an upper layer of a stack, on Below, the head of the layer under
// it, which must be base: an answer on another head of the layer under it is no answer. base is not
// the head of the default branch for an upper layer, so GitAnswersAt checks that head for each
// answer of a snapshot. An answer that names no branch is a best answer of a hypothetical
// judgement (WithGitClean), and holds at any base.
func (pr *PullRequest) gitConflictAt(base string) *GitConflict {
	g := pr.GitConflict
	switch {
	case g == nil || pr.Head == "" || g.Head != pr.Head:
		return nil
	case g.Branch == "":
		return g
	case g.Branch == pr.BaseRef:
		if g.Base != base || g.Below != "" {
			return nil
		}
	case g.Below == "" || g.Below != base:
		return nil
	}
	return g
}

// GitConflictsAt is whether Dispatch's git worker answers that pr's head conflicts with the head of
// the default branch, where that answer holds at base (gitConflictAt).
func (pr PullRequest) GitConflictsAt(base string) bool {
	g := pr.gitConflictAt(base)
	return g != nil && g.Verdict == conflicts.VerdictChangeConflictsBase
}

// gitCleanAt is whether Dispatch's git worker answers that pr's head merges with the head of the
// default branch without a conflict, where that answer holds at base (gitConflictAt).
func (pr *PullRequest) gitCleanAt(base string) bool {
	g := pr.gitConflictAt(base)
	return g != nil && g.Verdict == conflicts.VerdictClean
}

// GitStackStaleAt is whether Dispatch's git worker answers that pr's stack is not up to date at its
// head, where that answer holds at base (gitConflictAt): the head of the layer below is outside pr's
// history, which no later read at these heads changes.
func (pr PullRequest) GitStackStaleAt(base string) bool {
	g := pr.gitConflictAt(base)
	return g != nil && g.Verdict == "" && g.Cause == GitCauseStaleStack
}

// gitConflictUnread is pr waiting for the git worker's answer at base, with the cause of its
// absence: the answer's own Cause, else the one the loader recorded.
func (pr PullRequest) gitConflictUnread(base string) Readiness {
	r := pr.unreadAs(UnreadMergeability, fmt.Sprintf("the git worker's conflict result for #%d", pr.Number))
	if g := pr.gitConflictAt(base); g != nil && g.Cause != "" {
		r.Cause = g.Cause
	}
	return r
}

// GitAnswersAt is s with no git answer given at another head of its default branch than s.BaseSHA:
// the window gives each answer of a pass at the head of the default branch of its snapshot, and a
// snapshot that holds one of another head holds a stale answer, for an upper layer of a stack too,
// where gitConflictAt does not see that head.
func GitAnswersAt(s Snapshot) Snapshot {
	var stale []int
	for k, p := range s.PullRequests {
		if g := p.GitConflict; g != nil && g.Branch != "" && g.Branch == s.DefaultBranch && g.Base != s.BaseSHA {
			stale = append(stale, k)
		}
	}
	if len(stale) == 0 {
		return s
	}
	s.PullRequests = slices.Clone(s.PullRequests)
	for _, k := range stale {
		s.PullRequests[k].GitConflict = nil
	}
	return s
}

// WithGitClean is pr with a clean answer of the git worker at its head and any base: the best
// answer it may get.
func (pr PullRequest) WithGitClean() PullRequest {
	pr.GitConflict = &GitConflict{Head: pr.Head, Verdict: conflicts.VerdictClean}
	return pr
}
