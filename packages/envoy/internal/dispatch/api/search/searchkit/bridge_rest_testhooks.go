//go:build testhooks

package searchkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ErrSearchTimedOutForTest = ErrSearchTimedOut

var RelatedRecordRetryableForTest = relatedRecordRetryable

var SearchFailedForTest = SearchFailed

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
