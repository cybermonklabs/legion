//go:build !merge_bot_runtime_fast

package mergebot

import "time"

const (
	// StepInterval is the bot's tick between window evaluations.
	StepInterval    = time.Minute
	StagingInterval = 2 * time.Minute
	StagingRunGrace = 10 * time.Minute
)
