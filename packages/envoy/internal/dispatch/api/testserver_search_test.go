package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// searchTestOptions holds the search module's part of testServerOptions.
type searchTestOptions struct {
	// searchItemsWorkerRuns is Deps.SearchItemsWorkerRuns: true builds a server whose searches do
	// not drain search_items_queue first, as production's, for a test that holds a search to the
	// reads alone. False, the default, drains it, so a search reads every write the test made.
	searchItemsWorkerRuns bool
	// embedder wires meaning search (LEGION-549); nil (every test but the meaning search tests'
	// own) is the deployment with no embedder configured, where search answers keyword-only.
	embedder embed.Embedder
	// searchHedgeAfter is the server's Deps.SearchHedgeAfter (DISPATCH_SEARCH_HEDGE_AFTER): how
	// long a search of the present lets its meaning statement run before it starts its keyword
	// statement beside it. Zero is no hedge, the deployment that has not set it.
	searchHedgeAfter time.Duration
	// slotWait is how long an interactive search waits in line for a meaning slot
	// (server.slotWait); zero keeps production's meaningSlotWait. A case that needs a search to
	// stay in line until the case moves passes pastTheRun; a case of a busy search passes
	// busySlotWait, which it holds every slot through.
	slotWait time.Duration
	// cutStatementBound overrides the whole bound a search at a cut splits between its meaning
	// statement and keyword fallback (server.cutStatementBound); zero keeps searchStatementBound.
	// Only a test sets it.
	cutStatementBound time.Duration
	// relatedBound is the related-item check's meaning allowance and its wait for the
	// cross-project leg, with the check's own allowance past them (server.withRelatedBound);
	// zero keeps production's. A case whose verdict is what the check's meaning stage found
	// passes meaningVerdictBound, so whether the machine met production's three seconds is not
	// what it measures. The bound counts from each check's start, the seed writes' checks among
	// them.
	relatedBound time.Duration
}

func searchTestInput(options searchTestOptions, input *DepsInput) {
	input.Embedder = options.embedder
	input.SearchHedgeAfter = options.searchHedgeAfter
}

func searchTestDeps(options searchTestOptions, deps *Deps) {
	deps.SearchItemsWorkerRuns = options.searchItemsWorkerRuns
}

func searchTestServed(options searchTestOptions, served *server) {
	served.cutStatementBound = options.cutStatementBound
	served.slotWait = options.slotWait
	served.withRelatedBound(options.relatedBound)
}
