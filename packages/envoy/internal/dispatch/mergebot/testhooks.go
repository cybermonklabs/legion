//go:build testhooks

package mergebot

import "time"

// FastIntervals are the bot's intervals in a test process that has seconds for what a deployment
// does in minutes (cmd/dispatch: DISPATCH_TEST_MERGE_BOT_FAST).
func FastIntervals() Intervals {
	return Intervals{Step: time.Second, Staging: 2 * time.Second, Landing: 500 * time.Millisecond, StagingRunGrace: 10 * time.Second}
}
