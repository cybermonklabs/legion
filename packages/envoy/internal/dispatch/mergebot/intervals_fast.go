//go:build merge_bot_runtime_fast

package mergebot

import "time"

// Keep the production ratios while whole-process recovery tests run on seconds.
const (
	StepInterval    = time.Second
	StagingInterval = 2 * time.Second
	StagingRunGrace = 10 * time.Second
	IntentRunSettle = 2 * time.Second
)
