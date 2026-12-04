package embedtest

// Answer describes one distinct HTTP answer shape written by the fake Bedrock
// embedder server. Every answer it writes is declared in fakeAnswers and held
// to testdata/answer-inventory.tsv by TestEveryAnswerOfTheFakeHasARow.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

var fakeAnswers = []Answer{}
