package api

// serverPrioritiesState holds the process cache for priority-membership reads.
type serverPrioritiesState struct {
	// priorityMembers is what this process has read of the fill of priority_members, which the
	// priorities read reads its member issues from once the fill is done (priorityMembersFilled):
	// a done read is kept for the process's life, a not-done one for a second.
	priorityMembers priorityMembersRead
}
