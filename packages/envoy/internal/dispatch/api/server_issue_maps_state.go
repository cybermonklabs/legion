package api

// serverIssueMapsState holds the issue-map reader's per-server bound.
type serverIssueMapsState struct {
	// issueMapWalkLimit bounds the descendants an issue map reads; production uses 10,000.
	// A test sets a lower bound on its own server rather than changing a package variable.
	issueMapWalkLimit int
}

func registerIssueMapsState(s *server) {
	s.issueMapWalkLimit = issueMapWalkBound
}
