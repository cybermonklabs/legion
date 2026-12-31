package api

import (
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

func registerIssueMapsState(s *server) {
	s.IssueMapWalkLimit = apiissues.IssueMapWalkBound
}
