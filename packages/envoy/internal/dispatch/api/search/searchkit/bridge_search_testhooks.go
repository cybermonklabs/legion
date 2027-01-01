//go:build testhooks

package searchkit

import (
	"context"
	apicontext "context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"
	apitime "time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	apidisplaymodel "github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	apistore "github.com/sjawhar/envoy/internal/dispatch/store"
)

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

var ScanKeywordListForTest = scanKeywordList

var KeywordListArgumentsForTest = keywordListArguments

const SearchConditionMetShareForTest = searchConditionMetShare

var SearchConditionRanksEveryWordForTest = searchConditionRanksEveryWord

func SearchConditionMetForTest(p SearchParameters, engine searchEngine, most int) (settings []string, statement string, arguments []any) {
	statement, arguments = p.conditionMet(engine, p.Kinds.candidateKinds(), most, nil)
	return searchConditionScan, statement, arguments
}

// SearchConditionMetWithPairsForTest is the statement that a search sends where the index of word pairs can be read.
func SearchConditionMetWithPairsForTest(ctx context.Context, tx pgx.Tx, p SearchParameters, engine searchEngine, most int) (settings []string, statement string, arguments []any, err error) {
	keys, err := readSearchPairKeys(ctx, tx, engine.conditions)
	if err != nil {
		return nil, "", nil, err
	}
	statement, arguments = p.conditionMet(engine, p.Kinds.candidateKinds(), most, keys)
	return searchConditionScan, statement, arguments, nil
}

// SearchPairsTestForTest is the test that a condition's pairs make, where pair and words answer each
// part: its SQL, whether it answers the condition without the words, and whether all of it was read.
func SearchPairsTestForTest(conditions string, pair func(first, second string) string, words func(condition string) string) (test string, exact, whole bool) {
	reader := searchConditionReader{
		pair: func(first, second string) searchPairsTest {
			return searchPairsTest{sql: pair(first, second), exact: true}
		},
		words: func(condition string) searchPairsTest { return searchPairsTest{sql: words(condition)} },
	}
	made, whole := reader.test(conditions)
	return made.sql, made.exact, whole
}

func SearchParametersLookedRowsForTest(v *SearchParameters) *int { return &v.lookedRows }

func SearchConditionRowsForTest(ctx context.Context, tx pgx.Tx, p SearchParameters, engine searchEngine) (kinds, items []string, matched *int64, err error) {
	found, err := p.conditionRows(ctx, tx, engine, searchBM25Narrow, nil, p.boundClock().Now().Add(SearchStatementBoundForAPI))
	return found.kinds, found.items, found.matched, err
}

func SearchConditionOfKindForTest(p SearchParameters, engine searchEngine, kind int, most int64) (settings []string, statement string, arguments []any) {
	arguments = append(searchBM25CountArguments(p, engine), most)
	return searchConditionScan, searchConditionOfKindSQL(p.projectScope(), searchBM25ReadParams(p.conditionWindow()), kind, searchPairsTest{}), arguments
}

var SearchConditionKindsReadForTest = searchConditionKindsRead

const SearchEngineReadingForTest = searchEngineReadingSQL

var ServerSearchKeywordListsForTest = func(s *core.Server, ctx apicontext.Context, read apistore.SearchRead) SearchKeywordLists {
	return Of(s).searchKeywordLists(ctx, read)
}

type SearchKeywordListsForTest = SearchKeywordLists

const (
	SearchKindListsForTest          = SearchKindLists
	SearchKindListsByOwnRowsForTest = SearchKindListsByOwnRows
	SearchOneKeywordListForTest     = SearchOneKeywordList
)

type SearchKeywordListDepthsForTest struct {
	Rows, Scan, KindRows, KindScan int
	Again                          bool
}

func (d SearchKeywordListDepthsForTest) Depths() SearchKeywordListDepths {
	return SearchKeywordListDepths{Rows: d.Rows, Scan: d.Scan, KindRows: d.KindRows, KindScan: d.KindScan, Again: d.Again}
}

var SearchKeywordListCountedForTest = SearchKeywordListCounted(SearchKeywordListItemText)

var SearchKeywordListLengthStepsForTest = SearchKeywordListLengthSteps

const SearchKeywordListLengthsForTest = searchKeywordListLengths

