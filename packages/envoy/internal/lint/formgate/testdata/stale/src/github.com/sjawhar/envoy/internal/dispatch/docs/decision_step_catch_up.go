package docs

import "github.com/sjawhar/envoy/internal/dispatch/asks"

// applyCaughtUpEvent builds another change than the census names.
func applyCaughtUpEvent() asks.Change { // want `^formgate: formgate\.AskOpeningChangeCensus names asks\.Recorded: applyCaughtUpEvent in internal/dispatch/docs/decision_step_catch_up\.go, which builds no such change there`
	return asks.Answered()
}
