package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

// openAskDirectly opens an ask, sets a gate, reopens an ask and writes a person's review directly,
// as a test does on purpose.
func openAskDirectly(exec func(string, ...any), documents *docs.API) {
	exec(`insert into asks (id, state) values ($1, 'open')`) // allowed: a test file is outside the rule
	documents.SetFormGate(func(string) error { return nil }) // allowed: a test file is outside the rule
	_ = asks.Settle("a", asks.Reopened())                    // allowed: a test file is outside the rule
	_ = docs.QueueReview(docs.ReviewKindPerson)              // allowed: a test file is outside the rule
}
