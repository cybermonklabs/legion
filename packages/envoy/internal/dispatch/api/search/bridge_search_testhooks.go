//go:build testhooks

package search

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchIndexCompactionIntervalForTest = searchIndexCompactionInterval

const SearchIndexCompactionPauseForTest = searchIndexCompactionPause

const SearchIndexCompactionPausedLineForTest = searchIndexCompactionPausedLine

const SearchIndexCompactionReadLineForTest = searchIndexCompactionReadLine

const SearchIndexStepBusyLineForTest = searchIndexStepBusyLine

const SearchIndexStepCutLineForTest = searchIndexStepCutLine

const SearchIndexStepEndedLineForTest = searchIndexStepEndedLine

const SearchIndexStepFailedLineForTest = searchIndexStepFailedLine

const SearchIndexStepGaveWayLineForTest = searchIndexStepGaveWayLine

const SearchIndexStepLineForTest = searchIndexStepLine

const SearchIndexStepLookLineForTest = searchIndexStepLookLine

const SearchIndexVacuumLongForTest = searchIndexVacuumLong

const SearchIndexVacuumLongLineForTest = searchIndexVacuumLongLine

func NewSearchIndexCompactionForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, true)
}

func NewSearchIndexCompactionOfKindsForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, false)
}

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

type SearchIndexRoundForTest = searchIndexRound

var RunSearchIndexReportOnForTest = runSearchIndexReportOn

var SearchIndexCompactionRunForTest = (*searchIndexCompaction).run

func DrainSearchItemsQueueForTest(ctx context.Context, database *store.Store) searchItemsDrain {
	return newSearchItemsPasses(database, clock.Real()).drain(ctx)
}

const MeaningVectorIndexBuildDeferredLineForTest = meaningVectorIndexBuildDeferredLine

const MeaningVectorIndexBuildHeldLineForTest = meaningVectorIndexBuildHeldLine

var ParseSearchKindsForTest = parseSearchKinds

const RelatedExcludeLimitForTest = relatedExcludeLimit

var RunMeaningVectorIndexBuildOnForTest = runMeaningVectorIndexBuildOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

const SearchIndexBuildDeferredLineForTest = searchIndexBuildDeferredLine

const SearchIndexBuildFailedLineForTest = searchIndexBuildFailedLine

const SearchIndexReadyFailedLineForTest = searchIndexReadyFailedLine

const SearchIndexesBuiltLineForTest = searchIndexesBuiltLine

const SearchAuthorMaxForTest = searchAuthorMax

const SearchItemsDrainedForTest = searchItemsDrained

var SearchItemsWorkerForTest = searchItemsWorker

const SearchMaxLimitForTest = searchMaxLimit

type SearchOpenedHitForTest = searchOpenedHit

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineVersionForTest = SearchPipelineVersion

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

var SweepSearchRecordsForTest = SweepSearchRecords

const SearchDegradedMetricForTest = searchDegradedMetric

type SearchRecordReadForTest = searchRecordRead

var (
	RegisterSearchDegradedForTest = RegisterSearchDegraded

	SearchPipelineInputsOfForTest = SearchPipelineInputsOf
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchTermModeFullForTest = SearchTermModeFull

const SearchTermModeStepForTest = searchTermModeStep

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RunSearchCountsOnForTest = runSearchCountsOn

var RunKeyFillOnForTest = runKeyFillOn
