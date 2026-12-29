package api

import (
	"cmp"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchTestOptions struct {
	searchItemsWorkerRuns     bool
	embedder                  embed.Embedder
	hedgeEmbedder             embed.Embedder
	searchHedgeAfter          time.Duration
	searchAddedIssues         bool
	slotWait                  time.Duration
	meaningSlots              int
	embedBudget               time.Duration
	writeSearchBudget         time.Duration
	cutStatementBound         time.Duration
	relatedBound              time.Duration
	meaningVectorArms         bool
	forceMeaningVectorWalk    bool
	meaningVectorExactWindows int64
	meaningWalkSettings       []meaningSetting
	meaningGraphTuning        func(store.MeaningGraphKind) store.MeaningGraphKind
	meaningColdBudget         time.Duration
	meaningQueueHelpers       int
}

func searchTestInput(options searchTestOptions) SearchDepsInput {
	return SearchDepsInput{Embedder: options.embedder, HedgeEmbedder: options.hedgeEmbedder, MeaningVectorArms: options.meaningVectorArms, MeaningSlots: options.meaningSlots, SearchHedgeAfter: options.searchHedgeAfter, SearchAddedIssues: options.searchAddedIssues}
}

func searchTestDeps(options searchTestOptions, deps *Deps) {
	deps.SearchItemsWorkerRuns = options.searchItemsWorkerRuns
}

func searchTestServed(options searchTestOptions, served *server) {
	served.cutStatementBound = options.cutStatementBound
	served.slotWait = options.slotWait
	served.embedBudget = cmp.Or(options.embedBudget, pastTheRun)
	served.writeSearchBudget = cmp.Or(options.writeSearchBudget, pastTheRun)
	served.meaningVectorExactWindows = options.meaningVectorExactWindows
	served.meaningWalkSettings = options.meaningWalkSettings
	served.meaningGraphTuning = options.meaningGraphTuning
	served.meaningColdBudget = options.meaningColdBudget
	served.meaningQueueHelpers = options.meaningQueueHelpers
	served.forceMeaningVectorWalk = options.forceMeaningVectorWalk
}

func searchTestRelatedBound(options searchTestOptions, served *server) {
	served.withRelatedBound(options.relatedBound)
}
