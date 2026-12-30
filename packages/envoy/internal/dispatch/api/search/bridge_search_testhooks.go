//go:build testhooks

package search

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const Bm25CountsFillLeaseForTest = bm25CountsFillLease

const SearchIndexCompactionIntervalForTest = searchIndexCompactionInterval

const SearchIndexCompactionPauseForTest = searchIndexCompactionPause

const SearchIndexCompactionPausedLineForTest = searchIndexCompactionPausedLine

const SearchIndexCompactionReadLineForTest = searchIndexCompactionReadLine

const SearchIndexStepBusyLineForTest = searchIndexStepBusyLine

const SearchIndexStepCutLineForTest = searchIndexStepCutLine

const SearchIndexStepFailedLineForTest = searchIndexStepFailedLine

const SearchIndexStepLineForTest = searchIndexStepLine

const SearchIndexVacuumLongForTest = searchIndexVacuumLong

const SearchIndexVacuumLongLineForTest = searchIndexVacuumLongLine

var NewSearchIndexCompactionForTest = newSearchIndexCompaction

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var SearchIndexCompactionRunForTest = (*searchIndexCompaction).run

var DrainSearchItemsQueueForTest = drainSearchItemsQueue

const MeaningVectorIndexBuildDeferredLineForTest = meaningVectorIndexBuildDeferredLine

const MeaningVectorIndexBuildHeldLineForTest = meaningVectorIndexBuildHeldLine

var MeaningVectorsPacingPauseForTest = MeaningVectorsPacing.pause

var ParseSearchKindsForTest = parseSearchKinds

const RelatedExcludeLimitForTest = relatedExcludeLimit

var RunBM25CountsFillOnForTest = runBM25CountsFillOn

var RunMeaningVectorIndexPassForTest = runMeaningVectorIndexPass

var RunMeaningVectorsFillOnForTest = runMeaningVectorsFillOn

var RunSearchIndexBuildOnForTest = runSearchIndexBuildOn

const SearchIndexBuildDeferredLineForTest = searchIndexBuildDeferredLine

const SearchIndexBuildFailedLineForTest = searchIndexBuildFailedLine

const SearchIndexReadyFailedLineForTest = searchIndexReadyFailedLine

const SearchIndexesBuiltLineForTest = searchIndexesBuiltLine

var RunSearchWordCountsFillOnForTest = runSearchWordCountsFillOn

const SearchAuthorMaxForTest = searchAuthorMax

type SearchFiltersV2ForTest = searchFiltersV2

const SearchItemsDrainFailedForTest = searchItemsDrainFailed

const SearchItemsDrainedForTest = searchItemsDrained

var SearchItemsWorkerForTest = searchItemsWorker

const SearchItemsWorkerRetryForTest = searchItemsWorkerRetry

const SearchMaxLimitForTest = searchMaxLimit

type SearchOpenedHitForTest = searchOpenedHit

type SearchPipelineInputsForTest = searchPipelineInputs

var SearchPipelineVersionForTest = SearchPipelineVersion

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

const SearchWordCountsFillLeaseForTest = searchWordCountsFillLease

var SweepSearchRecordsForTest = SweepSearchRecords

const (
	SearchDegradedMetricForTest     = searchDegradedMetric
	SearchPipelineVersionHexForTest = searchPipelineVersionHex
)

type SearchRecordReadForTest = searchRecordRead

type SearchTermStatsSkipForTest = searchTermStatsSkip

var (
	RefreshEverySearchTermStatsForTest = refreshEverySearchTermStats
	RegisterSearchDegradedForTest      = RegisterSearchDegraded

	SearchPipelineInputsOfForTest = SearchPipelineInputsOf
)
