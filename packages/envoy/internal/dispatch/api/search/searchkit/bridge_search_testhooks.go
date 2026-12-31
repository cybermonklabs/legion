//go:build testhooks

package searchkit

import (
	"context"
	apicontext "context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	apidisplaymodel "github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	apistore "github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AskBlockNodeSQLForTest = askBlockNodeSQL

const CrossProjectGraceForTest = crossProjectGrace

var ErrSearchWithoutOriginForTest = errSearchWithoutOrigin

var ErrSearchWithoutViewerForTest = errSearchWithoutViewer

var JoinMeaningSearchArmsForTest = joinMeaningSearchArms

var MarkSnippetForTest = markSnippet

func MeaningProjectScopeCandidateProjectFuncForTest(v meaningProjectScope) func(column string) string {
	return v.candidateProject
}

var MeaningStatementAtACutForTest = meaningStatementAtACut

var MeaningStatementForForTest = meaningStatementFor

var MeaningStatementForSeveralForTest = meaningStatementForSeveral

func NewRelatedExclusionForTest(f core.RelatedExclusionFieldsForTest) *RelatedExclusion {
	return &RelatedExclusion{artifactID: f.ArtifactID, issueKey: f.IssueKey}
}

func NewRelatedPickForTest(f RelatedPickFieldsForTest) *RelatedPick {
	return &RelatedPick{ready: f.Ready, terms: f.Terms, matched: f.Matched}
}

func NewSearchBM25ReadForTest(f core.SearchBM25ReadFieldsForTest) *searchBM25Read {
	return &searchBM25Read{matched: f.Matched}
}

func NewSearchEngineForTest(f core.SearchEngineFieldsForTest) *searchEngine {
	return &searchEngine{ranked: f.Ranked}
}

func NewSearchStatementsForTest(f core.SearchStatementsFieldsForTest) *searchStatements {
	return &searchStatements{keyword: f.Keyword, meaningEvery: f.MeaningEvery, meaningJoined: f.MeaningJoined, meaningScoped: f.MeaningScoped}
}

func NewSearchStepClockForTest(f core.SearchStepClockFieldsForTest) *searchStepClock {
	return &searchStepClock{name: f.Name, started: f.Started}
}

func NewSearchTraceForTest(f core.SearchTraceFieldsForTest) *SearchTrace {
	return &SearchTrace{id: f.Id}
}

var NewSearchTraceForTest2 = NewSearchTrace

var ReadSearchQueryForTest = ReadSearchQuery

func ReadyEmbeddingForTest(vector []float32) *QueryEmbedding {
	return &QueryEmbedding{vector: vector, recorded: true}
}

const RelatedAccessTimedOutForTest = relatedAccessTimedOut

const RelatedCommonFloorForTest = relatedCommonFloor

const SearchWordsParamForTest = searchWordsParam

type RelatedExclusionForTest = RelatedExclusion

var RelatedKeywordStatementForTest = relatedKeywordStatement

const RelatedKeywordsOnlyForTest = RelatedKeywordsOnly

const RelatedMatchBudgetForTest = relatedMatchBudget

const RelatedMeaningAndKeywordsForTest = RelatedMeaningAndKeywords

var RelatedOtherProjectsArgumentsForTest = relatedOtherProjectsArguments

var RelatedOtherProjectsSQLForTest = relatedOtherProjectsSQL

type RelatedPickFieldsForTest struct {
	Ready   chan struct{}
	Matched chan struct{}
	Terms   RelatedTerms
}

type RelatedPickForTest = RelatedPick

func RelatedPickReadyForTest(v *RelatedPick) chan struct{} { return v.ready }

func RelatedPickTermsForTest(v *RelatedPick) *RelatedTerms { return &v.terms }

const RelatedReasonMeaningTimeoutForTest = RelatedReasonMeaningTimeout

type RelatedRecordForTest = RelatedRecord

const RelatedRecordTimeoutForTest = relatedRecordTimeout

const RelatedSearchFailedMissingForTest = RelatedSearchFailedMissing

func RelatedStageCrossForTest(v *RelatedStage) <-chan []displaymodel.SearchResult { return v.cross }

type RelatedStageForTest = RelatedStage

func RelatedStageReasonForTest(v *RelatedStage) string { return v.reason }

var RelatedTermsSQLForTest = relatedTermsSQL

var ScanBM25ReadForTest = scanBM25Read

const SearchAccessTestMarkerForTest = searchAccessTestMarker

var SearchAsOfAsksOfProjectForTest = searchAsOfAsksOfProject

var SearchAsOfEditedAtForTest = searchAsOfEditedAt

var SearchAsOfEntryIssueAtCutForTest = searchAsOfEntryIssueAtCut

var SearchAsOfIssueStatusForTest = searchAsOfIssueStatus

var SearchAsOfIssueStatusOfForTest = searchAsOfIssueStatusOf

var SearchAsOfKeywordLegsForTest = searchAsOfKeywordLegs

var SearchAsOfKeywordQueryForTest = searchAsOfKeywordQuery

var SearchAsOfLiteralForTest = searchAsOfLiteral

var SearchAsOfPostFiltersForTest = searchAsOfPostFilters

var SearchAsOfQueryForTest = searchAsOfQuery

const SearchAsOfRankedPageForTest = searchAsOfRankedPage

var SearchAsOfShownForTest = searchAsOfShown

var SearchAsOfTextsForTest = searchAsOfTexts

var SearchAsOfVersionAtForTest = searchAsOfVersionAt

var SearchAsOfVersionThenForTest = searchAsOfVersionThen

var SearchAsOfVersionsForTest = searchAsOfVersions

var SearchAsOfVisibleItemForTest = searchAsOfVisibleItem

var SearchBM25CandidatesOfForTest = searchBM25CandidatesOf

var SearchBM25ConditionBoundedForTest = searchBM25ConditionBounded

var SearchBM25ConditionCandidatesForTest = searchBM25ConditionCandidates

const SearchBM25ConditionCandidatesNameForTest = searchBM25ConditionCandidatesName

var SearchBM25ConditionWordsQueryForTest = searchBM25ConditionWordsQuery

const SearchBM25CountIndexForTest = searchBM25CountIndex

var SearchBM25CountSQLForTest = searchBM25CountSQL

func SearchBM25DepthsCandidatesForTest(v *searchBM25Depths) *int { return &v.candidates }

func SearchBM25DepthsCutoffForTest(v *searchBM25Depths) *int { return &v.cutoff }

type SearchBM25DepthsForTest = searchBM25Depths

func SearchBM25DepthsRescoreForTest(v *searchBM25Depths) *int { return &v.rescore }

var SearchBM25FiltersForTest = searchBM25Filters

var SearchBM25LabelForTest = searchBM25Label

var SearchBM25NameQueryForTest = searchBM25NameQuery

const SearchBM25NewestIndexForTest = searchBM25NewestIndex

var SearchBM25OwnerFilterForTest = searchBM25OwnerFilter

func SearchBM25ParamsCountForTest(v *searchBM25Params) int { return v.count }

var SearchBM25ParamsForForTest = searchBM25ParamsFor

type SearchBM25ParamsForTest = searchBM25Params

func SearchBM25ParamsMustOfForTest(v searchBM25Params) int { return v.must }

func SearchBM25ParamsSeenOfForTest(v searchBM25Params) int { return v.seen }

func SearchBM25ParamsViewerOfForTest(v searchBM25Params) int { return v.viewer }

func SearchBM25ParamsWordsOfForTest(v searchBM25Params) int { return v.words }

const SearchBM25PathsForTest = searchBM25Paths

var SearchBM25PlanSettingsForTest = searchBM25PlanSettings

func SearchBM25PlanSettingsNameForTest(v *struct {
	name  string
	value string
}) string {
	return v.name
}

func SearchBM25PlanSettingsValueForTest(v *struct {
	name  string
	value string
}) string {
	return v.value
}

var SearchBM25ProbeForTest = searchBM25Probe

var SearchBM25ProductionDepthsForTest = searchBM25ProductionDepths

const SearchBM25ProjectSharesForTest = searchBM25ProjectShares

func SearchBM25ReadBroadenedForTest(v *searchBM25Read) bool { return v.broadened }

func SearchBM25ReadDeadlineForTest(v *searchBM25Read) *time.Time { return &v.deadline }

func SearchBM25ReadEngineForTest(v *searchBM25Read) searchEngine { return v.engine }

func SearchBM25ReadIdsForTest(v *searchBM25Read) []string { return v.ids }

func SearchBM25ReadKindsForTest(v *searchBM25Read) []string { return v.kinds }

func SearchBM25ReadListsForTest(v *searchBM25Read) []string { return v.lists }

func SearchBM25ReadMatchedForTest(v *searchBM25Read) **int64 { return &v.matched }

func SearchBM25ReadPathForTest(v *searchBM25Read) string { return v.path }

const SearchBM25ReadOrderForTest = searchBM25ReadOrder

var SearchBM25ReadParamsForTest = searchBM25ReadParams

var SearchBM25ReadSQLForTest = searchBM25ReadSQL

var SearchBM25TermsScoreForTest = searchBM25TermsScore

var SearchBM25TextScoreForTest = searchBM25TextScore

var SearchBM25TitleTestsForTest = searchBM25TitleTests

const SearchBM25WideShareForTest = searchBM25WideShare

const SearchBuiltinPathForTest = searchBuiltinPath

var SearchClientConnectionCheckForTest = searchClientConnectionCheck

const SearchCommentKindForTest = searchCommentKind

var SearchConditionWordsBudgetLiteralForTest = searchConditionWordsBudgetLiteral

const SearchConditionWordsFunctionForTest = searchConditionWordsFunction

const SearchCountWorkMemForTest = searchCountWorkMem

const SearchCountWorkMemSizeForTest = searchCountWorkMemSize

const SearchDocumentKindForTest = searchDocumentKind

const SearchEmbedTimeoutForTest = searchEmbedTimeout

const SearchEmbedWaitReserveForTest = searchEmbedWaitReserve

type SearchEngineForTest = searchEngine

var SearchEngineOperatorsForTest = searchEngine.Operators

const SearchFallbackEmbedCancelledForTest = SearchFallbackEmbedCancelled

const SearchFallbackEmbedFailedForTest = SearchFallbackEmbedFailed

const SearchFallbackEmbedTimeoutForTest = SearchFallbackEmbedTimeout

const SearchFallbackMeaningTimeoutForTest = SearchFallbackMeaningTimeout

const SearchFallbackNoEmbedderForTest = SearchFallbackNoEmbedder

var SearchFallbackReasonForTest = searchFallbackReason

const SearchIssueAboveItsDocumentForTest = searchIssueAboveItsDocument

var SearchKeyFormsForTest = searchKeyForms

var SearchKeysInForTest = searchKeysIn

const SearchKeywordBudgetAtACutForTest = searchKeywordBudgetAtACut

var SearchKeywordFallbackOutcomeForTest = searchKeywordFallbackOutcome

var SearchKindsRankedForTest = SearchKinds.ranked

const SearchListKeywordForTest = searchListKeyword

const SearchListTitleForTest = searchListTitle

var SearchMeaningAskProjectionForTest = searchMeaningAskProjection

var SearchMeaningIssueProjectionForTest = searchMeaningIssueProjection

var SearchMeaningMessageProjectionForTest = searchMeaningMessageProjection

const SearchMeaningUnindexedKindsForTest = searchMeaningUnindexedKinds

const SearchMessageKindForTest = searchMessageKind

const SearchIssueKindForTest = searchIssueKind

const SearchNoKindForTest = SearchNoKind

const SearchOneProjectForTest = searchOneProject

var SearchOriginLateralForTest = searchOriginLateral

const SearchOutcomeCanceledForTest = SearchOutcomeCanceled

const SearchOutcomeFailedForTest = SearchOutcomeFailed

const SearchOutcomeOKForTest = SearchOutcomeOK

var SearchOutcomeOfForTest = searchOutcome

const SearchOutcomeTimedOutForTest = SearchOutcomeTimedOut

var SearchOwnIssueKeysForTest = searchOwnIssueKeys

const SearchOwnKeyLeadForTest = searchOwnKeyLead

const SearchOwnWindowCommentWindowsForTest = SearchOwnWindowCommentWindows

const SearchOwnWindowDocumentWindowsForTest = SearchOwnWindowDocumentWindows

var SearchParamForTest = searchParam

func SearchParametersAuthorForTest(v *SearchParameters) *string { return &v.Author }

var SearchParametersBuiltinReadForTest = SearchParameters.builtinRead

var SearchParametersFilteredForTest = SearchParameters.filtered

var SearchParametersKeywordStatementForTest = SearchParameters.keywordStatement

func SearchParametersKeywordsOnlyForTest(v *SearchParameters) *bool { return &v.KeywordsOnly }

func SearchParametersMissingIndexesForTest(v *SearchParameters) *store.SearchIndexSet {
	return &v.missingIndexes
}

var SearchParametersNumberScopeForTest = SearchParameters.numberScope

func SearchParametersOwnKeysForTest(v *SearchParameters) *[]string { return &v.ownKeys }

var SearchParametersProjectArgumentForTest = SearchParameters.projectArgument

func SearchParametersProjectForTest(v *SearchParameters) *string { return &v.Project }

var SearchParametersProjectScopeForTest = SearchParameters.projectScope

func SearchParametersProjectsForTest(v *SearchParameters) *[]string { return &v.Projects }

var SearchParametersQueryReadingForTest = SearchParameters.queryReading

var SearchParametersRanksFirstAtACutForTest = SearchParameters.ranksFirstAtACut

var SearchParametersReadsAuthorItemsForTest = SearchParameters.readsAuthorItems

var SearchParametersReadableProjectsForTest = SearchParameters.readableProjects

func SearchParametersSinceForTest(v *SearchParameters) **time.Time { return &v.Since }

var SearchParametersStatementsForTest = SearchParameters.statements

func SearchParametersStatusForTest(v *SearchParameters) *string { return &v.Status }

func SearchParametersStopWordsOnlyForTest(v *SearchParameters) *bool { return &v.stopWordsOnly }

func SearchParametersUntilForTest(v *SearchParameters) **time.Time { return &v.Until }

func SearchParametersVersionsForTest(v *SearchParameters) **store.TextVersions { return &v.Versions }

func SearchParametersViewerForTest(v *SearchParameters) *model.Viewer { return &v.Viewer }

const SearchPartsGateSQLForTest = searchPartsGateSQL

type SearchProjectScopeForTest = searchProjectScope

var SearchProjectScopeOfReadableForTest = searchProjectScope.ofReadable

type SearchQuerierForTest = searchQuerier

func SearchReadingWordsOfForTest(v searchReading) []string { return v.words }

var SearchRowFiltersForTest = searchRowFilters

var SearchRowKindsForTest = SearchRowKinds

const SearchSeveralProjectsForTest = searchSeveralProjects

const SearchShapeKeywordBusyForTest = searchShapeKeywordBusy

const SearchShapeKeywordDegradedForTest = searchShapeKeywordDegraded

const SearchShapeKeywordForTest = searchShapeKeyword

const SearchShapeMeaningAsOfForTest = searchShapeMeaningAsOf

const SearchShapeMeaningAsOfScopedForTest = searchShapeMeaningAsOfScoped

const SearchShapeMeaningEveryForTest = searchShapeMeaningEvery

const SearchShapeMeaningJoinedForTest = searchShapeMeaningJoined

const SearchShapeMeaningScopedForTest = searchShapeMeaningScoped

func SearchStatementsBm25CountForTest(v *searchStatements) string { return v.bm25Count }

func SearchStatementsBm25CountSeveralForTest(v *searchStatements) string { return v.bm25CountSeveral }

func SearchStatementsBm25CountSeveralUntilForTest(v *searchStatements) string {
	return v.bm25CountSeveralUntil
}

func SearchStatementsBm25CountUntilForTest(v *searchStatements) string { return v.bm25CountUntil }

func SearchStatementsBm25ReadForTest(v *searchStatements) [searchBM25Paths]string { return v.bm25Read }

func SearchStatementsBuiltinReadForTest(v *searchStatements) [2][2]string { return v.builtinRead }

func SearchStatementsBm25ReadNamesForTest(v *searchStatements) [searchBM25Paths]bool {
	return v.bm25ReadNames
}

func SearchStatementsBm25ReadSeveralForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadSeveral
}

