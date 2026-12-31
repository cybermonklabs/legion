package api

import (
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func registerIssueMapsState(s *server) {
	s.IssueMapWalkLimit = apiissues.IssueMapWalkBound
}
