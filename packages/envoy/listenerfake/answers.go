// Package listenerfake holds the in-process fake Envoy listener used by the
// Dispatch test harness. Every answer it writes is declared in fakeAnswers and
// held to testdata/answer-inventory.tsv by TestEveryAnswerOfTheFakeHasARow.
package listenerfake

// Answer describes one distinct HTTP answer shape written by the fake listener.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

var fakeAnswers = []Answer{}
