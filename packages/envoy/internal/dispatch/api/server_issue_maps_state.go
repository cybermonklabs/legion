package api

import (
	"context"
	"time"
)

// serverIssueMapsState holds the issue-map reader's per-server bound, and the near-copy gate's
// bound and test seams.
type serverIssueMapsState struct {
	// issueMapWalkLimit bounds the descendants an issue map reads; production uses 10,000.
	// A test sets a lower bound on its own server rather than changing a package variable.
	issueMapWalkLimit int
	// duplicateBound overrides the bound the near-copy gate's read runs under; zero, which every
	// server the deployment builds leaves it, means duplicateGateTimeout. Only a test sets it: a
	// case that reads the gate's verdict gives it a bound of its own (testServerOptions'
	// duplicateBound), and a forced create whose check does not answer a short one, so a case's
	// outcome is its own choice rather than its machine's speed.
	duplicateBound time.Duration
	// beforeDuplicateRead runs at the head of the near-copy gate's read, inside its bound, and its
	// error stands in for the read failing. Only a test sets it: it is how a case holds the read
	// until the bound ends it, so the bound and nothing else decides that case.
	beforeDuplicateRead func(ctx context.Context) error
	// nearCopyRowID overrides how a near_copy_checks row gets its id; nil, which every server the
	// deployment builds leaves it, means a random uuid. Only a test sets it, to put a refused row in
	// place under the id a create will write, as a refusal whose insert landed but whose answer the
	// server never read.
	nearCopyRowID func() string
}

func registerIssueMapsState(s *server) {
	s.issueMapWalkLimit = issueMapWalkBound
}
