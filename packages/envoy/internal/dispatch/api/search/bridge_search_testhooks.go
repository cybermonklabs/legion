//go:build testhooks

package search

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchIndexCompactionIntervalForTest = searchIndexCompactionInterval

const SearchIndexLargeJoinQuietForTest = searchIndexLargeJoinQuiet

const SearchIndexGiveBackCallsForTest = searchIndexGiveBackCalls

const SearchIndexGiveBackLongLineForTest = searchIndexGiveBackLongLine

const SearchIndexGiveBackSyncLineForTest = searchIndexGiveBackSyncLine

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
	return newSearchIndexCompaction(c, compactor, SearchIndexUpkeep{OneList: true})
}

func NewSearchIndexCompactionInStepsForTest(c clock.Clock, compactor searchIndexCompactor) *searchIndexCompaction {
	return newSearchIndexCompaction(c, compactor, SearchIndexUpkeep{OneList: true, JoinsInSteps: true})
}

var NewSearchIndexWriteOutForTest = newSearchIndexWriteOut

var RunSearchIndexCompactionOnForTest = runSearchIndexCompactionOn

var RunSearchIndexWriteOutOnForTest = runSearchIndexWriteOutOn

type SearchIndexRoundForTest = searchIndexRound

var RunSearchIndexReportOnForTest = runSearchIndexReportOn

var SearchIndexCompactionRunForTest = (*searchIndexCompaction).run

var SearchIndexWriteOutRunForTest = (*searchIndexWriteOut).run

const (
	SearchPagesWarmLineForTest        = searchPagesWarmLine
	SearchPagesWarmFailedLineForTest  = searchPagesWarmFailedLine
	SearchPagesWarmGivenUpLineForTest = searchPagesWarmGivenUpLine
)

var (
	LoadSearchPagesForTest      = loadSearchPages
	SearchPagesWarmLimitForTest = searchPagesWarmLimit
)

func WarmSearchPagesForTest(ctx context.Context, c clock.Clock, database *store.Store, started time.Time) (done bool, blocks int64, err error) {
	return (&searchPagesWarmer{logger: slog.Default()}).pass(ctx, c, database, started)
}

// SearchPagesWarmerForTest is one process's turn at the pass over the search pages, as its loop takes one each minute.
func SearchPagesWarmerForTest(logger *slog.Logger) func(context.Context, clock.Clock, *store.Store) int64 {
	return (&searchPagesWarmer{logger: logger}).turn
}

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

const SearchRecordFailuresMetricForTest = searchRecordFailuresMetric

const SearchDegradedMetricForTest = searchDegradedMetric

var VersionWordsLoopForTest = versionWordsLoop

type SearchRecordReadForTest = searchRecordRead

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchTermModeStepForTest = searchTermModeStep

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RunSearchCountsOnForTest = runSearchCountsOn

var RunKeyFillOnForTest = runKeyFillOn

var SearchRecordSeenSQLForTest = searchRecordSeenSQL

var SearchRecordOfItsMakerSeenSQLForTest = searchRecordOfItsMakerSeenSQL
