package api

import "time"

// serverBroadcastState holds the broadcast module's part of server.
type serverBroadcastState struct {
	// broadcastResolveBudget overrides the budget a broadcast's recipient resolution runs under,
	// on the server's clock (Deps.Clock); zero, which every server the deployment builds leaves it,
	// means broadcastResolveTimeout. Only a test sets it, for a budget already over when the
	// resolution first looks at it, as
	// TestBroadcastWhoseBudgetEndsBeforeEverySessionIsReadWritesNothingAndLeavesItsKeyFree needs:
	// no clock a test moves can give that, since a fake fires a positive budget only once the test
	// moves it, and the resolution looks before any move can.
	broadcastResolveBudget time.Duration
}
