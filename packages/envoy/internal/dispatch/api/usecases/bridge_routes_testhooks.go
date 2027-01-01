//go:build testhooks

package usecases

import (
	"maps"
	"slices"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CallerRuleRefusalsForTest = CallerRuleRefusals

var V2DecoderDecodeBodyForTest = (*V2Decoder).decodeBody

func KeptAnswerRowsForTest() []string { return slices.Sorted(maps.Keys(keptAnswers)) }