var SearchKeywordListLengthOfForTest = searchKeywordListLengthOf

const SearchKeywordListRowsKeptForTest = SearchKeywordListRowsKept

const SearchKeywordListRowsReachedForTest = SearchKeywordListRowsReached

const SearchKeywordListReadOrderForTest = SearchKeywordListReadOrder

var SearchAsOfIssueOfForTest = SearchAsOfIssueOf

const SearchAsOfTextsOfProjectForTest = SearchAsOfTextsOfProject

const SearchStepSecondConnForTest = SearchStepSecondConn

const SearchStepWordsReadForTest = SearchStepWordsRead

var MeaningWalkBreakEvenVectorsForTest = MeaningWalkBreakEvenVectors

func SearchKeywordListReadSQLForTest(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths SearchKeywordListDepthsForTest) (string, bool) {
	return searchKeywordListReadSQL(projects, window, kinds, missing, path, keywordListDepthsForTest(depths), SearchQueryParts{Words: true}, false)
}

func keywordListDepthsForTest(depths SearchKeywordListDepthsForTest) SearchKeywordListDepths {
	read := depths.Depths()
	read.Looked = searchConditionListed
	return read
}

var SearchKeywordListScoreForTest = searchKeywordListScore

var SearchKeywordListOwnTextScoreForTest = searchKeywordListOwnTextScore

var SearchKeywordListOwnProbesForTest = searchKeywordListOwnProbes

var SearchKeywordListExactForTest = searchKeywordListExact

var SearchKeywordListUnseenForTest = SearchKeywordListUnseen(searchBM25ProbeName)

const (
	SearchKeywordListScanForTest = searchKeywordListScan
)

func SearchStatementTextsForTest(kinds SearchKinds, missing store.SearchIndexSet, builtin bool, lists SearchKeywordLists) (reads, keywordPages, meaningPages []string) {
	set := SearchParameters{Kinds: kinds, missingIndexes: missing, builtin: builtin, lists: lists}.statements()
	for _, texts := range [][searchBM25Paths]string{set.bm25Read, set.bm25ReadSeveral, set.bm25ReadUntil, set.bm25ReadSeveralUntil} {
		reads = append(reads, texts[:]...)
	}
	for _, texts := range set.builtinRead {
		reads = append(reads, texts[:]...)
	}
	reads = append(reads, set.bm25Count, set.bm25CountSeveral, set.bm25CountUntil, set.bm25CountSeveralUntil)
	for _, pages := range []*searchStatements{set, set.exactNumber} {
		if pages == nil {
			continue
		}
		keywordPages = append(keywordPages, pages.keyword, pages.keywordSeveral, pages.keywordUntil, pages.keywordSeveralUntil)
		for _, forms := range []*searchMeaningForms{&pages.searchMeaningForms, pages.bound} {
			for _, form := range forms.forms() {
				meaningPages = append(meaningPages, *form.text)
			}
		}
	}
	return reads, keywordPages, meaningPages
}

var SearchAsOfEditedAtForTest = searchAsOfEditedAt

var SearchAsOfEntryIssueAtCutForTest = searchAsOfEntryIssueAtCut

var SearchAsOfIssueStatusForTest = searchAsOfIssueStatus

var SearchAsOfLiteralForTest = searchAsOfLiteral

var SearchAsOfPostFiltersForTest = searchAsOfPostFilters

var SearchAsOfQueryForTest = searchAsOfQuery

const SearchAsOfRankedPageForTest = searchAsOfRankedPage

var SearchAsOfShownForTest = searchAsOfShown

var SearchAsOfTextsForTest = searchAsOfTexts

var SearchAsOfVersionAtForTest = searchAsOfVersionAt

var SearchAsOfVersionThenForTest = searchAsOfVersionThen

var SearchAsOfVisibleItemForTest = searchAsOfVisibleItem

var SearchBM25CandidatesOfForTest = searchBM25CandidatesOf

var SearchBM25ConditionBoundedForTest = searchBM25ConditionBounded

var SearchBM25ConditionCandidatesForTest = searchBM25ConditionCandidates

const SearchBM25ConditionCandidatesNameForTest = searchBM25ConditionCandidatesName