func SearchStatementsBm25ReadSeveralUntilForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadSeveralUntil
}

func SearchStatementsBm25ReadUntilForTest(v *searchStatements) [searchBM25Paths]string {
	return v.bm25ReadUntil
}

var SearchStatementsByKindsForTest = &searchStatementsByKinds

type SearchStatementsForTest = searchStatements

func SearchStatementsKeywordSeveralForTest(v *searchStatements) string { return v.keywordSeveral }

func SearchStatementsKeywordSeveralUntilForTest(v *searchStatements) string {
	return v.keywordSeveralUntil
}

func SearchStatementsKeywordUntilForTest(v *searchStatements) string { return v.keywordUntil }

func SearchStatementsMeaningJoinedForTest(v *searchStatements) string { return v.meaningJoined }

func SearchStatementsMeaningJoinedUntilForTest(v *searchStatements) string {
	return v.meaningJoinedUntil
}

func SearchStatementsMeaningSeveralJoinedUntilForTest(v *searchStatements) string {
	return v.meaningSeveralJoinedUntil
}

var SearchStatusCommentVectorSQLForTest = searchStatusCommentVectorSQL

var SearchStatusFilterForTest = searchStatusFilter

const SearchStepBM25ReadForTest = searchStepBM25Read

var SearchStepClockEndEmbeddingForTest = searchStepClock.endEmbedding

