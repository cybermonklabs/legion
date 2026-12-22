package api

// serverPrioritiesState holds the process cache for priority-membership reads.
type serverPrioritiesState struct {
	// priorityMembers is what this process has read of the fill of priority_members, which the
	// priorities read reads its member issues from once the fill is done (priorityMembersFilled):
	// a done read is kept for the process's life, a not-done one for a second.
	priorityMembers fillRecordRead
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
	// once the fill is done (issueResolvedFilled): a done read is kept for the process's life, a
	// not-done one for a second.
	issueResolved fillRecordRead
	// priorityShares is what this process has read of the planner's statistics of
	// issue_resolved's priorities, which pick the side of the stored rows a stored priority= read
	// tests (prioritySideDrops), read again at most once a priorityShareReread.
	priorityShares priorityShareRead
	// prioritySide, which only a test sets, holds every stored priority= read to one side, which
	// must answer what the other answers (prioritySideDrops).
	prioritySide prioritySide
}
