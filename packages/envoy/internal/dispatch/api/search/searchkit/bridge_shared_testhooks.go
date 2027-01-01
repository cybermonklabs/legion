//go:build testhooks

package searchkit

import (
	"context"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendSearchOriginsForTest = appendSearchOrigins

var CountAuthorFirstForTest = countAuthorFirst

const SearchNobodysItemForTest = searchNobodysItem

func SearchBM25AuthorCountForTest(count string) string {
	return searchBM25AuthorCount(count, searchBM25ReadParams(searchSince))
}

var CountBM25ForTest = countBM25

const HeadlineOptionsForTest = headlineOptions

const MeaningEveryProjectForTest = meaningEveryProject

const MeaningOneProjectForTest = meaningOneProject

const MeaningOneProjectJoinedForTest = meaningOneProjectJoined

type MeaningProjectScopeForTest = meaningProjectScope

func NewRelatedInputForTest(f RelatedInputFieldsForTest) *RelatedInput {
	return &RelatedInput{Embedding: f.Embedding, ExcludeIssues: f.ExcludeIssues, KeywordsOnly: f.KeywordsOnly, Project: f.Project, Question: f.Question, Record: f.Record, Source: f.Source, Text: f.Text, Title: f.Title, Viewer: f.Viewer}
}

func NewSearchParametersForTest(f SearchParametersFieldsForTest) *SearchParameters {
	parameters := &SearchParameters{Author: f.Author, KeywordsOnly: f.KeywordsOnly, lists: f.Lists, Kinds: f.Kinds, Limit: f.Limit, missingIndexes: f.MissingIndexes, NumberProject: f.NumberProject, Offset: f.Offset, ownKeys: f.OwnKeys, Project: f.Project, Projects: f.Projects, Reading: f.Reading, rerank: f.Rerank, Since: f.Since, Status: f.Status, Text: f.Text, Trees: f.Trees, Until: f.Until, Versions: f.Versions, Viewer: f.Viewer, Who: f.Who, wideRows: f.WideRows, conditionStops: f.ConditionStops}
	if f.ListDepths != nil {
		depths := keywordListDepthsForTest(*f.ListDepths)
		parameters.listDepths = &depths
	}
	return parameters
}

func NewSuggestionSourceForTest(f core.SuggestionSourceFieldsForTest) *SuggestionSource {
	return &SuggestionSource{Actor: f.Actor, ArtifactID: f.ArtifactID, AskID: f.AskID, IssueKey: f.IssueKey, Kind: f.Kind}
}

var NullableTextForTest = NullableText

var ReadBM25ForTest = readBM25

var ReadSearchEngineForTest = ReadSearchEngine

const RelatedCheckAllowanceForTest = relatedCheckAllowance

const RelatedFoundForTest = RelatedFound

type RelatedInputFieldsForTest struct {
	Embedding     *RelatedEmbedding
	ExcludeIssues []string
	KeywordsOnly  bool
	Project       string
	Question      bool
	Record        bool
	Source        SuggestionSource
	Text          string
	Title         string
	Viewer        func(context.Context) (model.Viewer, error)
}

type RelatedInputForTest = RelatedInput

var RelatedKeywordExcludingQueryForTest = relatedKeywordExcludingQuery

var RelatedKeywordQueryForTest = relatedKeywordQuery

const RelatedMeaningAllowanceForTest = relatedMeaningAllowance

const RelatedNoneForTest = RelatedNone

const RelatedNotMadeForTest = RelatedNotMade

var RelatedQOpenerForTest = relatedQOpener

type RelatedTermForTest = relatedTerm

const RelatedTermLimitForTest = relatedTermLimit

type RelatedTermsForTest = RelatedTerms

var ScanSearchRowsForTest = scanSearchRows

var SearchBM25AnyWordForTest = searchBM25AnyWord

const SearchBM25AuthorForTest = searchBM25Author

var SearchBM25CountArgumentsForTest = searchBM25CountArguments

const SearchBM25IndexForTest = searchBM25Index

var SearchBM25KindIndexForTest = searchBM25KindIndex

const SearchBM25NameIndexForTest = searchBM25NameIndex

const SearchBM25NarrowForTest = searchBM25Narrow

var SearchBM25PathForForTest = searchBM25PathFor

type SearchBM25PathForTest = searchBM25Path

var SearchBM25ReadArgumentsForTest = searchBM25ReadArguments

type SearchBM25ReadForTest = searchBM25Read

var SearchBM25ReadPlanResetForTest = searchBM25ReadPlanReset

var SearchBM25ReadPlanSettingsForTest = searchBM25ReadPlanSettings

var SearchBM25StatementArgumentsForTest = searchBM25StatementArguments

const SearchBM25WideForTest = searchBM25Wide

const SearchDefaultLimitForTest = SearchDefaultLimit

func SearchEngineConditionsForTest(v *searchEngine) string { return v.conditions }

func SearchEngineRankedForTest(v *searchEngine) string { return v.ranked }

func SearchEngineLeftOutForTest(v *searchEngine) int { return v.leftOut }

var SearchFusedSQLForTest = searchFusedSQL

const SearchFusionKForTest = searchFusionK

var SearchIndexedKindsForTest = SearchIndexedKinds

var SearchKeyFormsForTest = searchKeyForms

var SearchKeywordRankForTest = searchKeywordRank

var SearchKeywordScanForTest = &searchKeywordScan

var SearchKindsCandidateKindsForTest = SearchKinds.candidateKinds

type SearchKindsForTest = SearchKinds

func SearchKindsStatementsForTest(kinds SearchKinds) *searchStatements {
	return kinds.statements(SearchKindLists)
}

var SearchKindsStatementsOfForTest = SearchKinds.statements

const SearchMeaningFloorForTest = searchMeaningFloor

var SearchMeaningQueryArgumentsForTest = searchMeaningQueryArguments

func SearchMeaningRankedPageForTest(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds) string {
	return searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown, seen, kinds, searchRankedLegs, "kinds")
}