var SearchStepClockEndForTest = searchStepClock.end

var SearchStepClockFinishBM25ForTest = searchStepClock.finishBM25

func SearchStepClockStartedForTest(v *searchStepClock) *time.Time { return &v.started }

const SearchStepEmbedForTest = searchStepEmbed

const SearchStepEmbedWaitForTest = SearchStepEmbedWait

const SearchStepIndexesForTest = searchStepIndexes

const SearchStepKeysForTest = searchStepKeys

const SearchStepKeywordFallbackForTest = searchStepKeywordFallback

const SearchStepMeaningSlotForTest = searchStepMeaningSlot

const SearchStepNumnodeForTest = searchStepNumnode

const SearchStepPostMarksForTest = searchStepPostMarks

const SearchStepStatementForTest = searchStepStatement

const SearchTimeoutFallbackBudgetForTest = SearchTimeoutFallbackBudget

const SearchStepAsksAtCutForTest = searchStepAsksAtCut

const SearchStepDisplayForTest = searchStepDisplay

var ServerSearchAsksAtTheCutForTest = func(s *core.Server, ctx apicontext.Context, reads apistore.Queryer, results []apidisplaymodel.SearchResult, asks []string, trees bool) error {
	return Of(s).searchAsksAtTheCut(ctx, reads, results, asks, trees)
}

