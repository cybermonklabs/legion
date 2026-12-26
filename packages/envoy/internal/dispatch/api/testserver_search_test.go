package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type searchTestOptions struct {
	searchItemsWorkerRuns bool
	embedder              embed.Embedder
	searchHedgeAfter      time.Duration
	searchAddedIssues     bool
	slotWait              time.Duration
	cutStatementBound     time.Duration
	relatedBound          time.Duration
}

func searchTestInput(options searchTestOptions) SearchDepsInput {
	return SearchDepsInput{Embedder: options.embedder, SearchHedgeAfter: options.searchHedgeAfter, SearchAddedIssues: options.searchAddedIssues}
}

func searchTestDeps(options searchTestOptions, deps *Deps) {
	deps.SearchItemsWorkerRuns = options.searchItemsWorkerRuns
}

func searchTestServed(options searchTestOptions, served *server) {
	served.cutStatementBound = options.cutStatementBound
	served.slotWait = options.slotWait
}

func searchTestRelatedBound(options searchTestOptions, served *server) {
	served.withRelatedBound(options.relatedBound)
}
