package mergebot

import (
	"context"
	"time"
)

const (
	StagingInterval           = 2 * time.Minute
	StagingRunGrace           = 10 * time.Minute
	StagingRefsKeep           = 6 * time.Hour
	CancelLimit               = 3
	StagingTransitionsPerStep = 8
)

// StagingRun is a run of the staging commit, identified by its branch as well as its SHA.
type StagingRun struct {
	GroupRun
	Branch string
}

// RunJob is an attempt-1 job and the failed-step facts used by staging recovery.
type RunJob struct {
	Name, Status, Conclusion string
	CompletedAt              time.Time
	Steps, FailedSteps       int
	FailedInGroupsStep       bool
}

func (b *Bot) stageStep(ctx context.Context, repo string) {}
