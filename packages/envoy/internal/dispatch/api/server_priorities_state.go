package api

// serverPrioritiesState holds the process state of priority-membership reads.
type serverPrioritiesState struct {
	// priorityPageOff, which only a test sets, keeps every listing on its listing text, the page of
	// one priority's issues included: the answer that page's own statement must equal
	// (priorityPageSource).
	priorityPageOff bool
}
