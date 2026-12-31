package api

import (
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var SearchRecordStatuses = []string{core.SearchOutcomeOK, core.SearchOutcomeFailed, core.SearchOutcomeTimedOut, core.SearchOutcomeCanceled}

var SearchRecordFallbackReasons = []string{
	core.SearchFallbackNoEmbedder, core.SearchFallbackEmbedTimeout, core.SearchFallbackEmbedCancelled, core.SearchFallbackEmbedFailed, core.SearchFallbackMeaningTimeout,
}

var SearchRecordDegradedReasons = []string{
	contracts.SearchDegradedEmbedderUnavailable, contracts.SearchDegradedMeaningTimeout,
	contracts.SearchDegradedIndexesBuilding, contracts.SearchDegradedMeaningPartial,
}