var SearchTraceEndStatementForTest = (*SearchTrace).endStatement

func SearchTraceHttpStatusForTest(v *SearchTrace) **int { return &v.HttpStatus }

var SearchTraceNoteShapeForTest = (*SearchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*SearchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*SearchTrace).RecordID

var SearchTraceSettleForTest = (*SearchTrace).settle

var SearchTraceStartBM25ForTest = (*SearchTrace).startBM25

var SearchTraceStartForTest = (*SearchTrace).start

var SearchTraceStartStatementForTest = (*SearchTrace).startStatement

func SearchTraceStatementForTest(v *SearchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *SearchTrace) []SearchStep { return v.steps }

var SearchTraceTakeForTest = (*SearchTrace).take

func SearchTraceTotalUSForTest(v *SearchTrace) *int64 { return &v.TotalUS }

const SearchUntilForTest = searchUntil

const SearchViewerForTest = searchViewer

const SearchWindowCandidatesForTest = searchWindowCandidates

var SearchWindowLimitForTest = searchWindowLimit

const SuggestionOtherProjectCountForTest = suggestionOtherProjectCount

var WindowItemUUIDForTest = windowItemUUID

var WithSearchTraceForTest = WithSearchTrace

const (
	DropUnheldTermsForTest             = dropUnheldTerms
	HedgeCallFailedLineForTest         = hedgeCallFailedLine
	PriceUnheldTermsForTest            = PriceUnheldTerms
	RelatedMeaningExcludingSeenForTest = relatedMeaningExcludingSeen
	RelatedMeaningSeenForTest          = relatedMeaningSeen
	RelatedWriteSearchBudgetForTest    = relatedWriteSearchBudget
	SearchAfterPageBoundForTest        = searchAfterPageBound
	SearchEmbedBudgetForTest           = searchEmbedBudget
	SearchHeadlineSelectSQLForTest     = searchHeadlineSelectSQL
)

