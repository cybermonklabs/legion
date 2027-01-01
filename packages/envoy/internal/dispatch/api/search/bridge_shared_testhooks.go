//go:build testhooks

package search

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var FirstTermForTest = firstTerm

var FixedRelatedViewerForTest = fixedRelatedViewer

const SearchRecordsWindowMaxForTest = searchRecordsWindowMax

type SearchResultsV2ForTest = searchResultsV2

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RefreshSearchTermStatsForTest = RefreshSearchTermStats

type SearchTermRefreshForTest = searchTermRefresh

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
