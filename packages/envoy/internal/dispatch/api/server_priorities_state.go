package api

import "sync/atomic"

// serverPrioritiesState holds the process cache for priority-membership reads.
type serverPrioritiesState struct {
	// The fast path keeps its original positive and one-second negative membership cache.
	priorityMembers fillRecordRead
	// Off-fast-path reads retain only a positive result for both fills.
	priorityMemberProjects atomic.Bool
	// priorityMembersFields is the same of the fill of the issue fields priority_members stores,
	// which the priorities read takes from the table rather than from issues once that fill is
	// done too (priorityMembersFieldsFilled).
	priorityMembersFields fillRecordRead
	// priorityMembersOrder is the same of the fill of the rank and the creation time
	// priority_members stores, which a page of one priority's issue list reads its order from once
	// that fill and the two above are done (priorityMembersOrderFilled, priorityPageSource).
	priorityMembersOrder fillRecordRead
	// priorityPageOff, which only a test sets, keeps every listing on its listing text, the page of
	// one priority's issues included, as a server reads it before priorityMembersOrderFilled: the
	// answer that page's own statement must equal (priorityPageSource).
	priorityPageOff bool
	// issueResolved is what this process has read of the fill of issue_resolved, which a listing
	// that names an `advances` key reads each row's repository, priority and component owner from
	// once the fill is done, except at a cut and for every viewer off the fast path
	// (listingSource): a done read is kept for the process's life, a not-done one for a second
	// (issueResolvedFilled).
	issueResolved fillRecordRead
}