type RelatedCandidateForTest = relatedCandidate

type RelatedMatchesForTest = RelatedMatches

type SearchEmbedCallForTest = searchEmbedCall

var (
	ChooseRelatedTermsForTest = chooseRelatedTerms

	FillRelatedItemsForTest = fillRelatedItems

	PresentSearchTxForTest                   = presentSearchTx
	ReadRelatedTermCountsForTest             = readRelatedTermCounts
	RelatedAskStatesForTest                  = relatedAskStates
	RelatedKeywordMatchesQueryForTest        = relatedKeywordMatchesQuery
	RelatedMatchArgumentsForTest             = relatedMatchArguments
	RelatedMatchKeywordsForTest              = relatedMatchKeywords
	RelatedMatchesArgumentsForTest           = RelatedMatches.arguments
	RelatedMeaningScopedExcludingForTest     = relatedMeaningScopedStatement.excluding
	RelatedMeaningScopedQueryForTest         = relatedMeaningScopedStatement.plain
	RelatedOpenerForTest                     = relatedOpener
	RelatedPickFoundForTest                  = (*RelatedPick).found
	RelatedRawStatusCommentExclusionForTest  = relatedRawStatusCommentExclusion
	RelatedTermReadOptionsForTest            = RelatedTermReadOptions
	RelatedTermSetSQLForTest                 = relatedTermSetSQL
	SearchAsOfMeaningQueryForTest            = searchAsOfMeaningQuery
	SearchAsOfMeaningScopedQueryForTest      = searchAsOfMeaningScopedQuery
	SearchAsOfWordsArgumentsForTest          = searchAsOfWordsArguments
	SearchAsOfWordsQueryForTest              = searchAsOfWordsQuery
	SearchProjectScopeOfOwnedReadableForTest = searchProjectScope.ofOwnedReadable
	SearchReadsAfterPageForTest              = searchReads.afterPage
	SearchTraceEmbedCallsForTest             = (*SearchTrace).embedCalls
	SearchTraceNoteEmbeddingForTest          = (*SearchTrace).noteEmbedding

	ServerEmbedQueryBoundedForTest = func(s *core.Server, ctx apicontext.Context, q string) ([]float32, string, error) {
		return Of(s).embedQueryBounded(ctx, q)
	}
	ServerInsertSearchRecordForTest = func(s *core.Server, ctx apicontext.Context, trace *SearchTrace, pipeline string) error {
		return Of(s).insertSearchRecord(ctx, trace, pipeline)
	}
	ServerQueryEmbeddersForTest = func(s *core.Server) []embed.Embedder { return Of(s).queryEmbedders() }
	ServerReadAfterPageForTest  = func(s *core.Server, ctx apicontext.Context, reads searchReads, parameters SearchParameters, results []apidisplaymodel.SearchResult) error {
		return Of(s).readAfterPage(ctx, reads, parameters, results)
	}

	ServerSearchReadForTest = func(s *core.Server, ctx apicontext.Context, reads apistore.Queryer) (apistore.SearchRead, error) {
		return Of(s).searchRead(ctx, reads)
	}
)

