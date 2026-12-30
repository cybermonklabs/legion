package api

import (
	"context"
	"time"
)

type serverIssueMapsState struct {
	issueMapWalkLimit   int
	duplicateBound      time.Duration
	beforeDuplicateRead func(ctx context.Context) error
	nearCopyRowID       func() string
	nearCopyGateRun     func()
}

func registerIssueMapsState(s *server) {
	s.issueMapWalkLimit = issueMapWalkBound
}
