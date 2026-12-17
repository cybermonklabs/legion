package indexupkeep

import (
	"context"
	"time"
)

type CleanupResult struct {
	Outcome CleanupOutcome
	Guard   string
	Reports []string
	NextXID uint64
	Took    time.Duration
}

type CleanupOutcome string

const (
	Completed CleanupOutcome = "completed"
	Busy      CleanupOutcome = "busy"
	Refused   CleanupOutcome = "refused"
	GaveWay   CleanupOutcome = "gave_way"
	Failed    CleanupOutcome = "failed"
)

func (u *Upkeep) CleanupVacuum(ctx context.Context, table string) (CleanupResult, error) {
	return CleanupResult{}, nil
}
