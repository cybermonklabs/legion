//go:build !race

// The source guards over the composed routes carry the build line of the guards whose graph they
// read (keyed_write_guard_test.go): they read the module's source, so the race detector adds
// nothing to them.

package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks follows the handler of every composed
// keyed write route (everyKeyedWriteCommitsInsideATransactionTheMarkHooks).
func TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t *testing.T) {
	t.Parallel()
	api.EveryKeyedWriteCommitsInsideATransactionTheMarkHooks(t, composed(t))
}

// TestTheKeyedWriteGuardSeesWhatItGuards holds the keyed write guard to every composed keyed write
// route (theKeyedWriteGuardSeesWhatItGuards).
func TestTheKeyedWriteGuardSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	api.TheKeyedWriteGuardSeesWhatItGuards(t, composed(t))
}

// TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes holds the keyed write guard
// over the composed routes to the mention sender's lanes
// (theKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes).
func TestTheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes(t *testing.T) {
	t.Parallel()
	api.TheKeyedWriteGuardFollowsAKeyedHandlerIntoTheMentionSendersLanes(t, composed(t))
}

// TestEveryRouteThatTakesABodyRefusesADecisionBlock holds every composed keyed route that takes a
// body to the decision block check (everyRouteThatTakesABodyRefusesADecisionBlock).
func TestEveryRouteThatTakesABodyRefusesADecisionBlock(t *testing.T) {
	t.Parallel()
	api.EveryRouteThatTakesABodyRefusesADecisionBlock(t, composed(t))
}

// TestTheDecisionBlockGuardSeesWhatItGuards holds the decision block guard over the composed routes
// to the writes it exists for (theDecisionBlockGuardSeesWhatItGuards).
func TestTheDecisionBlockGuardSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	api.TheDecisionBlockGuardSeesWhatItGuards(t, composed(t))
}

// TestNoV2HandlerReadsTheRawQuery follows the handler of every composed /api/v2 route
// (noV2HandlerReadsTheRawQuery).
func TestNoV2HandlerReadsTheRawQuery(t *testing.T) {
	t.Parallel()
	api.NoV2HandlerReadsTheRawQuery(t, composed(t))
}
