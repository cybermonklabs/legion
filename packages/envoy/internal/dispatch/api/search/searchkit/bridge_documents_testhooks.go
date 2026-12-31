//go:build testhooks

package searchkit

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var RelatedExcludedOwnersForTest = relatedExcludedOwners

const RelatedFusedSQLForTest = relatedFusedSQL

var RelatedKeywordLegsForTest = relatedKeywordLegs

var RelatedTermWeightsForTest = relatedTermWeights

var SearchKindsExclusionForTest = SearchKinds.exclusion

var SearchMeaningArmsForTest = searchMeaningArms

const SearchMeaningSimilarityForTest = searchMeaningSimilarity

var SearchPresentTextsForTest = searchPresentTexts

type SuggestionSourceForTest = SuggestionSource
