package session

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/nats-io/nats.go"
)

type AgentOutcome uint8

const (
	// AgentHasRecord is a session with a record, live or unresponsive. Its consumer delivers the
	// message, or the consumer its next registration starts does. Where the record says its
	// consumer holds the message (SessionEntry.ConsumerHoldsStored), a listener whose user may
	// read session consumers holds it until that consumer takes it and reports the session's
	// wake when it did not (cmd/listener's decideConsumerCopy); otherwise it acknowledges the
	// message and reports no wake.
	AgentHasRecord AgentOutcome = iota
	AgentOwnedElsewhere
	AgentNoRecord
	AgentRecordUnread
)

func HandleAgentMessage(machineID string, interest *store.Interest, readErr error) AgentOutcome {
	if interest != nil && interest.Owner() != "" && interest.Owner() != machineID {
		return AgentOwnedElsewhere
	}
	switch {
	case readErr == nil:
		return AgentHasRecord
	case errors.Is(readErr, nats.ErrKeyNotFound):
		return AgentNoRecord
	default:
		return AgentRecordUnread
	}
}
