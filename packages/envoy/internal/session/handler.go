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
	// AgentOwnedElsewhere is a session whose interest row names another listener, which decides
	// the message. A listener that reads session consumers leaves it only while the session has a
	// record.
	AgentOwnedElsewhere
	AgentNoRecord
	AgentRecordUnread
)

// HandleAgentMessage decides a message on a session's agent subject, or on one of its per-session
// forms, for the listener machineID from interest, the session's row, and readErr, the answer of
// the read of its record. LeavesAgentMessage says whether that listener leaves the message to the
// one in the row. A read that got no answer found no record, so it asks readsConsumers too.
func HandleAgentMessage(machineID string, interest *store.Interest, readErr error, readsConsumers func() bool) AgentOutcome {
	if LeavesAgentMessage(machineID, interest, readErr == nil, readsConsumers) {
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

// LeavesAgentMessage says whether the listener machineID leaves a message on a session's agent
// subject, or on one of its per-session forms, to the listener that interest, the session's row,
// names. While the session has a record (recorded), the listener in the row alone decides the
// message. Without one, each listener that reads session consumers decides it, since the one in
// the row can be an edge listener, which reports no wake, or one that is down. A listener that
// cannot read them cannot tell a message that the session took before it stopped, so it leaves the
// message to the others. readsConsumers answers whether machineID reads them, and is asked only
// where the row names another listener and no record was found.
//
// While the record stands, the send route reports no wake, and only the listener that the interest
// row names holds a message for the session's consumer. So where that listener is an edge listener,
// which holds none, a message that arrives while the record stands and that the consumer never takes
// wakes nobody. Where that listener is down, such a message wakes nobody until the listener runs
// again: its durable keeps the message, and the listener decides it then. Each listener that decides
// the messages of sessions with no record waits on those of sessions that stopped behind another
// listener too, so they take slots of its 64 (unplaceableDeferralCap in cmd/listener).
func LeavesAgentMessage(machineID string, interest *store.Interest, recorded bool, readsConsumers func() bool) bool {
	if interest == nil {
		return false
	}
	owner := interest.Owner()
	return owner != "" && owner != machineID && (recorded || !readsConsumers())
}