var SearchBM25ConditionWordsQueryForTest = searchBM25ConditionWordsQuery

const SearchBM25CountIndexForTest = searchBM25CountIndex

func SearchBM25DepthsCandidatesForTest(v *searchBM25Depths) *int { return &v.candidates }

func SearchBM25DepthsCutoffForTest(v *searchBM25Depths) *int { return &v.cutoff }

type SearchBM25DepthsForTest = searchBM25Depths

func SearchBM25DepthsRescoreForTest(v *searchBM25Depths) *int { return &v.rescore }

var SearchBM25FiltersForTest = searchBM25Filters

var SearchBM25CountLabelForTest = searchBM25CountLabel

var SearchBM25LabelForTest = searchBM25Label

var SearchBM25NameQueryForTest = searchBM25NameQuery

var SearchBM25DocumentNameQueryForTest = searchBM25DocumentNameQuery

const SearchBM25NewestIndexForTest = searchBM25NewestIndex

var SearchBM25OwnerFilterForTest = searchBM25OwnerFilter

var SearchBM25OwnerFilterOfForTest = searchBM25OwnerFilterOf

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

func SearchBM25ReadEngineForTest(v *searchBM25Read) searchEngine { return v.engine }

func SearchBM25ReadIdsForTest(v *searchBM25Read) []string { return v.ids }

func SearchBM25ReadKindsForTest(v *searchBM25Read) []string { return v.kinds }

func SearchBM25ReadListsForTest(v *searchBM25Read) []string { return v.lists }

func SearchBM25ReadPathForTest(v *searchBM25Read) string { return v.path }

func SearchBM25ReadMatchedForTest(v *searchBM25Read) **int64 { return &v.matched }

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

const SearchAskKindForTest = searchAskKind

const SearchNoKindForTest = SearchNoKind

const SearchOneProjectForTest = searchOneProject

var SearchOriginLateralForTest = searchOriginLateral

var SearchOutcomeOfForTest = searchOutcome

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

const SearchShapeNoneForTest = searchShapeNone

func SearchStatementsBm25CountForTest(v *searchStatements) string { return v.bm25Count }

func SearchStatementsBm25ReadForTest(v *searchStatements) [searchBM25Paths]string { return v.bm25Read }

var SearchStatementsByKindsForTest = &searchStatementsByKinds[SearchKindLists]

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

const SearchStepBM25ReadForTest = searchStepBM25Read

const SearchAsOfDocumentWordsForTest = searchAsOfDocumentWords

const SearchAsOfPriceOfWordsForTest = searchAsOfPriceOfWords

var SearchStepClockEndEmbeddingForTest = searchStepClock.endEmbedding

var SearchStepClockEndForTest = searchStepClock.end

var SearchStepClockFinishReadForTest = searchStepClock.finishRead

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

const SearchStepDisplayForTest = searchStepDisplay

func LeaveOutAsksAtTheCutForTest(ctx context.Context, pool *store.Pool, results []displaymodel.SearchResult, asks []string, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(asks) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	read := queueAsksAtTheCut(batch, asks, cut)
	if err := pool.SendBatchInOneTrip(ctx, batch).Close(); err != nil {
		return err
	}
	read.leaveOut(ctx, results, asks, trees)
	return nil
}

var SearchTraceEndStatementForTest = (*SearchTrace).endStatement

func SearchTraceHttpStatusForTest(v *SearchTrace) **int { return &v.HttpStatus }

var SearchTraceNoteShapeForTest = (*SearchTrace).noteShape

var SearchTraceNoteVectorSetForTest = (*SearchTrace).noteVectorSet

var SearchTraceRecordIDForTest = (*SearchTrace).RecordID

var SearchTraceSettleForTest = (*SearchTrace).settle

var SearchTraceStartReadForTest = (*SearchTrace).startRead

var SearchTraceStartForTest = (*SearchTrace).start

var SearchTraceStartStatementForTest = (*SearchTrace).startStatement

// SearchAsOfHeldWordsForTest is what a page's statement gets of the words that sql ranks: sql is
// SearchAsOfWordsQueryForTest's text.
func SearchAsOfHeldWordsForTest(ctx context.Context, q store.Queryer, sql string, parameters SearchParameters) (json.RawMessage, error) {
	var words rankedWords
	err := q.QueryRow(ctx, sql, searchAsOfWordsArguments(parameters)...).Scan(&words.standing, &words.bounds, &words.documents, &words.others)
	return words.encoded(), err
}

