package session

import "time"

func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	next.UpdatedAt, next.CredentialAt = now, now
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
	}
	if !found || next.Delivery != DeliveryConsumer {
		return next
	}
	if promised := cur.PromisedStart(); promised > 0 && promised < next.ConsumerStart {
		next.ConsumerStart, next.ConsumerCreatedAt = promised, time.Time{}
		next.MarkConsumerUnconfirmed()
	}
	return next
}
