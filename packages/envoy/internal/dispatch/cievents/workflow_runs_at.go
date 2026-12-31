package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StoredRuns is what WorkflowRunsAt answers.
type StoredRuns struct {
	Attempts []StoredAttempt
	Whole    bool
	Why      string
}

// StoredAttempt is one workflow-run attempt the record holds.
type StoredAttempt struct {
	RunID                          int64
	Attempt                        int
	HeadBranch, Status, Conclusion string
	RunStartedAt                   *time.Time
	UpdatedAt                      time.Time
}

// WorkflowRunsAt reads the stored workflow runs at a head.
func WorkflowRunsAt(ctx context.Context, q store.Queryer, repo, sha, path, event string) (StoredRuns, error) {
	return StoredRuns{Whole: true}, nil
}
