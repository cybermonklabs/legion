package docs

import "github.com/sjawhar/envoy/internal/dispatch/asks"

// applyCaughtUpEvent states the state an earlier release recorded, which no census entry names.
func applyCaughtUpEvent(state string) asks.Change {
	return asks.Recorded(state) // want `^formgate: asks\.Recorded: applyCaughtUpEvent in internal/dispatch/docs/decision_step_catch_up\.go builds a change of an ask's answer state that can leave the ask open, and formgate\.AskOpeningChangeCensus does not name it there`
}

// answer answers an ask, which leaves it closed.
func answer() asks.Change {
	return asks.Answered() // allowed: a change that cannot leave the ask open
}
