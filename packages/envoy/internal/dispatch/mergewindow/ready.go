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

// gitConflictAt is pr's git answer where it was given at pr's head and, for a pull request into
// the branch the answer merged it with, at base, the head of that branch the caller judges pr at;
// else nil. An answer for another head or another head of the default branch is no answer.
func (pr *PullRequest) gitConflictAt(base string) *GitConflict {
	g := pr.GitConflict
	if g == nil || pr.Head == "" || g.Head != pr.Head || g.Branch != "" && g.Branch == pr.BaseRef && g.Base != base {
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

// gitConflictUnread is pr waiting for the git worker's answer at base, with the cause of its
// absence: the answer's own Cause, else the one the loader recorded.
func (pr PullRequest) gitConflictUnread(base string) Readiness {
	r := pr.unreadAs(UnreadMergeability, fmt.Sprintf("the git worker's conflict result for #%d", pr.Number))
	if g := pr.gitConflictAt(base); g != nil && g.Cause != "" {
		r.Cause = g.Cause
	}
	return r
}

// WithGitClean is pr with a clean answer of the git worker at its head and any base: the best
// answer it may get.
func (pr PullRequest) WithGitClean() PullRequest {
	pr.GitConflict = &GitConflict{Head: pr.Head, Verdict: conflicts.VerdictClean}
	return pr
}
