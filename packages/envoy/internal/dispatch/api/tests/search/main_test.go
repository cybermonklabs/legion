//go:build testhooks

package search_test

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testserver.RunTestsBeside(m, row165EagerTemplates, besideTemplates) }))
}

var row165CorpusMode = flag.String("row165.corpus", "stock", "when to fill the search results corpus: stock or shared")

func row165EagerTemplates() []storetest.Filled {
	templates := eagerTemplates()
	if !selectedTopLevel("TestJoinedMeaningPlansKeepOwnerLookupsBounded") &&
		!selectedTopLevel("TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordList") {
		return templates
	}
	fmt.Fprintf(os.Stderr, "search-results-corpus: mode=%s\n", *row165CorpusMode)
	switch *row165CorpusMode {
	case "stock":
		return templates
	case "shared":
		return append(templates, filledInMain(func(t testing.TB) storetest.Filled {
			return searchResultsFilled(t, searchResultsEmbedder())
		}))
	default:
		panic(fmt.Sprintf("unknown row165.corpus mode %q", *row165CorpusMode))
	}
}
