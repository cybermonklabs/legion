//go:build testhooks

package search_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	walkTwinBaseUsers = []string{
		"TestAColdGraphsWalkEndsAtItsShare",
		"TestASearchThatLosesItsTransactionToAnItemAnswersByKeywords",
		"TestATimedOutItemRunsOnTheFirstHelper",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultAfterADelete",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoPastMeaningResultAndItWalksNoGraph",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	walkTwinHiddenUsers = []string{
		"TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultAfterADelete",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoPastMeaningResultAndItWalksNoGraph",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	filteredBaseUsers = []string{
		"TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss",
		"TestAFilteredSearchsMarksTellNothingOfAStatusCommentsHiddenLines",
		"TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead",
		"TestAPrivateProjectsRowsChangeTheFilteredSearchMarksOfItsOwner",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestFilteredFallbackCannotRefreshItsAllowance",
		"TestFilteredPassAndExactReadTimeoutsRecover",
		"TestFilteredSearchAdmissionCoversBothKindsAndReleases",
		"TestFilteredSliceUsesRemainingDeadlineShare",
		"TestFilteredSlicesShareOnePreparationPass",
		"TestHiddenRowsNearestTheQueryMoveNoPlaceOfAJoinedList",
		"TestItemsThatAreNotLiveTakeNoneOfTheFilteredPasssRows",
		"TestTheFilteredPassFindsAnAuthorsItemsByTheAuthorInItsIndex",
		"TestTheFilteredPassReadsOneEntryPastItsRowLimit",
		"TestTheFilteredPassVisitsNoItemOfAnotherProject",
	}
	keptBaseUsers = []string{
		"TestAComparisonOneByOneTakesTheVectorInsideTheRow",
		"TestAFilterIsReadFromItsItemsUpToTheWalksBreakEven",
		"TestAFilterPastTheBoundReadsNoVectorOfItsItems",
		"TestAFilterThatKeepsFewItemsReadsThoseItemsAlone",
		"TestAFiltersItemsPastTheRowLimitAnswerTheNearest",
		"TestAListIsWholeFromWhicheverSetItStarts",
		"TestAListLeavesTheWalkAfterItTimeAndThePlannersSettings",
		"TestAListThatPassesItsBoundLeavesAColdGraphItsWalk",
		"TestAReadOfAFiltersItemsThatTimesOutLeavesTheArmComplete",
		"TestASearchForABareNumberReadsAFiltersItemsAlone",
		"TestItemsAReaderMayNotReadMoveNoBoundOfTheirSearch",
		"TestTheItemsOfAnAuthorOfNearlyAllAreReadInTheirProjectAlone",
		"TestTheReadOfAFiltersItemsVisitsNoItemOfAnotherProject",
		"TestTheRecordNamesOneListWithItsOwnTime",
		"TestWorkBeforeAColdGraphsWalkTakesNoneOfItsTime",
	}
	readerCostUsers = []string{
		"TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt",
		"TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForItOnTheOneKeywordList",
	}
	hiddenRowsBaseUsers = []string{
		"TestAHiddenProjectMovesNoCheckOfAListedProject",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswers",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheSettingOn",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped",
		"TestTheArmsHeaderTurnsTheVectorArmsOnForItsOwnSearchAlone",
	}
	hiddenRowsVectorUsers = []string{
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswers",
		"TestHiddenRowsMadeReadableAppearInTheReadersAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRoute",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersFromTheResultsRouteOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsFullSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutes",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersFromTheOtherRoutesOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheSettingOn",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStopped",
		"TestRowsAReaderMayNotReadChangeNoneOfItsMeaningSearchAnswersWithTheWorkerStoppedOnTheOneKeywordList",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers",
		"TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswersWithTheWorkerStopped",
	}
	searchResultsUsers = []string{
		"TestJoinedMeaningPlansKeepOwnerLookupsBounded",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForAsks",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForComments",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForDocuments",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForKeywords",
		"TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForMessages",
	}
)

func eagerTemplates() []storetest.Filled {
	base := testserver.FilledInMain(walkTwinBaseFilled)
	hidden := testserver.FilledInMain(func(t testing.TB) storetest.Filled { return walkTwinHiddenFilled(t, base) })
	return testserver.EagerFor(
		testserver.EagerTemplate{Filled: base, Users: walkTwinBaseUsers},
		testserver.EagerTemplate{Filled: hidden, Users: walkTwinHiddenUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(filteredBaseFilled), Users: filteredBaseUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(keptBaseFilled), Users: keptBaseUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(readerCostFilled), Users: readerCostUsers},
	)
}

func besideTemplates() []storetest.Filled {
	hiddenRows := testserver.FilledInMain(hiddenRowsBaseFilled)
	hiddenRowsVector := testserver.FilledInMain(func(t testing.TB) storetest.Filled { return hiddenRowsVectorBaseFilled(t, hiddenRows) })
	return testserver.EagerFor(
		testserver.EagerTemplate{Filled: hiddenRows, Users: hiddenRowsBaseUsers},
		testserver.EagerTemplate{Filled: hiddenRowsVector, Users: hiddenRowsVectorUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(searchResultsFilled), Users: searchResultsUsers},
	)
}