var SearchMeaningScanForTest = &searchMeaningScan

const SearchMeaningSeenParamForTest = searchMeaningSeenParam

var SearchParametersBm25CountForTest = SearchParameters.bm25Count

func SearchParametersBm25ReadForTest(p SearchParameters, path searchBM25Path) (read string, names bool) {
	parts := SearchWordsAlone
	if p.Engine != nil {
		parts = p.Engine.parts()
	}
	return p.bm25Read(path, parts)
}

func SearchParametersBuiltinForTest(v *SearchParameters) *bool { return &v.builtin }

func SearchParametersCountScanForTest(parameters SearchParameters) (set, reset []string) {
	return parameters.countScan()
}

type SearchParametersFieldsForTest struct {
	Author         string
	KeywordsOnly   bool
	Lists          SearchKeywordLists
	ListDepths     *SearchKeywordListDepthsForTest
	Kinds          SearchKinds
	Limit          int
	MissingIndexes store.SearchIndexSet
	NumberProject  string
	Offset         int
	OwnKeys        []string
	Project        string
	Projects       []string
	Reading        *searchReading
	Rerank         bool
	Since          *time.Time
	Status         string
	Text           string
	Trees          bool
	Until          *time.Time
	Versions       *store.TextVersions
	Viewer         model.Viewer
	WideRows       int
	Who            model.Actor
	ConditionStops bool
}

type SearchParametersForTest = SearchParameters

func SearchParametersListsForTest(v *SearchParameters) *SearchKeywordLists { return &v.lists }

func SearchParametersLiveMeanForTest(v *SearchParameters) *bool { return &v.liveMean }

func SearchParametersConditionStopsForTest(v *SearchParameters) *bool { return &v.conditionStops }

func SearchParametersWideRowsForTest(v *SearchParameters) *int { return &v.wideRows }

func SearchParametersKindsForTest(v *SearchParameters) *SearchKinds { return &v.Kinds }

func SearchParametersLimitForTest(v *SearchParameters) *int { return &v.Limit }

func SearchParametersOffsetForTest(v *SearchParameters) *int { return &v.Offset }

var SearchParametersReadScanForTest = SearchParameters.readScan

func SearchParametersTextForTest(v *SearchParameters) *string { return &v.Text }

var SearchQOpenerForTest = searchQOpener

var SearchQueryArgumentsForTest = searchQueryArguments

var SearchQueryBodyForTest = searchQueryBody

type SearchRecordFiltersForTest = SearchRecordFilters

var SearchScanSettingsForTest = searchScanSettings

const SearchSeenParamForTest = searchSeenParam

const SearchSinceForTest = searchSince

const SearchStatementBoundForTest = SearchStatementBoundForAPI

var SearchStatementEndedForTest = SearchStatementEnded

func SearchStatementsKeywordForTest(v *searchStatements) string { return v.keyword }

func SearchStatementsMeaningEveryForTest(v *searchStatements) string { return v.meaningEvery }

func SearchStatementsMeaningScopedForTest(v *searchStatements) string { return v.meaningScoped }

func SearchStatementsMeaningSeveralForTest(v *searchStatements) string { return v.meaningSeveral }

func SearchStatementsMeaningSeveralJoinedForTest(v *searchStatements) string {
	return v.meaningSeveralJoined
}

type SearchStepForTest = SearchStep

const SearchTotalCapForTest = searchTotalCap

const SearchWebsearchTextForTest = searchWebsearchText

const SuggestionRelatedCountForTest = suggestionRelatedCount

const SuggestionSearchDepthForTest = suggestionSearchDepth

var ErrSearchOutOfTimeForTest = errSearchOutOfTime

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const SearchWordsMemoryForTest = SearchWordsMemory
