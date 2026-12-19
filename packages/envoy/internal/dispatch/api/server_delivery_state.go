package api

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverDeliveryState holds the delivery hub, the live feed it and every events subscription
// read, the work requests leave running past their clients, and the deploy pages' warning marks.
type serverDeliveryState struct {
	// sweepBatch overrides deliverySweepBatch, how many attempts of each kind one pass of the
	// delivery sweep reads (sweepBatchSize); zero, which every server the deployment builds leaves
	// it, means deliverySweepBatch. Only a test sets it, so a row that fills a batch to prove what a
	// full one leaves out seeds a batch of its own size rather than a hundred rows of each kind.
	sweepBatch int
	// deliveryHub keeps the open Delivery and Pipeline pages current (LEGION-690); every server
	// register mounts has one, and only a server a test builds directly (directServer) has none.
	deliveryHub *deliveryHub
	// deliveryAcceptLatency measures how long a delivery attempt took to be accepted.
	deliveryAcceptLatency *metrics.Histogram
	// eventRelay is the live feed every events subscription and the delivery hub read (INFRA-66),
	// on every server register mounts: it starts its listening connection on the first of them to
	// subscribe and stops it with the last.
	eventRelay *eventStreamRelay
	// detached is the server's work that no request waits for: every keyed write's handler
	// (keyedWrites, which runs it on a context the client's going away does not cancel), every
	// delivery a handler started and did not wait for (a broadcast's recipients, a sweep's resumed
	// attempts), and the comment lists' warm-up (Background.WarmCommentLists). A request's work
	// runs on a context the request's end does not cancel, and shutdown waits for all of it
	// (waitBackground) before the database pool closes. Request deliveries must outlive SIGTERM,
	// which cancels lifetime before HTTP drains.
	// Nothing stops it, so its Begin and Go never refuse, and their callers drop the answer.
	detached duty.Work
	// beforeTreeStore runs on each detached store of display trees before it stores anything
	// (storeTreesDetached); nil, which every server the deployment builds leaves it, runs nothing.
	// Only a test sets it, before its first request, to read what a write answers while the
	// write's trees are not stored yet.
	beforeTreeStore func()
	// treeStores bounds the stores of display trees this server's reads leave running behind
	// them, and starts one store for each set of texts at a time (displayTreeReader.storeOf).
	treeStores treeStores
	// warnedUnmatchedRuns holds a warnedProductionRun for each deploy run productionApplies has
	// asked about - one with no production job or no configured apply step - so this process asks
	// delivery_run_warnings, which decides which process logs the warning (firstToWarn), once per
	// run and configuration rather than on every read. Nothing evicts an entry: the map holds one
	// per configured job names and apply step it has asked about, until the configuration is fixed
	// or the process restarts.
	warnedUnmatchedRuns sync.Map
}
