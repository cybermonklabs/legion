package mergewindow

import "slices"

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
	return Readiness{Unread: text, Fact: fact, Cause: pr.UnreadCauses[fact], NamesKnown: true}
}
