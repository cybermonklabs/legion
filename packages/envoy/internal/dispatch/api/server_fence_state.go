package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/metrics"
)

// serverFenceState holds the Legion fence's counters and its test seams (legion_fence.go, and the
// close's afterCloseSettlement in issue_patch.go).
type serverFenceState struct {
	// legionFenceChecks and legionFenceRaises count the Legion fence's checks and its raises
	// (registerLegionFenceMetrics, legion_fence.go); nil, which counts nothing, where Deps.Metrics
	// is nil.
	legionFenceChecks, legionFenceRaises *metrics.Counter
	// fenceMounted hears the name ("<method> <pattern>") of each route fenceDaemonWrites mounts on,
	// as routeHandler builds the route's chain. nil, as every server the deployment builds leaves
	// it, hears nothing. Only TestEveryWriteRouteIsBehindTheFence sets it, before it builds each
	// write route's chain, to see the wrapper on a route whose outer layer refuses a daemon first.
	fenceMounted func(name string)
	// afterFenceCheck runs in fenceDaemonWrites once a daemon's write has passed the fence's first
	// check, before its handler and so before its first transaction asks for the fence's gate;
	// afterFenceGate runs in each transaction of such a write once its step holds the gate shared
	// and has passed, before its COMMIT; and afterRaiseGate runs in a raise once it holds the gate
	// exclusively, before it writes the fence and commits (legion.TransactionStep,
	// legion.RaiseFence). nil, which every server the deployment builds leaves each, runs nothing.
	// Only a test sets them (testServerOptions' afterFenceCheck, afterFenceGate and
	// afterRaiseGate), as barriers that hold a write or a raise at that point while it sends the
	// other.
	afterFenceCheck, afterFenceGate, afterRaiseGate func()
	// afterCloseSettlement runs in writeIssue once a close has settled its issue's documents
	// (settleIssueBeforeClose) and before it opens its own transaction, with the issue's key, so
	// between two transactions of one write, holding no lock; nil, which every server the
	// deployment builds leaves it, runs nothing. Only a test sets it: it is how a case raises a
	// Legion fence between the settlement and the close (TestARaiseBetweenTwoTransactionsKeepsTheFirst).
	afterCloseSettlement func(ctx context.Context, key string)
}
