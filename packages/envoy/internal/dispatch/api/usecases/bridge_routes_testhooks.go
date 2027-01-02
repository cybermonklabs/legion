//go:build testhooks

package usecases

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CallerRuleRefusalsForTest = CallerRuleRefusals

var ErrKeptUnjudgedForTest = errKeptUnjudged

var ServerRefuseKeptForTest = (*Server).refuseKept

var V2DecoderDecodeBodyForTest = (*V2Decoder).decodeBody
