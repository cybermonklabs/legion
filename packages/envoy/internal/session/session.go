package session

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

var ErrNoSessionRecord = errors.New("no session record")

// ErrNoConsumerDelivery reports that the session's record names no consumer that relays its messages.
var ErrNoConsumerDelivery = errors.New("the session record names no consumer delivery")

// ErrTopicNotCaptured reports that the deployed stream does not capture the message's topic, so no
// session consumer relays the message.
var ErrTopicNotCaptured = errors.New("the deployed stream does not capture the topic")

// ErrBeforeConsumerStart reports a stored message below the consumer start in the session's record
// (SessionEntry.ConsumerStart). It does not say whether the session took the message: a consumer
// made again starts after what its session acknowledged, a session's first consumer can start after
// messages that the stream stored before the session registered, and the recorded start can be above
// the real one until the session registers again.
var ErrBeforeConsumerStart = errors.New("the stored message is below the consumer start in the session record, which does not say whether the session took it")

func (e SessionEntry) ConsumerRelaysStored(captured bool, storedSeq uint64) bool {
	return captured && e.ConsumerHoldsStored(storedSeq)
}

// Resolve returns nil where the session's record says that its own consumer relays the message, and
// otherwise the reason the record does not say so.
func Resolve(item contracts.Envelope, sessionID string, entry *SessionEntry, storedSeq uint64, captured bool) error {
	switch {
	case entry == nil:
		return fmt.Errorf("%w for session %s", ErrNoSessionRecord, sessionID)
	case entry.ConsumerRelaysStored(captured, storedSeq):
		return nil
	case entry.Delivery != DeliveryConsumer:
		return fmt.Errorf("%w for session %s", ErrNoConsumerDelivery, sessionID)
	case !captured:
		return fmt.Errorf("%w: topic %s, session %s", ErrTopicNotCaptured, item.Topic, sessionID)
	default:
		return fmt.Errorf("%w: stream sequence %d, consumer start %d, session %s", ErrBeforeConsumerStart, storedSeq, entry.ConsumerStart, sessionID)
	}
}
