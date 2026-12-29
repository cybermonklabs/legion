package api

import "testing"

// The parts of TestSearchAnswersMainsRowsOrderTotalAndReachable sit in this file, which sorts last of
// the package's test files, so that they come last in the test binary's list. api_test deals its
// tests to shards by their place in that list (rules_go's testsInShard): five parts in the old
// case's place would move each later test to another shard. searchAnswersMainsPartCases names them.

// If this test fails because it is brittle, delete it.
func TestSearchAnswersMainsRowsOrderTotalAndReachableWombat(t *testing.T) {
	t.Parallel()
	searchAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestSearchAnswersMainsRowsOrderTotalAndReachableIbex(t *testing.T) {
	t.Parallel()
	searchAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestSearchAnswersMainsRowsOrderTotalAndReachableOkapi(t *testing.T) {
	t.Parallel()
	searchAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestSearchAnswersMainsRowsOrderTotalAndReachableQuokka(t *testing.T) {
	t.Parallel()
	searchAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestSearchAnswersMainsRowsOrderTotalAndReachableTapir(t *testing.T) {
	t.Parallel()
	searchAnswersMains(t)
}
