//go:build testhooks

package search

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BeginSearchTermRefreshForTest = beginSearchTermRefresh

const SearchTermRefreshStatementTimeoutForTest = searchTermRefreshStatementTimeout

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
