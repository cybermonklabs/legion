package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"

// applyCaughtUpEvent states the state an earlier release recorded.
func applyCaughtUpEvent(state string) asks.Change {
	return asks.Recorded(state) // allowed: a change formgate.AskOpeningChangeCensus names
}

// answer answers an ask, which leaves it closed.
func answer() asks.Change {
	return asks.Answered() // allowed: a change that cannot leave the ask open
}
