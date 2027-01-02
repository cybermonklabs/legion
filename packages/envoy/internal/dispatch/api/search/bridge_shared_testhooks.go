//go:build testhooks

package search

import (
	"github.com/sjawhar/envoy/dispatchops/searches"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func FirstTermForTest(query string) string { return searchkit.ReadSearchQuery(query).FirstTerm() }

var FixedRelatedViewerForTest = fixedRelatedViewer

const SearchRecordsWindowMaxForTest = searches.RecordsWindowMax

type SearchResultsV2ForTest = searchResultsV2

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type SearchTermRefreshForTest = searchTermRefresh

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
