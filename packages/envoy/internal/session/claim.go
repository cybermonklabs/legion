package session

import "time"

func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	ended := next.NarrowedUntil
	next.UpdatedAt, next.CredentialAt, next.NarrowedUntil = now, now, 0
	if next.uncredentialed {
		next.CredentialAt, next.uncredentialed = 0, false
	}
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
		if cur.NarrowedUntil != ended {
			next.NarrowedUntil = cur.NarrowedUntil
		}
	}
	if !found || next.Delivery != DeliveryConsumer || cur.ConsumerStay != next.ConsumerStay {
		return next
	}
	if promised := cur.PromisedStart(); promised > 0 && promised < next.ConsumerStart {
		next.ConsumerStart, next.ConsumerCreatedAt = promised, time.Time{}
		next.MarkConsumerUnconfirmed()
	}
	return next
}
