package topology

import "math/big"

// MessageIDs is the publish ids (Nats-Msg-Id) of a stream, as its row states them. Every server
// that holds the stream keeps each id in memory until the duplicate window has passed it.
type MessageIDs struct {
	// Messages is how many messages with an id the stream stores in 72 hours at ten times today's
	// load.
	Messages Number
	// Share is the largest part of Messages that one duplicate window holds.
	Share Number
	// Characters is the length of the longest id.
	Characters int
}

// InWindow is how many ids the busiest duplicate window holds at ten times, rounded up. Its value
// is empty where Messages or Share is no number.
func (m *MessageIDs) InWindow() Number {
	messages, counted := new(big.Rat).SetString(m.Messages.Value)
	share, shared := new(big.Rat).SetString(m.Share.Value)
	if !counted || !shared {
		return Number{}
	}
	return Number{Value: ceil(messages.Mul(messages, share)).String(), Source: m.Messages.Source + ", times " + m.Share.Source}
}
