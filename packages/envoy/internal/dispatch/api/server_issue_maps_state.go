package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func registerIssueMapsState(s *server) {
	s.IssueMapWalkLimit = issues.IssueMapWalkBound
}
