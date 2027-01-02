//go:build testhooks

package searchkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var SearchKindsExclusionForTest = SearchKinds.exclusion
