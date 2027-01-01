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
		"TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	walkTwinHiddenUsers = []string{
		"TestHiddenVectorsChangeNoDocumentOrCommentResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultAfterADelete",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsChangeNoPastMeaningResultOfAnApproximateWalk",
		"TestHiddenVectorsMadeReadableAppearInEachMeaningResult",
	}
	filteredBaseUsers = []string{
		"TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss",
		"TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestFilteredFallbackCannotRefreshItsAllowance",
		"TestFilteredPassAndExactReadTimeoutsRecover",
		"TestFilteredSearchAdmissionCoversBothKindsAndReleases",
		"TestFilteredSliceUsesRemainingDeadlineShare",
		"TestFilteredSlicesShareOnePreparationPass",
		"TestItemsThatAreNotLiveTakeNoneOfTheFilteredPasssRows",
		"TestTheFilteredPassFindsAnAuthorsItemsByTheAuthorInItsIndex",
		"TestTheFilteredPassVisitsNoItemOfAnotherProject",
	}
	keptBaseUsers = []string{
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
)

func eagerTemplates() []storetest.Filled {
	base := testserver.FilledInMain(walkTwinBaseFilled)
	hidden := testserver.FilledInMain(func(t testing.TB) storetest.Filled { return walkTwinHiddenFilled(t, base) })
	return testserver.EagerFor(
		testserver.EagerTemplate{Filled: base, Users: walkTwinBaseUsers},
		testserver.EagerTemplate{Filled: hidden, Users: walkTwinHiddenUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(filteredBaseFilled), Users: filteredBaseUsers},
		testserver.EagerTemplate{Filled: testserver.FilledInMain(keptBaseFilled), Users: keptBaseUsers},
	)
}