func NewRelatedCandidateForTest(term RelatedTermForTest, tf int, quoted string) RelatedCandidateForTest {
	return relatedCandidate{relatedTerm: term, tf: tf, quoted: quoted}
}

func PageItemsAsksForTest(results []displaymodel.SearchResult) []string {
	return pageItemsOf(results).asks
}

func RelatedMatchesIdsForTest(v *RelatedMatches) *[]string { return &v.ids }

func RelatedMatchesKindsForTest(v *RelatedMatches) *[]string { return &v.kinds }

func RelatedMatchesRanksForTest(v *RelatedMatches) *[]float64 { return &v.ranks }

func RelatedRecordReasonForTest(v *RelatedRecord) *string { return &v.Reason }

func RelatedStageLegForTest(v *RelatedStage) *CrossProjectLeg { return v.leg }

func SearchTraceDegradedCauseForTest(v *SearchTrace) *string { return &v.degradedCause }

func ServerRecordRelatedCheckForTest(s *core.Server, ctx context.Context, source SuggestionSource, suggestions *displaymodel.Suggestions, project string, terms []string, outcome *asks.CrossProject) {
	Of(s).RecordRelatedChecks(ctx, RelatedCheckRecord{
		Source:      source,
		Suggestions: suggestions,
		Record:      RelatedRecord{Project: project, Terms: terms, crossProject: outcome},
	})
}

