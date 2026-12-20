// Package outbox builds envelopes, one of which carries the plant.
package outbox

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// plantedExpectsReply is the plant.
var plantedExpectsReply = contracts.ExpectsReplyNone // want `^expectsreply: contracts\.ExpectsReplyNone marshals to the JSON literal false, which no listener built before #2903 can read: leave the field out instead$`

// envelope says what it wants back.
type envelope struct {
	ExpectsReply listenerwire.ExpectsReply
	// ExpectsReplyNone is a field of the envelope's own, not the package's value.
	ExpectsReplyNone bool
}

// build names the values in each form the rule reads and in forms it passes.
func build(silent bool) envelope {
	sent := envelope{ExpectsReply: contracts.ExpectsReplyOptional} // allowed: the value that marshals to "optional"
	if silent {
		sent.ExpectsReply = listenerwire.ExpectsReplyNone // want `^expectsreply: listenerwire\.ExpectsReplyNone marshals to the JSON literal false`
	}
	// A comment that names contracts.ExpectsReplyNone is no finding.
	sent.ExpectsReplyNone = sent.ExpectsReply == "" // allowed: the selector of another value than either package
	_ = plantedExpectsReply
	return sent
}
