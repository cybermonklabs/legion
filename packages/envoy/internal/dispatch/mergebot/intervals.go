//go:build !merge_bot_runtime_fast

package mergebot

import "time"

const (
	// StepInterval is the bot's tick between window evaluations.
	StepInterval    = time.Minute
	StagingInterval = 2 * time.Minute
	StagingRunGrace = 10 * time.Minute
	// IntentRunSettle is how long after a CI send recovery waits before it binds the earliest
	// visible run of the intent, so the bot's own run, listed late, is not displaced by a copy.
	IntentRunSettle = 2 * time.Minute
)
