//go:build testhooks

package issuelists_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listCorpusUsers are the top-level tests that open the list corpus (seedListCorpus).
var listCorpusUsers = []string{
	"TestAPriorityListAnswersWhileAWriterHoldsItsTables",
	"TestAPriorityListAnswersWithinItsBoundOnEveryPlan",
	"TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex",
	"TestNoListingRequestReadsMoreOnTheGenericPlan",
	"TestNoListingShapeReadsMoreThanMainsText",
	"TestTheListsBufferBoundFailsEachPlantedRead",
}

func eagerTemplates() []storetest.Filled {
	return testserver.EagerFor(testserver.EagerTemplate{Filled: testserver.FilledInMain(listCorpusFilled), Users: listCorpusUsers})
}