func NewSearchExactNumberSourceForTest(fields core.SearchExactNumberSourceFieldsForTest) *searchExactNumberSource {
	return &searchExactNumberSource{fields: fields.Fields, id: fields.Id, kind: fields.Kind}
}

var ProjectSearchExactNumberSourcesForTest = projectSearchExactNumberSources

var SearchExactNumberPageSQLForTest = searchExactNumberPageSQL

func SearchExactNumberProjectionIdsForTest(v searchExactNumberProjection) []string { return v.ids }

func SearchExactNumberProjectionKindsForTest(v searchExactNumberProjection) []string { return v.kinds }

func SearchExactNumberProjectionTextsForTest(v searchExactNumberProjection) []string { return v.texts }

type SearchExactNumberSourceForTest = searchExactNumberSource

var SearchExactNumberSourcesSQLForTest = searchExactNumberSourcesSQL

const SearchIssuesAloneForTest = searchIssuesAlone

var SearchKeyProjectReadableSQLForTest = searchKeyProjectReadableSQL

var SearchParametersIssueKeyStatementForTest = SearchParameters.issueKeyStatement

func SearchStatementsExactNumberForTest(v *searchStatements) *searchStatements { return v.exactNumber }

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchItemsWorkerRetryForTest = SearchItemsWorkerRetry
