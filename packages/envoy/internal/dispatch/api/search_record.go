package api

import (
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var SearchRecordStatuses = []string{core.SearchOutcomeOK, core.SearchOutcomeFailed, core.SearchOutcomeTimedOut, core.SearchOutcomeCanceled}

var SearchRecordFallbackReasons = []string{
	core.SearchFallbackNoEmbedder, core.SearchFallbackEmbedTimeout, core.SearchFallbackEmbedCancelled, core.SearchFallbackEmbedFailed, core.SearchFallbackMeaningTimeout,
}

const (
	searchDegradedMeaningPartial = "meaning_partial"

	searchCauseGraphMissing = "graph_missing"
	searchCauseGraphCold    = "graph_cold"
	searchCauseReachFailed  = "reach_failed"
	searchCauseGraphHeld    = "graph_held"
	searchCauseFilterBudget = "filter_budget"
)

var SearchRecordDegradedReasons = []string{
	contracts.SearchDegradedEmbedderUnavailable, contracts.SearchDegradedMeaningTimeout,
	contracts.SearchDegradedIndexesBuilding, searchDegradedMeaningPartial,
}

var SearchRecordDegradedCauses = []string{
	searchCauseGraphMissing, searchCauseGraphCold, searchCauseReachFailed, searchCauseGraphHeld, searchCauseFilterBudget,
	core.SearchCauseSlotsBusy, core.SearchFallbackEmbedTimeout, core.SearchFallbackEmbedCancelled, core.SearchFallbackEmbedFailed, core.SearchFallbackNoEmbedder,
}
