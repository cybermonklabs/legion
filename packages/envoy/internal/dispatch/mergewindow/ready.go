package mergewindow

import (
	"fmt"
	"slices"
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
// that basis. Otherwise a draft is not ready, and a state or reviews fact that was not read at the
// head answers Unread rather than a verdict. An approval counts at Head, or at a commit Head
// carries by forward merges alone, and the pull request is ready since the earliest of those that
// a record dates. With one, a checks fact must have been read: a failed check at Head counts only
// when it is in required and is not CheckRunName, and a failure recorded at an older head, or a
// check still running, does not hold it. A pull request that is not ready by its approval, a
// draft included, while its queue place was not read answers Unread: it may be queued.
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

// approvalReadiness is Ready's rule for a pull request that is not ready by its queue place. Its
// basis names the approval's commit and, for an approval of an earlier head that Head carries,
// that it carries across merges of the base, so a line says why an older approval counts.
func approvalReadiness(pr PullRequest, required []string) Readiness {
	short := pr.Head[:min(7, len(pr.Head))]
	if pr.FactsHead != pr.Head || slices.Contains(pr.Unread, UnreadState) {
		return Readiness{Unread: fmt.Sprintf("the state of #%d at %s", pr.Number, short)}
	}
	if slices.Contains(pr.Unread, UnreadReviews) {
		return Readiness{Unread: fmt.Sprintf("the reviews of #%d", pr.Number)}
	}
	if slices.Contains(pr.Unread, UnreadCarry) {
		return Readiness{Unread: fmt.Sprintf("the approval carry of #%d", pr.Number)}
	}
	var approved string
	var since time.Time
	for _, a := range pr.Approvals {
		if a.Commit != pr.Head && !pr.CarriedFrom[a.Commit] {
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
		return Readiness{}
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
	basis := "approved at " + approved[:min(7, len(approved))]
	if approved != pr.Head {
		base := pr.BaseRef
		if base == "" {
			base = "the base"
		}
		basis += ", carried across merges of " + base
	}
	return Readiness{Ready: true, Basis: basis, Since: since}
}
