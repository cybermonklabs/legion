package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// queuePlaceUnread is whether pr's queue place was not read at Head. The loader marks UnreadQueue
// while a queued row's queue_head differs from Head; a QueueHead that is not "" and differs from
// Head is unread on its own too, so a snapshot that carries it without that mark is still unread.
func queuePlaceUnread(pr PullRequest) bool {
	return slices.Contains(pr.Unread, UnreadQueue) || pr.QueueHead != "" && pr.QueueHead != pr.Head
}

func queuedAndRead(pr PullRequest) bool {
	return pr.Queued && !queuePlaceUnread(pr)
}

// Ready applies the spec's rule of a ready pull request with required, the repository's required
// checks. A queued pull request is ready on the "queued" basis whatever else is known, since queued
// work lands, but only while its queue place was read: a queue place that was not read is never
// that basis. Otherwise a draft is not ready, and a state fact that was not read at the head
// answers Unread rather than a verdict. A pull request GitHub answered CONFLICTING at its head and
// base (Conflicting) is then not ready, whatever its reviews say, so it holds nothing; a reviews
// fact that was not read answers Unread. An approval counts only with a ready Approval.Proof:
// the evaluator proves independent resolution reads and a clean suffix to Head. The pull request
// is ready since the earliest of those standing approvals that a record dates (Approval.At); a
// historical read alone (ApprovalReads) makes it neither ready nor ready since any time.
// With one, a checks fact must have been read: a failed check at Head counts only when it is in
// required and is not CheckRunName, and an older failure or a running check does not hold it.
// A pull request not ready by its approval, a draft and a conflicting one included, answers
// Unread while its queue place was not read, since it may be queued.
func Ready(pr PullRequest, required []string) Readiness {
	if queuedAndRead(pr) {
		return Readiness{Ready: true, Basis: "queued"}
	}
	var readiness Readiness
	if !pr.Draft {
		readiness = approvalReadiness(pr, required)
	}
	if !readiness.Ready && readiness.Unread == "" && queuePlaceUnread(pr) {
		return Readiness{Unread: fmt.Sprintf("the queue of #%d", pr.Number)}
	}
	return readiness
}

// approvalReadiness is Ready's rule for a pull request that is not ready by its queue place.
func approvalReadiness(pr PullRequest, required []string) Readiness {
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.FactsHead != pr.Head || slices.Contains(pr.Unread, UnreadState) {
		return Readiness{Unread: fmt.Sprintf("the state of #%d at %s", pr.Number, short)}
	}
	if pr.Conflicting {
		return Readiness{Reason: fmt.Sprintf("GitHub answers that #%d at %s conflicts with %s", pr.Number, short, pr.BaseRef)}
	}
	if slices.Contains(pr.Unread, UnreadReviews) {
		return Readiness{Unread: fmt.Sprintf("the reviews of #%d", pr.Number)}
	}
	var approved, reason, unread string
	var since time.Time
	for _, a := range pr.Approvals {
		if !a.Proof.Ready {
			if a.Proof.Unread != "" {
				unread = a.Proof.Unread
			}
			if reason == "" {
				reason = a.Proof.Reason
			}
			continue
		}
		if approved == "" {
			approved = a.Commit
		}
		if !a.At.IsZero() && (since.IsZero() || a.At.Before(since)) {
			since = a.At
		}
	}
	if approved == "" {
		if unread != "" {
			return Readiness{Unread: unread}
		}
		return Readiness{Reason: reason}
	}
	if pr.ChecksHead == "" || slices.Contains(pr.Unread, UnreadChecks) {
		return Readiness{Unread: fmt.Sprintf("the checks of #%d at %s", pr.Number, short)}
	}
	if pr.ChecksHead == pr.Head {
		for _, name := range pr.FailedChecks {
			if name != CheckRunName && slices.Contains(required, name) {
				return Readiness{}
			}
		}
	}
	return Readiness{Ready: true, Basis: "approved at " + approved[:min(7, len(approved))], Since: since}
}

// normalizedLogin compares the account spellings GitHub gives reviews and commits.
// Reviews can name an App without the [bot] suffix that the same App's commit actor carries.
func normalizedLogin(login string) string {
	return strings.TrimSuffix(strings.ToLower(login), "[bot]")
}

// approvalRefusal names the first merge whose actors do not permit this source approval.
// A missing account link is a settled refusal, not a failed read that a later pass can answer.
func approvalRefusal(merges []ConflictMerge, approval Approval) string {
	reviewer := normalizedLogin(approval.Reviewer)
	for _, m := range merges {
		short := m.Commit[:min(7, len(m.Commit))]
		if m.Unlinked {
			return fmt.Sprintf("merge %s resolved a conflict, and GitHub links its author or committer to no account", short)
		}
		if reviewer == normalizedLogin(m.Author) || reviewer == normalizedLogin(m.Committer) {
			return fmt.Sprintf("approved at %s by %s, who made merge %s, which resolved a conflict", approval.Commit[:min(7, len(approval.Commit))], approval.Reviewer, short)
		}
	}
	return ""
}