func SearchTraceStatementForTest(v *SearchTrace) *searchStepClock { return &v.statement }

func SearchTraceStepsForTest(v *SearchTrace) []SearchStep { return v.steps }

func AppendSearchTraceStepsForTest(v *SearchTrace, steps ...SearchStep) {
	v.steps = append(v.steps, steps...)
}

var SearchTraceTakeForTest = (*SearchTrace).take

func SearchTraceTotalUSForTest(v *SearchTrace) *int64 { return &v.TotalUS }

const SearchUntilForTest = searchUntil

const SearchViewerForTest = searchViewer

const SearchWindowCandidatesForTest = searchWindowCandidates

const (
	SearchCopiedMarginForTest = searchCopiedMargin
	SearchCopiedTextsForTest  = searchCopiedTexts
	SearchCopiedIssuesForTest = searchCopiedIssues
)

func SearchWindowLimitForTest() *string { return &searchWindowLimit }

var WindowItemUUIDForTest = windowItemUUID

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

func ReadRelatedTermCountsForTest(
	ctx context.Context, q core.RelatedTermReader, project string, lexemes []string, exclude RelatedExclusion,
	viewer model.Viewer,
) (int, map[string]int, error) {
	counts, err := readRelatedTermCounts(ctx, q, project, lexemes, exclude, viewer)
	return counts.Items, counts.Df, err
}

type RelatedMatchesForTest = RelatedMatches

type SearchEmbedCallForTest = searchEmbedCall

var (
	ChooseRelatedTermsForTest = chooseRelatedTerms

	FillRelatedItemsForTest = fillRelatedItems

	ReadRelatedHiddenKeyWordsForTest = readRelatedHiddenKeyWords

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
	RelatedTermCountsSQLForTest              = relatedTermCountsSQL
	RelatedTermSetSQLForTest                 = relatedTermSetSQL
	RelatedTermShownCountsSQLForTest         = relatedTermShownCountsSQL
	RelatedTermShownSetSQLForTest            = relatedTermShownSetSQL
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

func RelatedRecordReasonForTest(v *RelatedRecord) *string { return &v.Reason }

func RelatedStageLegForTest(v *RelatedStage) *CrossProjectLeg { return v.leg }

func ServerRecordRelatedCheckForTest(s *core.Server, ctx context.Context, source SuggestionSource, suggestions *displaymodel.Suggestions, project string, terms []string, outcome *asks.CrossProject) {
	Of(s).RecordRelatedChecks(ctx, RelatedCheckRecord{
		Source:      source,
		Suggestions: suggestions,
		Record:      RelatedRecord{Project: project, Terms: terms, crossProject: outcome},
	})
}

func MeaningItemArmFieldForTest(v *meaningItem) *meaningVectorArmKind { return v.arm }

var MeaningItemArmOfForTest = meaningItemArmOf

var MeaningItemArmStatementForTest = meaningItemArm.statement

func MeaningItemColdForTest(v *meaningItem) bool { return v.cold }

func MeaningItemCopiesForTest(v *meaningItem) int64 { return v.copies }

func MeaningItemKindFieldForTest(v *meaningItem) core.MeaningItemKind { return v.kind }

var MeaningItemReadsForTest = (*meaningItem).reads

func MeaningItemStatementSqlForTest(v *meaningItemStatement) string { return v.sql }

func MeaningItemStatementUnreadForTest(v *meaningItemStatement) []int { return v.unread }

var MeaningPrewarmPassSessionForTest = (*meaningPrewarmPass).session

func MeaningQueueArmsFieldForTest(v *meaningQueue) []*meaningVectorArmKind { return v.arms }

var MeaningQueueBuildForTest = (*meaningQueue).build

func MeaningQueueCancelsForTest(v *meaningQueue) *[]context.CancelFunc { return &v.cancels }

func MeaningQueueChangedForTest(v *meaningQueue) **sync.Cond { return &v.changed }

func MeaningQueueColdSpentForTest(v *meaningQueue) *time.Duration { return &v.coldSpent }

var MeaningQueueColdTimeoutForTest = (*meaningQueue).coldTimeout

var MeaningQueueDegradedForTest = (*meaningQueue).degraded

func MeaningQueueHelpersHeldForTest(v *meaningQueue) *atomic.Int64 { return &v.helpersHeld }

var MeaningQueueItemArgumentsForTest = (*meaningQueue).itemArguments

var MeaningQueueJoinForTest = (*meaningQueue).join

// MeaningQueueMarkMovedForTest runs the look of a search over projects that lost its first reader,
// on the search's transaction tx, and returns the causes it marks the page with.
func MeaningQueueMarkMovedForTest(ctx context.Context, s *core.Server, tx pgx.Tx, projects []string, deadline time.Time) []string {
	q := Of(s).newMeaningQueue(SearchParameters{}, nil, projects, deadline, "")
	q.reader, q.readerReleased = meaningFirstHelper, true
	q.markMoved(ctx, tx)
	return q.degraded()
}

var MeaningQueueMergeForTest = (*meaningQueue).merge

func MeaningQueueMuForTest(v *meaningQueue) *sync.Mutex { return &v.mu }

var MeaningQueueNextForTest = (*meaningQueue).next

var MeaningQueueOpenHelperForTest = (*meaningQueue).openHelper

var MeaningQueueQueueForTest = (*meaningQueue).queue

var MeaningQueueRecordColdDropsForTest = (*meaningQueue).recordColdDrops

var MeaningQueueRecordForTest = (*meaningQueue).record

var MeaningQueueRecordHelpersForTest = (*meaningQueue).recordHelpers

var MeaningQueueRecordRoundsForTest = (*meaningQueue).recordRounds

var MeaningQueueRunItemForTest = (*meaningQueue).runItem

func MeaningQueueRunningForTest(v *meaningQueue) *int { return &v.running }

var MeaningQueueSetVectorForTest = (*meaningQueue).setVector

var MeaningQueueSettleForTest = (*meaningQueue).settle

func MeaningQueueSharedForTest(v *meaningQueue) []*meaningItem { return v.shared }

var MeaningQueueStatementForTest = (*meaningQueue).statement

var MeaningQueueStopForTest = (*meaningQueue).stop

var MeaningQueueTimingHoldForTest = (*meaningQueue).timingHold

func MeaningQueueWaitForTest(v *meaningQueue) *duty.Work { return &v.wait }

var MeaningQueueWalkDepthForTest = (*meaningQueue).walkDepth

var MeaningQueueWalkSearchForTest = (*meaningQueue).walkSearch

func MeaningSessionReadBlocksForTest(v *meaningSessionRead) int64 { return v.blocks }

func MeaningSessionReadProbeBytesForTest(v *meaningSessionRead) int64 { return v.probeBytes }

func MeaningSessionReadReadBytesForTest(v *meaningSessionRead) int64 { return v.readBytes }

func MeaningSessionReadReadTimeForTest(v *meaningSessionRead) time.Duration { return v.readTime }

func MeaningSessionReadReadsUnavailableForTest(v *meaningSessionRead) error {
	return v.readsUnavailable
}

func MeaningSessionReadSessionForTest(v *meaningSessionRead) int { return v.session }

func MeaningSessionReadWindowsForTest(v *meaningSessionRead) int64 { return v.windows }

func MeaningVectorArmKindGraphForTest(v *meaningVectorArmKind) store.MeaningGraphKind { return v.graph }

func MeaningVectorArmKindKindForTest(v *meaningVectorArmKind) string { return v.kind }

func MeaningVectorArmKindNameForTest(v *meaningVectorArmKind) string { return v.name }

var MeaningVectorParamsNextForTest = meaningVectorParams.next

func MeaningVectorResidencyClockForTest(v *MeaningVectorResidency) *clock.Clock { return &v.clock }

func MeaningVectorResidencyPassBudgetForTest(v *MeaningVectorResidency) *int64 { return &v.passBudget }

var MeaningVectorResidencyPassForTest = (*MeaningVectorResidency).pass

func MeaningVectorResidencyPrewarmForTest(v *MeaningVectorResidency) *MeaningVectorPrewarm {
	return &v.prewarm
}

type LostMeaningTransactionFieldsForTest struct {
	Err error
}

func NewLostMeaningTransactionForTest(f LostMeaningTransactionFieldsForTest) *lostMeaningTransaction {
	return &lostMeaningTransaction{err: f.Err}
}

func NewMeaningConnStateForTest(f core.MeaningConnStateFieldsForTest) *meaningConnState {
	return &meaningConnState{role: f.Role}
}

type MeaningItemFieldsForTest struct {
	Kind    core.MeaningItemKind
	Arm     *meaningVectorArmKind
	Project string
	Copies  int64
	Cold    bool
}

func NewMeaningItemForTest(f MeaningItemFieldsForTest) *meaningItem {
	return &meaningItem{kind: f.Kind, arm: f.Arm, project: f.Project, copies: f.Copies, cold: f.Cold}
}

type MeaningItemAnswerFieldsForTest struct {
	Flag       bool
	Rows       string
	Held       bool
	Timeout    time.Duration
	Left       time.Duration
	RolledBack bool
}

func NewMeaningItemAnswerForTest(f MeaningItemAnswerFieldsForTest) *meaningItemAnswer {
	return &meaningItemAnswer{flag: f.Flag, rows: f.Rows, held: f.Held, timeout: f.Timeout, left: f.Left, rolledBack: f.RolledBack}
}

type MeaningPrewarmPassFieldsForTest struct {
	Budget int64
	Queue  []meaningPrewarmWork
}

func NewMeaningPrewarmPassForTest(f MeaningPrewarmPassFieldsForTest) *meaningPrewarmPass {
	return &meaningPrewarmPass{budget: f.Budget, queue: f.Queue}
}

type MeaningPrewarmWorkFieldsForTest struct {
	Relation *meaningRelationWork
}

func NewMeaningPrewarmWorkForTest(f MeaningPrewarmWorkFieldsForTest) *meaningPrewarmWork {
	return &meaningPrewarmWork{relation: f.Relation}
}

func NewMeaningQueueForTest(f core.MeaningQueueFieldsForTest) *meaningQueue {
	return &meaningQueue{s: f.S}
}

type MeaningRelationWorkFieldsForTest struct {
	MeaningPrewarmRelation store.MeaningPrewarmRelation
	Open                   map[int64]bool
}

func NewMeaningRelationWorkForTest(f MeaningRelationWorkFieldsForTest) *meaningRelationWork {
	return &meaningRelationWork{MeaningPrewarmRelation: f.MeaningPrewarmRelation, open: f.Open}
}

type MeaningSliceFieldsForTest struct {
	Arm     *meaningVectorArmKind
	Project string
	Reach   store.MeaningReach
}

func NewMeaningSliceForTest(f MeaningSliceFieldsForTest) *meaningSlice {
	return &meaningSlice{arm: f.Arm, project: f.Project, reach: f.Reach}
}

type MeaningVectorArmKindFieldsForTest struct {
	Name                string
	Kind                string
	Selection           string
	Live                func(credential string) string
	Readable            string
	Filters             func(window searchWindow) string
	Projection          string
	ExactWhenUnwalkable bool
	ExactWhenShort      bool
	Graph               store.MeaningGraphKind
}

func NewMeaningVectorArmKindForTest(f MeaningVectorArmKindFieldsForTest) *meaningVectorArmKind {
	return &meaningVectorArmKind{name: f.Name, kind: f.Kind, selection: f.Selection, live: f.Live, readable: f.Readable, filters: f.Filters, projection: f.Projection, exactWhenUnwalkable: f.ExactWhenUnwalkable, exactWhenShort: f.ExactWhenShort, graph: f.Graph}
}

type MeaningVectorParamsFieldsForTest struct {
	First int
}

func NewMeaningVectorParamsForTest(f MeaningVectorParamsFieldsForTest) *meaningVectorParams {
	return &meaningVectorParams{first: f.First}
}

func NewRelatedMeaningSlotForTest(f core.RelatedMeaningSlotFieldsForTest) *relatedMeaningSlot {
	return &relatedMeaningSlot{slots: f.Slots}
}

var QueryEmbeddingCollectForTest = (*QueryEmbedding).collect

var QueryEmbeddingVectorForForTest = (*QueryEmbedding).vectorFor

var RelatedMeaningSlotTakeForTest = (*relatedMeaningSlot).take

func SearchMeaningFormsMeaningEveryForTest(v *searchMeaningForms) string { return v.meaningEvery }

func SearchMeaningFormsMeaningScopedForTest(v *searchMeaningForms) string { return v.meaningScoped }

var SearchParametersBoundClockForTest = SearchParameters.boundClock

func SearchStatementsBoundForTest(v *searchStatements) *searchMeaningForms { return v.bound }

func SearchStatementsSearchMeaningFormsForTest(v *searchStatements) *searchMeaningForms {
	return &v.searchMeaningForms
}

func SearchTraceIdForTest(v *SearchTrace) string { return v.id }

var SearchTraceNoteDegradedForTest = (*SearchTrace).noteDegraded

var ServerMeaningGraphKindOfForTest = func(s *core.Server, arm *meaningVectorArmKind) apistore.MeaningGraphKind {
	return Of(s).meaningGraphKindOf(arm)
}

var ServerMeaningVectorArmsFillForTest = func(s *core.Server, ctx apicontext.Context, q apistore.Queryer, asked bool) core.FillState {
	return Of(s).meaningVectorArmsFill(ctx, q, asked)
}

var ServerMeaningVectorsFillOnForTest = func(s *core.Server, ctx apicontext.Context, q apistore.Queryer) core.FillState {
	return Of(s).meaningVectorsFillOn(ctx, q)
}

var ServerNewMeaningQueueForTest = func(s *core.Server, parameters SearchParameters, arms []*meaningVectorArmKind, readProjects []string, deadline apitime.Time, identity string) *meaningQueue {
	return Of(s).newMeaningQueue(parameters, arms, readProjects, deadline, identity)
}

var ServerSearchFallbackAllowanceForTest = func(s *core.Server) apitime.Duration { return Of(s).searchFallbackAllowance() }

var ServerStartQueryEmbeddingForTest = func(s *core.Server, ctx apicontext.Context, parameters SearchParameters) *QueryEmbedding {
	return Of(s).startQueryEmbedding(ctx, parameters)
}

var AnswersByKeywordsForTest = answersByKeywords

var CrossProjectDropReasonForTest = crossProjectDropReason

var ErrMeaningSlotWaitForTest = errMeaningSlotWait

var MeaningArmColumnNamesForTest = meaningArmColumnNames

var MeaningArmsBoundSQLForTest = meaningArmsBoundSQL

const MeaningArmsExportSQLForTest = meaningArmsExportSQL

const MeaningArmsExportFailedLineForTest = meaningArmsExportFailedLine

const MeaningArmsLockWaitForTest = meaningArmsLockWait

var MeaningArmsUnreadSQLForTest = meaningArmsUnreadSQL

const MeaningCandidatesItemForTest = meaningCandidatesItem

const MeaningCodeItemForTest = meaningCodeItem

const MeaningColdBudgetForTest = meaningColdBudget

const MeaningConn0ForTest = meaningConn0

const MeaningExactItemForTest = meaningExactItem

var MeaningFilteredBudgetsForTest = meaningFilteredBudgets

const MeaningFilteredCodeForTest = meaningFilteredCode

const MeaningFilteredCommentAllowanceForTest = meaningFilteredCommentAllowance

const MeaningFilteredCommentPassFractionForTest = meaningFilteredCommentPassFraction

const MeaningFilteredDocumentAllowanceForTest = meaningFilteredDocumentAllowance

const MeaningFilteredDocumentPassFractionForTest = meaningFilteredDocumentPassFraction

const MeaningFilteredFallbackForTest = meaningFilteredFallback

const MeaningFilteredFirstSearchForTest = meaningFilteredFirstSearch

const MeaningFilteredKeptForTest = meaningFilteredKept

const MeaningFilteredPassForTest = meaningFilteredPass

const MeaningFilteredWalkForTest = meaningFilteredWalk

const MeaningFirstHelperForTest = meaningFirstHelper

var MeaningGraphCurrentSQLForTest = meaningGraphCurrentSQL

var MeaningGraphKindForTest = meaningGraphKind

type MeaningItemForTest = meaningItem

var MeaningItemMarkerForTest = meaningItemMarker

const MeaningKeptItemForTest = meaningKeptItem

const MeaningOtherHelperForTest = meaningOtherHelper

var MeaningPageBindingsForTest = meaningPageBindings

const MeaningPassItemForTest = meaningPassItem

type MeaningPrewarmWorkForTest = meaningPrewarmWork

var MeaningQueueArmsForTest = meaningQueueArms

type MeaningQueueForTest = meaningQueue

const MeaningQueueHelpersForTest = meaningQueueHelpers

type MeaningRowForTest = meaningRow

const MeaningShareReserveForTest = meaningShareReserve

const MeaningShortItemForTest = meaningShortItem

type MeaningSliceForTest = meaningSlice

type MeaningVectorArmKindForTest = meaningVectorArmKind

func MeaningVectorArmKindsForTest() *[]*meaningVectorArmKind { return &meaningVectorArmKinds }

var MeaningVectorAskArmForTest = meaningVectorAskArm

func MeaningVectorDocumentArmForTest() *meaningVectorArmKind { return &meaningVectorDocumentArm }

var MeaningVectorFormArmsForTest = meaningVectorFormArms

const MeaningVectorGraphsGateForTest = meaningVectorGraphsGate

var MeaningVectorIssueArmForTest = meaningVectorIssueArm

const MeaningVectorLocksSQLForTest = meaningVectorLocksSQL

var MeaningVectorMessageArmForTest = meaningVectorMessageArm

const MeaningVectorPrewarmEveryForTest = meaningVectorPrewarmEvery

var MeaningVectorReachedForTest = meaningVectorReached

var MeaningVectorReadProjectsForTest = meaningVectorReadProjects

const MeaningVectorRowsBatchForTest = meaningVectorRowsBatch

const MeaningWalkItemForTest = meaningWalkItem

var MeaningWalkVectorForTest = meaningWalkVector

var RelatedKeywordsOnlyNoteForTest = relatedKeywordsOnlyNote

type RelatedMeaningSlotForTest = relatedMeaningSlot

type SearchColdDropsForTest = searchColdDrops

type SearchHelpersForTest = searchHelpers

var SearchMeaningUnreadBoundForTest = searchMeaningUnreadBound

var SearchOutcomeForTest = searchOutcome

var SearchParamsUnreadForTest = searchParamsUnread

const SearchShapeVectorsForTest = searchShapeVectors

const SearchStepColdDroppedForTest = searchStepColdDropped

const SearchStepCountForTest = searchStepCount

const SearchStepFilteredPassForTest = searchStepFilteredPass

const SearchStepHelpersForTest = searchStepHelpers

const SearchStepPageForTest = searchStepPage

const SearchStepRound1ForTest = searchStepRound1

const SearchStepRound2ForTest = searchStepRound2

const SearchStepSlowestExactForTest = searchStepSlowestExact

const SearchStepSlowestWalkForTest = searchStepSlowestWalk

type SearchWindowForTest = searchWindow

const SearchStepRerankForTest = searchStepRerank

var SearchEngineAndKeysReadingSQLForTest = searchEngineAndKeysReadingSQL

type SearchPageForTest = searchPage

type SearchPageFieldsForTest struct {
	SearchResponse displaymodel.SearchResponse
	Inputs         []rerank.Input
	PassageIDs     []string
	Leads          int
}

func NewSearchPageForTest(f SearchPageFieldsForTest) *searchPage {
	return &searchPage{SearchResponse: f.SearchResponse, inputs: f.Inputs, passageIDs: f.PassageIDs, leads: f.Leads}
}

func SearchPageInputsForTest(v *searchPage) *[]rerank.Input { return &v.inputs }

func SearchRerankingFinishPageForTest(r core.SearchReranking, ctx context.Context, params SearchParameters, page *searchPage) error {
	return finishRerankPage(ctx, r, params, page)
}

var (
	BestRerankPassageForTest             = bestRerankPassage
	RerankOpeningForTest                 = rerankOpening
	RerankPassagesForTest                = rerankPassages
	RerankTermsForTest                   = rerankTerms
	SearchPageExcerptRerankInputsForTest = (*searchPage).excerptRerankInputs
)

var SearchKeyProjectsAloneForTest = searchKeyProjectsAlone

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

const SearchItemsWorkerRetryForTest = SearchItemsWorkerRetry
